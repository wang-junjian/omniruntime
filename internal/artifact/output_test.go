package artifact

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/wang-junjian/omniruntime/internal/wav"
)

const (
	instanceA      = "f1cb8f6d-4b32-4f4c-b92b-82b4d3ee86fa"
	outputRequestA = "3e6be04e-b9b0-4c46-a20f-a914edcf533b"
	outputRequestB = "30ca01f3-f86f-4d58-9455-4ba1fa7ceaf2"
)

func TestOutputStorePublishesVerifiesAndClosesLease(t *testing.T) {
	store, err := NewOutputStore(filepath.Join(t.TempDir(), "output"))
	if err != nil {
		t.Fatal(err)
	}
	ref := commitOutput(t, store, instanceA, outputRequestA, []float32{0, 0.5, -0.5}, 24000)
	output, err := store.Open(ref)
	if err != nil {
		t.Fatal(err)
	}
	if output.Audio.SampleRate != 24000 || output.Audio.Samples != 3 {
		t.Fatalf("audio = %+v", output.Audio)
	}
	content, err := io.ReadAll(output.File)
	if err != nil || len(content) != 50 || string(content[:4]) != "RIFF" {
		t.Fatalf("output content length = %d, %v", len(content), err)
	}
	if err := output.Close(); err != nil {
		t.Fatal(err)
	}
	if err := output.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(store.Root(), instanceA, outputRequestA)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("output request remains: %v", err)
	}
	if _, err := os.Stat(filepath.Join(store.Root(), instanceA)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("empty output instance remains: %v", err)
	}
}

func TestOutputStoreRejectsChangedOrInvalidOutput(t *testing.T) {
	store, err := NewOutputStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ref := commitOutput(t, store, instanceA, outputRequestA, []float32{0.1}, 24000)
	wrong := ref
	wrong.Path = outputRequestA + "/output.wav"
	if _, err := store.Open(wrong); err == nil {
		t.Fatal("Open accepted wrong path")
	}
	wrong = ref
	wrong.SHA256 = outputRequestA + outputRequestA[:28]
	if _, err := store.Open(wrong); err == nil {
		t.Fatal("Open accepted wrong digest")
	}
	filename := filepath.Join(store.Root(), ref.Path)
	if err := os.WriteFile(filename, []byte("not wav"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Open(ref); err == nil {
		t.Fatal("Open accepted changed content")
	}
	if err := store.RemoveRequest(instanceA, outputRequestA); err != nil {
		t.Fatal(err)
	}
}

func TestOutputRemoveRequestPreservesNonEmptyInstance(t *testing.T) {
	store, err := NewOutputStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	commitOutput(t, store, instanceA, outputRequestA, []float32{0.1}, 24000)
	other := filepath.Join(store.Root(), instanceA, outputRequestB)
	if err := os.Mkdir(other, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := store.RemoveRequest(instanceA, outputRequestA); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Fatal("non-empty instance was removed")
	}
	if err := store.RemoveRequest(instanceA, outputRequestA); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Fatal("repeated removal deleted another request")
	}
}

func TestOutputCleanupPreservesUnknownEntries(t *testing.T) {
	root := filepath.Join(t.TempDir(), "output")
	if err := os.MkdirAll(filepath.Join(root, instanceA, outputRequestA), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "unknown"), 0o700); err != nil {
		t.Fatal(err)
	}
	unknown := filepath.Join(root, "unknown", "keep")
	if err := os.WriteFile(unknown, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := NewOutputStore(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, instanceA)); err != nil {
		t.Fatal("constructor must not clean live workers")
	}
	if err := store.Cleanup(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, instanceA)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("stale UUID instance remains")
	}
	if content, err := os.ReadFile(unknown); err != nil || string(content) != "keep" {
		t.Fatalf("unknown content = %q, %v", content, err)
	}
}

func TestOutputStoreStageRecreatesInstanceRemovedConcurrently(t *testing.T) {
	store, err := NewOutputStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	old, err := store.Stage(instanceA, outputRequestA)
	if err != nil {
		t.Fatal(err)
	}
	old.Close()

	instanceChecked := make(chan struct{})
	resumeStage := make(chan struct{})
	var once sync.Once
	store.afterInstanceCheck = func() {
		once.Do(func() {
			close(instanceChecked)
			<-resumeStage
		})
	}
	defer func() { store.afterInstanceCheck = nil }()

	type stageResult struct {
		staged *StagedOutput
		err    error
	}
	resultCh := make(chan stageResult, 1)
	go func() {
		staged, err := store.Stage(instanceA, outputRequestB)
		resultCh <- stageResult{staged: staged, err: err}
	}()

	<-instanceChecked
	if err := store.RemoveRequest(instanceA, outputRequestA); err != nil {
		close(resumeStage)
		t.Fatal(err)
	}
	instanceDir := filepath.Join(store.Root(), instanceA)
	if _, err := os.Lstat(instanceDir); !errors.Is(err, os.ErrNotExist) {
		close(resumeStage)
		t.Fatalf("instance directory remains before request creation: %v", err)
	}
	close(resumeStage)

	result := <-resultCh
	if result.err != nil {
		t.Fatalf("Stage failed after concurrent request removal: %v", result.err)
	}
	defer result.staged.Close()
	info, err := os.Stat(filepath.Join(instanceDir, outputRequestB))
	if err != nil || !info.IsDir() {
		t.Fatalf("new request directory was not created: %v", err)
	}
}

func commitOutput(t *testing.T, store *OutputStore, instanceID, requestID string, samples []float32, sampleRate int) OutputRef {
	t.Helper()
	staged, err := store.Stage(instanceID, requestID)
	if err != nil {
		t.Fatal(err)
	}
	defer staged.Close()
	if err := wav.WritePCM16(staged, sampleRate, samples); err != nil {
		t.Fatal(err)
	}
	ref, err := staged.Commit()
	if err != nil {
		t.Fatal(err)
	}
	return ref
}
