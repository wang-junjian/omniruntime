package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/wang-junjian/omniruntime/internal/artifact"
	"github.com/wang-junjian/omniruntime/internal/llama"
)

func main() {
	config, err := parseFlags(os.Args[1:])
	if err != nil {
		log.Printf("fixture llama-server flags: %v", err)
		os.Exit(2)
	}
	if config.version {
		fmt.Println("fixture-only llama-server 1.0")
		return
	}
	if delay := fixtureDuration("OMNIRUNTIME_FIXTURE_LLAMA_HEALTH_DELAY_MS"); delay > 0 {
		time.Sleep(delay)
	}
	if os.Getenv("OMNIRUNTIME_FIXTURE_LLAMA_EXIT_BEFORE_READY") == "1" {
		os.Exit(2)
	}
	if err := serve(config); err != nil {
		log.Printf("fixture llama-server stopped: %v", err)
		os.Exit(1)
	}
}

type fixtureConfig struct {
	alias     string
	host      string
	model     string
	mmproj    string
	reasoning string
	threads   int
	batch     int
	context   int
	parallel  int
	gpuLayers int
	noBatch   bool
	noUI      bool
	fixture   bool
	version   bool
}

func parseFlags(args []string) (fixtureConfig, error) {
	flags := flag.NewFlagSet("omniruntime-fixture-llama-server", flag.ContinueOnError)
	var config fixtureConfig
	flags.StringVar(&config.alias, "alias", "", "instance alias")
	flags.StringVar(&config.host, "host", "", "UNIX socket path")
	flags.StringVar(&config.model, "model", "", "GGUF model path")
	flags.StringVar(&config.mmproj, "mmproj", "", "multimodal projector path")
	flags.StringVar(&config.reasoning, "reasoning", "", "reasoning mode")
	flags.IntVar(&config.threads, "threads", 0, "thread count")
	flags.IntVar(&config.batch, "threads-batch", 0, "batch thread count")
	flags.IntVar(&config.context, "ctx-size", 0, "context size")
	flags.IntVar(&config.parallel, "parallel", 0, "slot count")
	flags.IntVar(&config.gpuLayers, "n-gpu-layers", -1, "GPU layers")
	flags.BoolVar(&config.noBatch, "no-cont-batching", false, "disable continuous batching")
	flags.BoolVar(&config.noUI, "no-ui", false, "disable UI")
	flags.BoolVar(&config.fixture, "fixture-only", false, "require fixture implementation")
	flags.BoolVar(&config.version, "version", false, "print version")
	if err := flags.Parse(args); err != nil {
		return fixtureConfig{}, err
	}
	if flags.NArg() != 0 || !config.fixture {
		return fixtureConfig{}, errors.New("fixture llama-server requires --fixture-only and no positional arguments")
	}
	if config.version {
		return config, nil
	}
	expectedHost := filepath.Join("/tmp", "omniruntime-"+config.alias, "s.sock")
	if !artifact.ValidRequestID(config.alias) || config.host != expectedHost || config.model == "" ||
		config.mmproj != "" && (!filepath.IsAbs(config.mmproj) || config.reasoning != "off") ||
		config.mmproj == "" && config.reasoning != "" ||
		config.threads < 1 || config.batch != config.threads || config.context < 1 || config.parallel != 1 ||
		config.gpuLayers != 0 || !config.noBatch || !config.noUI {
		return fixtureConfig{}, errors.New("fixture llama-server received unsupported process arguments")
	}
	return config, nil
}

func serve(config fixtureConfig) error {
	listener, err := net.Listen("unix", config.host)
	if err != nil {
		return err
	}
	defer listener.Close()
	defer os.Remove(config.host)
	mux := http.NewServeMux()
	var processing atomic.Bool
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		writeFixtureJSON(w, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /v1/models", func(w http.ResponseWriter, _ *http.Request) {
		alias := config.alias
		if override := os.Getenv("OMNIRUNTIME_FIXTURE_LLAMA_MODEL_ALIAS"); override != "" {
			alias = override
		}
		writeFixtureJSON(w, map[string]any{"object": "list", "data": []map[string]any{{"id": alias, "object": "model"}}})
	})
	mux.HandleFunc("POST /v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		serveFixtureChat(w, r, config.alias, &processing)
	})
	mux.HandleFunc("POST /v1/audio/transcriptions", func(w http.ResponseWriter, r *http.Request) {
		serveFixtureTranscription(w, r, config.alias, &processing)
	})
	mux.HandleFunc("GET /slots", func(w http.ResponseWriter, _ *http.Request) {
		writeFixtureJSON(w, []map[string]any{{"id": 0, "is_processing": processing.Load()}})
	})
	return http.Serve(listener, mux)
}

func serveFixtureChat(w http.ResponseWriter, r *http.Request, alias string, processing *atomic.Bool) {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	var request llama.ChatRequest
	if err := decoder.Decode(&request); err != nil || request.Model != alias || !request.Stream || len(request.Messages) == 0 {
		writeFixtureError(w, http.StatusBadRequest, "invalid_request", "fixture chat request is invalid")
		return
	}
	if os.Getenv("OMNIRUNTIME_FIXTURE_LLAMA_CRASH_CHAT") == "1" {
		os.Exit(2)
	}
	processing.Store(true)
	defer processing.Store(false)
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeFixtureError(w, http.StatusInternalServerError, "internal_error", "fixture response does not support SSE")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()
	if os.Getenv("OMNIRUNTIME_FIXTURE_LLAMA_BLOCK_CHAT") == "1" {
		<-r.Context().Done()
		return
	}
	chunks := []llama.ChatDelta{{Role: "assistant"}, {Content: "FIXTURE "}, {Content: "流式"}, {Content: "响应"}, {FinishReason: "stop"}}
	for _, delta := range chunks {
		if delay := fixtureDuration("OMNIRUNTIME_FIXTURE_LLAMA_CHUNK_DELAY_MS"); delay > 0 {
			if os.Getenv("OMNIRUNTIME_FIXTURE_LLAMA_IGNORE_DISCONNECT") == "1" {
				time.Sleep(delay)
			} else {
				select {
				case <-r.Context().Done():
					return
				case <-time.After(delay):
				}
			}
		}
		if err := writeFixtureChunk(w, r, alias, delta); err != nil && os.Getenv("OMNIRUNTIME_FIXTURE_LLAMA_IGNORE_DISCONNECT") != "1" {
			return
		}
		flusher.Flush()
	}
	if os.Getenv("OMNIRUNTIME_FIXTURE_LLAMA_OMIT_DONE") != "1" {
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
		flusher.Flush()
	}
}

func writeFixtureChunk(w io.Writer, r *http.Request, alias string, delta llama.ChatDelta) error {
	choice := map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": nil}
	deltaBody := choice["delta"].(map[string]any)
	if delta.Role != "" {
		deltaBody["role"] = delta.Role
		if delta.Role == "assistant" && delta.Content == "" {
			deltaBody["content"] = nil
		}
	}
	if delta.Content != "" {
		deltaBody["content"] = delta.Content
	}
	if delta.FinishReason != "" {
		choice["finish_reason"] = delta.FinishReason
	}
	payload := map[string]any{
		"id": "fixture-upstream", "object": "chat.completion.chunk", "created": time.Now().Unix(),
		"model": alias, "system_fingerprint": "fixture-only", "choices": []any{choice},
	}
	if delta.FinishReason != "" {
		payload["timings"] = map[string]any{"prompt_n": 1, "predicted_n": 3}
	}
	if err := r.Context().Err(); err != nil && os.Getenv("OMNIRUNTIME_FIXTURE_LLAMA_IGNORE_DISCONNECT") != "1" {
		return err
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "data: %s\n\n", encoded)
	return err
}

func writeFixtureJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}

func writeFixtureError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": code, "message": message}})
}

func fixtureDuration(name string) time.Duration {
	value, err := strconv.Atoi(os.Getenv(name))
	if err != nil || value <= 0 {
		return 0
	}
	return time.Duration(value) * time.Millisecond
}
