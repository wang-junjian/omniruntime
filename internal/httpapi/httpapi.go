// Package httpapi maps HTTP transport to the model control service.
package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/wang-junjian/omniruntime/internal/control"
	"github.com/wang-junjian/omniruntime/internal/model"
	"github.com/wang-junjian/omniruntime/internal/task"
)

// Handler serves only implemented routes.
type Handler struct {
	service *control.Service
	tasks   *task.Manager
	mux     *http.ServeMux
}

// New creates the control-plane HTTP handler.
func New(service *control.Service, tasks *task.Manager) http.Handler {
	h := &Handler{service: service, tasks: tasks, mux: http.NewServeMux()}
	h.mux.HandleFunc("/healthz", getOnly(h.health))
	h.mux.HandleFunc("/readyz", getOnly(h.ready))
	h.mux.HandleFunc("/api/models", getOnly(h.listModels))
	h.mux.HandleFunc("/api/models/download", postOnly(h.downloadModel))
	h.mux.HandleFunc("/api/models/{id}", h.modelDetail)
	h.mux.HandleFunc("/api/tasks", getOnly(h.listTasks))
	h.mux.HandleFunc("/api/tasks/{id}", getOnly(h.getTask))
	h.mux.HandleFunc("/api/tasks/{id}/cancel", postOnly(h.cancelTask))
	h.mux.HandleFunc("/api/events", getOnly(h.events))
	h.mux.HandleFunc("/", h.notFound)
	return h
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mux.ServeHTTP(w, r)
}

type errorBody struct {
	Error task.Error `json:"error"`
}

func getOnly(next http.HandlerFunc) http.HandlerFunc {
	return methodOnly(http.MethodGet, next)
}

func postOnly(next http.HandlerFunc) http.HandlerFunc {
	return methodOnly(http.MethodPost, next)
}

func methodOnly(method string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != method {
			methodNotAllowed(w, method)
			return
		}
		next(w, r)
	}
}

func methodNotAllowed(w http.ResponseWriter, allow string) {
	w.Header().Set("Allow", allow)
	writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", "请求方法不允许", "")
}

func (h *Handler) health(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (h *Handler) ready(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
}

func (h *Handler) listModels(w http.ResponseWriter, _ *http.Request) {
	models, err := h.service.ListModels()
	if err != nil {
		log.Printf("list models: %v", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "读取模型文件状态失败", "")
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Models []model.ModelView `json:"models"`
	}{Models: models})
}

func (h *Handler) modelDetail(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		h.getModel(w, r)
	case http.MethodDelete:
		h.deleteModel(w, r)
	default:
		methodNotAllowed(w, "GET, DELETE")
	}
}

func (h *Handler) getModel(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	view, found, err := h.service.GetModel(id)
	if err != nil {
		log.Printf("get model %q: %v", id, err)
		writeError(w, http.StatusInternalServerError, "internal_error", "读取模型文件状态失败", id)
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "model_not_found", "模型不存在", id)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (h *Handler) downloadModel(w http.ResponseWriter, r *http.Request) {
	var request struct {
		ModelID  string `json:"model_id"`
		Provider string `json:"provider"`
	}
	if err := decodeJSON(w, r, &request); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error(), "")
		return
	}
	if request.ModelID == "" {
		writeError(w, http.StatusBadRequest, "invalid_request", "model_id 不能为空", "")
		return
	}
	created, err := h.service.CreateDownload(request.ModelID, request.Provider)
	if err != nil {
		writeOperationError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, created)
}

func (h *Handler) deleteModel(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	created, err := h.service.CreateDelete(id)
	if err != nil {
		writeOperationError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, created)
}

func (h *Handler) listTasks(w http.ResponseWriter, r *http.Request) {
	status := task.Status(r.URL.Query().Get("status"))
	if status != "" && !validTaskStatus(status) {
		writeError(w, http.StatusBadRequest, "invalid_request", "任务状态过滤值无效", "")
		return
	}
	views := h.tasks.List(status, r.URL.Query().Get("model_id"))
	writeJSON(w, http.StatusOK, struct {
		Tasks []task.View `json:"tasks"`
	}{Tasks: views})
}

func (h *Handler) getTask(w http.ResponseWriter, r *http.Request) {
	view, found := h.tasks.Get(r.PathValue("id"))
	if !found {
		writeError(w, http.StatusNotFound, "task_not_found", "任务不存在", "")
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (h *Handler) cancelTask(w http.ResponseWriter, r *http.Request) {
	view, err := h.tasks.Cancel(r.PathValue("id"))
	if err != nil {
		writeOperationError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (h *Handler) events(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "internal_error", "当前连接不支持 SSE", "")
		return
	}
	events, unsubscribe := h.tasks.Subscribe()
	defer unsubscribe()
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()
	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-heartbeat.C:
			if _, err := io.WriteString(w, ": heartbeat\n\n"); err != nil {
				return
			}
			flusher.Flush()
		case event, open := <-events:
			if !open {
				return
			}
			if err := writeSSE(w, event); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func writeSSE(w io.Writer, event task.Event) error {
	var payload any
	switch event.Name {
	case "task.updated":
		payload = event.Task
	case "system.notice":
		payload = event.Notice
	default:
		return nil
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	_, err = io.WriteString(w, "event: "+event.Name+"\ndata: "+string(data)+"\n\n")
	return err
}

func (h *Handler) notFound(w http.ResponseWriter, _ *http.Request) {
	writeError(w, http.StatusNotFound, "route_not_found", "接口不存在", "")
}

func decodeJSON(w http.ResponseWriter, r *http.Request, target any) error {
	if contentType := r.Header.Get("Content-Type"); contentType != "" {
		mediaType, _, err := mime.ParseMediaType(contentType)
		if err != nil || mediaType != "application/json" {
			return errors.New("Content-Type 必须是 application/json")
		}
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64*1024))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return errors.New("请求 JSON 无效")
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return errors.New("请求只能包含一个 JSON 对象")
	}
	return nil
}

func validTaskStatus(status task.Status) bool {
	switch status {
	case task.StatusQueued, task.StatusRunning, task.StatusSucceeded, task.StatusFailed, task.StatusCancelled:
		return true
	default:
		return false
	}
}

func writeOperationError(w http.ResponseWriter, err error) {
	var operationErr *task.Error
	if !errors.As(err, &operationErr) {
		log.Printf("control operation: %v", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "操作失败", "")
		return
	}
	status := http.StatusInternalServerError
	switch operationErr.Code {
	case "invalid_request":
		status = http.StatusBadRequest
	case "model_not_found", "task_not_found":
		status = http.StatusNotFound
	case "task_conflict":
		status = http.StatusConflict
	case "queue_full":
		status = http.StatusTooManyRequests
	case "unavailable":
		status = http.StatusServiceUnavailable
	}
	writeJSON(w, status, errorBody{Error: *operationErr})
}

func writeError(w http.ResponseWriter, status int, code, message, modelID string) {
	writeJSON(w, status, errorBody{Error: task.Error{Code: code, Message: message, ModelID: modelID}})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(value); err != nil && !strings.Contains(err.Error(), "broken pipe") {
		log.Printf("encode HTTP response: %v", err)
	}
}
