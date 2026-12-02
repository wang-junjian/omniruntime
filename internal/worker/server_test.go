package worker

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wang-junjian/omniruntime/internal/manifest"
)

const (
	testInstance = "30ca01f3-f86f-4d58-9455-4ba1fa7ceaf2"
	testRequest  = "3e6be04e-b9b0-4c46-a20f-a914edcf533b"
)

type testEngine struct {
	started chan struct{}
	once    sync.Once
}

func (e *testEngine) Implementation() string { return "fixture-only" }
func (e *testEngine) Version() string        { return "test" }
func (e *testEngine) Capabilities() []string { return []string{"asr", "tts"} }
func (e *testEngine) Load(_ context.Context, request LoadRequest) (LoadResult, error) {
	return LoadResult{InstanceID: request.InstanceID, WorkerVersion: "test", MaxConcurrency: 1}, nil
}
func (e *testEngine) Infer(ctx context.Context, _ InferRequest) (InferenceResult, error) {
	e.once.Do(func() { close(e.started) })
	<-ctx.Done()
	return InferenceResult{}, ctx.Err()
}
func (e *testEngine) Close() error { return nil }

func TestServerEnforcesSingleExecutionAndCancellation(t *testing.T) {
	engine := &testEngine{started: make(chan struct{})}
	srv := &server{
		config:   ServerConfig{InstanceID: testInstance},
		engine:   engine,
		active:   make(map[string]context.CancelFunc),
		shutdown: make(chan struct{}),
	}
	httpServer := httptest.NewServer(srv.handler())
	defer httpServer.Close()
	client := NewClient(httpServer.URL)
	envelope := Envelope{ProtocolVersion: ProtocolVersion, RequestID: testRequest, InstanceID: testInstance, IdempotencyKey: testRequest}
	if _, err := client.Load(context.Background(), LoadRequest{Envelope: envelope}); err != nil {
		t.Fatal(err)
	}
	firstDone := make(chan error, 1)
	go func() {
		_, err := client.Infer(context.Background(), InferRequest{Envelope: envelope})
		firstDone <- err
	}()
	select {
	case <-engine.started:
	case <-time.After(time.Second):
		t.Fatal("inference did not start")
	}
	secondEnvelope := envelope
	secondEnvelope.RequestID = "c4416b0a-ecb2-477c-b74c-85f34708cb24"
	secondEnvelope.IdempotencyKey = secondEnvelope.RequestID
	_, err := client.Infer(context.Background(), InferRequest{Envelope: secondEnvelope})
	assertWorkerCode(t, err, "queue_full")
	cancelEnvelope := secondEnvelope
	if _, err := client.Cancel(context.Background(), CancelRequest{Envelope: cancelEnvelope, TargetRequestID: testRequest}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-firstDone:
		assertWorkerCode(t, err, "cancelled")
	case <-time.After(time.Second):
		t.Fatal("cancelled inference did not return")
	}
	unloadEnvelope := envelope
	unloadEnvelope.RequestID = "1fc40a7d-a49e-4e7c-9545-c187b82de342"
	unloadEnvelope.IdempotencyKey = unloadEnvelope.RequestID
	if _, err := client.Unload(context.Background(), UnloadRequest{Envelope: unloadEnvelope}); err != nil {
		t.Fatal(err)
	}
	health, err := client.Health(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if health.Status != "draining" || health.QueueCapacity != 0 || health.MaxConcurrency != 1 {
		t.Errorf("health = %+v", health)
	}
}

func TestServerRejectsInvalidProtocolAndTrailingJSON(t *testing.T) {
	srv := &server{
		config:   ServerConfig{InstanceID: testInstance},
		engine:   &testEngine{started: make(chan struct{})},
		active:   make(map[string]context.CancelFunc),
		shutdown: make(chan struct{}),
	}
	httpServer := httptest.NewServer(srv.handler())
	defer httpServer.Close()
	envelope := Envelope{ProtocolVersion: "2.0", RequestID: testRequest, InstanceID: testInstance, IdempotencyKey: testRequest}
	_, err := NewClient(httpServer.URL).Load(context.Background(), LoadRequest{Envelope: envelope})
	assertWorkerCode(t, err, "unsupported_protocol_version")

	payload, _ := json.Marshal(LoadRequest{Envelope: Envelope{ProtocolVersion: ProtocolVersion, RequestID: testRequest, InstanceID: testInstance, IdempotencyKey: testRequest}})
	response, err := http.Post(httpServer.URL+"/v1/load", "application/json", bytes.NewReader(append(payload, '{', '}')))
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusBadRequest {
		t.Errorf("trailing JSON status = %d", response.StatusCode)
	}
	response, err = http.Post(httpServer.URL+"/v1/health", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusMethodNotAllowed || response.Header.Get("Allow") != http.MethodGet {
		t.Errorf("health method response = %d, Allow %q", response.StatusCode, response.Header.Get("Allow"))
	}
}

func TestClientRejectsInvalidResponseEnvelopes(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{name: "protocol", body: `{"protocol_version":"2.0","result":{}}`},
		{name: "correlation", body: `{"protocol_version":"1.0","request_id":"wrong","result":{}}`},
		{name: "trailing JSON", body: `{"protocol_version":"1.0","result":{}} {}`},
		{name: "missing result", body: `{"protocol_version":"1.0"}`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Write([]byte(test.body))
			}))
			defer server.Close()
			if _, err := NewClient(server.URL).Health(context.Background()); err == nil {
				t.Fatal("Health succeeded, want protocol error")
			}
		})
	}
	t.Run("size limit", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Write([]byte(strings.Repeat(" ", maxResponseBytes+1)))
		}))
		defer server.Close()
		if _, err := NewClient(server.URL).Health(context.Background()); err == nil || !strings.Contains(err.Error(), "exceeds") {
			t.Fatalf("Health error = %v", err)
		}
	})
}

func TestResolveArtifactVerifiesRequestOwnershipAndDigest(t *testing.T) {
	root := t.TempDir()
	content := []byte("audio")
	digest := sha256.Sum256(content)
	if err := os.Mkdir(filepath.Join(root, testRequest), 0o700); err != nil {
		t.Fatal(err)
	}
	filename := filepath.Join(root, testRequest, "input.wav")
	if err := os.WriteFile(filename, content, 0o600); err != nil {
		t.Fatal(err)
	}
	ref := ArtifactRef{Root: ArtifactInput, Path: testRequest + "/input.wav", MIMEType: "audio/wav", SizeBytes: int64(len(content)), SHA256: hex.EncodeToString(digest[:])}
	file, err := ResolveArtifact(root, testRequest, ref)
	if err != nil {
		t.Fatal(err)
	}
	file.Close()
	wrongDigest := ref
	wrongDigest.SHA256 = strings.Repeat("0", 64)
	_, err = ResolveArtifact(root, testRequest, wrongDigest)
	assertWorkerCode(t, err, "artifact_checksum_mismatch")
	wrongPath := ref
	wrongPath.Path = testInstance + "/input.wav"
	_, err = ResolveArtifact(root, testRequest, wrongPath)
	assertWorkerCode(t, err, "unauthorized_path")
	wrongRoot := ref
	wrongRoot.Root = ArtifactModel
	_, err = ResolveArtifact(root, testRequest, wrongRoot)
	assertWorkerCode(t, err, "unauthorized_path")
}

func TestResolveModelFileRejectsEscapeAndIntegrityMismatch(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "model"), 0o700); err != nil {
		t.Fatal(err)
	}
	content := []byte("model")
	digest := sha256.Sum256(content)
	if err := os.WriteFile(filepath.Join(root, "model", "model.onnx"), content, 0o600); err != nil {
		t.Fatal(err)
	}
	integrity := manifest.FileIntegrity{SizeBytes: int64(len(content)), SHA256: hex.EncodeToString(digest[:])}
	if _, err := ResolveModelFile(root, "model", "model.onnx", integrity); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveModelFile(root, "model", "../model.onnx", integrity); err == nil {
		t.Fatal("path escape succeeded")
	}
	integrity.SHA256 = strings.Repeat("0", 64)
	_, err := ResolveModelFile(root, "model", "model.onnx", integrity)
	assertWorkerCode(t, err, "artifact_checksum_mismatch")
}

func assertWorkerCode(t *testing.T, err error, code string) {
	t.Helper()
	var workerErr *Error
	if !errors.As(err, &workerErr) || workerErr.Code != code {
		t.Fatalf("error = %v, want %s", err, code)
	}
}
