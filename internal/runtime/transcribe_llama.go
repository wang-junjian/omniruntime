package runtime

import (
	"context"
	"time"

	"github.com/wang-junjian/omniruntime/internal/artifact"
	"github.com/wang-junjian/omniruntime/internal/llama"
	"github.com/wang-junjian/omniruntime/internal/manifest"
	"github.com/wang-junjian/omniruntime/internal/task"
	"github.com/wang-junjian/omniruntime/internal/wav"
	"github.com/wang-junjian/omniruntime/internal/worker"
)

func (m *Manager) runLlamaInference(ctx context.Context, lease *executionLease, instance *Instance, queueMS int64, request worker.InferRequest) (inferenceCompletion, error) {
	cleanup := func() { m.removeArtifact(request.RequestID) }
	releaseAfterSlots := false
	defer func() {
		if releaseAfterSlots {
			go m.releaseLlamaLeaseAfterSlots(instance, lease, cleanup)
			return
		}
		lease.release(cleanup)
	}()
	if request.Capability != manifest.CapabilityASR || len(request.Input.Artifacts) != 1 || instance.backend.llama == nil {
		return inferenceCompletion{}, &task.Error{Code: "capability_unsupported", Message: "直接 llama 后端只支持 ASR 转写", ModelID: instance.ModelID}
	}
	input := request.Input.Artifacts[0]
	file, err := m.artifacts.Open(artifact.Ref{
		RequestID: request.RequestID, Path: input.Path, SizeBytes: input.SizeBytes, SHA256: input.SHA256,
	})
	if err != nil {
		return inferenceCompletion{}, mapArtifactError(err, instance.ModelID)
	}
	defer file.Close()
	info, err := wav.InspectPCM16(file)
	if err != nil || info.SampleRate != 16000 {
		return inferenceCompletion{}, &task.Error{Code: "unsupported_audio_format", Message: "音频必须是 16 kHz、单声道、16-bit PCM WAV", ModelID: instance.ModelID}
	}
	if _, err := file.Seek(0, 0); err != nil {
		return inferenceCompletion{}, &task.Error{Code: "internal_error", Message: "读取音频 artifact 失败", ModelID: instance.ModelID}
	}

	requestCtx, cancel := context.WithTimeout(ctx, m.config.InferTimeout)
	defer cancel()
	started := time.Now()
	language := request.StandardOptions.Language
	if language == "" {
		language = instance.Options.LanguageHint
	}
	output, err := instance.backend.llama.Transcribe(requestCtx, llama.TranscriptionRequest{
		Model: instance.ID, Language: language, File: file,
	})
	if err != nil {
		releaseAfterSlots = true
		return inferenceCompletion{}, m.llamaRequestError(instance, requestCtx, err)
	}
	if err := m.waitLlamaSlotIdle(requestCtx, instance); err != nil {
		releaseAfterSlots = true
		return inferenceCompletion{}, m.llamaRequestError(instance, requestCtx, err)
	}
	inferenceMS := time.Since(started).Milliseconds()
	return inferenceCompletion{
		result: worker.InferenceResult{
			Output: worker.InferenceOutput{
				Text: output.Text, Language: output.Language,
				Usage: worker.InferenceUsage{InputAudioMS: info.DurationMS},
			},
			Metrics: worker.InferenceMetrics{InferenceMS: inferenceMS},
		},
		instance: instance, queueMS: queueMS,
	}, nil
}
