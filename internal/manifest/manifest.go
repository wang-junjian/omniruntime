// Package manifest parses and validates model manifests at the trust boundary.
package manifest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Capability identifies the model's primary AI capability.
type Capability string

const (
	CapabilityASR         Capability = "asr"
	CapabilityTTS         Capability = "tts"
	CapabilityLLM         Capability = "llm"
	CapabilityVAD         Capability = "vad"
	CapabilityDiarization Capability = "diarization"
	CapabilityPunctuation Capability = "punctuation"
	CapabilityEnhancement Capability = "enhancement"
	CapabilitySeparation  Capability = "separation"
)

// Runtime identifies the model file runtime, not its implementation language.
type Runtime string

const (
	RuntimeONNX Runtime = "onnx"
	RuntimeGGUF Runtime = "gguf"
	RuntimeMLX  Runtime = "mlx"
)

const (
	LayoutGGUFSingleFile = "gguf-single-file"
	LayoutGGUFMultimodal = "gguf-multimodal"
	LayoutGGUFASR        = "gguf-asr-mmproj"
	InputText            = "text"
	InputImage           = "image"
)

// OptionType is the supported runtime option JSON type.
type OptionType string

const (
	OptionString  OptionType = "string"
	OptionNumber  OptionType = "number"
	OptionInteger OptionType = "integer"
	OptionBoolean OptionType = "boolean"
	OptionObject  OptionType = "object"
	OptionArray   OptionType = "array"
)

// Source identifies the upstream model repository and its pinned revision.
type Source struct {
	HuggingFace string `json:"huggingface,omitempty"`
	ModelScope  string `json:"modelscope,omitempty"`
	Revision    string `json:"revision"`
}

// FileIntegrity is the expected size and SHA-256 digest of one declared file.
type FileIntegrity struct {
	SizeBytes int64  `json:"size_bytes"`
	SHA256    string `json:"sha256"`
}

// Voice maps a public voice ID to the engine's speaker ID.
type Voice struct {
	ID        string `json:"id"`
	SpeakerID int32  `json:"speaker_id"`
}

// Capabilities describes details that are true for the selected implementation.
type Capabilities struct {
	Streaming       bool     `json:"streaming"`
	Languages       []string `json:"languages"`
	VoiceClone      bool     `json:"voice_clone"`
	InputModalities []string `json:"input_modalities,omitempty"`
	Voices          []Voice  `json:"voices,omitempty"`
}

// SupportsInput reports whether the selected implementation accepts a modality.
func (c Capabilities) SupportsInput(modality string) bool {
	return slices.Contains(c.InputModalities, modality)
}

// Resources contains verified resource requirements. RAMMB zero means unspecified.
type Resources struct {
	DiskMB int64 `json:"disk_mb"`
	RAMMB  int64 `json:"ram_mb,omitempty"`
}

// RuntimeOptionSchema describes one model-specific runtime option.
type RuntimeOptionSchema struct {
	Type OptionType        `json:"type"`
	Enum []json.RawMessage `json:"enum,omitempty"`
}

// Manifest is the on-disk contract for one model.
type Manifest struct {
	ID                   string                         `json:"id"`
	Name                 string                         `json:"name"`
	Capability           Capability                     `json:"capability"`
	Runtime              Runtime                        `json:"runtime"`
	Implementation       string                         `json:"implementation"`
	Layout               string                         `json:"layout"`
	Source               Source                         `json:"source"`
	Files                []string                       `json:"files"`
	FileIntegrity        map[string]FileIntegrity       `json:"file_integrity"`
	Capabilities         Capabilities                   `json:"capabilities"`
	Defaults             map[string]json.RawMessage     `json:"defaults"`
	RuntimeOptionsSchema map[string]RuntimeOptionSchema `json:"runtime_options_schema"`
	Resources            Resources                      `json:"resources"`
	License              string                         `json:"license"`
}

var (
	modelIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	sha256Pattern  = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// LoadDir strictly loads every .json file in dir. Any error aborts the load.
func LoadDir(dir string) ([]Manifest, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read manifest directory %s: %w", dir, err)
	}

	manifests := make([]Manifest, 0)
	origins := make(map[string]string)
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		filename := filepath.Join(dir, entry.Name())
		info, err := entry.Info()
		if err != nil {
			return nil, fmt.Errorf("%s: inspect manifest: %w", filename, err)
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("%s: manifest is not a regular file", filename)
		}

		m, err := loadFile(filename)
		if err != nil {
			return nil, err
		}
		if previous, exists := origins[m.ID]; exists {
			return nil, fmt.Errorf("%s: duplicate model id %q, already declared in %s", filename, m.ID, previous)
		}
		origins[m.ID] = filename
		manifests = append(manifests, m)
	}
	return manifests, nil
}

func loadFile(filename string) (Manifest, error) {
	data, err := os.ReadFile(filename)
	if err != nil {
		return Manifest{}, fmt.Errorf("%s: %w", filename, err)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var m Manifest
	if err := decoder.Decode(&m); err != nil {
		return Manifest{}, fmt.Errorf("%s: invalid manifest JSON: %w", filename, err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err == nil {
			err = errors.New("multiple JSON values")
		}
		return Manifest{}, fmt.Errorf("%s: invalid trailing JSON: %w", filename, err)
	}
	if err := m.validate(); err != nil {
		return Manifest{}, fmt.Errorf("%s: %w", filename, err)
	}
	return m, nil
}

func (m Manifest) validate() error {
	if m.ID == "" {
		return errors.New("id is required")
	}
	if !modelIDPattern.MatchString(m.ID) || m.ID == "." || m.ID == ".." {
		return fmt.Errorf("id %q must be one safe path segment containing only letters, digits, dots, underscores, and hyphens", m.ID)
	}
	if strings.TrimSpace(m.Name) == "" {
		return errors.New("name is required")
	}
	if m.Capability == "" {
		return errors.New("capability is required")
	}
	if !slices.Contains([]Capability{CapabilityASR, CapabilityTTS, CapabilityLLM, CapabilityVAD, CapabilityDiarization, CapabilityPunctuation, CapabilityEnhancement, CapabilitySeparation}, m.Capability) {
		return fmt.Errorf("unsupported capability %q", m.Capability)
	}
	if m.Runtime == "" {
		return errors.New("runtime is required")
	}
	if !slices.Contains([]Runtime{RuntimeONNX, RuntimeGGUF, RuntimeMLX}, m.Runtime) {
		return fmt.Errorf("unsupported runtime %q", m.Runtime)
	}
	if strings.TrimSpace(m.Implementation) == "" {
		return errors.New("implementation is required")
	}
	if strings.TrimSpace(m.Layout) == "" {
		return errors.New("layout is required")
	}
	if strings.TrimSpace(m.Source.HuggingFace) == "" && strings.TrimSpace(m.Source.ModelScope) == "" {
		return errors.New("source requires a non-empty huggingface or modelscope repository")
	}
	if strings.TrimSpace(m.Source.Revision) == "" {
		return errors.New("source.revision is required")
	}
	if len(m.Files) == 0 {
		return errors.New("files is required and must not be empty")
	}
	if m.Layout == LayoutGGUFSingleFile && (len(m.Files) != 1 || path.Ext(m.Files[0]) != ".gguf") {
		return errors.New("gguf-single-file layout requires exactly one .gguf file")
	}
	if m.Layout == LayoutGGUFASR {
		if m.Capability != CapabilityASR || m.Runtime != RuntimeGGUF || len(m.Files) != 2 || path.Ext(m.Files[0]) != ".gguf" || path.Ext(m.Files[1]) != ".gguf" {
			return errors.New("gguf-asr-mmproj layout requires an ASR GGUF model and one mmproj .gguf file")
		}
	}
	if m.Layout == LayoutGGUFMultimodal {
		if m.Capability != CapabilityLLM || m.Runtime != RuntimeGGUF || len(m.Files) != 2 || path.Ext(m.Files[0]) != ".gguf" || path.Ext(m.Files[1]) != ".gguf" {
			return errors.New("gguf-multimodal layout requires an LLM GGUF model and one mmproj .gguf file")
		}
		if !m.Capabilities.SupportsInput(InputText) || !m.Capabilities.SupportsInput(InputImage) {
			return errors.New("gguf-multimodal capabilities.input_modalities must contain text and image")
		}
	}
	seenFiles := make(map[string]struct{}, len(m.Files))
	for _, file := range m.Files {
		if err := validateFilePath(file); err != nil {
			return err
		}
		if _, exists := seenFiles[file]; exists {
			return fmt.Errorf("duplicate file path %q", file)
		}
		seenFiles[file] = struct{}{}
	}
	if m.FileIntegrity == nil {
		return errors.New("file_integrity is required")
	}
	if len(m.FileIntegrity) != len(m.Files) {
		return errors.New("file_integrity keys must exactly match files")
	}
	for _, file := range m.Files {
		integrity, exists := m.FileIntegrity[file]
		if !exists {
			return fmt.Errorf("file_integrity is missing declared file %q; keys must exactly match files", file)
		}
		if integrity.SizeBytes <= 0 {
			return fmt.Errorf("file_integrity[%q].size_bytes must be greater than zero", file)
		}
		if !sha256Pattern.MatchString(integrity.SHA256) {
			return fmt.Errorf("file_integrity[%q].sha256 must be 64 lowercase hexadecimal characters", file)
		}
	}
	if m.Capabilities.Languages == nil {
		return errors.New("capabilities and capabilities.languages are required")
	}
	seenLanguages := make(map[string]struct{}, len(m.Capabilities.Languages))
	for _, language := range m.Capabilities.Languages {
		if language == "" {
			return errors.New("capabilities.languages must not contain an empty value")
		}
		if _, exists := seenLanguages[language]; exists {
			return fmt.Errorf("duplicate language %q", language)
		}
		seenLanguages[language] = struct{}{}
	}
	seenModalities := make(map[string]struct{}, len(m.Capabilities.InputModalities))
	for _, modality := range m.Capabilities.InputModalities {
		if modality != InputText && modality != InputImage {
			return fmt.Errorf("unsupported input modality %q", modality)
		}
		if _, exists := seenModalities[modality]; exists {
			return fmt.Errorf("duplicate input modality %q", modality)
		}
		seenModalities[modality] = struct{}{}
	}
	if m.Layout != LayoutGGUFMultimodal && len(m.Capabilities.InputModalities) != 0 {
		return errors.New("capabilities.input_modalities is only valid for gguf-multimodal")
	}
	if m.Capability == CapabilityTTS && len(m.Capabilities.Voices) == 0 {
		return errors.New("TTS capabilities.voices must declare at least one voice")
	}
	if m.Capability != CapabilityTTS && len(m.Capabilities.Voices) != 0 {
		return errors.New("capabilities.voices is only valid for TTS")
	}
	seenVoiceIDs := make(map[string]struct{}, len(m.Capabilities.Voices))
	seenSpeakerIDs := make(map[int32]struct{}, len(m.Capabilities.Voices))
	for _, voice := range m.Capabilities.Voices {
		if strings.TrimSpace(voice.ID) == "" || voice.ID != strings.TrimSpace(voice.ID) {
			return errors.New("capabilities.voices IDs must be non-empty and unpadded")
		}
		if voice.SpeakerID < 0 {
			return fmt.Errorf("voice %q has a negative speaker_id", voice.ID)
		}
		if _, exists := seenVoiceIDs[voice.ID]; exists {
			return fmt.Errorf("duplicate voice ID %q", voice.ID)
		}
		if _, exists := seenSpeakerIDs[voice.SpeakerID]; exists {
			return fmt.Errorf("duplicate speaker_id %d", voice.SpeakerID)
		}
		seenVoiceIDs[voice.ID] = struct{}{}
		seenSpeakerIDs[voice.SpeakerID] = struct{}{}
	}
	if m.Defaults == nil {
		return errors.New("defaults is required and must be an object")
	}
	if m.RuntimeOptionsSchema == nil {
		return errors.New("runtime_options_schema is required and must be an object")
	}
	if m.Resources.DiskMB <= 0 {
		return errors.New("resources.disk_mb is required and must be greater than zero")
	}
	if m.Resources.RAMMB < 0 {
		return errors.New("resources.ram_mb must not be negative")
	}
	for name, schema := range m.RuntimeOptionsSchema {
		if name == "" {
			return errors.New("runtime_options_schema contains an empty option name")
		}
		if !slices.Contains([]OptionType{OptionString, OptionNumber, OptionInteger, OptionBoolean, OptionObject, OptionArray}, schema.Type) {
			return fmt.Errorf("runtime option %q has unsupported type %q", name, schema.Type)
		}
		for _, value := range schema.Enum {
			if !jsonValueHasType(value, schema.Type) {
				return fmt.Errorf("runtime option %q has enum value %s that does not match type %q", name, value, schema.Type)
			}
		}
	}
	if strings.TrimSpace(m.License) == "" {
		return errors.New("license is required")
	}
	return nil
}

func validateFilePath(file string) error {
	if file == "" {
		return errors.New("file path must not be empty")
	}
	if strings.ContainsRune(file, '\x00') || strings.Contains(file, `\`) {
		return fmt.Errorf("unsafe file path %q", file)
	}
	if path.IsAbs(file) || filepath.IsAbs(file) || hasWindowsVolume(file) {
		return fmt.Errorf("file path %q must be relative", file)
	}
	if path.Clean(file) != file || file == "." || file == ".." {
		return fmt.Errorf("file path %q is not a clean relative path", file)
	}
	for _, segment := range strings.Split(file, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return fmt.Errorf("file path %q contains an unsafe segment", file)
		}
	}
	return nil
}

func hasWindowsVolume(file string) bool {
	return len(file) >= 2 && ((file[0] >= 'a' && file[0] <= 'z') || (file[0] >= 'A' && file[0] <= 'Z')) && file[1] == ':'
}

func jsonValueHasType(raw json.RawMessage, optionType OptionType) bool {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return false
	}
	switch optionType {
	case OptionString:
		_, ok := value.(string)
		return ok
	case OptionNumber:
		_, ok := value.(json.Number)
		return ok
	case OptionInteger:
		number, ok := value.(json.Number)
		if !ok {
			return false
		}
		_, err := number.Int64()
		return err == nil
	case OptionBoolean:
		_, ok := value.(bool)
		return ok
	case OptionObject:
		_, ok := value.(map[string]any)
		return ok
	case OptionArray:
		_, ok := value.([]any)
		return ok
	default:
		return false
	}
}

// Clone returns a deep copy so callers cannot mutate the registry's manifests.
func (m Manifest) Clone() Manifest {
	clone := m
	clone.Files = slices.Clone(m.Files)
	clone.FileIntegrity = make(map[string]FileIntegrity, len(m.FileIntegrity))
	for file, integrity := range m.FileIntegrity {
		clone.FileIntegrity[file] = integrity
	}
	clone.Capabilities.Languages = slices.Clone(m.Capabilities.Languages)
	if clone.Capabilities.Languages == nil {
		clone.Capabilities.Languages = []string{}
	}
	clone.Capabilities.InputModalities = slices.Clone(m.Capabilities.InputModalities)
	clone.Capabilities.Voices = slices.Clone(m.Capabilities.Voices)
	clone.Defaults = cloneRawMap(m.Defaults)
	if clone.Defaults == nil {
		clone.Defaults = map[string]json.RawMessage{}
	}
	if m.RuntimeOptionsSchema != nil {
		clone.RuntimeOptionsSchema = make(map[string]RuntimeOptionSchema, len(m.RuntimeOptionsSchema))
		for name, schema := range m.RuntimeOptionsSchema {
			schema.Enum = slices.Clone(schema.Enum)
			for i, value := range schema.Enum {
				schema.Enum[i] = bytes.Clone(value)
			}
			clone.RuntimeOptionsSchema[name] = schema
		}
	} else {
		clone.RuntimeOptionsSchema = map[string]RuntimeOptionSchema{}
	}
	return clone
}

func cloneRawMap(source map[string]json.RawMessage) map[string]json.RawMessage {
	if source == nil {
		return nil
	}
	clone := make(map[string]json.RawMessage, len(source))
	for key, value := range source {
		clone[key] = bytes.Clone(value)
	}
	return clone
}
