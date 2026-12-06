package download

import (
	"encoding/json"
	"fmt"
	"path"
	"strings"

	"github.com/wang-junjian/omniruntime/internal/manifest"
)

var (
	onnxSenseVoiceFiles = []string{"model.int8.onnx", "tokens.txt"}
	onnxKokoroFiles     = []string{"model.int8.onnx", "voices.bin", "tokens.txt", "lexicon-us-en.txt", "lexicon-zh.txt"}
	mlxVoxCPM2Files     = []string{"config.json", "model.safetensors", "special_tokens_map.json", "tokenizer.json", "tokenizer_config.json"}
)

func buildImportedManifest(metadata repositoryMetadata, requestedFile string) (manifest.Manifest, error) {
	if requestedFile != "" {
		switch strings.ToLower(path.Ext(requestedFile)) {
		case ".gguf":
			return buildGGUFImportedManifest(metadata, requestedFile)
		case ".onnx":
			return buildONNXImportedManifest(metadata, requestedFile)
		case ".safetensors":
			return buildMLXImportedManifest(metadata, requestedFile)
		default:
			return manifest.Manifest{}, unsupportedRepository("指定文件不受支持，请使用 GGUF、ONNX 或 MLX VoxCPM2 的模型文件地址")
		}
	}
	switch {
	case hasRemoteExtension(metadata.files, ".gguf"):
		return buildGGUFImportedManifest(metadata, "")
	case hasRemoteExtension(metadata.files, ".onnx"):
		return buildONNXImportedManifest(metadata, "")
	case hasRemoteExtension(metadata.files, ".safetensors"):
		return buildMLXImportedManifest(metadata, "")
	default:
		return manifest.Manifest{}, unsupportedRepository("暂不支持该仓库：当前可自动导入 GGUF LLM、SenseVoice/Kokoro ONNX 和 VoxCPM2 MLX 模型")
	}
}

func buildONNXImportedManifest(metadata repositoryMetadata, requestedFile string) (manifest.Manifest, error) {
	if requestedFile != "" && requestedFile != "model.int8.onnx" {
		return manifest.Manifest{}, unsupportedRepository("当前 ONNX 后端要求根目录 model.int8.onnx，请使用仓库首页或该文件的地址")
	}
	files := remoteFilesByPath(metadata.files)
	provider := ""
	var required []string
	spec := importedPackage{
		runtime: manifest.RuntimeONNX, implementation: "sherpa-onnx", layout: "sherpa-onnx-package",
		defaults:       map[string]json.RawMessage{"num_threads": json.RawMessage(`4`), "provider": json.RawMessage(`"cpu"`)},
		runtimeOptions: map[string]manifest.RuntimeOptionSchema{},
	}
	switch {
	case metadataMentions(metadata, "kokoro") || hasAllRemoteFiles(files, onnxKokoroFiles):
		provider = "Kokoro ONNX TTS"
		required = onnxKokoroFiles
		spec.capability = manifest.CapabilityTTS
		spec.languages = []string{"zh", "en"}
		spec.voices = []manifest.Voice{{ID: "default", SpeakerID: 0}}
	case metadataMentions(metadata, "sensevoice"):
		provider = "SenseVoice ONNX ASR"
		required = onnxSenseVoiceFiles
		spec.capability = manifest.CapabilityASR
		spec.languages = []string{"zh", "en", "ja", "ko", "yue"}
		spec.runtimeOptions["language_hint"] = manifest.RuntimeOptionSchema{Type: manifest.OptionString, Enum: rawJSONStrings("zh", "en", "ja", "ko", "yue", "auto")}
	default:
		return manifest.Manifest{}, unsupportedRepository("发现 ONNX 文件，但当前 ONNX 推理后端仅支持 SenseVoice ASR 和 Kokoro TTS 的 sherpa-onnx 根目录布局")
	}
	if missing := missingRemoteFiles(files, required); len(missing) > 0 {
		return manifest.Manifest{}, unsupportedRepository(fmt.Sprintf("识别为 %s，但缺少当前后端所需根目录文件：%s", provider, strings.Join(missing, "、")))
	}
	spec.files = required
	return buildPackageImportedManifest(metadata, spec)
}

func buildMLXImportedManifest(metadata repositoryMetadata, requestedFile string) (manifest.Manifest, error) {
	if requestedFile != "" && requestedFile != "model.safetensors" {
		return manifest.Manifest{}, unsupportedRepository("当前 MLX 后端要求根目录单文件 model.safetensors，暂不支持分片权重")
	}
	isMLX := hasMetadataTag(metadata.tags, "mlx", "mlx-audio") || strings.Contains(strings.ToLower(metadata.repository), "mlx")
	if !isMLX || !metadataMentions(metadata, "voxcpm2") {
		return manifest.Manifest{}, unsupportedRepository("发现 Safetensors 权重，但当前 MLX 推理后端仅支持 VoxCPM2 TTS；其他 MLX 或 Safetensors 模型暂不能自动导入")
	}
	files := remoteFilesByPath(metadata.files)
	if missing := missingRemoteFiles(files, mlxVoxCPM2Files); len(missing) > 0 {
		return manifest.Manifest{}, unsupportedRepository("识别为 VoxCPM2 MLX TTS，但缺少当前后端所需根目录文件：" + strings.Join(missing, "、"))
	}
	return buildPackageImportedManifest(metadata, importedPackage{
		capability: manifest.CapabilityTTS, runtime: manifest.RuntimeMLX, implementation: "python", layout: "mlx-voxcpm2",
		files: mlxVoxCPM2Files, languages: []string{"en", "zh", "id", "ja", "ko", "multilingual"},
		voices:         []manifest.Voice{{ID: "default", SpeakerID: 0}},
		defaults:       map[string]json.RawMessage{"num_threads": json.RawMessage(`1`), "provider": json.RawMessage(`"metal"`)},
		runtimeOptions: map[string]manifest.RuntimeOptionSchema{},
	})
}

type importedPackage struct {
	capability     manifest.Capability
	runtime        manifest.Runtime
	implementation string
	layout         string
	files          []string
	languages      []string
	voices         []manifest.Voice
	defaults       map[string]json.RawMessage
	runtimeOptions map[string]manifest.RuntimeOptionSchema
}

func buildPackageImportedManifest(metadata repositoryMetadata, spec importedPackage) (manifest.Manifest, error) {
	if metadata.revision == "" {
		return manifest.Manifest{}, unsupportedRepository("仓库没有返回可固定的 revision")
	}
	item := manifest.Manifest{
		ID: importedPackageModelID(metadata.name, spec.runtime), Name: importedPackageModelName(metadata.name, spec.runtime),
		Capability: spec.capability, Runtime: spec.runtime, Implementation: spec.implementation, Layout: spec.layout,
		Source: manifest.Source{Revision: metadata.revision}, Files: make([]string, 0, len(spec.files)),
		FileIntegrity: make(map[string]manifest.FileIntegrity, len(spec.files)),
		Capabilities:  manifest.Capabilities{Streaming: false, Languages: spec.languages, VoiceClone: false, Voices: spec.voices},
		Defaults:      spec.defaults, RuntimeOptionsSchema: spec.runtimeOptions, License: displayLicense(metadata.license),
	}
	if metadata.provider == "huggingface" {
		item.Source.HuggingFace = metadata.repository
	} else {
		item.Source.ModelScope = metadata.repository
	}
	files := remoteFilesByPath(metadata.files)
	var totalBytes int64
	for _, name := range spec.files {
		file := files[name]
		if file.Size <= 0 || !remoteSHA256Pattern.MatchString(file.SHA256) {
			return manifest.Manifest{}, unsupportedRepository(fmt.Sprintf("文件 %s 缺少准确的字节数或 SHA-256，无法安全自动导入", name))
		}
		item.Files = append(item.Files, name)
		item.FileIntegrity[name] = manifest.FileIntegrity{SizeBytes: file.Size, SHA256: strings.ToLower(file.SHA256)}
		totalBytes += file.Size
	}
	item.Resources.DiskMB = (totalBytes + 1024*1024 - 1) / (1024 * 1024)
	return item, nil
}

func importedPackageModelID(repositoryName string, runtime manifest.Runtime) string {
	base := strings.ToLower(repositoryName)
	base = strings.ReplaceAll(base, "_", "-")
	base = modelIDSafePattern.ReplaceAllString(base, "-")
	base = strings.Trim(base, "-.")
	base = strings.TrimSuffix(base, "-"+string(runtime))
	if base == "" {
		base = "imported-model"
	}
	return base + "-" + string(runtime)
}

func importedPackageModelName(repositoryName string, runtime manifest.Runtime) string {
	name := strings.TrimSpace(repositoryName)
	label := strings.ToUpper(string(runtime))
	if !strings.HasSuffix(strings.ToLower(name), " "+strings.ToLower(label)) {
		name += " " + label
	}
	return name
}

func remoteFilesByPath(files []remoteFile) map[string]remoteFile {
	result := make(map[string]remoteFile, len(files))
	for _, file := range files {
		result[file.Path] = file
	}
	return result
}

func hasRemoteExtension(files []remoteFile, extension string) bool {
	for _, file := range files {
		if strings.EqualFold(path.Ext(file.Path), extension) {
			return true
		}
	}
	return false
}

func hasAllRemoteFiles(files map[string]remoteFile, required []string) bool {
	return len(missingRemoteFiles(files, required)) == 0
}

func missingRemoteFiles(files map[string]remoteFile, required []string) []string {
	missing := make([]string, 0)
	for _, name := range required {
		if _, found := files[name]; !found {
			missing = append(missing, name)
		}
	}
	return missing
}

func metadataMentions(metadata repositoryMetadata, keyword string) bool {
	parts := append([]string{metadata.repository, metadata.name, metadata.pipeline}, metadata.tags...)
	normalized := strings.ToLower(strings.Join(parts, " "))
	compact := strings.NewReplacer("-", "", "_", "", ".", "", "/", "", " ", "").Replace(normalized)
	return strings.Contains(compact, strings.ToLower(keyword))
}

func rawJSONStrings(values ...string) []json.RawMessage {
	result := make([]json.RawMessage, 0, len(values))
	for _, value := range values {
		encoded, _ := json.Marshal(value)
		result = append(result, encoded)
	}
	return result
}
