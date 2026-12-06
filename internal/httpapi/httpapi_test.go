package httpapi_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wang-junjian/omniruntime/internal/artifact"
	"github.com/wang-junjian/omniruntime/internal/control"
	"github.com/wang-junjian/omniruntime/internal/download"
	"github.com/wang-junjian/omniruntime/internal/httpapi"
	"github.com/wang-junjian/omniruntime/internal/manifest"
	"github.com/wang-junjian/omniruntime/internal/model"
	"github.com/wang-junjian/omniruntime/internal/runtime"
	"github.com/wang-junjian/omniruntime/internal/task"
	"github.com/wang-junjian/omniruntime/internal/worker"
)

var (
	modelContent        = []byte{1, 2, 3}
	tokensContent       = []byte{4, 5}
	fixtureWorkerBinary string
	fixtureLlamaBinary  string
)

func TestMain(m *testing.M) {
	root, err := filepath.Abs("../..")
	if err != nil {
		panic(err)
	}
	directory, err := os.MkdirTemp("", "omniruntime-httpapi-test-")
	if err != nil {
		panic(err)
	}
	fixtureWorkerBinary = filepath.Join(directory, "fixture-worker")
	build := exec.Command("go", "build", "-o", fixtureWorkerBinary, "./cmd/omniruntime-fixture-worker")
	build.Dir = root
	if output, err := build.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "build fixture worker: %v\n%s", err, output)
		os.RemoveAll(directory)
		os.Exit(1)
	}
	fixtureLlamaBinary = filepath.Join(directory, "fixture-llama-server")
	build = exec.Command("go", "build", "-o", fixtureLlamaBinary, "./cmd/omniruntime-fixture-llama-server")
	build.Dir = root
	if output, err := build.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "build fixture llama-server: %v\n%s", err, output)
		os.RemoveAll(directory)
		os.Exit(1)
	}
	status := m.Run()
	os.RemoveAll(directory)
	os.Exit(status)
}

func TestModelListAndDetail(t *testing.T) {
	fixture := newAPIFixture(t, []manifest.Manifest{fixtureManifest("z-model"), fixtureManifest("a-model")}, "http://127.0.0.1", false, 8)
	response := request(t, http.MethodGet, fixture.server.URL+"/api/models", nil)
	assertJSONResponse(t, response, http.StatusOK)
	var list struct {
		Models []model.ModelView `json:"models"`
	}
	decodeResponse(t, response, &list)
	if len(list.Models) != 2 || list.Models[0].Manifest.ID != "a-model" || list.Models[1].Manifest.ID != "z-model" {
		t.Errorf("model order = %+v", list.Models)
	}
	if list.Models[0].Status != model.StatusNotDownloaded || len(list.Models[0].Files) != 2 {
		t.Errorf("first model = %+v", list.Models[0])
	}
	response = request(t, http.MethodGet, fixture.server.URL+"/api/models/a-model", nil)
	assertJSONResponse(t, response, http.StatusOK)
	var detail model.ModelView
	decodeResponse(t, response, &detail)
	if detail.Manifest.ID != "a-model" {
		t.Errorf("detail ID = %q", detail.Manifest.ID)
	}
}

func TestCreateAndUpdateModelManifest(t *testing.T) {
	fixture := newAPIFixture(t, []manifest.Manifest{writableManifest("a-model")}, "http://127.0.0.1", false, 8)
	item := writableManifest("b-model")
	response := request(t, http.MethodPost, fixture.server.URL+"/api/models", manifestBody(t, item))
	assertJSONResponse(t, response, http.StatusCreated)
	var created model.ModelView
	decodeResponse(t, response, &created)
	if created.Manifest.ID != "b-model" || created.Manifest.Name != "Test model" {
		t.Fatalf("created model = %+v", created.Manifest)
	}
	persisted, err := manifest.LoadDir(fixture.manifestDir)
	if err != nil || len(persisted) != 1 || persisted[0].ID != "b-model" {
		t.Fatalf("persisted manifests = %+v, error = %v", persisted, err)
	}

	item.Name = "Updated model"
	item.Defaults = map[string]json.RawMessage{"context_size": json.RawMessage(`4096`)}
	response = request(t, http.MethodPut, fixture.server.URL+"/api/models/b-model", manifestBody(t, item))
	assertJSONResponse(t, response, http.StatusOK)
	var updated model.ModelView
	decodeResponse(t, response, &updated)
	if updated.Manifest.Name != "Updated model" || string(updated.Manifest.Defaults["context_size"]) != "4096" {
		t.Errorf("updated model = %+v", updated.Manifest)
	}
	persisted, err = manifest.LoadDir(fixture.manifestDir)
	if err != nil || len(persisted) != 1 || persisted[0].Name != "Updated model" {
		t.Fatalf("updated manifest on disk = %+v, error = %v", persisted, err)
	}

	response = request(t, http.MethodPost, fixture.server.URL+"/api/models", manifestBody(t, item))
	assertAPIError(t, response, http.StatusConflict, "model_already_exists", "b-model")
	mismatched := item
	mismatched.ID = "other-model"
	response = request(t, http.MethodPut, fixture.server.URL+"/api/models/b-model", manifestBody(t, mismatched))
	assertAPIError(t, response, http.StatusBadRequest, "invalid_request", "b-model")
	invalid := item
	invalid.Name = "  "
	response = request(t, http.MethodPut, fixture.server.URL+"/api/models/b-model", manifestBody(t, invalid))
	assertAPIError(t, response, http.StatusBadRequest, "invalid_request", "b-model")
	response = request(t, http.MethodPut, fixture.server.URL+"/api/models/missing", manifestBody(t, writableManifest("missing")))
	assertAPIError(t, response, http.StatusNotFound, "model_not_found", "missing")

	createdTask := operationRequest(t, fixture.server.URL+"/api/models/download", http.MethodPost, map[string]string{"model_id": "a-model"}, http.StatusAccepted)
	response = request(t, http.MethodPut, fixture.server.URL+"/api/models/a-model", manifestBody(t, writableManifest("a-model")))
	assertAPIError(t, response, http.StatusConflict, "task_conflict", "a-model")
	if _, err := fixture.tasks.Cancel(createdTask.ID); err != nil {
		t.Fatal(err)
	}
}

func TestImportModelFromRepositoryURL(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/models/org/imported" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"id":"org/imported","sha":"fixed-revision","siblings":[{"rfilename":"model-Q4_K_M.gguf","size":3,"lfs":{"size":3,"sha256":%q}}]}`, strings.Repeat("a", 64))
	}))
	defer upstream.Close()
	fixture := newAPIFixture(t, nil, upstream.URL, false, 8)
	response := request(t, http.MethodPost, fixture.server.URL+"/api/models/import", strings.NewReader(`{"url":`+strconv.Quote(upstream.URL+"/org/imported")+`}`))
	assertJSONResponse(t, response, http.StatusCreated)
	var created model.ModelView
	decodeResponse(t, response, &created)
	if created.Manifest.ID != "imported-q4_k_m-gguf" || created.Manifest.Source.Revision != "fixed-revision" || len(created.Manifest.Files) != 1 {
		t.Errorf("imported model = %+v", created.Manifest)
	}
	persisted, err := manifest.LoadDir(fixture.manifestDir)
	if err != nil || len(persisted) != 1 || persisted[0].ID != created.Manifest.ID {
		t.Fatalf("persisted import = %+v, error = %v", persisted, err)
	}
	response = request(t, http.MethodPost, fixture.server.URL+"/api/models/import", strings.NewReader(`{"url":"https://example.com/org/model"}`))
	assertAPIError(t, response, http.StatusUnprocessableEntity, "capability_unsupported", "")
}

func writableManifest(id string) manifest.Manifest {
	item := fixtureManifest(id)
	item.Capabilities.Languages = []string{"zh"}
	item.Defaults = map[string]json.RawMessage{}
	item.RuntimeOptionsSchema = map[string]manifest.RuntimeOptionSchema{}
	item.Resources = manifest.Resources{DiskMB: 1}
	item.License = "MIT"
	return item
}

func manifestBody(t *testing.T, item manifest.Manifest) io.Reader {
	t.Helper()
	encoded, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	return bytes.NewReader(encoded)
}

func TestModelDetailReportsVerifiedAndFailedFiles(t *testing.T) {
	tests := []struct {
		name         string
		modelContent []byte
		status       model.Status
		verified     bool
	}{
		{name: "correct content", modelContent: modelContent, status: model.StatusDownloaded, verified: true},
		{name: "same size wrong content", modelContent: []byte{9, 9, 9}, status: model.StatusNotDownloaded, verified: false},
		{name: "wrong size", modelContent: []byte{1, 2}, status: model.StatusNotDownloaded, verified: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			modelDir := t.TempDir()
			registry := model.NewRegistry([]manifest.Manifest{fixtureManifest("a-model")}, modelDir)
			if err := os.MkdirAll(filepath.Join(modelDir, "a-model"), 0o700); err != nil {
				t.Fatal(err)
			}
			for name, content := range map[string][]byte{"model.onnx": test.modelContent, "tokens.txt": tokensContent} {
				if err := os.WriteFile(filepath.Join(modelDir, "a-model", name), content, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			fixture := newAPIFixtureWithRegistry(t, registry, modelDir, "http://127.0.0.1", false, 8)
			response := request(t, http.MethodGet, fixture.server.URL+"/api/models/a-model", nil)
			assertJSONResponse(t, response, http.StatusOK)
			var detail model.ModelView
			decodeResponse(t, response, &detail)
			if detail.Status != test.status {
				t.Errorf("status = %q, want %q", detail.Status, test.status)
			}
			if !detail.Files[0].Present || detail.Files[0].Verified != test.verified {
				t.Errorf("model file = %+v", detail.Files[0])
			}
		})
	}
}

func TestDownloadDeleteAndTaskHTTPFlow(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/org/repo/resolve/fixture-revision/model.onnx" {
			_, _ = w.Write(modelContent)
			return
		}
		if r.URL.Path == "/org/repo/resolve/fixture-revision/tokens.txt" {
			_, _ = w.Write(tokensContent)
			return
		}
		http.NotFound(w, r)
	}))
	defer upstream.Close()
	fixture := newAPIFixture(t, []manifest.Manifest{fixtureManifest("a-model")}, upstream.URL, true, 8)

	created := operationRequest(t, fixture.server.URL+"/api/models/download", http.MethodPost, map[string]string{"model_id": "a-model"}, http.StatusAccepted)
	if created.Kind != task.KindDownload || created.Status != task.StatusQueued && created.Status != task.StatusRunning || created.BytesTotal != 5 {
		t.Errorf("created download = %+v", created)
	}
	waitForTaskHTTP(t, fixture.server.URL, created.ID, task.StatusSucceeded)
	modelResponse := request(t, http.MethodGet, fixture.server.URL+"/api/models/a-model", nil)
	var downloaded model.ModelView
	decodeResponse(t, modelResponse, &downloaded)
	if downloaded.Status != model.StatusDownloaded {
		t.Errorf("model after download = %+v", downloaded)
	}

	response := request(t, http.MethodGet, fixture.server.URL+"/api/tasks?model_id=a-model&status=succeeded", nil)
	assertJSONResponse(t, response, http.StatusOK)
	var list struct {
		Tasks []task.View `json:"tasks"`
	}
	decodeResponse(t, response, &list)
	if len(list.Tasks) != 1 || list.Tasks[0].ID != created.ID || list.Tasks[0].BytesDone != 5 || list.Tasks[0].Progress != 1 {
		t.Errorf("task list = %+v", list.Tasks)
	}
	cancelled := operationRequest(t, fixture.server.URL+"/api/tasks/"+created.ID+"/cancel", http.MethodPost, nil, http.StatusOK)
	if cancelled.Status != task.StatusSucceeded {
		t.Errorf("terminal cancellation = %+v, want idempotent succeeded task", cancelled)
	}

	deleted := operationRequest(t, fixture.server.URL+"/api/models/a-model", http.MethodDelete, nil, http.StatusAccepted)
	if deleted.Kind != task.KindDelete {
		t.Errorf("delete task = %+v", deleted)
	}
	waitForTaskHTTP(t, fixture.server.URL, deleted.ID, task.StatusSucceeded)
	modelResponse = request(t, http.MethodGet, fixture.server.URL+"/api/models/a-model", nil)
	decodeResponse(t, modelResponse, &downloaded)
	if downloaded.Status != model.StatusNotDownloaded {
		t.Errorf("model after delete = %+v", downloaded)
	}
}

func TestQueueConflictCancellationAndValidationHTTP(t *testing.T) {
	fixture := newAPIFixture(t, []manifest.Manifest{fixtureManifest("a-model"), fixtureManifest("b-model")}, "http://127.0.0.1", false, 1)
	first := operationRequest(t, fixture.server.URL+"/api/models/download", http.MethodPost, map[string]string{"model_id": "a-model"}, http.StatusAccepted)
	response := request(t, http.MethodPost, fixture.server.URL+"/api/models/download", strings.NewReader(`{"model_id":"b-model"}`))
	assertAPIError(t, response, http.StatusTooManyRequests, "queue_full", "b-model")
	response = request(t, http.MethodPost, fixture.server.URL+"/api/models/download", strings.NewReader(`{"model_id":"a-model"}`))
	assertAPIError(t, response, http.StatusConflict, "task_conflict", "a-model")
	cancelled := operationRequest(t, fixture.server.URL+"/api/tasks/"+first.ID+"/cancel", http.MethodPost, nil, http.StatusOK)
	if cancelled.Status != task.StatusCancelled {
		t.Errorf("queued cancellation = %+v", cancelled)
	}

	for _, test := range []struct {
		name   string
		body   string
		status int
		code   string
	}{
		{name: "unknown field", body: `{"model_id":"a-model","extra":true}`, status: 400, code: "invalid_request"},
		{name: "trailing JSON", body: `{"model_id":"a-model"} {}`, status: 400, code: "invalid_request"},
		{name: "missing model", body: `{"model_id":""}`, status: 400, code: "invalid_request"},
		{name: "invalid provider", body: `{"model_id":"a-model","provider":"other"}`, status: 400, code: "invalid_request"},
		{name: "unknown model", body: `{"model_id":"missing"}`, status: 404, code: "model_not_found"},
	} {
		t.Run(test.name, func(t *testing.T) {
			response := request(t, http.MethodPost, fixture.server.URL+"/api/models/download", strings.NewReader(test.body))
			assertAPIError(t, response, test.status, test.code, "")
		})
	}
	response = request(t, http.MethodGet, fixture.server.URL+"/api/tasks?status=invalid", nil)
	assertAPIError(t, response, http.StatusBadRequest, "invalid_request", "")
	response = request(t, http.MethodGet, fixture.server.URL+"/api/tasks/missing", nil)
	assertAPIError(t, response, http.StatusNotFound, "task_not_found", "")
}

func TestSSEStartsWithResyncNoticeAndSendsFullTask(t *testing.T) {
	fixture := newAPIFixture(t, []manifest.Manifest{fixtureManifest("a-model")}, "http://127.0.0.1", false, 8)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fixture.server.URL+"/api/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK || !strings.HasPrefix(response.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("SSE response = %s, %s", response.Status, response.Header.Get("Content-Type"))
	}
	reader := bufio.NewReader(response.Body)
	notice := readSSE(t, reader)
	if notice.name != "system.notice" || !strings.Contains(notice.data, `"resync":true`) {
		t.Errorf("notice = %+v", notice)
	}
	created := operationRequest(t, fixture.server.URL+"/api/models/download", http.MethodPost, map[string]string{"model_id": "a-model"}, http.StatusAccepted)
	updated := readSSE(t, reader)
	if updated.name != "task.updated" {
		t.Fatalf("event = %+v", updated)
	}
	var view task.View
	if err := json.Unmarshal([]byte(updated.data), &view); err != nil {
		t.Fatal(err)
	}
	if view.ID != created.ID || view.ModelID != "a-model" || view.Kind != task.KindDownload || view.BytesTotal != 5 || view.CreatedAt == "" {
		t.Errorf("task.updated data = %+v", view)
	}
}

func TestHTTPErrorsAndMethods(t *testing.T) {
	fixture := newAPIFixture(t, []manifest.Manifest{fixtureManifest("a-model")}, "http://127.0.0.1", false, 8)
	tests := []struct {
		name    string
		method  string
		path    string
		status  int
		code    string
		modelID string
		allow   string
	}{
		{name: "model not found", method: http.MethodGet, path: "/api/models/missing", status: 404, code: "model_not_found", modelID: "missing"},
		{name: "list method", method: http.MethodPut, path: "/api/models", status: 405, code: "method_not_allowed", allow: "GET, POST"},
		{name: "detail methods", method: http.MethodPatch, path: "/api/models/a-model", status: 405, code: "method_not_allowed", allow: "GET, PUT, DELETE"},
		{name: "download method", method: http.MethodGet, path: "/api/models/download", status: 405, code: "method_not_allowed", allow: http.MethodPost},
		{name: "task list method", method: http.MethodPost, path: "/api/tasks", status: 405, code: "method_not_allowed", allow: http.MethodGet},
		{name: "cancel method", method: http.MethodGet, path: "/api/tasks/some-id/cancel", status: 405, code: "method_not_allowed", allow: http.MethodPost},
		{name: "events method", method: http.MethodPost, path: "/api/events", status: 405, code: "method_not_allowed", allow: http.MethodGet},
		{name: "unimplemented search is not successful", method: http.MethodGet, path: "/api/models/search", status: 404, code: "model_not_found", modelID: "search"},
		{name: "load with invalid JSON", method: http.MethodPost, path: "/api/models/a-model/load", status: 400, code: "invalid_request", modelID: "a-model"},
		{name: "invalid chat request", method: http.MethodPost, path: "/v1/chat/completions", status: 400, code: "invalid_request"},
		{name: "audio stream requires websocket upgrade", method: http.MethodGet, path: "/v1/audio/stream", status: 400, code: "invalid_request"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			response := request(t, test.method, fixture.server.URL+test.path, nil)
			assertJSONResponse(t, response, test.status)
			if allow := response.Header.Get("Allow"); allow != test.allow {
				t.Errorf("Allow = %q, want %q", allow, test.allow)
			}
			var body errorResponse
			decodeResponse(t, response, &body)
			if body.Error.Code != test.code || body.Error.ModelID != test.modelID || body.Error.Message == "" {
				t.Errorf("error body = %+v", body.Error)
			}
		})
	}
}

func TestTranscriptionMultipartValidationAndCleanup(t *testing.T) {
	fixture := newAPIFixture(t, []manifest.Manifest{fixtureManifest("a-model")}, "http://127.0.0.1", false, 8)
	baseFields := [][2]string{{"model", "a-model"}}
	tests := []struct {
		name   string
		fields [][2]string
		files  int
		status int
		code   string
	}{
		{name: "unknown field", fields: appendFields(baseFields, "unknown", "value"), files: 1, status: 400, code: "invalid_request"},
		{name: "unimplemented prompt", fields: appendFields(baseFields, "prompt", "value"), files: 1, status: 422, code: "capability_unsupported"},
		{name: "unimplemented stream", fields: appendFields(baseFields, "stream", "false"), files: 1, status: 422, code: "capability_unsupported"},
		{name: "duplicate model", fields: appendFields(baseFields, "model", "a-model"), files: 1, status: 400, code: "invalid_request"},
		{name: "duplicate language", fields: appendFields(baseFields, "language", "auto", "language", "auto"), files: 1, status: 400, code: "invalid_request"},
		{name: "duplicate response format", fields: appendFields(baseFields, "response_format", "json", "response_format", "json"), files: 1, status: 400, code: "invalid_request"},
		{name: "duplicate runtime options", fields: appendFields(baseFields, "runtime_options", "{}", "runtime_options", "{}"), files: 1, status: 400, code: "invalid_request"},
		{name: "duplicate file", fields: baseFields, files: 2, status: 400, code: "invalid_request"},
		{name: "field too large", fields: [][2]string{{"model", strings.Repeat("m", 1025)}}, files: 1, status: 400, code: "invalid_request"},
		{name: "nonempty runtime options", fields: appendFields(baseFields, "runtime_options", `{"language_hint":"zh"}`), files: 1, status: 422, code: "capability_unsupported"},
		{name: "empty runtime options value", fields: appendFields(baseFields, "runtime_options", ""), files: 1, status: 400, code: "invalid_request"},
		{name: "null runtime options", fields: appendFields(baseFields, "runtime_options", " null \n"), files: 1, status: 409, code: "model_not_loaded"},
		{name: "empty runtime options object", fields: appendFields(baseFields, "runtime_options", " {} "), files: 1, status: 409, code: "model_not_loaded"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			body, contentType := transcriptionBody(t, test.fields, test.files)
			request, err := http.NewRequest(http.MethodPost, fixture.server.URL+"/v1/audio/transcriptions", body)
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("Content-Type", contentType)
			response, err := http.DefaultClient.Do(request)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			assertAPIError(t, response, test.status, test.code, "")
			entries, err := os.ReadDir(fixture.artifactRoot)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 0 {
				t.Errorf("artifact entries remain: %+v", entries)
			}
		})
	}
}

func appendFields(fields [][2]string, values ...string) [][2]string {
	result := append([][2]string(nil), fields...)
	for index := 0; index < len(values); index += 2 {
		result = append(result, [2]string{values[index], values[index+1]})
	}
	return result
}

func transcriptionBody(t *testing.T, fields [][2]string, files int) (*bytes.Buffer, string) {
	t.Helper()
	body := &bytes.Buffer{}
	writer := multipart.NewWriter(body)
	for _, field := range fields {
		if err := writer.WriteField(field[0], field[1]); err != nil {
			t.Fatal(err)
		}
	}
	for index := 0; index < files; index++ {
		part, err := writer.CreateFormFile("file", "input.wav")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write([]byte("wav")); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return body, writer.FormDataContentType()
}

func TestSpeechReturnsVerifiedWAVAndMetrics(t *testing.T) {
	item := ttsManifest("tts-fixture")
	fixture := newAPIFixture(t, []manifest.Manifest{item}, "http://127.0.0.1", false, 8)
	if _, err := fixture.runtime.Load(context.Background(), item, worker.LoadOptions{}); err != nil {
		t.Fatal(err)
	}
	instanceID := fixture.runtime.View(item.ID).InstanceID
	for attempt := 0; attempt < 2; attempt++ {
		response := request(t, http.MethodPost, fixture.server.URL+"/v1/audio/speech", strings.NewReader(`{"model":"tts-fixture","input":"你好","voice":"default","speed":1.25}`))
		if response.StatusCode != http.StatusOK || response.Header.Get("Content-Type") != "audio/wav" {
			t.Fatalf("speech response = %d %q", response.StatusCode, response.Header.Get("Content-Type"))
		}
		content, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		if len(content) < 44 || string(content[:4]) != "RIFF" || int64(len(content)) != response.ContentLength {
			t.Fatalf("WAV bytes = %d, Content-Length = %d", len(content), response.ContentLength)
		}
		digest := sha256.Sum256(content)
		if response.Header.Get("X-OmniRuntime-Sha256") != hex.EncodeToString(digest[:]) ||
			response.Header.Get("X-OmniRuntime-Instance-Id") != instanceID ||
			response.Header.Get("X-OmniRuntime-Implementation") != "fixture-only" ||
			response.Header.Get("X-OmniRuntime-Output-Audio-Ms") == "" {
			t.Fatalf("speech headers = %+v", response.Header)
		}
	}
	assertOutputRootEmpty(t, fixture.runtimeRoot)
}

func TestSpeechRejectsInvalidAndDuplicateJSON(t *testing.T) {
	item := ttsManifest("tts-fixture")
	fixture := newAPIFixture(t, []manifest.Manifest{item, fixtureManifest("asr-model")}, "http://127.0.0.1", false, 8)
	if _, err := fixture.runtime.Load(context.Background(), item, worker.LoadOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name   string
		body   string
		status int
		code   string
	}{
		{name: "duplicate", body: `{"model":"tts-fixture","model":"tts-fixture","input":"hello","voice":"default"}`, status: 400, code: "invalid_request"},
		{name: "unknown", body: `{"model":"tts-fixture","input":"hello","voice":"default","stream":true}`, status: 400, code: "invalid_request"},
		{name: "trailing", body: `{"model":"tts-fixture","input":"hello","voice":"default"} {}`, status: 400, code: "invalid_request"},
		{name: "null speed", body: `{"model":"tts-fixture","input":"hello","voice":"default","speed":null}`, status: 400, code: "invalid_request"},
		{name: "zero speed", body: `{"model":"tts-fixture","input":"hello","voice":"default","speed":0}`, status: 400, code: "invalid_request"},
		{name: "high speed", body: `{"model":"tts-fixture","input":"hello","voice":"default","speed":4.1}`, status: 400, code: "invalid_request"},
		{name: "null format", body: `{"model":"tts-fixture","input":"hello","voice":"default","response_format":null}`, status: 400, code: "invalid_request"},
		{name: "format", body: `{"model":"tts-fixture","input":"hello","voice":"default","response_format":"mp3"}`, status: 422, code: "capability_unsupported"},
		{name: "runtime options", body: `{"model":"tts-fixture","input":"hello","voice":"default","runtime_options":{"x":1}}`, status: 422, code: "capability_unsupported"},
		{name: "whitespace input", body: `{"model":"tts-fixture","input":"  ","voice":"default"}`, status: 400, code: "invalid_request"},
		{name: "NUL input", body: `{"model":"tts-fixture","input":"a\u0000b","voice":"default"}`, status: 400, code: "invalid_request"},
		{name: "unknown voice", body: `{"model":"tts-fixture","input":"hello","voice":"other"}`, status: 422, code: "capability_unsupported"},
		{name: "unknown model", body: `{"model":"missing","input":"hello","voice":"default"}`, status: 404, code: "model_not_found"},
		{name: "wrong capability", body: `{"model":"asr-model","input":"hello","voice":"default"}`, status: 422, code: "capability_unsupported"},
	} {
		t.Run(test.name, func(t *testing.T) {
			response := request(t, http.MethodPost, fixture.server.URL+"/v1/audio/speech", strings.NewReader(test.body))
			assertAPIError(t, response, test.status, test.code, "")
		})
	}
	tooLong := strings.Repeat("界", 4097)
	response := request(t, http.MethodPost, fixture.server.URL+"/v1/audio/speech", strings.NewReader(`{"model":"tts-fixture","input":"`+tooLong+`","voice":"default"}`))
	assertAPIError(t, response, http.StatusBadRequest, "invalid_request", "")
}

func TestSpeechResponseWriteFailureClosesOutputLease(t *testing.T) {
	item := ttsManifest("tts-fixture")
	fixture := newAPIFixture(t, []manifest.Manifest{item}, "http://127.0.0.1", false, 8)
	if _, err := fixture.runtime.Load(context.Background(), item, worker.LoadOptions{}); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/v1/audio/speech", strings.NewReader(`{"model":"tts-fixture","input":"hello","voice":"default"}`))
	req.Header.Set("Content-Type", "application/json")
	writer := &earlyFailureWriter{header: make(http.Header), remaining: 17}
	fixture.server.Config.Handler.ServeHTTP(writer, req)
	if writer.status != http.StatusOK || writer.writes == 0 {
		t.Fatalf("writer status = %d writes = %d", writer.status, writer.writes)
	}
	assertOutputRootEmpty(t, fixture.runtimeRoot)
}

type earlyFailureWriter struct {
	header    http.Header
	status    int
	remaining int
	writes    int
}

func (w *earlyFailureWriter) Header() http.Header    { return w.header }
func (w *earlyFailureWriter) WriteHeader(status int) { w.status = status }
func (w *earlyFailureWriter) Write(p []byte) (int, error) {
	w.writes++
	if w.remaining <= 0 {
		return 0, io.ErrClosedPipe
	}
	if len(p) > w.remaining {
		p = p[:w.remaining]
	}
	w.remaining -= len(p)
	return len(p), io.ErrClosedPipe
}

func assertOutputRootEmpty(t *testing.T, runtimeRoot string) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for {
		entries, err := os.ReadDir(filepath.Join(runtimeRoot, "output"))
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) == 0 {
			return
		}
		if !time.Now().Before(deadline) {
			t.Fatalf("output entries remain: %+v", entries)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestHealthAndReady(t *testing.T) {
	fixture := newAPIFixture(t, nil, "http://127.0.0.1", false, 8)
	for _, test := range []struct {
		path   string
		status string
	}{
		{path: "/healthz", status: "ok"},
		{path: "/readyz", status: "ready"},
	} {
		response := request(t, http.MethodGet, fixture.server.URL+test.path, nil)
		assertJSONResponse(t, response, http.StatusOK)
		var body map[string]string
		decodeResponse(t, response, &body)
		if body["status"] != test.status {
			t.Errorf("%s status = %q", test.path, body["status"])
		}
	}
}

type apiFixture struct {
	server       *httptest.Server
	handler      http.Handler
	tasks        *task.Manager
	runtime      *runtime.Manager
	artifactRoot string
	runtimeRoot  string
	modelDir     string
	manifestDir  string
}

func newAPIFixture(t *testing.T, manifests []manifest.Manifest, upstream string, start bool, capacity int) apiFixture {
	t.Helper()
	modelDir := t.TempDir()
	registry := model.NewRegistry(manifests, modelDir)
	return newAPIFixtureWithRegistry(t, registry, modelDir, upstream, start, capacity)
}

func newAPIFixtureWithRegistry(t *testing.T, registry *model.Registry, modelDir, upstream string, start bool, capacity int) apiFixture {
	t.Helper()
	manager, err := task.NewManager(task.Config{Dir: t.TempDir(), Workers: 1, QueueCapacity: capacity})
	if err != nil {
		t.Fatal(err)
	}
	downloader, err := download.New(registry, download.Config{ModelDir: modelDir, HuggingFaceBase: upstream, ModelScopeBase: upstream, RetryBaseDelay: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	artifacts, err := artifact.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	runtimeRoot := t.TempDir()
	runtimeManager, err := runtime.NewManager(runtime.Config{ModelDir: modelDir, ArtifactDir: artifacts.Root(), RuntimeDir: runtimeRoot, FixtureBinary: fixtureWorkerBinary, FixtureLlamaBinary: fixtureLlamaBinary}, artifacts)
	if err != nil {
		t.Fatal(err)
	}
	manifestDir := t.TempDir()
	service := control.New(registry, manager, runtimeManager, artifacts, downloader, modelDir, manifestDir)
	if start {
		if err := manager.Start(context.Background(), service); err != nil {
			t.Fatal(err)
		}
	}
	handler := httpapi.New(service, manager, runtimeManager, artifacts)
	server := httptest.NewServer(handler)
	t.Cleanup(func() {
		server.Close()
		_ = runtimeManager.Close(context.Background())
		manager.Close()
	})
	return apiFixture{server: server, handler: handler, tasks: manager, runtime: runtimeManager, artifactRoot: artifacts.Root(), runtimeRoot: runtimeRoot, modelDir: modelDir, manifestDir: manifestDir}
}

func request(t *testing.T, method, url string, body io.Reader) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, url, body)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { response.Body.Close() })
	return response
}

func operationRequest(t *testing.T, url, method string, body any, expected int) task.View {
	t.Helper()
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(encoded)
	}
	response := request(t, method, url, reader)
	assertJSONResponse(t, response, expected)
	var view task.View
	decodeResponse(t, response, &view)
	return view
}

func waitForTaskHTTP(t *testing.T, baseURL, id string, expected task.Status) task.View {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		response := request(t, http.MethodGet, baseURL+"/api/tasks/"+id, nil)
		assertJSONResponse(t, response, http.StatusOK)
		var view task.View
		decodeResponse(t, response, &view)
		if view.Status == expected {
			return view
		}
		if view.Status == task.StatusFailed || view.Status == task.StatusCancelled || view.Status == task.StatusSucceeded {
			t.Fatalf("task = %+v, want %s", view, expected)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for task %s", id)
	return task.View{}
}

type errorResponse struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		ModelID string `json:"model_id"`
	} `json:"error"`
}

func assertAPIError(t *testing.T, response *http.Response, status int, code, modelID string) {
	t.Helper()
	assertJSONResponse(t, response, status)
	var body errorResponse
	decodeResponse(t, response, &body)
	if body.Error.Code != code || modelID != "" && body.Error.ModelID != modelID {
		t.Errorf("error = %+v, want %s and model %s", body.Error, code, modelID)
	}
}

func assertJSONResponse(t *testing.T, response *http.Response, status int) {
	t.Helper()
	if response.StatusCode != status {
		t.Errorf("status = %d, want %d", response.StatusCode, status)
	}
	if contentType := response.Header.Get("Content-Type"); contentType != "application/json; charset=utf-8" {
		t.Errorf("Content-Type = %q", contentType)
	}
}

func decodeResponse(t *testing.T, response *http.Response, target any) {
	t.Helper()
	if err := json.NewDecoder(response.Body).Decode(target); err != nil {
		t.Fatal(err)
	}
}

type sseEvent struct {
	name string
	data string
}

func readSSE(t *testing.T, reader *bufio.Reader) sseEvent {
	t.Helper()
	var event sseEvent
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		line = strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
		if line == "" {
			if event.name != "" {
				return event
			}
			continue
		}
		if strings.HasPrefix(line, "event: ") {
			event.name = strings.TrimPrefix(line, "event: ")
		}
		if strings.HasPrefix(line, "data: ") {
			event.data += strings.TrimPrefix(line, "data: ")
		}
	}
}

func ttsManifest(id string) manifest.Manifest {
	item := fixtureManifest(id)
	item.Capability = manifest.CapabilityTTS
	item.Implementation = "fixture-only"
	item.Layout = "generic"
	item.Capabilities.Voices = []manifest.Voice{{ID: "default", SpeakerID: 0}}
	return item
}

func fixtureManifest(id string) manifest.Manifest {
	return manifest.Manifest{
		ID: id, Name: "Test model", Capability: manifest.CapabilityASR, Runtime: manifest.RuntimeONNX,
		Implementation: "sherpa-onnx", Layout: "sherpa-onnx-package",
		Source: manifest.Source{HuggingFace: "org/repo", Revision: "fixture-revision"},
		Files:  []string{"model.onnx", "tokens.txt"},
		FileIntegrity: map[string]manifest.FileIntegrity{
			"model.onnx": fileIntegrity(modelContent),
			"tokens.txt": fileIntegrity(tokensContent),
		},
	}
}

func fileIntegrity(content []byte) manifest.FileIntegrity {
	digest := sha256.Sum256(content)
	return manifest.FileIntegrity{SizeBytes: int64(len(content)), SHA256: hex.EncodeToString(digest[:])}
}
