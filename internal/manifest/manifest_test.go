package manifest_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wang-junjian/omniruntime/internal/manifest"
)

const (
	modelSHA256  = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	tokensSHA256 = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

func TestLoadDirValidManifest(t *testing.T) {
	dir := t.TempDir()
	writeManifest(t, dir, "model.json", validManifest("sensevoice-small-onnx"))

	got, err := manifest.LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir() error = %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("LoadDir() returned %d manifests, want 1", len(got))
	}
	m := got[0]
	if m.ID != "sensevoice-small-onnx" || m.Capability != manifest.CapabilityASR || m.Runtime != manifest.RuntimeONNX {
		t.Fatalf("LoadDir() returned unexpected manifest: %+v", m)
	}
	if string(m.Defaults["num_threads"]) != "4" {
		t.Errorf("num_threads = %s, want 4", m.Defaults["num_threads"])
	}
	if m.RuntimeOptionsSchema["language_hint"].Type != manifest.OptionString {
		t.Errorf("language_hint type = %q, want string", m.RuntimeOptionsSchema["language_hint"].Type)
	}
	if m.FileIntegrity["model.onnx"].SizeBytes != 3 || m.FileIntegrity["model.onnx"].SHA256 != modelSHA256 {
		t.Errorf("model integrity = %+v, want declared size and SHA-256", m.FileIntegrity["model.onnx"])
	}
}

func TestLoadDirAllowsEmptyOptionObjectsAndModelScopeSource(t *testing.T) {
	content := validManifest("model-a")
	content = strings.Replace(content, `"huggingface": "example/model"`, `"modelscope": "example/model"`, 1)
	content = strings.Replace(content, `"defaults": {"num_threads": 4, "provider": "cpu"}`, `"defaults": {}`, 1)
	content = strings.Replace(content, `"runtime_options_schema": {
    "language_hint": {"type": "string", "enum": ["zh", "en"]},
    "stream": {"type": "boolean"}
  }`, `"runtime_options_schema": {}`, 1)
	dir := t.TempDir()
	writeManifest(t, dir, "model.json", content)
	if _, err := manifest.LoadDir(dir); err != nil {
		t.Fatalf("LoadDir() error = %v, want empty objects and ModelScope source to be valid", err)
	}
}

func TestLoadDirRejectsInvalidJSONAndUnknownFields(t *testing.T) {
	tests := map[string]string{
		"bad json":      `{"id":`,
		"unknown field": strings.Replace(validManifest("model-a"), `"name":`, `"unexpected":true,"name":`, 1),
		"trailing json": validManifest("model-a") + `{}`,
	}
	for name, content := range tests {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			filename := writeManifest(t, dir, "model.json", content)
			_, err := manifest.LoadDir(dir)
			if err == nil {
				t.Fatal("LoadDir() error = nil, want parse error")
			}
			if !strings.Contains(err.Error(), filename) {
				t.Errorf("error %q does not identify %q", err, filename)
			}
		})
	}
}

func TestLoadDirRejectsMissingRequiredFields(t *testing.T) {
	tests := map[string]struct {
		old string
		new string
	}{
		"id":             {`"id": "model-a",`, ""},
		"name":           {`"name": "Test model",`, ""},
		"capability":     {`"capability": "asr",`, ""},
		"runtime":        {`"runtime": "onnx",`, ""},
		"implementation": {`"implementation": "sherpa-onnx",`, ""},
		"layout":         {`"layout": "sherpa-onnx-package",`, ""},
		"source": {`"source": {
    "huggingface": "example/model",
    "revision": "0123456789abcdef0123456789abcdef01234567"
  },`, ""},
		"files": {`"files": ["model.onnx", "tokens.txt"],`, ""},
		"file_integrity": {`"file_integrity": {
    "model.onnx": {"size_bytes": 3, "sha256": "` + modelSHA256 + `"},
    "tokens.txt": {"size_bytes": 2, "sha256": "` + tokensSHA256 + `"}
  },`, ""},
		"capabilities": {`"capabilities": {
    "streaming": false,
    "languages": ["zh", "en"],
    "voice_clone": false
  },`, ""},
		"defaults": {`"defaults": {"num_threads": 4, "provider": "cpu"},`, ""},
		"runtime_options_schema": {`"runtime_options_schema": {
    "language_hint": {"type": "string", "enum": ["zh", "en"]},
    "stream": {"type": "boolean"}
  },`, ""},
		"resources": {`"resources": {"disk_mb": 2},`, ""},
		"disk_mb":   {`"resources": {"disk_mb": 2}`, `"resources": {}`},
		"license":   {`"license": "MIT"`, ""},
		"revision": {`,
    "revision": "0123456789abcdef0123456789abcdef01234567"`, ""},
	}
	for name, replacement := range tests {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeManifest(t, dir, "model.json", strings.Replace(validManifest("model-a"), replacement.old, replacement.new, 1))
			if _, err := manifest.LoadDir(dir); err == nil {
				t.Fatal("LoadDir() error = nil, want required-field error")
			}
		})
	}
}

func TestLoadDirRejectsInvalidRequiredValues(t *testing.T) {
	tests := map[string]struct {
		old string
		new string
	}{
		"blank name":           {`"name": "Test model"`, `"name": "  "`},
		"blank implementation": {`"implementation": "sherpa-onnx"`, `"implementation": "  "`},
		"blank layout":         {`"layout": "sherpa-onnx-package"`, `"layout": "  "`},
		"blank license":        {`"license": "MIT"`, `"license": "  "`},
		"blank source":         {`"huggingface": "example/model"`, `"huggingface": "  "`},
		"blank revision":       {`"revision": "0123456789abcdef0123456789abcdef01234567"`, `"revision": "  "`},
		"zero disk":            {`"resources": {"disk_mb": 2}`, `"resources": {"disk_mb": 0}`},
		"negative disk":        {`"resources": {"disk_mb": 2}`, `"resources": {"disk_mb": -1}`},
		"negative ram":         {`"resources": {"disk_mb": 2}`, `"resources": {"disk_mb": 2, "ram_mb": -1}`},
		"null defaults":        {`"defaults": {"num_threads": 4, "provider": "cpu"}`, `"defaults": null`},
		"null option schema": {`"runtime_options_schema": {
    "language_hint": {"type": "string", "enum": ["zh", "en"]},
    "stream": {"type": "boolean"}
  }`, `"runtime_options_schema": null`},
		"missing languages": {`    "languages": ["zh", "en"],
`, ""},
	}
	for name, replacement := range tests {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeManifest(t, dir, "model.json", strings.Replace(validManifest("model-a"), replacement.old, replacement.new, 1))
			if _, err := manifest.LoadDir(dir); err == nil {
				t.Fatal("LoadDir() error = nil, want invalid-value error")
			}
		})
	}
}

func TestLoadDirRejectsInvalidFileIntegrity(t *testing.T) {
	tests := map[string]struct {
		old string
		new string
	}{
		"key mismatch": {`"tokens.txt": {"size_bytes": 2`, `"other.txt": {"size_bytes": 2`},
		"missing entry": {`,
    "tokens.txt": {"size_bytes": 2, "sha256": "` + tokensSHA256 + `"}`, ""},
		"extra entry": {`"file_integrity": {`, `"file_integrity": {
    "extra.onnx": {"size_bytes": 1, "sha256": "` + modelSHA256 + `"},`},
		"zero size":      {`"model.onnx": {"size_bytes": 3`, `"model.onnx": {"size_bytes": 0`},
		"negative size":  {`"model.onnx": {"size_bytes": 3`, `"model.onnx": {"size_bytes": -3`},
		"short digest":   {modelSHA256, "abc"},
		"uppercase hash": {modelSHA256, strings.Repeat("A", 64)},
		"non hex digest": {modelSHA256, strings.Repeat("g", 64)},
	}
	for name, replacement := range tests {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeManifest(t, dir, "model.json", strings.Replace(validManifest("model-a"), replacement.old, replacement.new, 1))
			if _, err := manifest.LoadDir(dir); err == nil {
				t.Fatal("LoadDir() error = nil, want file_integrity error")
			}
		})
	}
}

func TestLoadDirRejectsInvalidEnums(t *testing.T) {
	tests := map[string]struct {
		old string
		new string
	}{
		"capability":  {`"capability": "asr"`, `"capability": "translation"`},
		"runtime":     {`"runtime": "onnx"`, `"runtime": "pytorch"`},
		"option type": {`"type": "string",`, `"type": "tuple",`},
		"enum type":   {`"enum": ["zh", "en"]`, `"enum": [1, 2]`},
	}
	for name, replacement := range tests {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeManifest(t, dir, "model.json", strings.Replace(validManifest("model-a"), replacement.old, replacement.new, 1))
			if _, err := manifest.LoadDir(dir); err == nil {
				t.Fatal("LoadDir() error = nil, want enum error")
			}
		})
	}
}

func TestLoadDirRejectsDuplicateID(t *testing.T) {
	dir := t.TempDir()
	writeManifest(t, dir, "a.json", validManifest("same-id"))
	second := writeManifest(t, dir, "b.json", validManifest("same-id"))
	_, err := manifest.LoadDir(dir)
	if err == nil {
		t.Fatal("LoadDir() error = nil, want duplicate ID error")
	}
	if !strings.Contains(err.Error(), second) || !strings.Contains(err.Error(), "same-id") {
		t.Errorf("error %q does not identify duplicate ID and file", err)
	}
}

func TestLoadDirRejectsUnsafeFilePaths(t *testing.T) {
	paths := []string{
		`"model.onnx", "model.onnx"`,
		`"../model.onnx"`,
		`"nested/../../model.onnx"`,
		`"/tmp/model.onnx"`,
		`""`,
		`"nested\\model.onnx"`,
		`"C:/model.onnx"`,
	}
	for _, files := range paths {
		t.Run(files, func(t *testing.T) {
			dir := t.TempDir()
			content := strings.Replace(validManifest("model-a"), `"model.onnx", "tokens.txt"`, files, 1)
			writeManifest(t, dir, "model.json", content)
			if _, err := manifest.LoadDir(dir); err == nil {
				t.Fatal("LoadDir() error = nil, want unsafe-path error")
			}
		})
	}
}

func TestLoadDirRejectsUnsafeModelID(t *testing.T) {
	for _, id := range []string{"../model", "nested/model", `nested\model`, "."} {
		t.Run(id, func(t *testing.T) {
			dir := t.TempDir()
			writeManifest(t, dir, "model.json", validManifest(id))
			if _, err := manifest.LoadDir(dir); err == nil {
				t.Fatal("LoadDir() error = nil, want unsafe-ID error")
			}
		})
	}
}

func TestLoadDirValidatesTTSVoicesAndClone(t *testing.T) {
	content := strings.Replace(validManifest("tts-model"), `"capability": "asr"`, `"capability": "tts"`, 1)
	content = strings.Replace(content, `"voice_clone": false`, `"voice_clone": false, "voices": [{"id":"default","speaker_id":0}]`, 1)
	dir := t.TempDir()
	writeManifest(t, dir, "model.json", content)
	got, err := manifest.LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(got[0].Capabilities.Voices) != 1 || got[0].Capabilities.Voices[0].SpeakerID != 0 {
		t.Fatalf("voices = %+v", got[0].Capabilities.Voices)
	}
	clone := got[0].Clone()
	clone.Capabilities.Voices[0].ID = "changed"
	if got[0].Capabilities.Voices[0].ID != "default" {
		t.Fatal("Clone did not isolate voices")
	}
}

func TestLoadDirRejectsInvalidTTSVoiceMappings(t *testing.T) {
	base := strings.Replace(validManifest("tts-model"), `"capability": "asr"`, `"capability": "tts"`, 1)
	for name, voices := range map[string]string{
		"missing":           ``,
		"duplicate ID":      `, "voices": [{"id":"default","speaker_id":0},{"id":"default","speaker_id":1}]`,
		"duplicate speaker": `, "voices": [{"id":"a","speaker_id":0},{"id":"b","speaker_id":0}]`,
		"negative speaker":  `, "voices": [{"id":"default","speaker_id":-1}]`,
		"blank ID":          `, "voices": [{"id":" ","speaker_id":0}]`,
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeManifest(t, dir, "model.json", strings.Replace(base, `"voice_clone": false`, `"voice_clone": false`+voices, 1))
			if _, err := manifest.LoadDir(dir); err == nil {
				t.Fatal("LoadDir() succeeded, want voice validation error")
			}
		})
	}
}

func TestLoadDirValidatesGGUFSingleFileLayout(t *testing.T) {
	base := validManifest("gguf-model")
	base = strings.Replace(base, `"capability": "asr"`, `"capability": "llm"`, 1)
	base = strings.Replace(base, `"runtime": "onnx"`, `"runtime": "gguf"`, 1)
	base = strings.Replace(base, `"layout": "sherpa-onnx-package"`, `"layout": "gguf-single-file"`, 1)
	base = strings.Replace(base, `"files": ["model.onnx", "tokens.txt"]`, `"files": ["model.gguf"]`, 1)
	base = strings.ReplaceAll(base, "model.onnx", "model.gguf")
	base = strings.Replace(base, `,
    "tokens.txt": {"size_bytes": 2, "sha256": "`+tokensSHA256+`"}`, "", 1)
	dir := t.TempDir()
	writeManifest(t, dir, "model.json", base)
	if _, err := manifest.LoadDir(dir); err != nil {
		t.Fatalf("LoadDir() rejected one GGUF file: %v", err)
	}
	for name, content := range map[string]string{
		"multiple files":  strings.Replace(base, `"model.gguf"]`, `"model.gguf", "other.gguf"]`, 1),
		"wrong extension": strings.Replace(base, `"model.gguf"`, `"model.bin"`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeManifest(t, dir, "model.json", content)
			if _, err := manifest.LoadDir(dir); err == nil {
				t.Fatal("LoadDir() succeeded, want gguf-single-file layout error")
			}
		})
	}
}

func TestLoadDirValidatesGGUFMultimodalLayout(t *testing.T) {
	base := validManifest("multimodal-model")
	base = strings.Replace(base, `"capability": "asr"`, `"capability": "llm"`, 1)
	base = strings.Replace(base, `"runtime": "onnx"`, `"runtime": "gguf"`, 1)
	base = strings.Replace(base, `"layout": "sherpa-onnx-package"`, `"layout": "gguf-multimodal"`, 1)
	base = strings.Replace(base, `"files": ["model.onnx", "tokens.txt"]`, `"files": ["model.gguf", "mmproj.gguf"]`, 1)
	base = strings.Replace(base, `"model.onnx": {"size_bytes": 3`, `"model.gguf": {"size_bytes": 3`, 1)
	base = strings.Replace(base, `"tokens.txt": {"size_bytes": 2`, `"mmproj.gguf": {"size_bytes": 2`, 1)
	base = strings.Replace(base, `"voice_clone": false`, `"voice_clone": false, "input_modalities": ["text", "image"]`, 1)
	dir := t.TempDir()
	writeManifest(t, dir, "model.json", base)
	got, err := manifest.LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir() rejected multimodal GGUF: %v", err)
	}
	clone := got[0].Clone()
	clone.Capabilities.InputModalities[0] = "changed"
	if got[0].Capabilities.InputModalities[0] != manifest.InputText {
		t.Fatal("Clone did not isolate input modalities")
	}
	for name, content := range map[string]string{
		"one file":         strings.Replace(base, `"model.gguf", "mmproj.gguf"`, `"model.gguf"`, 1),
		"missing modality": strings.Replace(base, `["text", "image"]`, `["text"]`, 1),
		"wrong runtime":    strings.Replace(base, `"runtime": "gguf"`, `"runtime": "onnx"`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeManifest(t, dir, "model.json", content)
			if _, err := manifest.LoadDir(dir); err == nil {
				t.Fatal("LoadDir() succeeded, want gguf-multimodal layout error")
			}
		})
	}
}

func writeManifest(t *testing.T, dir, name, content string) string {
	t.Helper()
	filename := filepath.Join(dir, name)
	if err := os.WriteFile(filename, []byte(content), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	return filename
}

func validManifest(id string) string {
	return fmt.Sprintf(`{
  "id": %q,
  "name": "Test model",
  "capability": "asr",
  "runtime": "onnx",
  "implementation": "sherpa-onnx",
  "layout": "sherpa-onnx-package",
  "source": {
    "huggingface": "example/model",
    "revision": "0123456789abcdef0123456789abcdef01234567"
  },
  "files": ["model.onnx", "tokens.txt"],
  "file_integrity": {
    "model.onnx": {"size_bytes": 3, "sha256": "%s"},
    "tokens.txt": {"size_bytes": 2, "sha256": "%s"}
  },
  "capabilities": {
    "streaming": false,
    "languages": ["zh", "en"],
    "voice_clone": false
  },
  "defaults": {"num_threads": 4, "provider": "cpu"},
  "runtime_options_schema": {
    "language_hint": {"type": "string", "enum": ["zh", "en"]},
    "stream": {"type": "boolean"}
  },
  "resources": {"disk_mb": 2},
  "license": "MIT"
}`, id, modelSHA256, tokensSHA256)
}
