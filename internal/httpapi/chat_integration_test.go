package httpapi_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wang-junjian/omniruntime/internal/artifact"
	"github.com/wang-junjian/omniruntime/internal/manifest"
	"github.com/wang-junjian/omniruntime/internal/worker"
)

const validChatBody = `{"model":"tiny-llm","messages":[{"role":"user","content":"hello"}],"stream":true}`

func TestChatCompletionSSEUsesPublicIdentityAndPreservesDeltas(t *testing.T) {
	t.Setenv("OMNIRUNTIME_FIXTURE_LLAMA_CHUNK_DELAY_MS", "20")
	fixture, item := newChatAPIFixture(t)
	response := postChat(t, fixture.server.URL, validChatBody)
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(response.Body)
		t.Fatalf("chat response = %d %s", response.StatusCode, body)
	}
	defer response.Body.Close()
	if response.Header.Get("Content-Type") != "text/event-stream; charset=utf-8" || response.Header.Get("Cache-Control") != "no-cache" || response.Header.Get("X-Accel-Buffering") != "no" || response.Header.Get("X-OmniRuntime-Implementation") != "fixture-only" {
		t.Fatalf("chat headers = %+v", response.Header)
	}
	requestID := response.Header.Get("X-OmniRuntime-Request-Id")
	if !artifact.ValidRequestID(requestID) || response.Header.Get("X-OmniRuntime-Instance-Id") != fixture.runtime.View(item.ID).InstanceID || response.Header.Get("X-OmniRuntime-Queue-Ms") == "" {
		t.Fatalf("chat identity headers = %+v", response.Header)
	}
	reader := bufio.NewReader(response.Body)
	var chunks []publicTestChunk
	for {
		data, err := readChatDataEvent(reader)
		if err != nil {
			t.Fatal(err)
		}
		if data == "[DONE]" {
			break
		}
		if strings.Contains(data, "system_fingerprint") || strings.Contains(data, "timings") || strings.Contains(data, "usage") || strings.Contains(data, "fixture-upstream") {
			t.Fatalf("upstream metadata leaked: %s", data)
		}
		var chunk publicTestChunk
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			t.Fatal(err)
		}
		chunks = append(chunks, chunk)
	}
	if len(chunks) != 5 {
		t.Fatalf("chunks = %+v", chunks)
	}
	if chunks[0].ID != "chatcmpl-"+requestID || chunks[0].Object != "chat.completion.chunk" || chunks[0].Model != item.ID || chunks[0].Created <= 0 || len(chunks[0].Choices) != 1 || chunks[0].Choices[0].Delta.Role != "assistant" || chunks[0].Choices[0].Delta.Content == nil || *chunks[0].Choices[0].Delta.Content != "" {
		t.Fatalf("first public chunk = %s", mustJSON(chunks[0]))
	}
	contents := []string{"FIXTURE ", "流式", "响应"}
	for i, expected := range contents {
		choice := chunks[i+1].Choices[0]
		if choice.Delta.Content == nil || *choice.Delta.Content != expected || choice.Delta.Role != "" || choice.FinishReason != nil {
			t.Errorf("content chunk %d = %s", i, mustJSON(chunks[i+1]))
		}
		if chunks[i+1].ID != chunks[0].ID || chunks[i+1].Created != chunks[0].Created {
			t.Errorf("public identity changed: %s", mustJSON(chunks[i+1]))
		}
	}
	if finish := chunks[4].Choices[0].FinishReason; finish == nil || *finish != "stop" {
		t.Fatalf("finish chunk = %s", mustJSON(chunks[4]))
	}
	if _, err := reader.ReadByte(); !errors.Is(err, io.EOF) {
		t.Fatalf("read after [DONE] = %v, want EOF", err)
	}

	second := postChat(t, fixture.server.URL, validChatBody)
	defer second.Body.Close()
	body, err := io.ReadAll(second.Body)
	if err != nil || second.StatusCode != http.StatusOK || bytes.Count(body, []byte("data: [DONE]")) != 1 {
		t.Fatalf("second chat = %d %s, %v", second.StatusCode, body, err)
	}
}

func TestChatDisconnectAndWriteFailureHoldSlotUntilFixtureReturns(t *testing.T) {
	for _, test := range []struct {
		name        string
		writeFailed bool
	}{
		{name: "disconnect"},
		{name: "write failure", writeFailed: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("OMNIRUNTIME_FIXTURE_LLAMA_CHUNK_DELAY_MS", "150")
			t.Setenv("OMNIRUNTIME_FIXTURE_LLAMA_IGNORE_DISCONNECT", "1")
			fixture, _ := newChatAPIFixture(t)
			if test.writeFailed {
				writer := &failAfterFirstChatWrite{header: make(http.Header)}
				req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(validChatBody))
				req.Header.Set("Content-Type", "application/json")
				fixture.handler.ServeHTTP(writer, req)
				if writer.writes < 2 {
					t.Fatalf("writer observed %d writes", writer.writes)
				}
			} else {
				response := postChat(t, fixture.server.URL, validChatBody)
				if response.StatusCode != http.StatusOK {
					t.Fatalf("first chat status = %d", response.StatusCode)
				}
				reader := bufio.NewReader(response.Body)
				if _, err := readChatDataEvent(reader); err != nil {
					t.Fatal(err)
				}
				response.Body.Close()
			}
			blocked := postChat(t, fixture.server.URL, validChatBody)
			assertAPIError(t, blocked, http.StatusTooManyRequests, "queue_full", "tiny-llm")
			blocked.Body.Close()
			deadline := time.Now().Add(3 * time.Second)
			for {
				response := postChat(t, fixture.server.URL, validChatBody)
				if response.StatusCode == http.StatusOK {
					body, err := io.ReadAll(response.Body)
					response.Body.Close()
					if err != nil || !bytes.Contains(body, []byte("data: [DONE]")) {
						t.Fatalf("reused slot response = %s, %v", body, err)
					}
					break
				}
				response.Body.Close()
				if time.Now().After(deadline) {
					t.Fatal("slot was not reusable after fixture handler returned")
				}
				time.Sleep(20 * time.Millisecond)
			}
		})
	}
}

func TestChatUpstreamTerminalErrorUsesErrorFrameWithoutDone(t *testing.T) {
	t.Setenv("OMNIRUNTIME_FIXTURE_LLAMA_OMIT_DONE", "1")
	fixture, _ := newChatAPIFixture(t)
	response := postChat(t, fixture.server.URL, validChatBody)
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK || !bytes.Contains(body, []byte(`"code":"inference_failed"`)) || bytes.Contains(body, []byte("data: [DONE]")) {
		t.Fatalf("terminal error response = %d %s", response.StatusCode, body)
	}
}

type publicTestChunk struct {
	ID      string `json:"id"`
	Object  string `json:"object"`
	Created int64  `json:"created"`
	Model   string `json:"model"`
	Choices []struct {
		Index int `json:"index"`
		Delta struct {
			Role    string  `json:"role"`
			Content *string `json:"content"`
		} `json:"delta"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
}

type failAfterFirstChatWrite struct {
	header http.Header
	status int
	writes int
}

func (w *failAfterFirstChatWrite) Header() http.Header    { return w.header }
func (w *failAfterFirstChatWrite) WriteHeader(status int) { w.status = status }
func (w *failAfterFirstChatWrite) Flush()                 {}
func (w *failAfterFirstChatWrite) SetWriteDeadline(time.Time) error {
	return http.ErrNotSupported
}
func (w *failAfterFirstChatWrite) Write(data []byte) (int, error) {
	w.writes++
	if w.writes > 1 {
		return 0, errors.New("injected downstream write failure")
	}
	return len(data), nil
}

func newChatAPIFixture(t *testing.T) (apiFixture, manifest.Manifest) {
	t.Helper()
	content := []byte("tiny local fixture GGUF")
	item := manifest.Manifest{
		ID: "tiny-llm", Name: "Tiny LLM", Capability: manifest.CapabilityLLM, Runtime: manifest.RuntimeGGUF,
		Implementation: "fixture-only", Layout: "gguf-single-file",
		Source: manifest.Source{HuggingFace: "local/fixture", Revision: "fixture"},
		Files:  []string{"model.gguf"}, FileIntegrity: map[string]manifest.FileIntegrity{"model.gguf": fileIntegrity(content)},
		Capabilities: manifest.Capabilities{Streaming: true, Languages: []string{"en"}},
		Defaults:     map[string]json.RawMessage{"num_threads": json.RawMessage("1"), "context_size": json.RawMessage("128"), "provider": json.RawMessage(`"cpu"`)},
	}
	fixture := newAPIFixture(t, []manifest.Manifest{item}, "http://127.0.0.1", false, 1)
	if err := os.Mkdir(filepath.Join(fixture.modelDir, item.ID), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fixture.modelDir, item.ID, "model.gguf"), content, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.runtime.Load(context.Background(), item, worker.LoadOptions{}); err != nil {
		t.Fatal(err)
	}
	return fixture, item
}

func postChat(t *testing.T, baseURL, body string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, baseURL+"/v1/chat/completions", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return response
}

func readChatDataEvent(reader *bufio.Reader) (string, error) {
	var data strings.Builder
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return "", err
		}
		line = strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
		if line == "" {
			if data.Len() > 0 {
				return data.String(), nil
			}
			continue
		}
		if strings.HasPrefix(line, "data: ") {
			if data.Len() > 0 {
				data.WriteByte('\n')
			}
			data.WriteString(strings.TrimPrefix(line, "data: "))
		}
	}
}

func mustJSON(value any) string {
	encoded, _ := json.Marshal(value)
	return string(encoded)
}
