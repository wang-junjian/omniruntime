// Package task owns asynchronous task state, persistence, cancellation, and subscriptions.
package task

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// Kind is an implemented asynchronous operation.
type Kind string

const (
	KindDownload Kind = "download"
	KindDelete   Kind = "delete"
	KindLoad     Kind = "load"
	KindUnload   Kind = "unload"
)

// Status is the task state machine's public state.
type Status string

const (
	StatusQueued    Status = "queued"
	StatusRunning   Status = "running"
	StatusSucceeded Status = "succeeded"
	StatusFailed    Status = "failed"
	StatusCancelled Status = "cancelled"
)

// Error is the stable error shape shared by tasks and the control API.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	ModelID string `json:"model_id,omitempty"`
}

func (e *Error) Error() string {
	return e.Message
}

// View is the complete persisted and public task representation.
type View struct {
	ID         string  `json:"id"`
	Kind       Kind    `json:"kind"`
	Status     Status  `json:"status"`
	ModelID    string  `json:"model_id"`
	Progress   float64 `json:"progress"`
	BytesDone  int64   `json:"bytes_done"`
	BytesTotal int64   `json:"bytes_total"`
	Error      *Error  `json:"error,omitempty"`
	CreatedAt  string  `json:"created_at"`
	UpdatedAt  string  `json:"updated_at"`
}

// Spec describes a new task. Provider is interpreted by the control executor.
// Options is deep-copied and held only in memory for the current Job.
type Spec struct {
	Kind       Kind
	ModelID    string
	Provider   string
	BytesTotal int64
	Options    json.RawMessage
}

// Job is one unit of executor work.
type Job struct {
	View     View
	Provider string
	Options  json.RawMessage
}

// ProgressFunc records the current total, never a delta.
type ProgressFunc func(bytesDone, bytesTotal int64) error

// Executor performs a job until completion, failure, or context cancellation.
type Executor interface {
	Execute(context.Context, Job, ProgressFunc) error
}

// Event is one SSE-ready notification. Exactly one payload field is set.
type Event struct {
	Name   string
	Task   *View
	Notice *Notice
}

// Notice asks clients to reconcile through REST.
type Notice struct {
	Message string `json:"message"`
	Resync  bool   `json:"resync"`
}

// Config bounds task execution and selects the durable task directory.
type Config struct {
	Dir           string
	Workers       int
	QueueCapacity int
}

type task struct {
	view            View
	provider        string
	options         json.RawMessage
	created         time.Time
	lastPersistedAt time.Time
	cancel          context.CancelFunc
	cancelRequested bool
}

type subscription struct {
	channel chan Event
}

// Manager is the only writer of task records and active model indexes.
type Manager struct {
	dir           string
	workers       int
	queueCapacity int

	mu       sync.Mutex
	cond     *sync.Cond
	tasks    map[string]*task
	queue    []string
	active   map[string]string
	subs     map[uint64]subscription
	nextSub  uint64
	ctx      context.Context
	cancel   context.CancelFunc
	started  bool
	closed   bool
	executor Executor
	wg       sync.WaitGroup
}

// NewManager recovers durable history. Interrupted work becomes failed and is not resumed implicitly.
func NewManager(config Config) (*Manager, error) {
	if config.Workers < 1 {
		return nil, errors.New("task workers must be at least 1")
	}
	if config.QueueCapacity < 1 {
		return nil, errors.New("task queue capacity must be at least 1")
	}
	if err := os.MkdirAll(config.Dir, 0o700); err != nil {
		return nil, fmt.Errorf("create task directory: %w", err)
	}
	m := &Manager{
		dir:           config.Dir,
		workers:       config.Workers,
		queueCapacity: config.QueueCapacity,
		tasks:         make(map[string]*task),
		active:        make(map[string]string),
		subs:          make(map[uint64]subscription),
	}
	m.cond = sync.NewCond(&m.mu)
	if err := m.recover(); err != nil {
		return nil, err
	}
	return m, nil
}

// Start launches the configured workers. Queued cancellation never invokes executor.
func (m *Manager) Start(ctx context.Context, executor Executor) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.started {
		return errors.New("task manager already started")
	}
	if m.closed {
		return errors.New("task manager is closed")
	}
	if executor == nil {
		return errors.New("task executor is required")
	}
	m.ctx, m.cancel = context.WithCancel(ctx)
	m.executor = executor
	m.started = true
	for i := 0; i < m.workers; i++ {
		m.wg.Add(1)
		go m.worker()
	}
	return nil
}

// Close stops execution. Interrupted records remain queued or running for restart reconciliation.
func (m *Manager) Close() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	if m.cancel != nil {
		m.cancel()
	}
	m.cond.Broadcast()
	for id, sub := range m.subs {
		close(sub.channel)
		delete(m.subs, id)
	}
	m.mu.Unlock()
	m.wg.Wait()
}

// Enqueue durably creates a task before making it visible to workers and subscribers.
func (m *Manager) Enqueue(spec Spec) (View, error) {
	if !validKind(spec.Kind) {
		return View{}, &Error{Code: "invalid_request", Message: "不支持的任务类型", ModelID: spec.ModelID}
	}
	if spec.BytesTotal < 0 {
		return View{}, &Error{Code: "invalid_request", Message: "任务字节数不能为负数", ModelID: spec.ModelID}
	}
	id, err := newUUID()
	if err != nil {
		return View{}, fmt.Errorf("generate task ID: %w", err)
	}
	now := time.Now().UTC()
	t := &task{
		view: View{
			ID: id, Kind: spec.Kind, Status: StatusQueued, ModelID: spec.ModelID,
			BytesTotal: spec.BytesTotal, CreatedAt: formatTime(now), UpdatedAt: formatTime(now),
		},
		provider: spec.Provider,
		options:  bytes.Clone(spec.Options),
		created:  now,
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return View{}, &Error{Code: "unavailable", Message: "服务正在停止", ModelID: spec.ModelID}
	}
	if _, exists := m.active[spec.ModelID]; exists {
		return View{}, &Error{Code: "task_conflict", Message: "该模型已有活动任务", ModelID: spec.ModelID}
	}
	if len(m.queue) >= m.queueCapacity {
		return View{}, &Error{Code: "queue_full", Message: "任务队列已满", ModelID: spec.ModelID}
	}
	if err := m.persist(t); err != nil {
		return View{}, fmt.Errorf("persist new task: %w", err)
	}
	m.tasks[id] = t
	m.active[spec.ModelID] = id
	m.queue = append(m.queue, id)
	m.cond.Signal()
	m.publishLocked(Event{Name: "task.updated", Task: viewPointer(t.view)})
	return cloneView(t.view), nil
}

// List returns matching tasks in reverse creation order.
func (m *Manager) List(status Status, modelID string) []View {
	m.mu.Lock()
	defer m.mu.Unlock()
	views := make([]View, 0, len(m.tasks))
	for _, t := range m.tasks {
		if status != "" && t.view.Status != status {
			continue
		}
		if modelID != "" && t.view.ModelID != modelID {
			continue
		}
		views = append(views, cloneView(t.view))
	}
	sort.Slice(views, func(i, j int) bool {
		left, right := m.tasks[views[i].ID], m.tasks[views[j].ID]
		if left.created.Equal(right.created) {
			return views[i].ID > views[j].ID
		}
		return left.created.After(right.created)
	})
	return views
}

// Get returns a consistent snapshot.
func (m *Manager) Get(id string) (View, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.tasks[id]
	if !ok {
		return View{}, false
	}
	return cloneView(t.view), true
}

// Cancel is idempotent. Running tasks remain running until the executor observes cancellation.
func (m *Manager) Cancel(id string) (View, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.tasks[id]
	if !ok {
		return View{}, &Error{Code: "task_not_found", Message: "任务不存在"}
	}
	switch t.view.Status {
	case StatusSucceeded, StatusFailed, StatusCancelled:
		return cloneView(t.view), nil
	case StatusRunning:
		t.cancelRequested = true
		if t.cancel != nil {
			t.cancel()
		}
		return cloneView(t.view), nil
	case StatusQueued:
		previous := t.view
		now := time.Now().UTC()
		t.view.Status = StatusCancelled
		t.view.UpdatedAt = formatTime(now)
		t.view.Error = nil
		if err := m.persist(t); err != nil {
			t.view = previous
			return View{}, fmt.Errorf("persist cancelled task: %w", err)
		}
		m.removeQueuedLocked(id)
		delete(m.active, t.view.ModelID)
		m.publishLocked(Event{Name: "task.updated", Task: viewPointer(t.view)})
		return cloneView(t.view), nil
	default:
		return View{}, &Error{Code: "internal_error", Message: "任务状态无效"}
	}
}

// ActiveKind reports the model's only active operation.
func (m *Manager) ActiveKind(modelID string) (Kind, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id, ok := m.active[modelID]
	if !ok {
		return "", false
	}
	return m.tasks[id].view.Kind, true
}

// LatestDownload returns the newest download, including a cancelled one.
func (m *Manager) LatestDownload(modelID string) (View, bool) {
	for _, view := range m.List(Status(""), modelID) {
		if view.Kind == KindDownload {
			return view, true
		}
	}
	return View{}, false
}

// Subscribe returns a bounded stream beginning with a REST resynchronization notice.
// A slow subscriber is disconnected instead of accumulating unbounded events.
func (m *Manager) Subscribe() (<-chan Event, func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	id := m.nextSub
	m.nextSub++
	channel := make(chan Event, 32)
	channel <- Event{Name: "system.notice", Notice: &Notice{Message: "请通过 REST 同步任务和模型状态", Resync: true}}
	m.subs[id] = subscription{channel: channel}
	var once sync.Once
	cancel := func() {
		once.Do(func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			if sub, ok := m.subs[id]; ok {
				close(sub.channel)
				delete(m.subs, id)
			}
		})
	}
	return channel, cancel
}

func (m *Manager) worker() {
	defer m.wg.Done()
	for {
		m.mu.Lock()
		for len(m.queue) == 0 && !m.closed && m.ctx.Err() == nil {
			m.cond.Wait()
		}
		if m.closed || m.ctx.Err() != nil {
			m.mu.Unlock()
			return
		}
		id := m.queue[0]
		m.queue = m.queue[1:]
		t := m.tasks[id]
		if t.view.Status == StatusCancelled {
			delete(m.active, t.view.ModelID)
			m.mu.Unlock()
			continue
		}
		now := time.Now().UTC()
		t.view.Status = StatusRunning
		t.view.UpdatedAt = formatTime(now)
		if err := m.persist(t); err != nil {
			log.Printf("persist running task %s: %v", id, err)
			m.failPersistenceLocked(t, "任务启动记录失败")
			m.mu.Unlock()
			continue
		}
		m.publishLocked(Event{Name: "task.updated", Task: viewPointer(t.view)})
		job := Job{View: cloneView(t.view), Provider: t.provider, Options: bytes.Clone(t.options)}
		ctx, cancel := context.WithCancel(m.ctx)
		t.cancel = cancel
		m.mu.Unlock()

		err := m.executor.Execute(ctx, job, func(done, total int64) error {
			return m.updateProgress(id, done, total)
		})
		cancel()
		m.finish(id, err)
	}
}

func (m *Manager) updateProgress(id string, done, total int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.tasks[id]
	if !ok || t.view.Status != StatusRunning {
		return context.Canceled
	}
	if done < 0 || total < 0 || done > total {
		return errors.New("invalid task progress")
	}
	t.view.BytesDone = done
	t.view.BytesTotal = total
	if total == 0 {
		t.view.Progress = 0
	} else {
		t.view.Progress = float64(done) / float64(total)
	}
	now := time.Now().UTC()
	if now.Sub(t.lastPersistedAt) < 100*time.Millisecond && done != total {
		return nil
	}
	t.view.UpdatedAt = formatTime(now)
	if err := m.persist(t); err != nil {
		return err
	}
	m.publishLocked(Event{Name: "task.updated", Task: viewPointer(t.view)})
	return nil
}

func (m *Manager) finish(id string, executionErr error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t := m.tasks[id]
	t.cancel = nil
	interruptedByServiceShutdown := m.ctx.Err() != nil && !t.cancelRequested
	if interruptedByServiceShutdown {
		return
	}
	now := time.Now().UTC()
	t.view.UpdatedAt = formatTime(now)
	switch {
	case t.cancelRequested || errors.Is(executionErr, context.Canceled):
		t.view.Status = StatusCancelled
		t.view.Error = nil
	case executionErr != nil:
		t.view.Status = StatusFailed
		var taskErr *Error
		if errors.As(executionErr, &taskErr) {
			copy := *taskErr
			if copy.ModelID == "" {
				copy.ModelID = t.view.ModelID
			}
			t.view.Error = &copy
		} else {
			log.Printf("task %s failed: %v", id, executionErr)
			t.view.Error = &Error{Code: "internal_error", Message: "任务执行失败", ModelID: t.view.ModelID}
		}
	default:
		t.view.Status = StatusSucceeded
		t.view.Error = nil
		t.view.BytesDone = t.view.BytesTotal
		t.view.Progress = 1
	}
	if err := m.persist(t); err != nil {
		log.Printf("persist terminal task %s: %v", id, err)
		m.failPersistenceLocked(t, "任务终态记录失败")
		return
	}
	delete(m.active, t.view.ModelID)
	m.publishLocked(Event{Name: "task.updated", Task: viewPointer(t.view)})
}

func (m *Manager) failPersistenceLocked(t *task, message string) {
	t.view.Status = StatusFailed
	t.view.UpdatedAt = formatTime(time.Now().UTC())
	t.view.Error = &Error{Code: "internal_error", Message: message, ModelID: t.view.ModelID}
	if err := m.persist(t); err != nil {
		log.Printf("persist task failure %s: %v", t.view.ID, err)
	}
	delete(m.active, t.view.ModelID)
	m.publishLocked(Event{Name: "task.updated", Task: viewPointer(t.view)})
}

func (m *Manager) removeQueuedLocked(id string) {
	for i, queuedID := range m.queue {
		if queuedID == id {
			m.queue = append(m.queue[:i], m.queue[i+1:]...)
			return
		}
	}
}

func (m *Manager) publishLocked(event Event) {
	for id, sub := range m.subs {
		select {
		case sub.channel <- cloneEvent(event):
		default:
			close(sub.channel)
			delete(m.subs, id)
		}
	}
}

func (m *Manager) persist(t *task) error {
	data, err := json.MarshalIndent(t.view, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	temporary, err := os.CreateTemp(m.dir, ".task-*.tmp")
	if err != nil {
		return err
	}
	temporaryName := temporary.Name()
	defer os.Remove(temporaryName)
	if _, err := temporary.Write(data); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	if err := os.Rename(temporaryName, filepath.Join(m.dir, t.view.ID+".json")); err != nil {
		return err
	}
	t.lastPersistedAt = time.Now().UTC()
	return nil
}

func (m *Manager) recover() error {
	entries, err := os.ReadDir(m.dir)
	if err != nil {
		return fmt.Errorf("read task directory: %w", err)
	}
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return fmt.Errorf("inspect task file %s: %w", entry.Name(), err)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("task file %s is not a regular file", entry.Name())
		}
		filename := filepath.Join(m.dir, entry.Name())
		data, err := os.ReadFile(filename)
		if err != nil {
			return fmt.Errorf("read task file %s: %w", entry.Name(), err)
		}
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.DisallowUnknownFields()
		var view View
		if err := decoder.Decode(&view); err != nil {
			return fmt.Errorf("decode task file %s: %w", entry.Name(), err)
		}
		var trailing any
		if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
			return fmt.Errorf("decode task file %s: multiple JSON values", entry.Name())
		}
		if err := validateRecoveredView(view, entry.Name()); err != nil {
			return err
		}
		created, _ := time.Parse(time.RFC3339Nano, view.CreatedAt)
		t := &task{view: view, created: created}
		if view.Status == StatusQueued || view.Status == StatusRunning {
			now := time.Now().UTC()
			t.view.Status = StatusFailed
			t.view.UpdatedAt = formatTime(now)
			t.view.Error = &Error{Code: "service_restarted", Message: "服务重启，未完成任务已终止", ModelID: view.ModelID}
			if err := m.persist(t); err != nil {
				return fmt.Errorf("recover task file %s: %w", entry.Name(), err)
			}
		}
		m.tasks[view.ID] = t
	}
	return nil
}

func validateRecoveredView(view View, filename string) error {
	if view.ID+".json" != filename {
		return fmt.Errorf("task file %s does not match task ID", filename)
	}
	if !validKind(view.Kind) {
		return fmt.Errorf("task file %s has invalid kind", filename)
	}
	switch view.Status {
	case StatusQueued, StatusRunning, StatusSucceeded, StatusFailed, StatusCancelled:
	default:
		return fmt.Errorf("task file %s has invalid status", filename)
	}
	if view.ModelID == "" || view.BytesDone < 0 || view.BytesTotal < 0 || view.BytesDone > view.BytesTotal {
		return fmt.Errorf("task file %s has invalid model or progress", filename)
	}
	if _, err := time.Parse(time.RFC3339Nano, view.CreatedAt); err != nil {
		return fmt.Errorf("task file %s has invalid created_at", filename)
	}
	if _, err := time.Parse(time.RFC3339Nano, view.UpdatedAt); err != nil {
		return fmt.Errorf("task file %s has invalid updated_at", filename)
	}
	return nil
}

func validKind(kind Kind) bool {
	switch kind {
	case KindDownload, KindDelete, KindLoad, KindUnload:
		return true
	default:
		return false
	}
}

func newUUID() (string, error) {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", err
	}
	value[6] = (value[6] & 0x0f) | 0x40
	value[8] = (value[8] & 0x3f) | 0x80
	encoded := hex.EncodeToString(value[:])
	return encoded[0:8] + "-" + encoded[8:12] + "-" + encoded[12:16] + "-" + encoded[16:20] + "-" + encoded[20:32], nil
}

func formatTime(value time.Time) string {
	return value.UTC().Format(time.RFC3339Nano)
}

func cloneView(view View) View {
	if view.Error != nil {
		copy := *view.Error
		view.Error = &copy
	}
	return view
}

func viewPointer(view View) *View {
	copy := cloneView(view)
	return &copy
}

func cloneEvent(event Event) Event {
	if event.Task != nil {
		event.Task = viewPointer(*event.Task)
	}
	if event.Notice != nil {
		copy := *event.Notice
		event.Notice = &copy
	}
	return event
}
