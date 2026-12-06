package download

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/wang-junjian/omniruntime/internal/model"
	"github.com/wang-junjian/omniruntime/internal/task"
)

func TestImportHuggingFaceMultimodalRepository(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/models/org/vision" || r.URL.Query().Get("blobs") != "true" {
			http.NotFound(w, r)
			return
		}
		writeRepositoryJSON(t, w, map[string]any{
			"id": "org/vision", "sha": "0123456789abcdef", "pipeline_tag": "image-text-to-text",
			"cardData": map[string]string{"license": "apache-2.0"},
			"gguf":     map[string]int{"context_length": 4096},
			"siblings": []map[string]any{
				remoteLFSFile("vision-F16.gguf", 300, "f"),
				remoteLFSFile("vision-Q4_K_M.gguf", 100, "a"),
				remoteLFSFile("mmproj-vision-Q8_0.gguf", 50, "b"),
			},
		})
	}))
	defer upstream.Close()
	downloader := newImportDownloader(t, upstream.URL)
	item, err := downloader.Import(context.Background(), upstream.URL+"/org/vision")
	if err != nil {
		t.Fatal(err)
	}
	if item.ID != "vision-q4_k_m-gguf" || item.Layout != "gguf-multimodal" || item.Source.HuggingFace != "org/vision" || item.Source.Revision != "0123456789abcdef" {
		t.Errorf("imported manifest = %+v", item)
	}
	if len(item.Files) != 2 || item.Files[0] != "vision-Q4_K_M.gguf" || item.Files[1] != "mmproj-vision-Q8_0.gguf" {
		t.Errorf("selected files = %v", item.Files)
	}
	if item.FileIntegrity[item.Files[0]].SHA256 != repeatedHex("a") || item.Resources.DiskMB != 1 || string(item.Defaults["context_size"]) != "4096" {
		t.Errorf("integrity/resources/defaults = %+v %+v %+v", item.FileIntegrity, item.Resources, item.Defaults)
	}
	if !item.Capabilities.SupportsInput("text") || !item.Capabilities.SupportsInput("image") || item.License != "Apache-2.0" {
		t.Errorf("capabilities/license = %+v %q", item.Capabilities, item.License)
	}
}

func TestImportModelScopeRepositoryAndDirectFile(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/models/org/text/repo/files":
			if r.URL.Query().Get("Revision") != "master" || r.URL.Query().Get("Recursive") != "true" {
				t.Errorf("query = %s", r.URL.RawQuery)
			}
			writeRepositoryJSON(t, w, map[string]any{
				"Code": 200, "Success": true, "Data": map[string]any{"Files": []map[string]any{
					{"Path": "text-Q8_0.gguf", "Size": 200, "Sha256": repeatedHex("c"), "Type": "blob"},
					{"Path": "text-Q4_0.gguf", "Size": 100, "Sha256": repeatedHex("d"), "Type": "blob"},
				}},
			})
		case "/api/v1/models/org/text":
			writeRepositoryJSON(t, w, map[string]any{
				"Code": 200, "Success": true, "Data": map[string]any{"Name": "Text", "License": "MIT", "Language": []string{"zh", "en"}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	downloader := newImportDownloader(t, upstream.URL)
	item, err := downloader.Import(context.Background(), upstream.URL+"/models/org/text")
	if err != nil {
		t.Fatal(err)
	}
	if item.Source.ModelScope != "org/text" || item.Layout != "gguf-single-file" || len(item.Files) != 1 || item.Files[0] != "text-Q4_0.gguf" {
		t.Errorf("ModelScope manifest = %+v", item)
	}
	item, err = downloader.Import(context.Background(), upstream.URL+"/models/org/text/blob/master/text-Q8_0.gguf")
	if err != nil {
		t.Fatal(err)
	}
	if len(item.Files) != 1 || item.Files[0] != "text-Q8_0.gguf" {
		t.Errorf("direct file selection = %v", item.Files)
	}
}

func TestImportReportsUnsupportedRepository(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeRepositoryJSON(t, w, map[string]any{
			"id": "org/safetensors", "sha": "main", "siblings": []map[string]any{{"rfilename": "model.safetensors", "size": 100}},
		})
	}))
	defer upstream.Close()
	downloader := newImportDownloader(t, upstream.URL)
	_, err := downloader.Import(context.Background(), upstream.URL+"/org/safetensors")
	assertImportError(t, err, "capability_unsupported")
	_, err = downloader.Import(context.Background(), "https://example.com/org/model")
	assertImportError(t, err, "capability_unsupported")
	_, err = downloader.Import(context.Background(), "not-a-url")
	assertImportError(t, err, "invalid_request")
}

func TestImportRejectsMissingSHA256(t *testing.T) {
	_, err := buildImportedManifest(repositoryMetadata{
		provider: "huggingface", repository: "org/model", name: "model", revision: "main", license: "MIT",
		files: []remoteFile{{Path: "model-Q4_0.gguf", Size: 100}},
	}, "")
	assertImportError(t, err, "capability_unsupported")
}

func TestImportedModelIDMatchesRegisteredNaming(t *testing.T) {
	if got := importedModelID("Qwen3.5-0.8B-GGUF", "Qwen3.5-0.8B-Q4_0.gguf"); got != "qwen3.5-0.8b-q4_0-gguf" {
		t.Errorf("Qwen model ID = %q", got)
	}
	if got := importedModelID("MiniCPM-V-4.7-1B-gguf", "MiniCPM-V-4_7-1B-Q4_K_M.gguf"); got != "minicpm-v-4.7-1b-q4_k_m-gguf" {
		t.Errorf("MiniCPM model ID = %q", got)
	}
}

func TestImportSenseVoiceONNXComputesAuxiliarySHA256(t *testing.T) {
	tokens := []byte("sense voice tokens\n")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/models/org/sense-voice-small":
			writeRepositoryJSON(t, w, map[string]any{
				"id": "org/sense-voice-small", "sha": "fixed-revision", "cardData": map[string]string{"license": "mit"},
				"siblings": []map[string]any{
					remoteLFSFile("model.int8.onnx", 100, "a"),
					{"rfilename": "tokens.txt", "size": len(tokens)},
				},
			})
		case "/org/sense-voice-small/resolve/fixed-revision/tokens.txt":
			_, _ = w.Write(tokens)
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	downloader := newImportDownloader(t, upstream.URL)
	item, err := downloader.Import(context.Background(), upstream.URL+"/org/sense-voice-small")
	if err != nil {
		t.Fatal(err)
	}
	if item.ID != "sense-voice-small-onnx" || item.Capability != "asr" || item.Runtime != "onnx" || item.Layout != "sherpa-onnx-package" {
		t.Errorf("SenseVoice manifest = %+v", item)
	}
	digest := sha256.Sum256(tokens)
	if got := item.FileIntegrity["tokens.txt"].SHA256; got != hex.EncodeToString(digest[:]) {
		t.Errorf("tokens SHA-256 = %q", got)
	}
	if len(item.Files) != 2 || item.RuntimeOptionsSchema["language_hint"].Type != "string" {
		t.Errorf("SenseVoice files/options = %+v %+v", item.Files, item.RuntimeOptionsSchema)
	}
}

func TestImportKokoroONNXDirectModelFile(t *testing.T) {
	files := make([]remoteFile, 0, len(onnxKokoroFiles))
	for _, name := range onnxKokoroFiles {
		files = append(files, remoteFile{Path: name, Size: 100, SHA256: repeatedHex("a")})
	}
	item, err := buildImportedManifest(repositoryMetadata{
		provider: "huggingface", repository: "org/kokoro-int8", name: "kokoro-int8", revision: "main", files: files,
	}, "model.int8.onnx")
	if err != nil {
		t.Fatal(err)
	}
	if item.ID != "kokoro-int8-onnx" || item.Capability != "tts" || item.Runtime != "onnx" || len(item.Files) != 5 {
		t.Errorf("Kokoro manifest = %+v", item)
	}
	if len(item.Capabilities.Voices) != 1 || item.Capabilities.Voices[0].ID != "default" {
		t.Errorf("Kokoro voices = %+v", item.Capabilities.Voices)
	}
}

func TestImportVoxCPM2MLXComputesConfigurationSHA256(t *testing.T) {
	auxiliary := map[string][]byte{
		"config.json": []byte(`{"model_type":"voxcpm2"}`), "special_tokens_map.json": []byte(`{}`),
		"tokenizer.json": []byte(`{"version":"1.0"}`), "tokenizer_config.json": []byte(`{}`),
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/models/mlx-community/VoxCPM2-8bit" {
			siblings := []map[string]any{remoteLFSFile("model.safetensors", 100, "a")}
			for name, content := range auxiliary {
				siblings = append(siblings, map[string]any{"rfilename": name, "size": len(content)})
			}
			writeRepositoryJSON(t, w, map[string]any{
				"id": "mlx-community/VoxCPM2-8bit", "sha": "fixed-revision", "pipeline_tag": "text-to-speech",
				"tags": []string{"mlx", "voxcpm2"}, "cardData": map[string]string{"license": "apache-2.0"}, "siblings": siblings,
			})
			return
		}
		const prefix = "/mlx-community/VoxCPM2-8bit/resolve/fixed-revision/"
		if strings.HasPrefix(r.URL.Path, prefix) {
			if content, found := auxiliary[strings.TrimPrefix(r.URL.Path, prefix)]; found {
				_, _ = w.Write(content)
				return
			}
		}
		http.NotFound(w, r)
	}))
	defer upstream.Close()
	downloader := newImportDownloader(t, upstream.URL)
	item, err := downloader.Import(context.Background(), upstream.URL+"/mlx-community/VoxCPM2-8bit")
	if err != nil {
		t.Fatal(err)
	}
	if item.ID != "voxcpm2-8bit-mlx" || item.Capability != "tts" || item.Runtime != "mlx" || item.Layout != "mlx-voxcpm2" || len(item.Files) != 5 {
		t.Errorf("VoxCPM2 manifest = %+v", item)
	}
	digest := sha256.Sum256(auxiliary["config.json"])
	if got := item.FileIntegrity["config.json"].SHA256; got != hex.EncodeToString(digest[:]) || string(item.Defaults["provider"]) != `"metal"` {
		t.Errorf("VoxCPM2 integrity/defaults = %+v %+v", item.FileIntegrity, item.Defaults)
	}
}

func TestImportRejectsUnsupportedONNXAndMLXLayouts(t *testing.T) {
	for _, test := range []struct {
		name     string
		metadata repositoryMetadata
		want     string
	}{
		{
			name:     "generic ONNX",
			metadata: repositoryMetadata{name: "whisper", files: []remoteFile{{Path: "model.onnx", Size: 100, SHA256: repeatedHex("a")}}},
			want:     "仅支持 SenseVoice ASR 和 Kokoro TTS",
		},
		{
			name:     "MLX LLM",
			metadata: repositoryMetadata{name: "Qwen-MLX", tags: []string{"mlx"}, files: []remoteFile{{Path: "model.safetensors", Size: 100, SHA256: repeatedHex("a")}}},
			want:     "仅支持 VoxCPM2 TTS",
		},
		{
			name:     "incomplete SenseVoice",
			metadata: repositoryMetadata{name: "sense-voice-small", files: []remoteFile{{Path: "model.int8.onnx", Size: 100, SHA256: repeatedHex("a")}}},
			want:     "tokens.txt",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := buildImportedManifest(test.metadata, "")
			assertImportError(t, err, "capability_unsupported")
			if !strings.Contains(err.Error(), test.want) {
				t.Errorf("error = %q, want substring %q", err, test.want)
			}
		})
	}
}

func newImportDownloader(t *testing.T, base string) *Downloader {
	t.Helper()
	downloader, err := New(model.NewRegistry(nil, t.TempDir()), Config{
		ModelDir: t.TempDir(), HuggingFaceBase: base, ModelScopeBase: base, RetryBaseDelay: time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	return downloader
}

func remoteLFSFile(name string, size int64, hexDigit string) map[string]any {
	return map[string]any{
		"rfilename": name, "size": size,
		"lfs": map[string]any{"size": size, "sha256": repeatedHex(hexDigit)},
	}
}

func repeatedHex(digit string) string {
	result := ""
	for len(result) < 64 {
		result += digit
	}
	return result
}

func writeRepositoryJSON(t *testing.T, w http.ResponseWriter, value any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(value); err != nil {
		t.Error(err)
	}
}

func assertImportError(t *testing.T, err error, code string) {
	t.Helper()
	var operationErr *task.Error
	if !errors.As(err, &operationErr) || operationErr.Code != code {
		t.Fatalf("error = %v, want code %q", err, code)
	}
}
