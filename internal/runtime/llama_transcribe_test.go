package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/wang-junjian/omniruntime/internal/manifest"
	"github.com/wang-junjian/omniruntime/internal/worker"
)

func TestLlamaASRLoadAndTranscribe(t *testing.T) {
	fixture := loadLlamaASRFixture(t, Config{}, worker.LoadOptions{LanguageHint: "zh"})

	request := newTranscriptionRequest(t, fixture.manager.artifacts)
	result, err := fixture.manager.Transcribe(context.Background(), fixture.manifest.ID, request)
	if err != nil {
		t.Fatal(err)
	}
	if result.Output.Text != "FIXTURE 转写" || result.Output.Language != "zh" || result.Output.Usage.InputAudioMS != 1 {
		t.Fatalf("transcription result = %+v", result.Output)
	}
	if result.InstanceID == "" || result.Implementation != "fixture-only" {
		t.Fatalf("transcription metadata = %+v", result)
	}
	assertArtifactMissing(t, fixture.manager.artifacts.Root(), request.Input.RequestID)

	invalidLanguage := newTranscriptionRequest(t, fixture.manager.artifacts)
	invalidLanguage.Language = "en"
	_, err = fixture.manager.Transcribe(context.Background(), fixture.manifest.ID, invalidLanguage)
	assertTaskCode(t, err, "capability_unsupported")
	assertArtifactMissing(t, fixture.manager.artifacts.Root(), invalidLanguage.Input.RequestID)

	invalidAudio := newTranscriptionRequestWithAudio(t, fixture.manager.artifacts, []byte("not a WAV"))
	_, err = fixture.manager.Transcribe(context.Background(), fixture.manifest.ID, invalidAudio)
	assertTaskCode(t, err, "unsupported_audio_format")
	assertArtifactMissing(t, fixture.manager.artifacts.Root(), invalidAudio.Input.RequestID)
}

func TestLlamaASRInferenceTimeoutWaitsForSlotBeforeCleanup(t *testing.T) {
	t.Setenv("OMNIRUNTIME_FIXTURE_LLAMA_TRANSCRIBE_DELAY_MS", "300")
	t.Setenv("OMNIRUNTIME_FIXTURE_LLAMA_IGNORE_DISCONNECT", "1")
	fixture := loadLlamaASRFixture(t, Config{QueueCapacity: 1, QueueTimeout: 40 * time.Millisecond, InferTimeout: 40 * time.Millisecond}, worker.LoadOptions{LanguageHint: "auto"})

	timedOut := newTranscriptionRequest(t, fixture.manager.artifacts)
	_, err := fixture.manager.Transcribe(context.Background(), fixture.manifest.ID, timedOut)
	assertTaskCode(t, err, "inference_timeout")
	assertArtifactPresent(t, fixture.manager.artifacts.Root(), timedOut.Input.RequestID)

	next := newTranscriptionRequest(t, fixture.manager.artifacts)
	_, err = fixture.manager.Transcribe(context.Background(), fixture.manifest.ID, next)
	assertTaskCode(t, err, "queue_timeout")
	assertArtifactMissing(t, fixture.manager.artifacts.Root(), next.Input.RequestID)
	assertArtifactPresent(t, fixture.manager.artifacts.Root(), timedOut.Input.RequestID)

	instance := currentInstance(t, fixture.manager, fixture.manifest.ID)
	waitFor(t, 2*time.Second, func() bool {
		_, err := os.Stat(filepath.Join(fixture.manager.artifacts.Root(), timedOut.Input.RequestID))
		fixture.manager.mu.Lock()
		defer fixture.manager.mu.Unlock()
		return errors.Is(err, os.ErrNotExist) && instance.Reservations == 0 && len(instance.ExecSem) == 0
	})
}

func loadLlamaASRFixture(t *testing.T, config Config, options worker.LoadOptions) llamaRuntimeFixture {
	t.Helper()
	fixture := newLlamaRuntimeFixture(t, config)
	projector := []byte("tiny local fixture audio projector")
	digest := sha256.Sum256(projector)
	projectorPath := filepath.Join(fixture.modelDir, fixture.manifest.ID, "mmproj.gguf")
	if err := os.WriteFile(projectorPath, projector, 0o600); err != nil {
		t.Fatal(err)
	}
	fixture.manifest.Capability = manifest.CapabilityASR
	fixture.manifest.Layout = manifest.LayoutGGUFASR
	fixture.manifest.Files = append(fixture.manifest.Files, "mmproj.gguf")
	fixture.manifest.FileIntegrity["mmproj.gguf"] = manifest.FileIntegrity{SizeBytes: int64(len(projector)), SHA256: hex.EncodeToString(digest[:])}
	fixture.manifest.Capabilities = manifest.Capabilities{Languages: []string{"zh"}}
	if _, err := fixture.manager.Load(context.Background(), fixture.manifest, options); err != nil {
		t.Fatal(err)
	}
	return fixture
}
