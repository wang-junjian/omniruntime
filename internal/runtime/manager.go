// Package runtime owns loaded model instances and their worker processes.
package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/wang-junjian/omniruntime/internal/artifact"
	"github.com/wang-junjian/omniruntime/internal/manifest"
	"github.com/wang-junjian/omniruntime/internal/task"
	"github.com/wang-junjian/omniruntime/internal/worker"
)

// Status is the runtime state of one model.
type Status string

const (
	StatusStopped   Status = "stopped"
	StatusLoading   Status = "loading"
	StatusReady     Status = "ready"
	StatusUnloading Status = "unloading"
	StatusFailed    Status = "failed"
)

// View is an immutable runtime snapshot.
type View struct {
	Status        Status      `json:"status"`
	InstanceID    string      `json:"model_instance_id,omitempty"`
	WorkerVersion string      `json:"worker_version,omitempty"`
	LoadMS        int64       `json:"load_ms,omitempty"`
	Error         *task.Error `json:"error,omitempty"`
}

// Event asks clients to resynchronize through REST.
type Event struct {
	ModelID string `json:"model_id"`
	Runtime View   `json:"runtime"`
}

// Config wires process, artifact and worker adapters.
type Config struct {
	WorkerBinary       string
	FixtureBinary      string
	LlamaBinary        string
	FixtureLlamaBinary string
	MLXPython          string
	MLXWorkerScript    string
	ModelDir           string
	ArtifactDir        string
	RuntimeDir         string
	QueueTimeout       time.Duration
	InferTimeout       time.Duration
	LoadTimeout        time.Duration
	UnloadTimeout      time.Duration
	HealthInterval     time.Duration
	MaxConcurrency     int
	QueueCapacity      int
}

// Manager is the only writer of instance state and process ownership.
type Manager struct {
	config    Config
	artifacts *artifact.Store
	outputs   *artifact.OutputStore

	mu        sync.Mutex
	instances map[string]*Instance
	subs      map[uint64]chan Event
	nextSub   uint64
	closing   bool
}

// Instance mutable fields are guarded by Manager.mu. Configuration is immutable after ready.
type Instance struct {
	ModelID        string
	ID             string
	State          Status
	Capability     manifest.Capability
	Runtime        manifest.Runtime
	Voices         map[string]int32
	SampleRate     int
	Process        *exec.Cmd
	Stdin          io.WriteCloser
	Listener       net.Listener
	backend        instanceBackend
	Options        worker.LoadOptions
	Resources      worker.Resources
	Implementation string
	WorkerVersion  string
	LoadDuration   time.Duration
	LastError      *task.Error
	Reservations   int
	ExecSem        chan struct{}
	Idle           chan struct{}
	WaitDone       chan struct{}
	WaitErr        error
	DiagnosticRef  string
}

// TranscriptionRequest is one committed audio input and its validated standard options.
type TranscriptionRequest struct {
	Input          artifact.Ref
	ResponseFormat string
	Language       string
	RuntimeOptions json.RawMessage
}

// TranscriptionResult contains measured main-service queue time and worker inference time.
type TranscriptionResult struct {
	InstanceID     string
	Implementation string
	Output         worker.InferenceOutput
	QueueMS        int64
	InferenceMS    int64
}

// SpeechRequest is one validated non-streaming TTS request.
type SpeechRequest struct {
	RequestID      string
	Input          string
	Voice          string
	ResponseFormat string
	Speed          float64
	RuntimeOptions json.RawMessage
}

// SpeechResult transfers a verified output lease to the HTTP handler.
type SpeechResult struct {
	RequestID      string
	InstanceID     string
	Implementation string
	Output         *artifact.Output
	QueueMS        int64
	InferenceMS    int64
}

// NewManager creates an empty runtime registry.
func NewManager(config Config, artifacts *artifact.Store) (*Manager, error) {
	if artifacts == nil {
		return nil, errors.New("artifact store is required")
	}
	if config.MaxConcurrency < 1 {
		config.MaxConcurrency = 1
	}
	if config.QueueCapacity < 0 {
		config.QueueCapacity = 0
	}
	if config.HealthInterval == 0 {
		config.HealthInterval = time.Second
	}
	if config.LoadTimeout == 0 {
		config.LoadTimeout = 120 * time.Second
	}
	if config.UnloadTimeout == 0 {
		config.UnloadTimeout = 30 * time.Second
	}
	if config.QueueTimeout == 0 {
		config.QueueTimeout = 5 * time.Second
	}
	if config.InferTimeout == 0 {
		config.InferTimeout = 60 * time.Second
	}
	if err := os.MkdirAll(config.RuntimeDir, 0o700); err != nil {
		return nil, fmt.Errorf("create runtime directory: %w", err)
	}
	outputs, err := artifact.NewOutputStore(filepath.Join(config.RuntimeDir, "output"))
	if err != nil {
		return nil, err
	}
	if err := outputs.Cleanup(); err != nil {
		return nil, err
	}
	manager := &Manager{
		config:    config,
		artifacts: artifacts,
		outputs:   outputs,
		instances: make(map[string]*Instance),
		subs:      make(map[uint64]chan Event),
	}
	if err := manager.recoverLlamaProcesses(); err != nil {
		return nil, err
	}
	return manager, nil
}

// Load starts a new process, checks health, and performs one real worker load.
func (m *Manager) Load(ctx context.Context, model manifest.Manifest, options worker.LoadOptions) (View, error) {
	instanceID, err := artifact.NewRequestID()
	if err != nil {
		return View{}, fmt.Errorf("generate instance ID: %w", err)
	}
	if isDirectLlama(model) {
		return m.loadLlama(ctx, model, instanceID, options)
	}
	executable, err := m.workerFor(model)
	if err != nil {
		return View{}, err
	}
	resources, err := resourcesFor(model, m.config.MaxConcurrency)
	if err != nil {
		return View{}, err
	}

	m.mu.Lock()
	if m.closing {
		m.mu.Unlock()
		return View{}, &task.Error{Code: "unavailable", Message: "服务正在停止", ModelID: model.ID}
	}
	if existing, ok := m.instances[model.ID]; ok && existing.State != StatusFailed {
		m.mu.Unlock()
		return View{}, &task.Error{Code: "instance_conflict", Message: "模型已有运行实例或生命周期操作", ModelID: model.ID}
	}
	m.mu.Unlock()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return View{}, fmt.Errorf("create worker listener: %w", err)
	}
	defer listener.Close()
	idle := make(chan struct{})
	close(idle)
	instance := &Instance{
		ModelID:        model.ID,
		ID:             instanceID,
		State:          StatusLoading,
		Capability:     model.Capability,
		Runtime:        model.Runtime,
		Voices:         make(map[string]int32, len(model.Capabilities.Voices)),
		Listener:       listener,
		backend:        instanceBackend{kind: backendWorkerV1},
		Options:        options,
		Resources:      resources,
		Implementation: model.Implementation,
		ExecSem:        make(chan struct{}, m.config.MaxConcurrency),
		Idle:           idle,
		WaitDone:       make(chan struct{}),
	}
	for _, voice := range model.Capabilities.Voices {
		instance.Voices[voice.ID] = voice.SpeakerID
	}

	m.mu.Lock()
	m.instances[model.ID] = instance
	m.mu.Unlock()
	m.publish(model.ID)

	if err := m.startProcess(instance, executable); err != nil {
		return View{}, m.failLoad(instance, err)
	}

	loadCtx, cancel := context.WithTimeout(ctx, m.config.LoadTimeout)
	defer cancel()
	if err := m.waitReady(loadCtx, instance, model); err != nil {
		cause := &task.Error{Code: "worker_not_ready", Message: "worker 启动后未就绪", ModelID: model.ID}
		if errors.Is(err, context.Canceled) {
			cause = &task.Error{Code: "cancelled", Message: "加载已取消", ModelID: model.ID}
		}
		return View{}, m.failLoad(instance, cause)
	}

	modelRef := worker.ArtifactRef{Root: worker.ArtifactModel, Path: model.ID, MIMEType: "application/x-directory"}
	for _, file := range model.Files {
		modelRef.SizeBytes += model.FileIntegrity[file].SizeBytes
	}
	start := time.Now()
	result, err := instance.backend.worker.Load(loadCtx, worker.LoadRequest{
		Envelope: worker.Envelope{
			ProtocolVersion: worker.ProtocolVersion,
			RequestID:       instanceID,
			InstanceID:      instanceID,
			IdempotencyKey:  instanceID,
		},
		Manifest:  model,
		Model:     modelRef,
		Resources: resources,
		Options:   options,
	})
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return View{}, m.failLoad(instance, &task.Error{Code: "worker_not_ready", Message: "worker 加载超时", ModelID: model.ID})
		}
		return View{}, m.failLoad(instance, mapWorkerError(err, model.ID))
	}
	if result.InstanceID != instanceID {
		return View{}, m.failLoad(instance, &task.Error{Code: "worker_not_ready", Message: "worker 返回了不同的实例 ID", ModelID: model.ID})
	}
	if len(result.Capabilities) != 1 || result.Capabilities[0] != string(model.Capability) {
		return View{}, m.failLoad(instance, &task.Error{Code: "worker_not_ready", Message: "worker load capability 与 manifest 不匹配", ModelID: model.ID})
	}
	if model.Capability == manifest.CapabilityTTS {
		if result.SampleRate <= 0 {
			return View{}, m.failLoad(instance, &task.Error{Code: "worker_not_ready", Message: "TTS worker 未报告有效采样率", ModelID: model.ID})
		}
		for _, voice := range model.Capabilities.Voices {
			if int(voice.SpeakerID) >= result.NumSpeakers {
				return View{}, m.failLoad(instance, &task.Error{Code: "worker_not_ready", Message: "TTS worker speaker 数不覆盖 manifest voices", ModelID: model.ID})
			}
		}
	}

	m.mu.Lock()
	instance.State = StatusReady
	instance.SampleRate = result.SampleRate
	instance.WorkerVersion = result.WorkerVersion
	instance.LoadDuration = time.Since(start)
	instance.LastError = nil
	m.mu.Unlock()
	m.publish(model.ID)

	go m.supervise(instance)
	return m.View(model.ID), nil
}

// Transcribe builds an ASR request; runInference owns queueing, RPC convergence, and input cleanup.
func (m *Manager) Transcribe(ctx context.Context, modelID string, request TranscriptionRequest) (TranscriptionResult, error) {
	completed, err := m.runInference(ctx, modelID, worker.InferRequest{
		Envelope: worker.Envelope{
			ProtocolVersion: worker.ProtocolVersion,
			RequestID:       request.Input.RequestID,
			IdempotencyKey:  request.Input.RequestID,
		},
		Capability: manifest.CapabilityASR,
		Input: worker.InferenceInput{Artifacts: []worker.ArtifactRef{{
			Root: worker.ArtifactInput, Path: request.Input.Path, MIMEType: "audio/wav",
			SizeBytes: request.Input.SizeBytes, SHA256: request.Input.SHA256,
		}}},
		StandardOptions: worker.StandardOptions{ResponseFormat: request.ResponseFormat, Language: request.Language},
		RuntimeOptions:  request.RuntimeOptions,
	})
	if err != nil {
		return TranscriptionResult{}, err
	}
	return TranscriptionResult{
		InstanceID:     completed.instance.ID,
		Implementation: completed.instance.Implementation,
		Output:         completed.result.Output,
		QueueMS:        completed.queueMS,
		InferenceMS:    completed.result.Metrics.InferenceMS,
	}, nil
}

// Synthesize returns a verified WAV lease or abandons and removes the worker output.
func (m *Manager) Synthesize(ctx context.Context, modelID string, request SpeechRequest) (SpeechResult, error) {
	if !artifact.ValidRequestID(request.RequestID) || request.ResponseFormat != "wav" ||
		math.IsNaN(request.Speed) || math.IsInf(request.Speed, 0) || request.Speed < 0.25 || request.Speed > 4 {
		return SpeechResult{}, &task.Error{Code: "invalid_request", Message: "TTS 请求参数无效", ModelID: modelID}
	}
	speed := request.Speed
	completed, err := m.runInference(ctx, modelID, worker.InferRequest{
		Envelope: worker.Envelope{
			ProtocolVersion: worker.ProtocolVersion,
			RequestID:       request.RequestID,
			IdempotencyKey:  request.RequestID,
		},
		Capability:      manifest.CapabilityTTS,
		Input:           worker.InferenceInput{Text: request.Input},
		StandardOptions: worker.StandardOptions{ResponseFormat: request.ResponseFormat, Voice: request.Voice, Speed: &speed},
		RuntimeOptions:  request.RuntimeOptions,
	})
	if err != nil {
		return SpeechResult{}, err
	}
	if completed.delivery == nil {
		m.discardOutput(completed.instance.ID, worker.InferRequest{Capability: manifest.CapabilityTTS, Envelope: worker.Envelope{RequestID: request.RequestID}})
		return SpeechResult{}, &task.Error{Code: "internal_error", Message: "TTS 输出所有权未建立", ModelID: modelID}
	}
	if len(completed.result.Output.Artifacts) != 1 {
		completed.delivery.abandon()
		return SpeechResult{}, &task.Error{Code: "inference_failed", Message: "TTS worker 必须返回恰好一个输出 artifact", ModelID: modelID}
	}
	artifactRef := completed.result.Output.Artifacts[0]
	if artifactRef.Root != worker.ArtifactOutput {
		completed.delivery.abandon()
		return SpeechResult{}, &task.Error{Code: "unauthorized_path", Message: "TTS 输出必须使用 output root", ModelID: modelID}
	}
	output, err := m.outputs.Open(artifact.OutputRef{
		InstanceID: completed.instance.ID, RequestID: request.RequestID, Path: artifactRef.Path,
		MIMEType: artifactRef.MIMEType, SizeBytes: artifactRef.SizeBytes, SHA256: artifactRef.SHA256,
	})
	if err != nil {
		completed.delivery.abandon()
		return SpeechResult{}, mapArtifactError(err, modelID)
	}
	if output.Audio.SampleRate != completed.instance.SampleRate {
		_ = output.Close()
		completed.delivery.abandon()
		return SpeechResult{}, &task.Error{Code: "inference_failed", Message: "TTS 输出采样率与 load 结果不一致", ModelID: modelID}
	}
	completed.delivery.accept()
	return SpeechResult{
		RequestID: request.RequestID, InstanceID: completed.instance.ID,
		Implementation: completed.instance.Implementation, Output: output,
		QueueMS: completed.queueMS, InferenceMS: completed.result.Metrics.InferenceMS,
	}, nil
}

type inferenceOutcome struct {
	result worker.InferenceResult
	err    error
}

type inferenceCompletion struct {
	result   worker.InferenceResult
	instance *Instance
	queueMS  int64
	delivery *outputDelivery
}

type executionLease struct {
	manager  *Manager
	instance *Instance
	once     sync.Once
}

func (l *executionLease) release(cleanup func()) {
	l.once.Do(func() {
		<-l.instance.ExecSem
		if cleanup != nil {
			cleanup()
		}
		l.manager.releaseReservation(l.instance)
	})
}

func (m *Manager) acquireExecution(ctx context.Context, modelID string, capability manifest.Capability, language, voice string) (*executionLease, int64, error) {
	return m.acquireExecutionWithTimeout(ctx, modelID, capability, language, voice, m.config.QueueTimeout)
}

func (m *Manager) acquireExecutionWithTimeout(ctx context.Context, modelID string, capability manifest.Capability, language, voice string, queueTimeout time.Duration) (*executionLease, int64, error) {
	queueStarted := time.Now()
	instance, err := m.reserve(modelID, capability, language, voice)
	if err != nil {
		return nil, 0, err
	}
	queueTimer := time.NewTimer(queueTimeout)
	defer queueTimer.Stop()
	select {
	case instance.ExecSem <- struct{}{}:
		return &executionLease{manager: m, instance: instance}, time.Since(queueStarted).Milliseconds(), nil
	case <-queueTimer.C:
		m.releaseReservation(instance)
		return nil, 0, &task.Error{Code: "queue_timeout", Message: "推理排队超时", ModelID: modelID}
	case <-ctx.Done():
		m.releaseReservation(instance)
		return nil, 0, contextError(ctx, "queue_timeout", "推理排队超时", modelID)
	case <-instance.WaitDone:
		m.releaseReservation(instance)
		return nil, 0, m.workerCrashedError(instance)
	}
}

type outputDelivery struct {
	once    sync.Once
	cleanup func()
}

func (d *outputDelivery) accept() {
	d.once.Do(func() {})
}

func (d *outputDelivery) abandon() {
	d.once.Do(d.cleanup)
}

func (m *Manager) runInference(ctx context.Context, modelID string, request worker.InferRequest) (inferenceCompletion, error) {
	if err := validateRuntimeOptions(request.RuntimeOptions, modelID); err != nil {
		m.cleanupQueuedRequest(request)
		return inferenceCompletion{}, err
	}
	lease, queueMS, err := m.acquireExecution(ctx, modelID, request.Capability, request.StandardOptions.Language, request.StandardOptions.Voice)
	if err != nil {
		m.cleanupQueuedRequest(request)
		return inferenceCompletion{}, err
	}
	instance := lease.instance
	request.InstanceID = instance.ID
	request.Deadlines = worker.Deadlines{
		QueueTimeoutMS: m.config.QueueTimeout.Milliseconds(), InferenceTimeoutMS: m.config.InferTimeout.Milliseconds(),
	}
	if instance.backend.kind == backendLlama {
		return m.runLlamaInference(ctx, lease, instance, queueMS, request)
	}
	rpcDone := make(chan inferenceOutcome, 1)
	go func() {
		result, rpcErr := instance.backend.worker.Infer(context.Background(), request)
		lease.release(func() {
			if request.Capability == manifest.CapabilityASR {
				m.removeArtifact(request.RequestID)
			}
		})
		rpcDone <- inferenceOutcome{result: result, err: rpcErr}
	}()

	inferenceTimer := time.NewTimer(m.config.InferTimeout)
	defer inferenceTimer.Stop()
	deadline := time.Now().Add(m.config.InferTimeout)
	for {
		select {
		case completed := <-rpcDone:
			if ctx.Err() != nil {
				m.discardOutput(instance.ID, request)
				return inferenceCompletion{}, contextError(ctx, "inference_timeout", "推理执行超时", modelID)
			}
			if !time.Now().Before(deadline) {
				m.discardOutput(instance.ID, request)
				return inferenceCompletion{}, &task.Error{Code: "inference_timeout", Message: "推理执行超时", ModelID: modelID}
			}
			if completed.err != nil {
				m.discardOutput(instance.ID, request)
				return inferenceCompletion{}, m.mapInferenceError(instance, completed.err)
			}
			completion := inferenceCompletion{result: completed.result, instance: instance, queueMS: queueMS}
			if request.Capability == manifest.CapabilityTTS {
				completion.delivery = &outputDelivery{cleanup: func() { m.discardOutput(instance.ID, request) }}
			}
			return completion, nil
		case <-inferenceTimer.C:
			m.cancelInference(instance, request.RequestID)
			go m.discardLateOutput(instance.ID, request, rpcDone)
			return inferenceCompletion{}, &task.Error{Code: "inference_timeout", Message: "推理执行超时", ModelID: modelID}
		case <-ctx.Done():
			m.cancelInference(instance, request.RequestID)
			go m.discardLateOutput(instance.ID, request, rpcDone)
			return inferenceCompletion{}, contextError(ctx, "inference_timeout", "推理执行超时", modelID)
		case <-instance.WaitDone:
			go m.discardLateOutput(instance.ID, request, rpcDone)
			return inferenceCompletion{}, m.workerCrashedError(instance)
		}
	}
}

func (m *Manager) cleanupQueuedRequest(request worker.InferRequest) {
	if request.Capability == manifest.CapabilityASR {
		m.removeArtifact(request.RequestID)
	}
}

func (m *Manager) discardLateOutput(instanceID string, request worker.InferRequest, rpcDone <-chan inferenceOutcome) {
	<-rpcDone
	m.discardOutput(instanceID, request)
}

func (m *Manager) discardOutput(instanceID string, request worker.InferRequest) {
	if request.Capability != manifest.CapabilityTTS {
		return
	}
	if err := m.outputs.RemoveRequest(instanceID, request.RequestID); err != nil {
		log.Printf("remove output artifact %s: %v", request.RequestID, err)
	}
}

func mapArtifactError(err error, modelID string) error {
	var artifactErr *artifact.Error
	if errors.As(err, &artifactErr) {
		return &task.Error{Code: artifactErr.Code, Message: artifactErr.Message, ModelID: modelID}
	}
	return &task.Error{Code: "internal_error", Message: "输出 artifact 校验失败", ModelID: modelID}
}

// Unload rejects new work, requests cancellation, and confirms process reaping and request cleanup.
func (m *Manager) Unload(_ context.Context, modelID string) error {
	m.mu.Lock()
	instance, ok := m.instances[modelID]
	if !ok {
		m.mu.Unlock()
		return nil
	}
	instance.State = StatusUnloading
	idle := instance.Idle
	m.mu.Unlock()
	m.publish(modelID)

	if instance.backend.kind == backendWorkerV1 {
		requestID, err := artifact.NewRequestID()
		if err != nil {
			return fmt.Errorf("generate unload request ID: %w", err)
		}
		rpcCtx, cancelRPC := context.WithTimeout(context.Background(), m.config.UnloadTimeout)
		_, rpcErr := instance.backend.worker.Unload(rpcCtx, worker.UnloadRequest{
			Envelope: worker.Envelope{
				ProtocolVersion: worker.ProtocolVersion,
				RequestID:       requestID,
				InstanceID:      instance.ID,
				IdempotencyKey:  requestID,
			},
			WaitForRequests: false,
		})
		cancelRPC()
		if rpcErr != nil {
			log.Printf("worker unload RPC for %s: %v", instance.ID, rpcErr)
		}
	}

	cleanupCtx, cancelCleanup := context.WithTimeout(context.Background(), m.config.UnloadTimeout)
	defer cancelCleanup()
	if err := m.terminateAndWait(instance, cleanupCtx); err != nil {
		return m.failUnload(instance, err)
	}
	select {
	case <-idle:
	case <-cleanupCtx.Done():
		return m.failUnload(instance, errors.New("worker requests did not finish cleanup"))
	}

	m.mu.Lock()
	if current, exists := m.instances[modelID]; exists && current.ID == instance.ID {
		delete(m.instances, modelID)
	}
	m.mu.Unlock()
	m.publish(modelID)
	return nil
}

// View returns the current runtime snapshot.
func (m *Manager) View(modelID string) View {
	m.mu.Lock()
	defer m.mu.Unlock()
	instance, ok := m.instances[modelID]
	if !ok {
		return View{Status: StatusStopped}
	}
	view := View{Status: instance.State, InstanceID: instance.ID, WorkerVersion: instance.WorkerVersion}
	if instance.LoadDuration > 0 {
		view.LoadMS = instance.LoadDuration.Milliseconds()
	}
	if instance.LastError != nil {
		copy := *instance.LastError
		view.Error = &copy
	}
	return view
}

// Subscribe returns a bounded runtime event stream.
func (m *Manager) Subscribe() (<-chan Event, func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id := m.nextSub
	m.nextSub++
	channel := make(chan Event, 32)
	m.subs[id] = channel
	var once sync.Once
	cancel := func() {
		once.Do(func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			if ch, ok := m.subs[id]; ok {
				close(ch)
				delete(m.subs, id)
			}
		})
	}
	return channel, cancel
}

// Close rejects new work and reaps every remaining process with independent cleanup deadlines.
func (m *Manager) Close(_ context.Context) error {
	m.mu.Lock()
	m.closing = true
	instances := make([]*Instance, 0, len(m.instances))
	for _, instance := range m.instances {
		instances = append(instances, instance)
	}
	m.mu.Unlock()

	var firstErr error
	for _, instance := range instances {
		if err := m.Unload(context.Background(), instance.ModelID); err != nil && firstErr == nil {
			firstErr = err
		}
	}

	m.mu.Lock()
	for id, ch := range m.subs {
		close(ch)
		delete(m.subs, id)
	}
	m.mu.Unlock()
	return firstErr
}

func (m *Manager) reserve(modelID string, capability manifest.Capability, language, voice string) (*Instance, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closing {
		return nil, &task.Error{Code: "unavailable", Message: "服务正在停止", ModelID: modelID}
	}
	instance, ok := m.instances[modelID]
	if !ok || instance.State != StatusReady {
		return nil, &task.Error{Code: "model_not_loaded", Message: "模型实例未就绪", ModelID: modelID}
	}
	if instance.Capability != capability {
		return nil, &task.Error{Code: "capability_unsupported", Message: "请求 capability 与已加载模型不一致", ModelID: modelID}
	}
	switch capability {
	case manifest.CapabilityASR:
		hint := instance.Options.LanguageHint
		if hint == "" {
			hint = "auto"
		}
		if language != "" && (hint == "auto" && language != "auto" || hint != "auto" && language != hint) {
			return nil, &task.Error{Code: "capability_unsupported", Message: "请求 language 必须与加载时的 language_hint 一致", ModelID: modelID}
		}
	case manifest.CapabilityTTS:
		if _, ok := instance.Voices[voice]; !ok {
			return nil, &task.Error{Code: "capability_unsupported", Message: "请求 voice 不在 manifest voices 中", ModelID: modelID}
		}
	}
	if instance.Reservations >= instance.Resources.MaxConcurrency+m.config.QueueCapacity {
		return nil, &task.Error{Code: "queue_full", Message: "推理队列已满", ModelID: modelID}
	}
	if instance.Reservations == 0 {
		instance.Idle = make(chan struct{})
	}
	instance.Reservations++
	return instance, nil
}

func (m *Manager) releaseReservation(instance *Instance) {
	m.mu.Lock()
	instance.Reservations--
	if instance.Reservations == 0 {
		close(instance.Idle)
	}
	m.mu.Unlock()
}

func (m *Manager) removeArtifact(requestID string) {
	if err := m.artifacts.RemoveRequest(requestID); err != nil {
		log.Printf("remove input artifact %s: %v", requestID, err)
	}
}

func (m *Manager) cancelInference(instance *Instance, targetRequestID string) {
	requestID, err := artifact.NewRequestID()
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, _ = instance.backend.worker.Cancel(ctx, worker.CancelRequest{
		Envelope: worker.Envelope{
			ProtocolVersion: worker.ProtocolVersion,
			RequestID:       requestID,
			InstanceID:      instance.ID,
			IdempotencyKey:  requestID,
		},
		TargetRequestID: targetRequestID,
	})
}

func (m *Manager) workerFor(model manifest.Manifest) (string, error) {
	if model.Runtime == manifest.RuntimeMLX {
		if model.Capability != manifest.CapabilityTTS || model.Layout != "mlx-voxcpm2" || (model.Implementation != "python" && model.Implementation != "fixture-only") {
			return "", &task.Error{Code: "capability_unsupported", Message: "MLX worker 只支持 VoxCPM2 TTS", ModelID: model.ID}
		}
		if m.config.MLXPython == "" || m.config.MLXWorkerScript == "" {
			return "", &task.Error{Code: "worker_unavailable", Message: "未配置 MLX Python 或 worker 脚本", ModelID: model.ID}
		}
		return m.config.MLXPython, nil
	}
	switch model.Implementation {
	case "sherpa-onnx":
		if m.config.WorkerBinary == "" {
			return "", &task.Error{Code: "worker_unavailable", Message: "未配置真实 worker 可执行文件", ModelID: model.ID}
		}
		return m.config.WorkerBinary, nil
	case "fixture-only":
		if m.config.FixtureBinary == "" {
			return "", &task.Error{Code: "worker_unavailable", Message: "未配置 fixture worker 可执行文件", ModelID: model.ID}
		}
		return m.config.FixtureBinary, nil
	default:
		return "", &task.Error{Code: "capability_unsupported", Message: "不支持的模型实现", ModelID: model.ID}
	}
}

func resourcesFor(model manifest.Manifest, maxConcurrency int) (worker.Resources, error) {
	resources := worker.Resources{NumThreads: 1, Provider: "cpu", MaxConcurrency: maxConcurrency, QueueCapacity: 0}
	if raw, ok := model.Defaults["num_threads"]; ok {
		if err := json.Unmarshal(raw, &resources.NumThreads); err != nil || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) || resources.NumThreads < 1 || resources.NumThreads > 32 {
			return worker.Resources{}, &task.Error{Code: "invalid_request", Message: "defaults.num_threads 必须是 1 到 32 的整数", ModelID: model.ID}
		}
	}
	if raw, ok := model.Defaults["provider"]; ok {
		if err := json.Unmarshal(raw, &resources.Provider); err != nil || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return worker.Resources{}, &task.Error{Code: "invalid_request", Message: "defaults.provider 必须是字符串", ModelID: model.ID}
		}
	}
	if model.Runtime == manifest.RuntimeMLX {
		if resources.Provider != "metal" {
			return worker.Resources{}, &task.Error{Code: "capability_unsupported", Message: "MLX 只支持 Metal provider", ModelID: model.ID}
		}
	} else if resources.Provider != "cpu" {
		return worker.Resources{}, &task.Error{Code: "capability_unsupported", Message: "当前后端只支持 CPU provider", ModelID: model.ID}
	}
	return resources, nil
}

func validateRuntimeOptions(raw json.RawMessage, modelID string) error {
	if raw == nil || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil
	}
	var options map[string]json.RawMessage
	if err := json.Unmarshal(raw, &options); err != nil || options == nil {
		return &task.Error{Code: "invalid_request", Message: "infer runtime_options 必须是对象或 null", ModelID: modelID}
	}
	if len(options) != 0 {
		return &task.Error{Code: "capability_unsupported", Message: "推理不支持 per-request runtime_options", ModelID: modelID}
	}
	return nil
}

func (m *Manager) startProcess(instance *Instance, executable string) error {
	modelRoot, err := filepath.Abs(m.config.ModelDir)
	if err != nil {
		return err
	}
	inputRoot := m.artifacts.Root()
	runtimeRoot, err := filepath.Abs(m.config.RuntimeDir)
	if err != nil {
		return err
	}
	diagnosticPath := filepath.Join(runtimeRoot, instance.ID+".log")
	diagnostic, err := os.OpenFile(diagnosticPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("create worker diagnostic: %w", err)
	}
	listenerFile, err := listenerFile(instance.Listener)
	if err != nil {
		diagnostic.Close()
		return err
	}

	arguments := []string{
		"--instance-id", instance.ID,
		"--model-root", modelRoot,
		"--input-root", inputRoot,
		"--runtime-root", runtimeRoot,
	}
	if instance.Runtime == manifest.RuntimeMLX {
		arguments = append([]string{m.config.MLXWorkerScript}, arguments...)
		if instance.Implementation == "fixture-only" {
			arguments = append(arguments, "--fixture-only")
		}
	}
	cmd := exec.Command(executable, arguments...)
	if instance.Runtime == manifest.RuntimeMLX {
		cmd.Env = append(os.Environ(),
			"PYTHONNOUSERSITE=1",
			"HF_HUB_OFFLINE=1",
			"HF_DATASETS_OFFLINE=1",
			"TRANSFORMERS_OFFLINE=1",
		)
	}
	cmd.ExtraFiles = []*os.File{listenerFile}
	cmd.Stderr = diagnostic
	cmd.Stdout = diagnostic
	stdin, err := cmd.StdinPipe()
	if err != nil {
		listenerFile.Close()
		diagnostic.Close()
		return err
	}
	m.mu.Lock()
	instance.Stdin = stdin
	m.mu.Unlock()
	if err := cmd.Start(); err != nil {
		stdin.Close()
		listenerFile.Close()
		diagnostic.Close()
		return fmt.Errorf("start worker process: %w", err)
	}
	if err := listenerFile.Close(); err != nil {
		log.Printf("close parent listener file for %s: %v", instance.ID, err)
	}
	m.mu.Lock()
	instance.Process = cmd
	instance.DiagnosticRef = instance.ID
	instance.backend.worker = worker.NewClient("http://" + instance.Listener.Addr().String())
	m.mu.Unlock()

	go func() {
		err := cmd.Wait()
		_ = stdin.Close()
		diagnostic.Close()
		m.mu.Lock()
		instance.WaitErr = err
		close(instance.WaitDone)
		m.mu.Unlock()
	}()
	return nil
}

func (m *Manager) waitReady(ctx context.Context, instance *Instance, model manifest.Manifest) error {
	ticker := time.NewTicker(m.config.HealthInterval)
	defer ticker.Stop()
	for {
		healthCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		health, err := instance.backend.worker.Health(healthCtx)
		cancel()
		if err == nil && health.ProtocolVersion == worker.ProtocolVersion && health.Status == "ready" &&
			slices.Contains(health.Capabilities, string(model.Capability)) && slices.Contains(health.Runtimes, string(model.Runtime)) &&
			slices.Contains(health.Implementations, model.Implementation) && health.QueueCapacity == 0 {
			m.mu.Lock()
			instance.Implementation = model.Implementation
			m.mu.Unlock()
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-instance.WaitDone:
			return errors.New("worker exited before readiness")
		case <-ticker.C:
		}
	}
}

func (m *Manager) supervise(instance *Instance) {
	<-instance.WaitDone
	m.mu.Lock()
	err := instance.WaitErr
	current, ok := m.instances[instance.ModelID]
	if ok && current.ID == instance.ID && current.State == StatusReady {
		current.State = StatusFailed
		message := "worker 进程异常退出"
		if err != nil {
			message = "worker 进程异常退出: " + err.Error()
		}
		current.LastError = &task.Error{Code: "worker_crashed", Message: message, ModelID: instance.ModelID}
	}
	m.mu.Unlock()
	m.publish(instance.ModelID)
}

func (m *Manager) failLoad(instance *Instance, cause error) error {
	cleanupCtx, cancel := context.WithTimeout(context.Background(), m.config.UnloadTimeout)
	defer cancel()
	if err := m.terminateAndWait(instance, cleanupCtx); err != nil {
		m.mu.Lock()
		instance.State = StatusFailed
		instance.LastError = &task.Error{Code: "worker_crashed", Message: "加载失败后 worker 退出未被确认", ModelID: instance.ModelID}
		m.mu.Unlock()
		m.publish(instance.ModelID)
		return err
	}
	m.mu.Lock()
	if current, ok := m.instances[instance.ModelID]; ok && current.ID == instance.ID {
		delete(m.instances, instance.ModelID)
	}
	m.mu.Unlock()
	m.publish(instance.ModelID)
	return cause
}

func (m *Manager) failUnload(instance *Instance, err error) error {
	m.mu.Lock()
	instance.State = StatusFailed
	instance.LastError = &task.Error{Code: "worker_crashed", Message: "worker 退出或请求清理未被确认", ModelID: instance.ModelID}
	m.mu.Unlock()
	m.publish(instance.ModelID)
	return err
}

func (m *Manager) terminateAndWait(instance *Instance, ctx context.Context) error {
	m.mu.Lock()
	process := instance.Process
	stdin := instance.Stdin
	m.mu.Unlock()
	if process == nil || process.Process == nil {
		return nil
	}
	if err := process.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		select {
		case <-instance.WaitDone:
		default:
			return err
		}
	}
	select {
	case <-instance.WaitDone:
		if stdin != nil {
			stdin.Close()
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (m *Manager) mapInferenceError(instance *Instance, err error) error {
	select {
	case <-instance.WaitDone:
		return m.workerCrashedError(instance)
	default:
	}
	return mapWorkerError(err, instance.ModelID)
}

func (m *Manager) workerCrashedError(instance *Instance) error {
	return &task.Error{Code: "worker_crashed", Message: "worker 进程异常退出", ModelID: instance.ModelID}
}

func (m *Manager) publish(modelID string) {
	view := m.View(modelID)
	event := Event{ModelID: modelID, Runtime: view}
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, ch := range m.subs {
		select {
		case ch <- event:
		default:
			close(ch)
			delete(m.subs, id)
		}
	}
}

func contextError(ctx context.Context, code, message, modelID string) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return &task.Error{Code: code, Message: message, ModelID: modelID}
	}
	return &task.Error{Code: "cancelled", Message: "请求已取消", ModelID: modelID}
}

func mapWorkerError(err error, modelID string) error {
	var workerErr *worker.Error
	if errors.As(err, &workerErr) {
		return &task.Error{Code: workerErr.Code, Message: workerErr.Message, ModelID: modelID}
	}
	if errors.Is(err, context.Canceled) {
		return &task.Error{Code: "cancelled", Message: "请求已取消", ModelID: modelID}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return &task.Error{Code: "inference_timeout", Message: "推理执行超时", ModelID: modelID}
	}
	return &task.Error{Code: "internal_error", Message: "worker 调用失败", ModelID: modelID}
}

func listenerFile(listener net.Listener) (*os.File, error) {
	tcp, ok := listener.(*net.TCPListener)
	if !ok {
		return nil, errors.New("worker listener is not TCP")
	}
	file, err := tcp.File()
	if err != nil {
		return nil, fmt.Errorf("duplicate worker listener: %w", err)
	}
	return file, nil
}
