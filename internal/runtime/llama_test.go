package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/wang-junjian/omniruntime/internal/artifact"
	"github.com/wang-junjian/omniruntime/internal/manifest"
	"github.com/wang-junjian/omniruntime/internal/worker"
)

func TestLlamaLoadChatTwiceAndUnload(t *testing.T) {
	fixture := newLlamaRuntimeFixture(t, Config{})
	if _, err := fixture.manager.Load(context.Background(), fixture.manifest, worker.LoadOptions{}); err != nil {
		t.Fatal(err)
	}
	instance := currentInstance(t, fixture.manager, fixture.manifest.ID)
	if instance.Resources.MaxConcurrency != 1 || instance.WorkerVersion == "" || instance.backend.kind != backendLlama {
		t.Fatalf("llama instance = %+v", instance)
	}
	for _, arg := range instance.Process.Args {
		if arg == "--no-slots" {
			t.Fatal("llama-server must retain its private /slots endpoint")
		}
	}
	if _, err := os.Stat(instance.backend.processRecordPath); err != nil {
		t.Fatalf("process record: %v", err)
	}
	first, metadata, err := fixture.manager.Chat(context.Background(), newLlamaChatRequest(t, fixture.manifest.ID))
	if err != nil {
		t.Fatal(err)
	}
	if metadata.InstanceID != instance.ID || metadata.Implementation != "fixture-only" {
		t.Fatalf("metadata = %+v", metadata)
	}
	deltas := collectLlamaChat(t, first)
	if len(deltas) != 5 || deltas[0] != (ChatDelta{Role: "assistant"}) || deltas[1].Content != "FIXTURE " || deltas[2].Content != "流式" || deltas[3].Content != "响应" || deltas[4].FinishReason != "stop" {
		t.Fatalf("deltas = %+v", deltas)
	}
	second, _, err := fixture.manager.Chat(context.Background(), newLlamaChatRequest(t, fixture.manifest.ID))
	if err != nil {
		t.Fatal(err)
	}
	if got := collectLlamaChat(t, second); len(got) != 5 {
		t.Fatalf("second stream deltas = %+v", got)
	}
	if err := fixture.manager.Unload(context.Background(), fixture.manifest.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case <-instance.WaitDone:
	default:
		t.Fatal("unload returned before llama-server Wait")
	}
	if _, err := os.Stat(instance.backend.processRecordPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("process record remains after unload: %v", err)
	}
	if _, err := os.Stat(instance.backend.socketDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket directory remains after unload: %v", err)
	}
}

func TestLlamaMultimodalLoadAndChat(t *testing.T) {
	fixture := newLlamaRuntimeFixture(t, Config{})
	projector := []byte("tiny local fixture mmproj")
	digest := sha256.Sum256(projector)
	projectorPath := filepath.Join(fixture.modelDir, fixture.manifest.ID, "mmproj.gguf")
	if err := os.WriteFile(projectorPath, projector, 0o600); err != nil {
		t.Fatal(err)
	}
	fixture.manifest.Layout = manifest.LayoutGGUFMultimodal
	fixture.manifest.Files = append(fixture.manifest.Files, "mmproj.gguf")
	fixture.manifest.FileIntegrity["mmproj.gguf"] = manifest.FileIntegrity{SizeBytes: int64(len(projector)), SHA256: hex.EncodeToString(digest[:])}
	fixture.manifest.Capabilities.InputModalities = []string{manifest.InputText, manifest.InputImage}
	loadLlamaFixture(t, fixture)
	instance := currentInstance(t, fixture.manager, fixture.manifest.ID)
	canonicalProjectorPath, err := filepath.EvalSymlinks(projectorPath)
	if err != nil {
		t.Fatal(err)
	}
	foundProjector := false
	foundReasoningOff := false
	for i, arg := range instance.Process.Args {
		if arg == "--mmproj" && i+1 < len(instance.Process.Args) && instance.Process.Args[i+1] == canonicalProjectorPath {
			foundProjector = true
		}
		if arg == "--reasoning" && i+1 < len(instance.Process.Args) && instance.Process.Args[i+1] == "off" {
			foundReasoningOff = true
		}
	}
	if !foundProjector || !foundReasoningOff {
		t.Fatalf("llama args do not contain verified mmproj and disabled reasoning: %+v", instance.Process.Args)
	}
	request := newLlamaChatRequest(t, fixture.manifest.ID)
	request.Messages[0].Parts = []ChatContentPart{{Type: "image_url", ImageURL: "data:image/png;base64,aGVsbG8="}, {Type: "text", Text: "describe"}}
	stream, _, err := fixture.manager.Chat(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if deltas := collectLlamaChat(t, stream); len(deltas) != 5 {
		t.Fatalf("multimodal deltas = %+v", deltas)
	}
}

func TestLlamaCloseWaitsForNativeHandlerBeforeReleasingSlot(t *testing.T) {
	t.Setenv("OMNIRUNTIME_FIXTURE_LLAMA_CHUNK_DELAY_MS", "150")
	t.Setenv("OMNIRUNTIME_FIXTURE_LLAMA_IGNORE_DISCONNECT", "1")
	fixture := newLlamaRuntimeFixture(t, Config{InferTimeout: 3 * time.Second})
	loadLlamaFixture(t, fixture)
	stream, _, err := fixture.manager.Chat(context.Background(), newLlamaChatRequest(t, fixture.manifest.ID))
	if err != nil {
		t.Fatal(err)
	}
	if delta, err := stream.Next(context.Background()); err != nil || delta.Role != "assistant" {
		t.Fatalf("first delta = %+v, %v", delta, err)
	}
	stream.Close()
	select {
	case <-stream.Done():
		t.Fatal("execution lease was released while fixture handler was still processing")
	default:
	}
	_, _, err = fixture.manager.Chat(context.Background(), newLlamaChatRequest(t, fixture.manifest.ID))
	assertTaskCode(t, err, "queue_full")
	waitChatDone(t, stream)
	next, _, err := fixture.manager.Chat(context.Background(), newLlamaChatRequest(t, fixture.manifest.ID))
	if err != nil {
		t.Fatal(err)
	}
	if deltas := collectLlamaChat(t, next); len(deltas) != 5 {
		t.Fatalf("next deltas = %+v", deltas)
	}
}

func TestLlamaCloseBeforeFirstDeltaHoldsSlot(t *testing.T) {
	t.Setenv("OMNIRUNTIME_FIXTURE_LLAMA_CHUNK_DELAY_MS", "300")
	t.Setenv("OMNIRUNTIME_FIXTURE_LLAMA_IGNORE_DISCONNECT", "1")
	fixture := newLlamaRuntimeFixture(t, Config{InferTimeout: 3 * time.Second})
	loadLlamaFixture(t, fixture)
	stream, _, err := fixture.manager.Chat(context.Background(), newLlamaChatRequest(t, fixture.manifest.ID))
	if err != nil {
		t.Fatal(err)
	}
	stream.Close()
	_, err = stream.Next(context.Background())
	assertTaskCode(t, err, "cancelled")
	_, _, err = fixture.manager.Chat(context.Background(), newLlamaChatRequest(t, fixture.manifest.ID))
	assertTaskCode(t, err, "queue_full")
	waitChatDone(t, stream)
}

func TestLlamaQueueFullAndTimeoutRetainLease(t *testing.T) {
	t.Setenv("OMNIRUNTIME_FIXTURE_LLAMA_CHUNK_DELAY_MS", "120")
	t.Setenv("OMNIRUNTIME_FIXTURE_LLAMA_IGNORE_DISCONNECT", "1")
	fixture := newLlamaRuntimeFixture(t, Config{QueueCapacity: 1, QueueTimeout: 40 * time.Millisecond, InferTimeout: 3 * time.Second})
	loadLlamaFixture(t, fixture)
	first, _, err := fixture.manager.Chat(context.Background(), newLlamaChatRequest(t, fixture.manifest.ID))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := first.Next(context.Background()); err != nil {
		t.Fatal(err)
	}
	queuedDone := make(chan error, 1)
	go func() {
		_, _, err := fixture.manager.Chat(context.Background(), newLlamaChatRequest(t, fixture.manifest.ID))
		queuedDone <- err
	}()
	waitFor(t, time.Second, func() bool {
		instance := currentInstance(t, fixture.manager, fixture.manifest.ID)
		fixture.manager.mu.Lock()
		defer fixture.manager.mu.Unlock()
		return instance.Reservations == 2
	})
	_, _, err = fixture.manager.Chat(context.Background(), newLlamaChatRequest(t, fixture.manifest.ID))
	assertTaskCode(t, err, "queue_full")
	assertTaskCode(t, <-queuedDone, "queue_timeout")
	first.Close()
	waitChatDone(t, first)

	timedOut, _, err := fixture.manager.Chat(context.Background(), newLlamaChatRequest(t, fixture.manifest.ID))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := timedOut.Next(context.Background()); err != nil {
		t.Fatal(err)
	}
	timedOut.cancel()
	_, err = timedOut.Next(context.Background())
	assertTaskCode(t, err, "cancelled")
	select {
	case <-timedOut.Done():
		t.Fatal("cancelled stream released lease before native handler exit")
	default:
	}
	waitChatDone(t, timedOut)
}

func TestLlamaInferenceTimeoutReturnsBeforeBackgroundCleanup(t *testing.T) {
	t.Setenv("OMNIRUNTIME_FIXTURE_LLAMA_CHUNK_DELAY_MS", "150")
	t.Setenv("OMNIRUNTIME_FIXTURE_LLAMA_IGNORE_DISCONNECT", "1")
	fixture := newLlamaRuntimeFixture(t, Config{InferTimeout: 250 * time.Millisecond})
	loadLlamaFixture(t, fixture)
	stream, _, err := fixture.manager.Chat(context.Background(), newLlamaChatRequest(t, fixture.manifest.ID))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stream.Next(context.Background()); err != nil {
		t.Fatal(err)
	}
	_, err = stream.Next(context.Background())
	assertTaskCode(t, err, "inference_timeout")
	select {
	case <-stream.Done():
		t.Fatal("timed out stream released lease before native handler exit")
	default:
	}
	_, _, err = fixture.manager.Chat(context.Background(), newLlamaChatRequest(t, fixture.manifest.ID))
	assertTaskCode(t, err, "queue_full")
	waitChatDone(t, stream)
}

func TestLlamaLoadAliasFailureAndCancellationReapProcess(t *testing.T) {
	for _, test := range []struct {
		name      string
		alias     string
		delayMS   string
		cancel    bool
		errorCode string
	}{
		{name: "alias", alias: "wrong-alias", errorCode: "worker_not_ready"},
		{name: "cancel", delayMS: "500", cancel: true, errorCode: "cancelled"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("OMNIRUNTIME_FIXTURE_LLAMA_MODEL_ALIAS", test.alias)
			t.Setenv("OMNIRUNTIME_FIXTURE_LLAMA_HEALTH_DELAY_MS", test.delayMS)
			fixture := newLlamaRuntimeFixture(t, Config{LoadTimeout: time.Second})
			ctx := context.Background()
			if test.cancel {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				time.AfterFunc(40*time.Millisecond, cancel)
				defer cancel()
			}
			_, err := fixture.manager.Load(ctx, fixture.manifest, worker.LoadOptions{})
			assertTaskCode(t, err, test.errorCode)
			if view := fixture.manager.View(fixture.manifest.ID); view.Status != StatusStopped {
				t.Fatalf("runtime view = %+v", view)
			}
		})
	}
}

type llamaRuntimeFixture struct {
	manager    *Manager
	manifest   manifest.Manifest
	modelDir   string
	runtimeDir string
}

func newLlamaRuntimeFixture(t *testing.T, config Config) llamaRuntimeFixture {
	t.Helper()
	modelDir := t.TempDir()
	content := []byte("tiny local fixture GGUF")
	digest := sha256.Sum256(content)
	modelID := "tiny-llm"
	if err := os.Mkdir(filepath.Join(modelDir, modelID), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(modelDir, modelID, "model.gguf"), content, 0o600); err != nil {
		t.Fatal(err)
	}
	item := manifest.Manifest{
		ID: modelID, Name: "Tiny LLM", Capability: manifest.CapabilityLLM, Runtime: manifest.RuntimeGGUF,
		Implementation: "fixture-only", Layout: "gguf-single-file",
		Source: manifest.Source{HuggingFace: "local/fixture", Revision: "fixture"},
		Files:  []string{"model.gguf"}, FileIntegrity: map[string]manifest.FileIntegrity{
			"model.gguf": {SizeBytes: int64(len(content)), SHA256: hex.EncodeToString(digest[:])},
		},
		Capabilities: manifest.Capabilities{Streaming: true, Languages: []string{"en"}},
		Defaults:     map[string]json.RawMessage{"num_threads": json.RawMessage("1"), "context_size": json.RawMessage("128"), "provider": json.RawMessage(`"cpu"`)},
	}
	artifacts, err := artifact.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	config.ModelDir = modelDir
	config.ArtifactDir = artifacts.Root()
	config.RuntimeDir = t.TempDir()
	config.FixtureLlamaBinary = fixtureLlamaBinary
	if config.HealthInterval == 0 {
		config.HealthInterval = 5 * time.Millisecond
	}
	if config.LoadTimeout == 0 {
		config.LoadTimeout = 2 * time.Second
	}
	if config.UnloadTimeout == 0 {
		config.UnloadTimeout = 2 * time.Second
	}
	if config.QueueTimeout == 0 {
		config.QueueTimeout = 100 * time.Millisecond
	}
	if config.InferTimeout == 0 {
		config.InferTimeout = 2 * time.Second
	}
	manager, err := NewManager(config, artifacts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Close(context.Background()) })
	return llamaRuntimeFixture{manager: manager, manifest: item, modelDir: modelDir, runtimeDir: config.RuntimeDir}
}

func loadLlamaFixture(t *testing.T, fixture llamaRuntimeFixture) {
	t.Helper()
	if _, err := fixture.manager.Load(context.Background(), fixture.manifest, worker.LoadOptions{}); err != nil {
		t.Fatal(err)
	}
}

func newLlamaChatRequest(t *testing.T, modelID string) ChatRequest {
	t.Helper()
	requestID, err := artifact.NewRequestID()
	if err != nil {
		t.Fatal(err)
	}
	return ChatRequest{ModelID: modelID, RequestID: requestID, Messages: []ChatMessage{{Role: "user", Content: "hello"}}}
}

func collectLlamaChat(t *testing.T, stream *ChatStream) []ChatDelta {
	t.Helper()
	defer stream.Close()
	var deltas []ChatDelta
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		delta, err := stream.Next(ctx)
		cancel()
		if errors.Is(err, io.EOF) {
			waitChatDone(t, stream)
			return deltas
		}
		if err != nil {
			t.Fatal(err)
		}
		deltas = append(deltas, delta)
	}
}

func waitChatDone(t *testing.T, stream *ChatStream) {
	t.Helper()
	select {
	case <-stream.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("chat stream cleanup did not finish")
	}
}
