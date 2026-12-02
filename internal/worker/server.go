package worker

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sort"
	"sync"
	"syscall"
	"time"

	"github.com/wang-junjian/omniruntime/internal/artifact"
)

// Engine is implemented by real and fixture workers.
type Engine interface {
	Implementation() string
	Version() string
	Capabilities() []string
	Load(ctx context.Context, request LoadRequest) (LoadResult, error)
	Infer(ctx context.Context, request InferRequest) (InferenceResult, error)
	Close() error
}

// ServerConfig holds worker startup configuration.
type ServerConfig struct {
	InstanceID  string
	ModelRoot   string
	InputRoot   string
	RuntimeRoot string
	Engine      Engine
}

// Serve runs until unload, a signal, or the main service watchdog closes stdin.
func Serve(config ServerConfig) error {
	if config.InstanceID == "" {
		return errors.New("instance ID is required")
	}
	if config.Engine == nil {
		return errors.New("engine is required")
	}

	listener, err := inheritedListener()
	if err != nil {
		return fmt.Errorf("inherit listener: %w", err)
	}
	defer listener.Close()

	stdinDone := make(chan struct{})
	go func() {
		io.Copy(io.Discard, os.Stdin)
		close(stdinDone)
	}()

	srv := &server{
		config:   config,
		engine:   config.Engine,
		active:   make(map[string]context.CancelFunc),
		shutdown: make(chan struct{}),
	}

	httpServer := &http.Server{Handler: srv.handler(), ReadHeaderTimeout: 5 * time.Second}
	serveErrors := make(chan error, 1)
	go func() {
		serveErrors <- httpServer.Serve(listener)
	}()

	sigCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var serveErr error
	select {
	case <-stdinDone:
		log.Printf("stdin closed, shutting down")
	case <-sigCtx.Done():
		log.Printf("signal received, shutting down")
	case <-srv.shutdown:
		log.Printf("unload requested, shutting down")
	case serveErr = <-serveErrors:
	}

	srv.cancelActive()
	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), 5*time.Second)
	shutdownErr := httpServer.Shutdown(shutdownCtx)
	cancelShutdown()
	if shutdownErr != nil {
		_ = httpServer.Close()
		return shutdownErr
	}
	closeErr := config.Engine.Close()
	if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
		return serveErr
	}
	return closeErr
}

type server struct {
	config       ServerConfig
	engine       Engine
	mu           sync.Mutex
	loaded       bool
	draining     bool
	active       map[string]context.CancelFunc
	shutdown     chan struct{}
	shutdownOnce sync.Once
}

func (s *server) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/health", s.health)
	mux.HandleFunc("/v1/load", s.load)
	mux.HandleFunc("/v1/unload", s.unload)
	mux.HandleFunc("/v1/infer", s.infer)
	mux.HandleFunc("/v1/cancel", s.cancel)
	return mux
}

func (s *server) health(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodGet) {
		return
	}
	s.mu.Lock()
	active := len(s.active)
	status := "ready"
	if s.draining {
		status = "draining"
	}
	s.mu.Unlock()
	writeResponse(w, Response{
		ProtocolVersion: ProtocolVersion,
		Result: mustMarshal(Health{
			ProtocolVersion: ProtocolVersion,
			Status:          status,
			Capabilities:    s.engine.Capabilities(),
			Runtimes:        []string{"onnx"},
			Implementations: []string{s.engine.Implementation()},
			WorkerVersion:   s.engine.Version(),
			ActiveRequests:  active,
			QueueDepth:      0,
			MaxConcurrency:  1,
			QueueCapacity:   0,
			Limits: HealthLimits{
				MaxTextFrameBytes:     1048576,
				MaxBinaryFrameBytes:   4194304,
				MaxArtifactBytes:      25 * 1024 * 1024,
				MaxInitialCreditBytes: 16777216,
			},
		}),
	})
}

func (s *server) load(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	var request LoadRequest
	if err := decodeRequest(w, r, &request); err != nil {
		writeError(w, Envelope{}, "invalid_request", err.Error(), http.StatusBadRequest)
		return
	}
	if !s.validEnvelope(w, request.Envelope) {
		return
	}
	s.mu.Lock()
	if s.draining {
		s.mu.Unlock()
		writeError(w, request.Envelope, "worker_not_ready", "worker 正在 draining", http.StatusServiceUnavailable)
		return
	}
	if s.loaded {
		s.mu.Unlock()
		writeError(w, request.Envelope, "instance_conflict", "模型已加载", http.StatusConflict)
		return
	}
	s.mu.Unlock()
	result, err := s.engine.Load(r.Context(), request)
	if err != nil {
		writeEngineError(w, request.Envelope, err)
		return
	}
	s.mu.Lock()
	s.loaded = true
	s.mu.Unlock()
	writeResponse(w, Response{
		ProtocolVersion: ProtocolVersion,
		RequestID:       request.RequestID,
		InstanceID:      request.InstanceID,
		Result:          mustMarshal(result),
	})
}

func (s *server) unload(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	var request UnloadRequest
	if err := decodeRequest(w, r, &request); err != nil {
		writeError(w, Envelope{}, "invalid_request", err.Error(), http.StatusBadRequest)
		return
	}
	if !s.validEnvelope(w, request.Envelope) {
		return
	}
	s.mu.Lock()
	if s.draining {
		s.mu.Unlock()
		writeError(w, request.Envelope, "worker_not_ready", "worker 已在卸载", http.StatusServiceUnavailable)
		return
	}
	s.draining = true
	s.loaded = false
	cancelled := make([]string, 0, len(s.active))
	for id, cancel := range s.active {
		cancelled = append(cancelled, id)
		cancel()
	}
	s.mu.Unlock()
	sort.Strings(cancelled)
	writeResponse(w, Response{
		ProtocolVersion: ProtocolVersion,
		RequestID:       request.RequestID,
		InstanceID:      request.InstanceID,
		Result:          mustMarshal(UnloadResult{CancelledRequestIDs: cancelled}),
	})
	s.shutdownOnce.Do(func() { close(s.shutdown) })
}

func (s *server) infer(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	var request InferRequest
	if err := decodeRequest(w, r, &request); err != nil {
		writeError(w, Envelope{}, "invalid_request", err.Error(), http.StatusBadRequest)
		return
	}
	if !s.validEnvelope(w, request.Envelope) {
		return
	}
	s.mu.Lock()
	if !s.loaded || s.draining {
		s.mu.Unlock()
		writeError(w, request.Envelope, "model_not_loaded", "模型尚未加载", http.StatusConflict)
		return
	}
	if len(s.active) >= 1 {
		s.mu.Unlock()
		writeError(w, request.Envelope, "queue_full", "worker 执行槽已满", http.StatusTooManyRequests)
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	s.active[request.RequestID] = cancel
	s.mu.Unlock()
	defer func() {
		cancel()
		s.mu.Lock()
		delete(s.active, request.RequestID)
		s.mu.Unlock()
	}()

	result, err := s.engine.Infer(ctx, request)
	if err != nil {
		writeEngineError(w, request.Envelope, err)
		return
	}
	writeResponse(w, Response{
		ProtocolVersion: ProtocolVersion,
		RequestID:       request.RequestID,
		InstanceID:      request.InstanceID,
		Result:          mustMarshal(result),
	})
}

func (s *server) cancel(w http.ResponseWriter, r *http.Request) {
	if !requireMethod(w, r, http.MethodPost) {
		return
	}
	var request CancelRequest
	if err := decodeRequest(w, r, &request); err != nil {
		writeError(w, Envelope{}, "invalid_request", err.Error(), http.StatusBadRequest)
		return
	}
	if !s.validEnvelope(w, request.Envelope) {
		return
	}
	if request.TargetRequestID == "" {
		writeError(w, request.Envelope, "invalid_request", "target_request_id 不能为空", http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	cancel, ok := s.active[request.TargetRequestID]
	s.mu.Unlock()
	state := "not_found"
	if ok {
		cancel()
		state = "cancelled"
	}
	writeResponse(w, Response{
		ProtocolVersion: ProtocolVersion,
		RequestID:       request.RequestID,
		InstanceID:      request.InstanceID,
		Result:          mustMarshal(CancelResult{State: state}),
	})
}

func (s *server) validEnvelope(w http.ResponseWriter, envelope Envelope) bool {
	code := ""
	message := ""
	switch {
	case envelope.ProtocolVersion != ProtocolVersion:
		code = "unsupported_protocol_version"
		message = "协议版本不匹配"
	case envelope.RequestID == "" || envelope.InstanceID == "" || envelope.IdempotencyKey == "":
		code = "invalid_request"
		message = "关联 ID 和幂等键不能为空"
	case envelope.InstanceID != s.config.InstanceID:
		code = "invalid_request"
		message = "实例 ID 不匹配"
	}
	if code != "" {
		writeError(w, envelope, code, message, http.StatusBadRequest)
		return false
	}
	return true
}

func (s *server) cancelActive() {
	s.mu.Lock()
	for _, cancel := range s.active {
		cancel()
	}
	s.mu.Unlock()
}

func decodeRequest(w http.ResponseWriter, r *http.Request, target any) error {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4*1024*1024))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return errors.New("请求 JSON 无效")
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return errors.New("请求只能包含一个 JSON 对象")
	}
	return nil
}

func requireMethod(w http.ResponseWriter, r *http.Request, method string) bool {
	if r.Method == method {
		return true
	}
	w.Header().Set("Allow", method)
	writeError(w, Envelope{}, "method_not_allowed", "请求方法不允许", http.StatusMethodNotAllowed)
	return false
}

func writeResponse(w http.ResponseWriter, response Response) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	json.NewEncoder(w).Encode(response)
}

func writeError(w http.ResponseWriter, envelope Envelope, code, message string, status int) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(Response{
		ProtocolVersion: ProtocolVersion,
		RequestID:       envelope.RequestID,
		InstanceID:      envelope.InstanceID,
		Error: &ErrorBody{
			Code:    code,
			Message: message,
		},
	})
}

func writeEngineError(w http.ResponseWriter, envelope Envelope, err error) {
	if errors.Is(err, context.Canceled) {
		writeError(w, envelope, "cancelled", "推理已取消", http.StatusConflict)
		return
	}
	var artifactErr *artifact.Error
	if errors.As(err, &artifactErr) {
		status := http.StatusUnprocessableEntity
		switch artifactErr.Code {
		case "invalid_request", "unauthorized_path":
			status = http.StatusBadRequest
		case "artifact_too_large":
			status = http.StatusRequestEntityTooLarge
		case "cancelled", "model_not_loaded", "instance_conflict":
			status = http.StatusConflict
		case "queue_full":
			status = http.StatusTooManyRequests
		case "worker_not_ready":
			status = http.StatusServiceUnavailable
		}
		writeError(w, envelope, artifactErr.Code, artifactErr.Message, status)
		return
	}
	var engineErr *Error
	if errors.As(err, &engineErr) {
		writeError(w, envelope, engineErr.Code, engineErr.Message, http.StatusUnprocessableEntity)
		return
	}
	writeError(w, envelope, "internal_error", "引擎执行失败", http.StatusInternalServerError)
}

func mustMarshal(value any) json.RawMessage {
	data, _ := json.Marshal(value)
	return data
}

func inheritedListener() (net.Listener, error) {
	file := os.NewFile(3, "inherited-listener")
	if file == nil {
		return nil, errors.New("listener FD 3 is required")
	}
	defer file.Close()
	return net.FileListener(file)
}

// ParseFlags parses common worker flags.
func ParseFlags() ServerConfig {
	instanceID := flag.String("instance-id", "", "model instance ID")
	modelRoot := flag.String("model-root", "", "model root directory")
	inputRoot := flag.String("input-root", "", "input artifact root directory")
	runtimeRoot := flag.String("runtime-root", "", "runtime root directory")
	flag.Parse()
	return ServerConfig{
		InstanceID:  *instanceID,
		ModelRoot:   *modelRoot,
		InputRoot:   *inputRoot,
		RuntimeRoot: *runtimeRoot,
	}
}
