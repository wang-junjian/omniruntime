package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/wang-junjian/omniruntime/internal/artifact"
	"github.com/wang-junjian/omniruntime/internal/manifest"
	"github.com/wang-junjian/omniruntime/internal/worker"
)

func TestMLXPythonFixtureSynthesizesTwiceAndUnloads(t *testing.T) {
	fixture := newMLXRuntimeFixture(t, Config{})
	if _, err := fixture.manager.Load(context.Background(), fixture.manifest, worker.LoadOptions{}); err != nil {
		t.Fatal(err)
	}
	instanceID := fixture.manager.View(fixture.manifest.ID).InstanceID
	for attempt := 0; attempt < 2; attempt++ {
		result, err := fixture.manager.Synthesize(context.Background(), fixture.manifest.ID, newSpeechRequest(t))
		if err != nil {
			t.Fatal(err)
		}
		if result.InstanceID != instanceID || result.Implementation != "fixture-only" {
			t.Fatalf("speech identity = %+v", result)
		}
		if result.Output.Audio.SampleRate != 48000 || result.Output.Audio.Samples <= 0 {
			t.Fatalf("MLX WAV = %+v", result.Output.Audio)
		}
		if err := result.Output.Close(); err != nil {
			t.Fatal(err)
		}
	}
	assertOutputEmpty(t, fixture.manager.outputs.Root())
	instance := currentInstance(t, fixture.manager, fixture.manifest.ID)
	if err := fixture.manager.Unload(context.Background(), fixture.manifest.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case <-instance.WaitDone:
	default:
		t.Fatal("MLX unload returned before Python Wait")
	}
	if view := fixture.manager.View(fixture.manifest.ID); view.Status != StatusStopped {
		t.Fatalf("runtime = %+v", view)
	}
}

func TestMLXPythonFixtureCancelConvergesAndReusesSlot(t *testing.T) {
	t.Setenv("OMNIRUNTIME_FIXTURE_MLX_DELAY_MS", "500")
	fixture := newMLXRuntimeFixture(t, Config{})
	if _, err := fixture.manager.Load(context.Background(), fixture.manifest, worker.LoadOptions{}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	inferDone := make(chan error, 1)
	go func() {
		_, err := fixture.manager.Synthesize(ctx, fixture.manifest.ID, newSpeechRequest(t))
		inferDone <- err
	}()
	instance := currentInstance(t, fixture.manager, fixture.manifest.ID)
	waitWorkerActive(t, fixture.manager, fixture.manifest.ID, 1)
	cancel()
	assertTaskCode(t, <-inferDone, "cancelled")
	waitFor(t, time.Second, func() bool {
		fixture.manager.mu.Lock()
		defer fixture.manager.mu.Unlock()
		return instance.Reservations == 0 && len(instance.ExecSem) == 0
	})
	waitFor(t, time.Second, func() bool {
		entries, err := os.ReadDir(fixture.manager.outputs.Root())
		return err == nil && len(entries) == 0
	})
	t.Setenv("OMNIRUNTIME_FIXTURE_MLX_DELAY_MS", "0")
	result, err := fixture.manager.Synthesize(context.Background(), fixture.manifest.ID, newSpeechRequest(t))
	if err != nil {
		t.Fatal(err)
	}
	if result.InstanceID != instance.ID {
		t.Fatal("cancellation did not reuse the same MLX instance")
	}
	if err := result.Output.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestMLXPythonFixtureUnloadReapsActiveInference(t *testing.T) {
	t.Setenv("OMNIRUNTIME_FIXTURE_MLX_DELAY_MS", "2000")
	t.Setenv("OMNIRUNTIME_FIXTURE_MLX_IGNORE_CANCEL", "1")
	fixture := newMLXRuntimeFixture(t, Config{InferTimeout: 5 * time.Second})
	if _, err := fixture.manager.Load(context.Background(), fixture.manifest, worker.LoadOptions{}); err != nil {
		t.Fatal(err)
	}
	instance := currentInstance(t, fixture.manager, fixture.manifest.ID)
	inferDone := make(chan error, 1)
	go func() {
		_, err := fixture.manager.Synthesize(context.Background(), fixture.manifest.ID, newSpeechRequest(t))
		inferDone <- err
	}()
	waitWorkerActive(t, fixture.manager, fixture.manifest.ID, 1)
	if err := fixture.manager.Unload(context.Background(), fixture.manifest.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case <-instance.WaitDone:
	default:
		t.Fatal("active MLX worker was not reaped")
	}
	assertTaskCode(t, <-inferDone, "worker_crashed")
	waitFor(t, time.Second, func() bool {
		entries, err := os.ReadDir(fixture.manager.outputs.Root())
		return err == nil && len(entries) == 0
	})
}

func newMLXRuntimeFixture(t *testing.T, override Config) runtimeFixture {
	t.Helper()
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is required for the MLX fixture")
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	modelDir := t.TempDir()
	modelID := "tiny-mlx-fixture"
	content := []byte("tiny MLX worker fixture\n")
	if err := os.Mkdir(filepath.Join(modelDir, modelID), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(modelDir, modelID, "config.json"), content, 0o600); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(content)
	artifacts, err := artifact.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	config := Config{
		MLXPython:       python,
		MLXWorkerScript: filepath.Join(root, "workers", "mlx-python", "worker.py"),
		ModelDir:        modelDir,
		RuntimeDir:      t.TempDir(),
		QueueTimeout:    time.Second,
		InferTimeout:    2 * time.Second,
		LoadTimeout:     10 * time.Second,
		UnloadTimeout:   2 * time.Second,
		HealthInterval:  5 * time.Millisecond,
		MaxConcurrency:  1,
		QueueCapacity:   1,
	}
	if override.InferTimeout != 0 {
		config.InferTimeout = override.InferTimeout
	}
	manager, err := NewManager(config, artifacts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Close(context.Background()) })
	return runtimeFixture{
		manager:   manager,
		artifacts: artifacts,
		manifest: manifest.Manifest{
			ID: modelID, Name: "Tiny MLX fixture", Capability: manifest.CapabilityTTS,
			Runtime: manifest.RuntimeMLX, Implementation: "fixture-only", Layout: "mlx-voxcpm2",
			Files: []string{"config.json"},
			FileIntegrity: map[string]manifest.FileIntegrity{
				"config.json": {SizeBytes: int64(len(content)), SHA256: hex.EncodeToString(digest[:])},
			},
			Capabilities:         manifest.Capabilities{Streaming: false, Languages: []string{"zh", "en"}, Voices: []manifest.Voice{{ID: "default", SpeakerID: 0}}},
			Defaults:             map[string]json.RawMessage{"provider": json.RawMessage(`"metal"`)},
			RuntimeOptionsSchema: map[string]manifest.RuntimeOptionSchema{},
		},
	}
}

func TestMLXRejectsUnsupportedProvider(t *testing.T) {
	fixture := newMLXRuntimeFixture(t, Config{})
	fixture.manifest.Defaults["provider"] = json.RawMessage(`"cpu"`)
	_, err := fixture.manager.Load(context.Background(), fixture.manifest, worker.LoadOptions{})
	assertTaskCode(t, err, "capability_unsupported")
}
