package runtime

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/wang-junjian/omniruntime/internal/artifact"
	"github.com/wang-junjian/omniruntime/internal/manifest"
	"github.com/wang-junjian/omniruntime/internal/task"
	"github.com/wang-junjian/omniruntime/internal/worker"
)

var fixtureWorkerBinary string
var fixtureLlamaBinary string

func TestMain(m *testing.M) {
	root, err := filepath.Abs("../..")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	directory, err := os.MkdirTemp("", "omniruntime-runtime-test-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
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

type runtimeFixture struct {
	manager   *Manager
	artifacts *artifact.Store
	manifest  manifest.Manifest
}

func TestTranscribeSuccessValidatesOptionsAndCleansInput(t *testing.T) {
	fixture := newRuntimeFixture(t, Config{QueueTimeout: time.Second, InferTimeout: 2 * time.Second})
	if _, err := fixture.manager.Load(context.Background(), fixture.manifest, worker.LoadOptions{LanguageHint: "zh"}); err != nil {
		t.Fatal(err)
	}
	instanceID := fixture.manager.View(fixture.manifest.ID).InstanceID
	request := newTranscriptionRequest(t, fixture.artifacts)
	result, err := fixture.manager.Transcribe(context.Background(), fixture.manifest.ID, request)
	if err != nil {
		t.Fatal(err)
	}
	if result.InstanceID != instanceID || result.Implementation != "fixture-only" || result.Output.Usage.InputAudioMS != 1 {
		t.Errorf("result = %+v", result)
	}
	if result.QueueMS < 0 || result.InferenceMS < 0 {
		t.Errorf("metrics = %+v", result)
	}
	assertArtifactMissing(t, fixture.artifacts.Root(), request.Input.RequestID)

	invalidLanguage := newTranscriptionRequest(t, fixture.artifacts)
	invalidLanguage.Language = "en"
	_, err = fixture.manager.Transcribe(context.Background(), fixture.manifest.ID, invalidLanguage)
	assertTaskCode(t, err, "capability_unsupported")
	assertArtifactMissing(t, fixture.artifacts.Root(), invalidLanguage.Input.RequestID)

	invalidOptions := newTranscriptionRequest(t, fixture.artifacts)
	invalidOptions.RuntimeOptions = json.RawMessage(`{"language_hint":"en"}`)
	_, err = fixture.manager.Transcribe(context.Background(), fixture.manifest.ID, invalidOptions)
	assertTaskCode(t, err, "capability_unsupported")
	assertArtifactMissing(t, fixture.artifacts.Root(), invalidOptions.Input.RequestID)
}

func TestQueueTimeoutAndFullCleanQueuedArtifacts(t *testing.T) {
	t.Setenv("OMNIRUNTIME_FIXTURE_DELAY_MS", "400")
	t.Setenv("OMNIRUNTIME_FIXTURE_IGNORE_CANCEL", "1")
	fixture := newRuntimeFixture(t, Config{QueueTimeout: 40 * time.Millisecond, InferTimeout: 2 * time.Second, QueueCapacity: 1})
	if _, err := fixture.manager.Load(context.Background(), fixture.manifest, worker.LoadOptions{}); err != nil {
		t.Fatal(err)
	}
	first := newTranscriptionRequest(t, fixture.artifacts)
	firstDone := make(chan error, 1)
	go func() {
		_, err := fixture.manager.Transcribe(context.Background(), fixture.manifest.ID, first)
		firstDone <- err
	}()
	waitWorkerActive(t, fixture.manager, fixture.manifest.ID, 1)

	queued := newTranscriptionRequest(t, fixture.artifacts)
	queuedDone := make(chan error, 1)
	go func() {
		_, err := fixture.manager.Transcribe(context.Background(), fixture.manifest.ID, queued)
		queuedDone <- err
	}()
	waitFor(t, time.Second, func() bool {
		instance := currentInstance(t, fixture.manager, fixture.manifest.ID)
		fixture.manager.mu.Lock()
		defer fixture.manager.mu.Unlock()
		return instance.Reservations == 2
	})
	assertArtifactPresent(t, fixture.artifacts.Root(), queued.Input.RequestID)
	full := newTranscriptionRequest(t, fixture.artifacts)
	_, err := fixture.manager.Transcribe(context.Background(), fixture.manifest.ID, full)
	assertTaskCode(t, err, "queue_full")
	assertArtifactMissing(t, fixture.artifacts.Root(), full.Input.RequestID)
	assertTaskCode(t, <-queuedDone, "queue_timeout")
	assertArtifactMissing(t, fixture.artifacts.Root(), queued.Input.RequestID)
	if err := <-firstDone; err != nil {
		t.Fatal(err)
	}
	assertArtifactMissing(t, fixture.artifacts.Root(), first.Input.RequestID)
}

func TestInferenceTimeoutWaitsForRPCBeforeReleasingSlotAndArtifact(t *testing.T) {
	t.Setenv("OMNIRUNTIME_FIXTURE_DELAY_MS", "500")
	t.Setenv("OMNIRUNTIME_FIXTURE_IGNORE_CANCEL", "1")
	fixture := newRuntimeFixture(t, Config{QueueTimeout: 50 * time.Millisecond, InferTimeout: 40 * time.Millisecond, QueueCapacity: 1})
	if _, err := fixture.manager.Load(context.Background(), fixture.manifest, worker.LoadOptions{}); err != nil {
		t.Fatal(err)
	}
	timedOut := newTranscriptionRequest(t, fixture.artifacts)
	_, err := fixture.manager.Transcribe(context.Background(), fixture.manifest.ID, timedOut)
	assertTaskCode(t, err, "inference_timeout")
	assertArtifactPresent(t, fixture.artifacts.Root(), timedOut.Input.RequestID)

	next := newTranscriptionRequest(t, fixture.artifacts)
	_, err = fixture.manager.Transcribe(context.Background(), fixture.manifest.ID, next)
	assertTaskCode(t, err, "queue_timeout")
	assertArtifactMissing(t, fixture.artifacts.Root(), next.Input.RequestID)
	assertArtifactPresent(t, fixture.artifacts.Root(), timedOut.Input.RequestID)
	waitFor(t, 2*time.Second, func() bool {
		_, err := os.Stat(filepath.Join(fixture.artifacts.Root(), timedOut.Input.RequestID))
		return errors.Is(err, os.ErrNotExist)
	})
	fixture.manager.mu.Lock()
	instance := fixture.manager.instances[fixture.manifest.ID]
	reservations := instance.Reservations
	executing := len(instance.ExecSem)
	fixture.manager.mu.Unlock()
	if reservations != 0 || executing != 0 {
		t.Errorf("reservations = %d, executing = %d", reservations, executing)
	}
}

func TestWorkerCrashFailsRequestAndRetainsDiagnosticState(t *testing.T) {
	t.Setenv("OMNIRUNTIME_FIXTURE_CRASH_INFER", "1")
	fixture := newRuntimeFixture(t, Config{QueueTimeout: time.Second, InferTimeout: 2 * time.Second})
	if _, err := fixture.manager.Load(context.Background(), fixture.manifest, worker.LoadOptions{}); err != nil {
		t.Fatal(err)
	}
	instance := currentInstance(t, fixture.manager, fixture.manifest.ID)
	request := newTranscriptionRequest(t, fixture.artifacts)
	_, err := fixture.manager.Transcribe(context.Background(), fixture.manifest.ID, request)
	assertTaskCode(t, err, "worker_crashed")
	select {
	case <-instance.WaitDone:
	case <-time.After(time.Second):
		t.Fatal("worker was not reaped")
	}
	waitFor(t, time.Second, func() bool {
		view := fixture.manager.View(fixture.manifest.ID)
		return view.Status == StatusFailed && view.Error != nil && view.Error.Code == "worker_crashed"
	})
	waitFor(t, time.Second, func() bool {
		_, err := os.Stat(filepath.Join(fixture.artifacts.Root(), request.Input.RequestID))
		return errors.Is(err, os.ErrNotExist)
	})
}

func TestLoadFailureReapsProcess(t *testing.T) {
	t.Setenv("OMNIRUNTIME_FIXTURE_LOAD_ERROR", "1")
	fixture := newRuntimeFixture(t, Config{LoadTimeout: 2 * time.Second})
	loadDone := make(chan error, 1)
	go func() {
		_, err := fixture.manager.Load(context.Background(), fixture.manifest, worker.LoadOptions{})
		loadDone <- err
	}()
	var instance *Instance
	waitFor(t, time.Second, func() bool {
		fixture.manager.mu.Lock()
		instance = fixture.manager.instances[fixture.manifest.ID]
		fixture.manager.mu.Unlock()
		return instance != nil && instance.Process != nil
	})
	assertTaskCode(t, <-loadDone, "inference_failed")
	select {
	case <-instance.WaitDone:
	case <-time.After(time.Second):
		t.Fatal("load failure did not reap worker")
	}
	if view := fixture.manager.View(fixture.manifest.ID); view.Status != StatusStopped {
		t.Errorf("runtime view = %+v", view)
	}
}

func TestLoadCancellationReapsProcess(t *testing.T) {
	t.Setenv("OMNIRUNTIME_FIXTURE_LOAD_DELAY_MS", "2000")
	fixture := newRuntimeFixture(t, Config{LoadTimeout: 5 * time.Second})
	ctx, cancel := context.WithCancel(context.Background())
	loadDone := make(chan error, 1)
	go func() {
		_, err := fixture.manager.Load(ctx, fixture.manifest, worker.LoadOptions{})
		loadDone <- err
	}()
	var instance *Instance
	waitFor(t, time.Second, func() bool {
		fixture.manager.mu.Lock()
		instance = fixture.manager.instances[fixture.manifest.ID]
		fixture.manager.mu.Unlock()
		return instance != nil && instance.Process != nil
	})
	cancel()
	assertTaskCode(t, <-loadDone, "cancelled")
	select {
	case <-instance.WaitDone:
	case <-time.After(time.Second):
		t.Fatal("load cancellation did not reap worker")
	}
	if view := fixture.manager.View(fixture.manifest.ID); view.Status != StatusStopped {
		t.Errorf("runtime view = %+v", view)
	}
}

func TestUnloadWithCancelledCallerReapsActiveWorkerAndCleansArtifact(t *testing.T) {
	t.Setenv("OMNIRUNTIME_FIXTURE_DELAY_MS", "1000")
	t.Setenv("OMNIRUNTIME_FIXTURE_IGNORE_CANCEL", "1")
	fixture := newRuntimeFixture(t, Config{QueueTimeout: time.Second, InferTimeout: 5 * time.Second, UnloadTimeout: 2 * time.Second})
	if _, err := fixture.manager.Load(context.Background(), fixture.manifest, worker.LoadOptions{}); err != nil {
		t.Fatal(err)
	}
	instance := currentInstance(t, fixture.manager, fixture.manifest.ID)
	request := newTranscriptionRequest(t, fixture.artifacts)
	inferDone := make(chan error, 1)
	go func() {
		_, err := fixture.manager.Transcribe(context.Background(), fixture.manifest.ID, request)
		inferDone <- err
	}()
	waitWorkerActive(t, fixture.manager, fixture.manifest.ID, 1)
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := fixture.manager.Unload(cancelled, fixture.manifest.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case <-instance.WaitDone:
	default:
		t.Fatal("Unload returned before Wait")
	}
	assertTaskCode(t, <-inferDone, "worker_crashed")
	assertArtifactMissing(t, fixture.artifacts.Root(), request.Input.RequestID)
	if view := fixture.manager.View(fixture.manifest.ID); view.Status != StatusStopped {
		t.Errorf("runtime view = %+v", view)
	}
}

func TestLoadRejectsInvalidManifestResourceDefaults(t *testing.T) {
	for _, test := range []struct {
		name     string
		defaults map[string]json.RawMessage
		code     string
	}{
		{name: "threads", defaults: map[string]json.RawMessage{"num_threads": json.RawMessage("33")}, code: "invalid_request"},
		{name: "provider", defaults: map[string]json.RawMessage{"provider": json.RawMessage(`"cuda"`)}, code: "capability_unsupported"},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newRuntimeFixture(t, Config{})
			fixture.manifest.Defaults = test.defaults
			_, err := fixture.manager.Load(context.Background(), fixture.manifest, worker.LoadOptions{})
			assertTaskCode(t, err, test.code)
			if view := fixture.manager.View(fixture.manifest.ID); view.Status != StatusStopped {
				t.Errorf("runtime view = %+v", view)
			}
		})
	}
}

func TestSynthesizeReturnsVerifiedLeaseAndCleansAfterUnload(t *testing.T) {
	fixture := newRuntimeFixture(t, Config{})
	fixture.manifest.Capability = manifest.CapabilityTTS
	fixture.manifest.Capabilities.Voices = []manifest.Voice{{ID: "default", SpeakerID: 0}}
	if _, err := fixture.manager.Load(context.Background(), fixture.manifest, worker.LoadOptions{}); err != nil {
		t.Fatal(err)
	}
	instanceID := fixture.manager.View(fixture.manifest.ID).InstanceID
	first, err := fixture.manager.Synthesize(context.Background(), fixture.manifest.ID, newSpeechRequest(t))
	if err != nil {
		t.Fatal(err)
	}
	if first.InstanceID != instanceID || first.Output.Audio.SampleRate != 24000 || first.Output.Audio.Samples <= 0 {
		t.Fatalf("speech = %+v audio = %+v", first, first.Output.Audio)
	}
	content, err := io.ReadAll(first.Output.File)
	if err != nil || len(content) != int(first.Output.Ref.SizeBytes) || !bytes.Equal(content[:4], []byte("RIFF")) {
		t.Fatalf("WAV content length = %d, %v", len(content), err)
	}
	if err := fixture.manager.Unload(context.Background(), fixture.manifest.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := first.Output.File.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(first.Output.File); err != nil {
		t.Fatalf("delivered output did not survive unload: %v", err)
	}
	if err := first.Output.Close(); err != nil {
		t.Fatal(err)
	}
	assertOutputEmpty(t, fixture.manager.outputs.Root())

	if _, err := fixture.manager.Load(context.Background(), fixture.manifest, worker.LoadOptions{}); err != nil {
		t.Fatal(err)
	}
	second, err := fixture.manager.Synthesize(context.Background(), fixture.manifest.ID, newSpeechRequest(t))
	if err != nil {
		t.Fatal(err)
	}
	if second.InstanceID == instanceID {
		t.Fatal("new load unexpectedly reused old instance")
	}
	if err := second.Output.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestSynthesizeTimeoutDiscardsLateOutputAndReleasesSlot(t *testing.T) {
	t.Setenv("OMNIRUNTIME_FIXTURE_DELAY_MS", "300")
	t.Setenv("OMNIRUNTIME_FIXTURE_IGNORE_CANCEL", "1")
	fixture := newRuntimeFixture(t, Config{InferTimeout: 30 * time.Millisecond})
	fixture.manifest.Capability = manifest.CapabilityTTS
	fixture.manifest.Capabilities.Voices = []manifest.Voice{{ID: "default", SpeakerID: 0}}
	if _, err := fixture.manager.Load(context.Background(), fixture.manifest, worker.LoadOptions{}); err != nil {
		t.Fatal(err)
	}
	request := newSpeechRequest(t)
	_, err := fixture.manager.Synthesize(context.Background(), fixture.manifest.ID, request)
	assertTaskCode(t, err, "inference_timeout")
	instance := currentInstance(t, fixture.manager, fixture.manifest.ID)
	fixture.manager.mu.Lock()
	held := instance.Reservations == 1 && len(instance.ExecSem) == 1
	fixture.manager.mu.Unlock()
	if !held {
		t.Fatal("timeout returned after releasing execution resources before RPC convergence")
	}
	waitFor(t, time.Second, func() bool {
		fixture.manager.mu.Lock()
		defer fixture.manager.mu.Unlock()
		return instance.Reservations == 0 && len(instance.ExecSem) == 0
	})
	assertOutputEmpty(t, fixture.manager.outputs.Root())
}

func TestSynthesizeRejectsInvalidOutputAndVoice(t *testing.T) {
	t.Setenv("OMNIRUNTIME_FIXTURE_OUTPUT_INVALID_WAV", "1")
	fixture := newRuntimeFixture(t, Config{})
	fixture.manifest.Capability = manifest.CapabilityTTS
	fixture.manifest.Capabilities.Voices = []manifest.Voice{{ID: "default", SpeakerID: 0}}
	if _, err := fixture.manager.Load(context.Background(), fixture.manifest, worker.LoadOptions{}); err != nil {
		t.Fatal(err)
	}
	request := newSpeechRequest(t)
	request.Voice = "unknown"
	_, err := fixture.manager.Synthesize(context.Background(), fixture.manifest.ID, request)
	assertTaskCode(t, err, "capability_unsupported")

	_, err = fixture.manager.Synthesize(context.Background(), fixture.manifest.ID, newSpeechRequest(t))
	assertTaskCode(t, err, "unsupported_audio_format")
	assertOutputEmpty(t, fixture.manager.outputs.Root())
}

func newRuntimeFixture(t *testing.T, override Config) runtimeFixture {
	t.Helper()
	artifacts, err := artifact.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	config := Config{
		FixtureBinary:  fixtureWorkerBinary,
		ModelDir:       t.TempDir(),
		RuntimeDir:     t.TempDir(),
		QueueTimeout:   time.Second,
		InferTimeout:   2 * time.Second,
		LoadTimeout:    10 * time.Second,
		UnloadTimeout:  2 * time.Second,
		HealthInterval: 5 * time.Millisecond,
		MaxConcurrency: 1,
		QueueCapacity:  2,
	}
	if override.QueueTimeout != 0 {
		config.QueueTimeout = override.QueueTimeout
	}
	if override.InferTimeout != 0 {
		config.InferTimeout = override.InferTimeout
	}
	if override.LoadTimeout != 0 {
		config.LoadTimeout = override.LoadTimeout
	}
	if override.UnloadTimeout != 0 {
		config.UnloadTimeout = override.UnloadTimeout
	}
	if override.QueueCapacity != 0 {
		config.QueueCapacity = override.QueueCapacity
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
			ID: "fixture-model", Capability: manifest.CapabilityASR, Runtime: manifest.RuntimeONNX,
			Implementation: "fixture-only", Layout: "generic", Defaults: map[string]json.RawMessage{},
		},
	}
}

func newSpeechRequest(t *testing.T) SpeechRequest {
	t.Helper()
	id, err := artifact.NewRequestID()
	if err != nil {
		t.Fatal(err)
	}
	return SpeechRequest{
		RequestID: id, Input: "你好，OmniRuntime。", Voice: "default",
		ResponseFormat: "wav", Speed: 1, RuntimeOptions: json.RawMessage("{}"),
	}
}

func newTranscriptionRequest(t *testing.T, store *artifact.Store) TranscriptionRequest {
	t.Helper()
	return newTranscriptionRequestWithAudio(t, store, testWAV())
}

func newTranscriptionRequestWithAudio(t *testing.T, store *artifact.Store, audio []byte) TranscriptionRequest {
	t.Helper()
	id, err := artifact.NewRequestID()
	if err != nil {
		t.Fatal(err)
	}
	staged, err := store.Stage(id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := staged.Write(audio); err != nil {
		t.Fatal(err)
	}
	ref, err := staged.Commit()
	if err != nil {
		t.Fatal(err)
	}
	return TranscriptionRequest{Input: ref, ResponseFormat: "verbose_json", RuntimeOptions: json.RawMessage("{}")}
}

func testWAV() []byte {
	data := make([]byte, 76)
	copy(data[0:4], "RIFF")
	binary.LittleEndian.PutUint32(data[4:8], uint32(len(data)-8))
	copy(data[8:12], "WAVE")
	copy(data[12:16], "fmt ")
	binary.LittleEndian.PutUint32(data[16:20], 16)
	binary.LittleEndian.PutUint16(data[20:22], 1)
	binary.LittleEndian.PutUint16(data[22:24], 1)
	binary.LittleEndian.PutUint32(data[24:28], 16000)
	binary.LittleEndian.PutUint32(data[28:32], 32000)
	binary.LittleEndian.PutUint16(data[32:34], 2)
	binary.LittleEndian.PutUint16(data[34:36], 16)
	copy(data[36:40], "data")
	binary.LittleEndian.PutUint32(data[40:44], 32)
	return bytes.Clone(data)
}

func currentInstance(t *testing.T, manager *Manager, modelID string) *Instance {
	t.Helper()
	manager.mu.Lock()
	defer manager.mu.Unlock()
	instance := manager.instances[modelID]
	if instance == nil {
		t.Fatal("instance not found")
	}
	return instance
}

func waitWorkerActive(t *testing.T, manager *Manager, modelID string, expected int) {
	t.Helper()
	instance := currentInstance(t, manager, modelID)
	waitFor(t, time.Second, func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		health, err := instance.backend.worker.Health(ctx)
		return err == nil && health.ActiveRequests == expected
	})
}

func waitFor(t *testing.T, timeout time.Duration, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !condition() {
		t.Fatal("condition was not met before timeout")
	}
}

func assertOutputEmpty(t *testing.T, root string) {
	t.Helper()
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("output entries remain: %+v", entries)
	}
}

func assertTaskCode(t *testing.T, err error, code string) {
	t.Helper()
	var taskErr *task.Error
	if !errors.As(err, &taskErr) || taskErr.Code != code {
		t.Fatalf("error = %v, want %s", err, code)
	}
}

func assertArtifactPresent(t *testing.T, root, id string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(root, id, "input.wav")); err != nil {
		t.Fatalf("input artifact missing: %v", err)
	}
}

func assertArtifactMissing(t *testing.T, root, id string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(root, id)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("input artifact remains: %v", err)
	}
}
