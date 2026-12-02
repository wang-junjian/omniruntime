// Package worker defines the v1 HTTP protocol shared by the main service and workers.
package worker

import (
	"encoding/json"

	"github.com/wang-junjian/omniruntime/internal/manifest"
)

// ProtocolVersion is the supported wire protocol major version.
const ProtocolVersion = "1.0"

// ArtifactRoot identifies one authorized filesystem root.
type ArtifactRoot string

const (
	ArtifactModel  ArtifactRoot = "model"
	ArtifactInput  ArtifactRoot = "input"
	ArtifactOutput ArtifactRoot = "output"
)

// ArtifactRef is the only binary reference allowed in worker JSON.
type ArtifactRef struct {
	Root      ArtifactRoot `json:"root"`
	Path      string       `json:"path"`
	MIMEType  string       `json:"mime_type"`
	SizeBytes int64        `json:"size_bytes"`
	SHA256    string       `json:"sha256,omitempty"`
}

// Envelope correlates every state-changing worker operation.
type Envelope struct {
	ProtocolVersion string `json:"protocol_version"`
	RequestID       string `json:"request_id"`
	InstanceID      string `json:"model_instance_id"`
	IdempotencyKey  string `json:"idempotency_key"`
}

// Health reports process readiness and implementation facts.
type Health struct {
	ProtocolVersion string       `json:"protocol_version"`
	Status          string       `json:"status"`
	Capabilities    []string     `json:"capabilities"`
	Runtimes        []string     `json:"runtimes"`
	Implementations []string     `json:"implementations"`
	WorkerVersion   string       `json:"worker_version"`
	ActiveRequests  int          `json:"active_requests"`
	QueueDepth      int          `json:"queue_depth"`
	MaxConcurrency  int          `json:"max_concurrency"`
	QueueCapacity   int          `json:"queue_capacity"`
	Limits          HealthLimits `json:"limits"`
}

// HealthLimits mirrors the worker protocol limits object.
type HealthLimits struct {
	MaxTextFrameBytes     int64 `json:"max_text_frame_bytes"`
	MaxBinaryFrameBytes   int64 `json:"max_binary_frame_bytes"`
	MaxArtifactBytes      int64 `json:"max_artifact_bytes"`
	MaxInitialCreditBytes int64 `json:"max_initial_credit_bytes"`
}

// LoadOptions is the stage 3 recognizer construction subset.
type LoadOptions struct {
	LanguageHint string `json:"language_hint"`
}

// Resources contains validated recognizer and queue limits.
type Resources struct {
	NumThreads     int    `json:"num_threads"`
	Provider       string `json:"provider"`
	MaxConcurrency int    `json:"max_concurrency"`
	QueueCapacity  int    `json:"queue_capacity"`
}

// LoadRequest asks a worker to construct its recognizer once.
type LoadRequest struct {
	Envelope
	Manifest  manifest.Manifest `json:"manifest"`
	Model     ArtifactRef       `json:"model"`
	Resources Resources         `json:"resources"`
	Options   LoadOptions       `json:"runtime_options"`
}

// LoadResult reports the actual instance limits and engine configuration.
type LoadResult struct {
	InstanceID     string      `json:"model_instance_id"`
	Capabilities   []string    `json:"capabilities"`
	WorkerVersion  string      `json:"worker_version"`
	MaxConcurrency int         `json:"max_concurrency"`
	QueueCapacity  int         `json:"queue_capacity"`
	Options        LoadOptions `json:"runtime_options"`
	SampleRate     int         `json:"sample_rate,omitempty"`
	NumSpeakers    int         `json:"num_speakers,omitempty"`
}

// UnloadRequest marks the worker draining before the main service terminates the process.
type UnloadRequest struct {
	Envelope
	WaitForRequests bool `json:"wait_for_requests"`
}

// UnloadResult reports cancellations performed by the worker.
type UnloadResult struct {
	CancelledRequestIDs []string `json:"cancelled_request_ids"`
}

// CancelRequest targets one queued or running inference.
type CancelRequest struct {
	Envelope
	TargetRequestID string `json:"target_request_id"`
}

// CancelResult reports whether the target was active when cancellation arrived.
type CancelResult struct {
	State string `json:"state"`
}

// StandardOptions contains only OpenAI fields supported by the selected instance.
type StandardOptions struct {
	ResponseFormat string   `json:"response_format,omitempty"`
	Language       string   `json:"language,omitempty"`
	Voice          string   `json:"voice,omitempty"`
	Speed          *float64 `json:"speed,omitempty"`
}

// Deadlines bounds queueing and execution independently.
type Deadlines struct {
	QueueTimeoutMS     int64 `json:"queue_timeout_ms"`
	InferenceTimeoutMS int64 `json:"inference_timeout_ms"`
}

// InferenceInput carries text or file references, never JSON base64 audio.
type InferenceInput struct {
	Text      string        `json:"text,omitempty"`
	Artifacts []ArtifactRef `json:"artifacts,omitempty"`
}

// InferRequest is the non-streaming ASR request.
type InferRequest struct {
	Envelope
	Capability      manifest.Capability `json:"capability"`
	Input           InferenceInput      `json:"input"`
	StandardOptions StandardOptions     `json:"standard_options"`
	RuntimeOptions  json.RawMessage     `json:"runtime_options"`
	Deadlines       Deadlines           `json:"deadlines"`
}

// InferenceUsage distinguishes audio duration from processing time.
type InferenceUsage struct {
	InputAudioMS  int64 `json:"input_audio_ms"`
	OutputAudioMS int64 `json:"output_audio_ms,omitempty"`
}

// InferenceOutput contains actual model output and measured audio usage.
type InferenceOutput struct {
	Text      string         `json:"text"`
	Language  string         `json:"language,omitempty"`
	Artifacts []ArtifactRef  `json:"artifacts,omitempty"`
	Usage     InferenceUsage `json:"usage"`
}

// InferenceMetrics carries worker timings. The stage 3 worker queue is empty, so QueueMS is zero.
type InferenceMetrics struct {
	QueueMS     int64 `json:"queue_ms"`
	InferenceMS int64 `json:"inference_ms"`
}

// InferenceResult is returned only after native decoding has completed.
type InferenceResult struct {
	Output  InferenceOutput  `json:"output"`
	Metrics InferenceMetrics `json:"metrics"`
}

// ErrorBody is the worker protocol error object.
type ErrorBody struct {
	Code          string `json:"code"`
	Message       string `json:"message"`
	Retryable     bool   `json:"retryable,omitempty"`
	RetryAfterMS  int64  `json:"retry_after_ms,omitempty"`
	DiagnosticRef string `json:"diagnostic_ref,omitempty"`
}

// Response is the common worker response envelope.
type Response struct {
	ProtocolVersion string          `json:"protocol_version"`
	RequestID       string          `json:"request_id"`
	InstanceID      string          `json:"model_instance_id,omitempty"`
	Result          json.RawMessage `json:"result,omitempty"`
	Error           *ErrorBody      `json:"error,omitempty"`
}
