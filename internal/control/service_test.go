package control_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/wang-junjian/omniruntime/internal/artifact"
	"github.com/wang-junjian/omniruntime/internal/control"
	"github.com/wang-junjian/omniruntime/internal/download"
	"github.com/wang-junjian/omniruntime/internal/manifest"
	"github.com/wang-junjian/omniruntime/internal/model"
	"github.com/wang-junjian/omniruntime/internal/runtime"
	"github.com/wang-junjian/omniruntime/internal/task"
	"github.com/wang-junjian/omniruntime/internal/worker"
)

type executorFunc func(context.Context, task.Job, task.ProgressFunc) error

func (f executorFunc) Execute(ctx context.Context, job task.Job, progress task.ProgressFunc) error {
	return f(ctx, job, progress)
}

func TestServiceSelectsDownloadProvider(t *testing.T) {
	fixture := newServiceFixture(t)
	providers := make(chan string, 3)
	if err := fixture.tasks.Start(context.Background(), executorFunc(func(_ context.Context, job task.Job, _ task.ProgressFunc) error {
		providers <- job.Provider
		return nil
	})); err != nil {
		t.Fatal(err)
	}
	for _, requested := range []string{"", "modelscope"} {
		created, err := fixture.service.CreateDownload("model-a", requested)
		if err != nil {
			t.Fatal(err)
		}
		waitForTask(t, fixture.tasks, created.ID, task.StatusSucceeded)
		select {
		case provider := <-providers:
			want := "huggingface"
			if requested != "" {
				want = requested
			}
			if provider != want {
				t.Errorf("provider = %q, want %q", provider, want)
			}
		case <-time.After(time.Second):
			t.Fatal("executor did not receive provider")
		}
	}
	if _, err := fixture.service.CreateDownload("model-a", "other"); !isCode(err, "invalid_request") {
		t.Errorf("invalid provider error = %v", err)
	}
}

func TestServiceLoadUsesManifestLanguageHintEnum(t *testing.T) {
	fixture := newServiceFixture(t)
	for name, content := range map[string][]byte{
		"nested/model.bin": alphaContent,
		"tokens.txt":       betaContent,
	} {
		filename := filepath.Join(fixture.modelDir, "model-a", filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(filename), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filename, content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	received := make(chan worker.LoadOptions, 2)
	if err := fixture.tasks.Start(context.Background(), executorFunc(func(_ context.Context, job task.Job, _ task.ProgressFunc) error {
		var options worker.LoadOptions
		if err := json.Unmarshal(job.Options, &options); err != nil {
			return err
		}
		received <- options
		return nil
	})); err != nil {
		t.Fatal(err)
	}
	created, err := fixture.service.CreateLoad("model-a", control.LoadRequest{RuntimeOptions: json.RawMessage(`{"language_hint":"zh"}`)})
	if err != nil {
		t.Fatal(err)
	}
	waitForTask(t, fixture.tasks, created.ID, task.StatusSucceeded)
	select {
	case options := <-received:
		if options.LanguageHint != "zh" {
			t.Errorf("LanguageHint = %q, want zh", options.LanguageHint)
		}
	case <-time.After(time.Second):
		t.Fatal("executor did not receive load options")
	}
	if _, err := fixture.service.CreateLoad("model-a", control.LoadRequest{RuntimeOptions: json.RawMessage(`{"language_hint":"en"}`)}); !isCode(err, "invalid_request") {
		t.Fatalf("language outside manifest enum error = %v, want invalid_request", err)
	}
}

func TestServiceModelStatusUsesActiveTasksThenFileTruth(t *testing.T) {
	fixture := newServiceFixture(t)
	assertModelStatus(t, fixture.service, model.StatusNotDownloaded)
	created, err := fixture.service.CreateDownload("model-a", "")
	if err != nil {
		t.Fatal(err)
	}
	assertModelStatus(t, fixture.service, model.StatusDownloading)
	if _, err := fixture.tasks.Cancel(created.ID); err != nil {
		t.Fatal(err)
	}
	assertModelStatus(t, fixture.service, model.StatusNotDownloaded)

	if err := fixture.tasks.Start(context.Background(), executorFunc(func(context.Context, task.Job, task.ProgressFunc) error {
		return &task.Error{Code: "upstream_error", Message: "fixture failed"}
	})); err != nil {
		t.Fatal(err)
	}
	failed, err := fixture.service.CreateDownload("model-a", "")
	if err != nil {
		t.Fatal(err)
	}
	waitForTask(t, fixture.tasks, failed.ID, task.StatusFailed)
	assertModelStatus(t, fixture.service, model.StatusDownloadFailed)
}

func TestServiceDeleteFailurePreservesEarlierDownloadFailure(t *testing.T) {
	fixture := newServiceFixture(t)
	if err := fixture.tasks.Start(context.Background(), executorFunc(func(context.Context, task.Job, task.ProgressFunc) error {
		return &task.Error{Code: "upstream_error", Message: "fixture failed"}
	})); err != nil {
		t.Fatal(err)
	}
	failedDownload, err := fixture.service.CreateDownload("model-a", "")
	if err != nil {
		t.Fatal(err)
	}
	waitForTask(t, fixture.tasks, failedDownload.ID, task.StatusFailed)
	assertModelStatus(t, fixture.service, model.StatusDownloadFailed)

	deleteTask, err := fixture.service.CreateDelete("model-a")
	if err != nil {
		t.Fatal(err)
	}
	waitForTask(t, fixture.tasks, deleteTask.ID, task.StatusFailed)
	assertModelStatus(t, fixture.service, model.StatusDownloadFailed)
}

func TestServiceDeleteIsIdempotentAndPreservesUnknownFiles(t *testing.T) {
	fixture := newServiceFixture(t)
	modelRoot := filepath.Join(fixture.modelDir, "model-a")
	unknown := filepath.Join(modelRoot, "unknown.bin")
	for name, content := range map[string][]byte{
		filepath.Join(modelRoot, "nested", "model.bin"): alphaContent,
		filepath.Join(modelRoot, "tokens.txt"):          betaContent,
		unknown:                                         []byte("keep me"),
		filepath.Join(fixture.modelDir, ".partial", "model-a", "partial.bin"): []byte("remove partial"),
	} {
		if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for run := 0; run < 2; run++ {
		err := fixture.service.Execute(context.Background(), task.Job{View: task.View{Kind: task.KindDelete, ModelID: "model-a"}}, func(int64, int64) error { return nil })
		if err != nil {
			t.Fatalf("delete run %d error = %v", run, err)
		}
	}
	for _, declared := range []string{filepath.Join(modelRoot, "nested", "model.bin"), filepath.Join(modelRoot, "tokens.txt")} {
		if _, err := os.Stat(declared); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("declared file remains: %s", declared)
		}
	}
	content, err := os.ReadFile(unknown)
	if err != nil || string(content) != "keep me" {
		t.Errorf("unknown file = %q, %v; want preserved", content, err)
	}
	if _, err := os.Stat(filepath.Join(fixture.modelDir, ".partial", "model-a")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("model partial directory remains: %v", err)
	}
}

func TestServiceDeleteRemovesOnlyEmptyModelRoot(t *testing.T) {
	fixture := newServiceFixture(t)
	for _, declared := range []string{"nested/model.bin", "tokens.txt"} {
		filename := filepath.Join(fixture.modelDir, "model-a", filepath.FromSlash(declared))
		if err := os.MkdirAll(filepath.Dir(filename), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filename, []byte("content"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := fixture.service.Execute(context.Background(), task.Job{View: task.View{Kind: task.KindDelete, ModelID: "model-a"}}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(fixture.modelDir, "model-a")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("empty model root remains: %v", err)
	}
}

type serviceFixture struct {
	modelDir string
	service  *control.Service
	tasks    *task.Manager
}

func newServiceFixture(t *testing.T) serviceFixture {
	t.Helper()
	modelDir := t.TempDir()
	registry := model.NewRegistry([]manifest.Manifest{serviceManifest()}, modelDir)
	manager, err := task.NewManager(task.Config{Dir: t.TempDir(), Workers: 1, QueueCapacity: 4})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Close)
	downloader, err := download.New(registry, download.Config{ModelDir: modelDir, HuggingFaceBase: "http://127.0.0.1", ModelScopeBase: "http://127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	artifacts, err := artifact.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	runtimeManager, err := runtime.NewManager(runtime.Config{ModelDir: modelDir, ArtifactDir: artifacts.Root(), RuntimeDir: t.TempDir()}, artifacts)
	if err != nil {
		t.Fatal(err)
	}
	return serviceFixture{modelDir: modelDir, service: control.New(registry, manager, runtimeManager, artifacts, downloader, modelDir, t.TempDir()), tasks: manager}
}

func serviceManifest() manifest.Manifest {
	return manifest.Manifest{
		ID: "model-a", Name: "Fixture", Capability: manifest.CapabilityASR, Runtime: manifest.RuntimeONNX,
		Implementation: "fixture", Layout: "generic",
		Source: manifest.Source{HuggingFace: "org/repo", ModelScope: "ms-org/ms-repo", Revision: "fixture-revision"},
		Files:  []string{"nested/model.bin", "tokens.txt"},
		FileIntegrity: map[string]manifest.FileIntegrity{
			"nested/model.bin": integrity(alphaContent),
			"tokens.txt":       integrity(betaContent),
		},
		RuntimeOptionsSchema: map[string]manifest.RuntimeOptionSchema{
			"language_hint": {Type: manifest.OptionString, Enum: []json.RawMessage{json.RawMessage(`"zh"`), json.RawMessage(`"auto"`)}},
		},
	}
}

var (
	alphaContent = []byte("alpha")
	betaContent  = []byte("beta")
)

func integrity(content []byte) manifest.FileIntegrity {
	digest := sha256.Sum256(content)
	return manifest.FileIntegrity{SizeBytes: int64(len(content)), SHA256: hex.EncodeToString(digest[:])}
}

func assertModelStatus(t *testing.T, service *control.Service, expected model.Status) {
	t.Helper()
	view, found, err := service.GetModel("model-a")
	if err != nil || !found || view.Status != expected {
		t.Errorf("GetModel() status = %q, found = %v, error = %v; want %q", view.Status, found, err, expected)
	}
}

func waitForTask(t *testing.T, manager *task.Manager, id string, expected task.Status) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		view, _ := manager.Get(id)
		if view.Status == expected {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	view, _ := manager.Get(id)
	t.Fatalf("task = %+v, want %s", view, expected)
}

func isCode(err error, code string) bool {
	var taskErr *task.Error
	return errors.As(err, &taskErr) && taskErr.Code == code
}
