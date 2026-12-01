package task_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wang-junjian/omniruntime/internal/task"
)

type executorFunc func(context.Context, task.Job, task.ProgressFunc) error

func (f executorFunc) Execute(ctx context.Context, job task.Job, progress task.ProgressFunc) error {
	return f(ctx, job, progress)
}

func TestManagerPersistsTasksAndPublishesTerminalState(t *testing.T) {
	dir := t.TempDir()
	manager, err := task.NewManager(task.Config{Dir: dir, Workers: 1, QueueCapacity: 2})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Close)
	events, unsubscribe := manager.Subscribe()
	defer unsubscribe()
	if event := <-events; event.Name != "system.notice" || event.Notice == nil || !event.Notice.Resync {
		t.Fatalf("initial event = %+v, want REST resync notice", event)
	}
	if err := manager.Start(context.Background(), executorFunc(func(_ context.Context, job task.Job, progress task.ProgressFunc) error {
		if err := progress(job.View.BytesTotal, job.View.BytesTotal); err != nil {
			return err
		}
		return nil
	})); err != nil {
		t.Fatalf("Start() error = %v", err)
	}

	created, err := manager.Enqueue(task.Spec{Kind: task.KindDownload, ModelID: "model-a", Provider: "huggingface", BytesTotal: 12})
	if err != nil {
		t.Fatalf("Enqueue() error = %v", err)
	}
	if !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`).MatchString(created.ID) {
		t.Errorf("task ID = %q, want RFC 4122 UUID v4", created.ID)
	}
	if created.Status != task.StatusQueued || created.BytesTotal != 12 {
		t.Errorf("created task = %+v", created)
	}
	finished := waitForStatus(t, manager, created.ID, task.StatusSucceeded)
	if finished.BytesDone != 12 || finished.Progress != 1 || finished.Error != nil {
		t.Errorf("finished task = %+v", finished)
	}
	if _, err := time.Parse(time.RFC3339Nano, finished.CreatedAt); err != nil {
		t.Errorf("created_at = %q: %v", finished.CreatedAt, err)
	}
	persisted := decodeTaskFile(t, filepath.Join(dir, created.ID+".json"))
	if persisted != finished {
		t.Errorf("persisted task = %+v, want %+v", persisted, finished)
	}
	temporaryFiles, err := filepath.Glob(filepath.Join(dir, ".task-*.tmp"))
	if err != nil || len(temporaryFiles) != 0 {
		t.Errorf("temporary task files = %v, %v; want none", temporaryFiles, err)
	}

	found, ok := manager.Get(created.ID)
	if !ok || found != finished {
		t.Errorf("Get() = %+v, %v; want %+v", found, ok, finished)
	}
	eventsSeen := map[task.Status]bool{}
	for !eventsSeen[task.StatusSucceeded] {
		select {
		case event, open := <-events:
			if !open {
				t.Fatal("event stream closed before terminal state")
			}
			if event.Name == "task.updated" && event.Task != nil && event.Task.ID == created.ID {
				eventsSeen[event.Task.Status] = true
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for task events")
		}
	}
	if !eventsSeen[task.StatusQueued] || !eventsSeen[task.StatusRunning] {
		t.Errorf("observed states = %v, want queued/running/succeeded", eventsSeen)
	}
}

func TestManagerQueueConflictAndQueuedCancellation(t *testing.T) {
	manager := newManager(t, 1, 1)
	started := make(chan string, 3)
	release := make(chan struct{})
	var executions atomic.Int32
	if err := manager.Start(context.Background(), executorFunc(func(ctx context.Context, job task.Job, _ task.ProgressFunc) error {
		executions.Add(1)
		started <- job.View.ID
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})); err != nil {
		t.Fatalf("Start() error = %v", err)
	}

	first, err := manager.Enqueue(task.Spec{Kind: task.KindDownload, ModelID: "model-a", BytesTotal: 1})
	if err != nil {
		t.Fatal(err)
	}
	<-started
	second, err := manager.Enqueue(task.Spec{Kind: task.KindDelete, ModelID: "model-b"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Enqueue(task.Spec{Kind: task.KindDelete, ModelID: "model-c"}); !isCode(err, "queue_full") {
		t.Fatalf("full queue error = %v, want queue_full", err)
	}
	if _, err := manager.Enqueue(task.Spec{Kind: task.KindDownload, ModelID: "model-a"}); !isCode(err, "task_conflict") {
		t.Fatalf("active model error = %v, want task_conflict", err)
	}
	cancelled, err := manager.Cancel(second.ID)
	if err != nil || cancelled.Status != task.StatusCancelled {
		t.Fatalf("Cancel() = %+v, %v", cancelled, err)
	}
	third, err := manager.Enqueue(task.Spec{Kind: task.KindDelete, ModelID: "model-c"})
	if err != nil {
		t.Fatalf("Enqueue() after queued cancellation error = %v", err)
	}
	close(release)
	waitForStatus(t, manager, first.ID, task.StatusSucceeded)
	waitForStatus(t, manager, third.ID, task.StatusSucceeded)
	if got := executions.Load(); got != 2 {
		t.Errorf("executor calls = %d, want 2; cancelled queued task must be skipped", got)
	}
}

func TestManagerRunningCancellationIsIdempotent(t *testing.T) {
	manager := newManager(t, 1, 1)
	started := make(chan struct{})
	if err := manager.Start(context.Background(), executorFunc(func(ctx context.Context, _ task.Job, _ task.ProgressFunc) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	})); err != nil {
		t.Fatal(err)
	}
	created, err := manager.Enqueue(task.Spec{Kind: task.KindDownload, ModelID: "model-a", BytesTotal: 10})
	if err != nil {
		t.Fatal(err)
	}
	<-started
	current, err := manager.Cancel(created.ID)
	if err != nil || current.Status != task.StatusRunning {
		t.Fatalf("running Cancel() = %+v, %v; executor must stop before terminal update", current, err)
	}
	cancelled := waitForStatus(t, manager, created.ID, task.StatusCancelled)
	if cancelled.Error != nil {
		t.Errorf("cancelled task error = %+v, want nil", cancelled.Error)
	}
	again, err := manager.Cancel(created.ID)
	if err != nil || again != cancelled {
		t.Errorf("repeated Cancel() = %+v, %v; want unchanged %+v", again, err, cancelled)
	}
	if _, err := manager.Cancel("missing"); !isCode(err, "task_not_found") {
		t.Errorf("missing Cancel() error = %v", err)
	}
}

func TestManagerRestartFailsInterruptedTasksWithoutReactivatingModels(t *testing.T) {
	dir := t.TempDir()
	manager, err := task.NewManager(task.Config{Dir: dir, Workers: 1, QueueCapacity: 2})
	if err != nil {
		t.Fatal(err)
	}
	queued, err := manager.Enqueue(task.Spec{Kind: task.KindDelete, ModelID: "queued-model"})
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	if err := manager.Start(context.Background(), executorFunc(func(ctx context.Context, _ task.Job, _ task.ProgressFunc) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	})); err != nil {
		t.Fatal(err)
	}
	running, err := manager.Enqueue(task.Spec{Kind: task.KindDownload, ModelID: "running-model", BytesTotal: 5})
	if err != nil {
		t.Fatal(err)
	}
	<-started
	manager.Close()

	restarted, err := task.NewManager(task.Config{Dir: dir, Workers: 1, QueueCapacity: 2})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{queued.ID, running.ID} {
		view, ok := restarted.Get(id)
		if !ok || view.Status != task.StatusFailed || view.Error == nil || view.Error.Code != "service_restarted" {
			t.Errorf("recovered task %s = %+v", id, view)
		}
		if _, active := restarted.ActiveKind(view.ModelID); active {
			t.Errorf("model %s reactivated after restart", view.ModelID)
		}
	}
	if kind, active := restarted.ActiveKind("new-model"); active || kind != "" {
		t.Errorf("unexpected active task = %q", kind)
	}
	restarted.Close()
}

func TestManagerDisconnectsSlowSubscriber(t *testing.T) {
	manager := newManager(t, 1, 64)
	events, unsubscribe := manager.Subscribe()
	defer unsubscribe()
	<-events
	for i := 0; i < 64; i++ {
		if _, err := manager.Enqueue(task.Spec{Kind: task.KindDelete, ModelID: string(rune('a' + i))}); err != nil {
			t.Fatal(err)
		}
	}
	for {
		select {
		case _, open := <-events:
			if !open {
				return
			}
		case <-time.After(2 * time.Second):
			t.Fatal("slow subscriber remained connected")
		}
	}
}

func TestManagerRejectsInvalidQueueCapacity(t *testing.T) {
	for _, capacity := range []int{0, -1} {
		manager, err := task.NewManager(task.Config{Dir: t.TempDir(), Workers: 1, QueueCapacity: capacity})
		if err == nil {
			manager.Close()
			t.Errorf("NewManager() accepted queue capacity %d", capacity)
		}
	}
}

func TestManagerRejectsTrailingJSONDuringRecovery(t *testing.T) {
	dir := t.TempDir()
	manager, err := task.NewManager(task.Config{Dir: dir, Workers: 1, QueueCapacity: 1})
	if err != nil {
		t.Fatal(err)
	}
	created, err := manager.Enqueue(task.Spec{Kind: task.KindDelete, ModelID: "model-a"})
	if err != nil {
		t.Fatal(err)
	}
	manager.Close()
	filename := filepath.Join(dir, created.ID+".json")
	file, err := os.OpenFile(filename, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write([]byte("{}\n")); err != nil {
		file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	recovered, err := task.NewManager(task.Config{Dir: dir, Workers: 1, QueueCapacity: 1})
	if err == nil {
		recovered.Close()
		t.Fatal("NewManager() silently loaded a task file containing multiple JSON values")
	}
}

func TestManagerRunningPersistenceFailureIsTerminalAndReleasesModel(t *testing.T) {
	dir := t.TempDir()
	manager, err := task.NewManager(task.Config{Dir: dir, Workers: 1, QueueCapacity: 2})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Close)
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	created, err := manager.Enqueue(task.Spec{Kind: task.KindDownload, ModelID: "model-a", BytesTotal: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	events, unsubscribe := manager.Subscribe()
	defer unsubscribe()
	<-events
	var executions atomic.Int32
	if err := manager.Start(context.Background(), executorFunc(func(context.Context, task.Job, task.ProgressFunc) error {
		executions.Add(1)
		return nil
	})); err != nil {
		t.Fatal(err)
	}

	failed := waitForStatus(t, manager, created.ID, task.StatusFailed)
	if failed.Error == nil || failed.Error.Code != "internal_error" {
		t.Errorf("failed task = %+v, want internal_error", failed)
	}
	if executions.Load() != 0 {
		t.Errorf("executor calls = %d, want 0", executions.Load())
	}
	if _, active := manager.ActiveKind(created.ModelID); active {
		t.Error("model remained active after running persistence failure")
	}
	waitForTaskEvent(t, events, created.ID, task.StatusFailed)
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	requeued, err := manager.Enqueue(task.Spec{Kind: task.KindDownload, ModelID: "model-a", BytesTotal: 1})
	if err != nil {
		t.Fatalf("Enqueue() after running persistence failure = %v", err)
	}
	waitForStatus(t, manager, requeued.ID, task.StatusSucceeded)
}

func TestManagerTerminalPersistenceFailureIsTerminalAndReleasesModel(t *testing.T) {
	dir := t.TempDir()
	manager, err := task.NewManager(task.Config{Dir: dir, Workers: 1, QueueCapacity: 2})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Close)
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	events, unsubscribe := manager.Subscribe()
	defer unsubscribe()
	<-events
	started := make(chan struct{}, 2)
	release := make(chan struct{})
	if err := manager.Start(context.Background(), executorFunc(func(context.Context, task.Job, task.ProgressFunc) error {
		started <- struct{}{}
		<-release
		return nil
	})); err != nil {
		t.Fatal(err)
	}
	created, err := manager.Enqueue(task.Spec{Kind: task.KindDownload, ModelID: "model-a", BytesTotal: 1})
	if err != nil {
		t.Fatal(err)
	}
	<-started
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	close(release)

	failed := waitForStatus(t, manager, created.ID, task.StatusFailed)
	if failed.Error == nil || failed.Error.Code != "internal_error" {
		t.Errorf("failed task = %+v, want internal_error", failed)
	}
	if _, active := manager.ActiveKind(created.ModelID); active {
		t.Error("model remained active after terminal persistence failure")
	}
	waitForTaskEvent(t, events, created.ID, task.StatusFailed)
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	requeued, err := manager.Enqueue(task.Spec{Kind: task.KindDownload, ModelID: "model-a", BytesTotal: 1})
	if err != nil {
		t.Fatalf("Enqueue() after terminal persistence failure = %v", err)
	}
	waitForStatus(t, manager, requeued.ID, task.StatusSucceeded)
}

func newManager(t *testing.T, workers, capacity int) *task.Manager {
	t.Helper()
	manager, err := task.NewManager(task.Config{Dir: t.TempDir(), Workers: workers, QueueCapacity: capacity})
	if err != nil {
		t.Fatalf("NewManager() error = %v", err)
	}
	t.Cleanup(manager.Close)
	return manager
}

func waitForStatus(t *testing.T, manager *task.Manager, id string, status task.Status) task.View {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		view, ok := manager.Get(id)
		if ok && view.Status == status {
			return view
		}
		if ok && view.Status != task.StatusQueued && view.Status != task.StatusRunning && view.Status != status {
			t.Fatalf("task = %+v, want %s", view, status)
		}
		time.Sleep(5 * time.Millisecond)
	}
	view, _ := manager.Get(id)
	t.Fatalf("timed out waiting for %s; task = %+v", status, view)
	return task.View{}
}

func waitForTaskEvent(t *testing.T, events <-chan task.Event, id string, status task.Status) {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case event, open := <-events:
			if !open {
				t.Fatal("event stream closed before expected task state")
			}
			if event.Name == "task.updated" && event.Task != nil && event.Task.ID == id && event.Task.Status == status {
				return
			}
		case <-deadline:
			t.Fatalf("timed out waiting for %s task event", status)
		}
	}
}

func isCode(err error, code string) bool {
	var taskErr *task.Error
	return errors.As(err, &taskErr) && taskErr.Code == code
}

func decodeTaskFile(t *testing.T, filename string) task.View {
	t.Helper()
	data, err := os.ReadFile(filename)
	if err != nil {
		t.Fatal(err)
	}
	var view task.View
	if err := json.Unmarshal(data, &view); err != nil {
		t.Fatal(err)
	}
	return view
}
