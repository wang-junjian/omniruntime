// Package httpapi maps HTTP transport to the model control service.
package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"mime"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/wang-junjian/omniruntime/internal/artifact"
	"github.com/wang-junjian/omniruntime/internal/control"
	"github.com/wang-junjian/omniruntime/internal/manifest"
	"github.com/wang-junjian/omniruntime/internal/model"
	"github.com/wang-junjian/omniruntime/internal/runtime"
	"github.com/wang-junjian/omniruntime/internal/task"
)

// Handler serves implemented control and data routes.
type Handler struct {
	service   *control.Service
	tasks     *task.Manager
	runtime   *runtime.Manager
	artifacts *artifact.Store
	mux       *http.ServeMux
}

// New creates the control-plane HTTP handler.
func New(service *control.Service, tasks *task.Manager, rt *runtime.Manager, artifacts *artifact.Store) http.Handler {
	h := &Handler{service: service, tasks: tasks, runtime: rt, artifacts: artifacts, mux: http.NewServeMux()}
	h.mux.HandleFunc("/healthz", getOnly(h.health))
	h.mux.HandleFunc("/readyz", getOnly(h.ready))
	h.mux.HandleFunc("/api/models", h.models)
	h.mux.HandleFunc("/api/models/import", postOnly(h.importModel))
	h.mux.HandleFunc("/api/models/download", postOnly(h.downloadModel))
	h.mux.HandleFunc("/api/models/{id}", h.modelDetail)
	h.mux.HandleFunc("/api/models/{id}/load", postOnly(h.loadModel))
	h.mux.HandleFunc("/api/models/{id}/unload", postOnly(h.unloadModel))
	h.mux.HandleFunc("/api/tasks", getOnly(h.listTasks))
	h.mux.HandleFunc("/api/tasks/{id}", getOnly(h.getTask))
	h.mux.HandleFunc("/api/tasks/{id}/cancel", postOnly(h.cancelTask))
	h.mux.HandleFunc("/api/events", getOnly(h.events))
	h.mux.HandleFunc("/v1/audio/transcriptions", postOnly(h.transcribe))
	h.mux.HandleFunc("/v1/audio/speech", postOnly(h.speech))
	h.mux.HandleFunc("/v1/audio/stream", h.audioStream)
	h.mux.HandleFunc("/v1/chat/completions", postOnly(h.chat))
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

func (h *Handler) models(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		h.listModels(w, r)
	case http.MethodPost:
		h.createModel(w, r)
	default:
		methodNotAllowed(w, "GET, POST")
	}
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

func (h *Handler) createModel(w http.ResponseWriter, r *http.Request) {
	var item manifest.Manifest
	if err := decodeJSON(w, r, &item); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error(), "")
		return
	}
	created, err := h.service.CreateModel(item)
	if err != nil {
		writeOperationError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

func (h *Handler) importModel(w http.ResponseWriter, r *http.Request) {
	var request struct {
		URL string `json:"url"`
	}
	if err := decodeJSON(w, r, &request); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error(), "")
		return
	}
	if request.URL == "" {
		writeError(w, http.StatusBadRequest, "invalid_request", "模型地址不能为空", "")
		return
	}
	created, err := h.service.ImportModel(r.Context(), request.URL)
	if err != nil {
		writeOperationError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

func (h *Handler) modelDetail(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		h.getModel(w, r)
	case http.MethodPut:
		h.updateModel(w, r)
	case http.MethodDelete:
		h.deleteModel(w, r)
	default:
		methodNotAllowed(w, "GET, PUT, DELETE")
	}
}

func (h *Handler) updateModel(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var item manifest.Manifest
	if err := decodeJSON(w, r, &item); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error(), id)
		return
	}
	updated, err := h.service.UpdateModel(id, item)
	if err != nil {
		writeOperationError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, updated)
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

func (h *Handler) loadModel(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var request control.LoadRequest
	if err := decodeJSON(w, r, &request); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error(), id)
		return
	}
	created, err := h.service.CreateLoad(id, request)
	if err != nil {
		writeOperationError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, created)
}

func (h *Handler) unloadModel(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	created, err := h.service.CreateUnload(id)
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
	taskEvents, unsubscribeTasks := h.tasks.Subscribe()
	defer unsubscribeTasks()
	runtimeEvents, unsubscribeRuntime := h.runtime.Subscribe()
	defer unsubscribeRuntime()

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
		case event, open := <-taskEvents:
			if !open {
				return
			}
			if err := writeTaskSSE(w, event); err != nil {
				return
			}
			flusher.Flush()
		case event, open := <-runtimeEvents:
			if !open {
				return
			}
			if err := writeRuntimeSSE(w, event); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func writeTaskSSE(w io.Writer, event task.Event) error {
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

func writeRuntimeSSE(w io.Writer, event runtime.Event) error {
	data, err := json.Marshal(event)
	if err != nil {
		return err
	}
	_, err = io.WriteString(w, "event: runtime.updated\ndata: "+string(data)+"\n\n")
	return err
}

// TranscriptionResult is the OpenAI-compatible response with runtime metrics.
type TranscriptionResult struct {
	Text     string             `json:"text"`
	Language string             `json:"language,omitempty"`
	Duration float64            `json:"duration,omitempty"`
	Runtime  TranscriptionStats `json:"runtime_metrics"`
}

// TranscriptionStats exposes measured timings.
type TranscriptionStats struct {
	RequestID      string `json:"request_id"`
	InstanceID     string `json:"model_instance_id"`
	InputAudioMS   int64  `json:"input_audio_ms"`
	QueueMS        int64  `json:"queue_ms"`
	InferenceMS    int64  `json:"inference_ms"`
	TotalMS        int64  `json:"total_ms"`
	Implementation string `json:"implementation"`
}

func (h *Handler) transcribe(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	contentType := r.Header.Get("Content-Type")
	mediaType, params, err := mime.ParseMediaType(contentType)
	if err != nil || mediaType != "multipart/form-data" {
		writeError(w, http.StatusBadRequest, "invalid_request", "Content-Type 必须是 multipart/form-data", "")
		return
	}
	boundary := params["boundary"]
	if boundary == "" {
		writeError(w, http.StatusBadRequest, "invalid_request", "multipart boundary 缺失", "")
		return
	}

	reader, err := r.MultipartReader()
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "multipart 请求无效", "")
		return
	}

	requestID, err := artifact.NewRequestID()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "生成请求 ID 失败", "")
		return
	}

	var modelID, responseFormat, language string
	var runtimeOptions json.RawMessage
	var staged *artifact.StagedInput
	seen := make(map[string]bool)
	ownedByRuntime := false

	defer func() {
		if staged != nil {
			staged.Close()
		}
		if !ownedByRuntime {
			_ = h.artifacts.RemoveRequest(requestID)
		}
	}()

	for {
		part, err := reader.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid_request", "读取 multipart 失败", "")
			return
		}
		name := part.FormName()
		switch name {
		case "model", "response_format", "language", "runtime_options":
			if seen[name] {
				writeError(w, http.StatusBadRequest, "invalid_request", name+" 字段不能重复", modelID)
				return
			}
			seen[name] = true
			limit := int64(1024)
			if name == "runtime_options" {
				limit = 64 * 1024
			}
			data, err := readMultipartField(part, limit)
			if err != nil {
				writeError(w, http.StatusBadRequest, "invalid_request", name+" 字段无效或超过大小上限", modelID)
				return
			}
			switch name {
			case "model":
				modelID = strings.TrimSpace(string(data))
			case "response_format":
				responseFormat = strings.TrimSpace(string(data))
			case "language":
				language = strings.TrimSpace(string(data))
			case "runtime_options":
				runtimeOptions = data
			}
		case "file":
			if seen[name] {
				writeError(w, http.StatusBadRequest, "invalid_request", "只能上传一个音频文件", modelID)
				return
			}
			seen[name] = true
			staged, err = h.artifacts.Stage(requestID)
			if err != nil {
				writeError(w, http.StatusInternalServerError, "internal_error", "创建音频暂存失败", modelID)
				return
			}
			if _, err := io.Copy(staged, part); err != nil {
				var artifactErr *artifact.Error
				if errors.As(err, &artifactErr) {
					writeOperationError(w, artifactErr)
				} else {
					writeError(w, http.StatusBadRequest, "invalid_request", "读取音频文件失败", modelID)
				}
				return
			}
		case "prompt", "temperature", "timestamp_granularities", "stream":
			writeError(w, http.StatusUnprocessableEntity, "capability_unsupported", name+" 字段尚未实现", modelID)
			return
		default:
			writeError(w, http.StatusBadRequest, "invalid_request", "未知 multipart 字段: "+name, modelID)
			return
		}
	}

	if modelID == "" {
		writeError(w, http.StatusBadRequest, "invalid_request", "model 字段不能为空", "")
		return
	}
	if !seen["file"] || staged == nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "file 字段不能为空", "")
		return
	}
	if responseFormat == "" {
		responseFormat = "json"
	}
	if responseFormat != "json" && responseFormat != "text" && responseFormat != "verbose_json" {
		writeError(w, http.StatusBadRequest, "capability_unsupported", "response_format 只支持 json、text、verbose_json", modelID)
		return
	}

	committed, err := staged.Commit()
	if err != nil {
		var artifactErr *artifact.Error
		if errors.As(err, &artifactErr) {
			writeOperationError(w, artifactErr)
		} else {
			writeError(w, http.StatusInternalServerError, "internal_error", "发布音频 artifact 失败", modelID)
		}
		return
	}
	staged = nil

	ownedByRuntime = true
	result, err := h.runtime.Transcribe(r.Context(), modelID, runtime.TranscriptionRequest{
		Input:          committed,
		ResponseFormat: responseFormat,
		Language:       language,
		RuntimeOptions: runtimeOptions,
	})
	if err != nil {
		writeOperationError(w, err)
		return
	}

	totalMS := time.Since(start).Milliseconds()
	stats := TranscriptionStats{
		RequestID:      requestID,
		InstanceID:     result.InstanceID,
		InputAudioMS:   result.Output.Usage.InputAudioMS,
		QueueMS:        result.QueueMS,
		InferenceMS:    result.InferenceMS,
		TotalMS:        totalMS,
		Implementation: result.Implementation,
	}

	switch responseFormat {
	case "text":
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("X-OmniRuntime-Request-Id", requestID)
		w.Header().Set("X-OmniRuntime-Instance-Id", result.InstanceID)
		w.Header().Set("X-OmniRuntime-Queue-Ms", fmt.Sprintf("%d", result.QueueMS))
		w.Header().Set("X-OmniRuntime-Inference-Ms", fmt.Sprintf("%d", result.InferenceMS))
		w.Header().Set("X-OmniRuntime-Total-Ms", fmt.Sprintf("%d", totalMS))
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(result.Output.Text))
	case "verbose_json":
		writeJSON(w, http.StatusOK, TranscriptionResult{
			Text:     result.Output.Text,
			Language: result.Output.Language,
			Duration: float64(result.Output.Usage.InputAudioMS) / 1000.0,
			Runtime:  stats,
		})
	default:
		writeJSON(w, http.StatusOK, map[string]string{"text": result.Output.Text})
	}
}

type speechJSON struct {
	Model          string
	Input          string
	Voice          string
	ResponseFormat string
	Speed          float64
	RuntimeOptions json.RawMessage
}

func (h *Handler) speech(w http.ResponseWriter, r *http.Request) {
	started := time.Now()
	request, err := decodeSpeechJSON(w, r)
	if err != nil {
		writeOperationError(w, err)
		return
	}
	item, found := h.service.ModelManifest(request.Model)
	if !found {
		writeError(w, http.StatusNotFound, "model_not_found", "模型不存在", request.Model)
		return
	}
	if item.Capability != manifest.CapabilityTTS {
		writeError(w, http.StatusUnprocessableEntity, "capability_unsupported", "该模型不是 TTS 模型", request.Model)
		return
	}
	validVoice := false
	for _, voice := range item.Capabilities.Voices {
		validVoice = validVoice || voice.ID == request.Voice
	}
	if !validVoice {
		writeError(w, http.StatusUnprocessableEntity, "capability_unsupported", "voice 不在 manifest voices 中", request.Model)
		return
	}
	requestID, err := artifact.NewRequestID()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "生成请求 ID 失败", request.Model)
		return
	}
	result, err := h.runtime.Synthesize(r.Context(), request.Model, runtime.SpeechRequest{
		RequestID: requestID, Input: request.Input, Voice: request.Voice,
		ResponseFormat: request.ResponseFormat, Speed: request.Speed, RuntimeOptions: request.RuntimeOptions,
	})
	if err != nil {
		writeOperationError(w, err)
		return
	}
	defer func() {
		if err := result.Output.Close(); err != nil {
			log.Printf("close speech output %s: %v", requestID, err)
		}
	}()

	totalMS := time.Since(started).Milliseconds()
	w.Header().Set("Content-Type", "audio/wav")
	w.Header().Set("Content-Length", fmt.Sprintf("%d", result.Output.Ref.SizeBytes))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-OmniRuntime-Request-Id", requestID)
	w.Header().Set("X-OmniRuntime-Instance-Id", result.InstanceID)
	w.Header().Set("X-OmniRuntime-Queue-Ms", fmt.Sprintf("%d", result.QueueMS))
	w.Header().Set("X-OmniRuntime-Inference-Ms", fmt.Sprintf("%d", result.InferenceMS))
	w.Header().Set("X-OmniRuntime-Total-Ms", fmt.Sprintf("%d", totalMS))
	w.Header().Set("X-OmniRuntime-Output-Audio-Ms", fmt.Sprintf("%d", result.Output.Audio.DurationMS))
	w.Header().Set("X-OmniRuntime-Implementation", result.Implementation)
	w.Header().Set("X-OmniRuntime-Sha256", result.Output.Ref.SHA256)
	w.WriteHeader(http.StatusOK)
	if _, err := io.CopyN(w, result.Output.File, result.Output.Ref.SizeBytes); err != nil {
		log.Printf("stream speech response %s: %v", requestID, err)
	}
}

func decodeSpeechJSON(w http.ResponseWriter, r *http.Request) (speechJSON, error) {
	mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" || params["charset"] != "" && !strings.EqualFold(params["charset"], "utf-8") {
		return speechJSON{}, &task.Error{Code: "invalid_request", Message: "Content-Type 必须是 UTF-8 application/json"}
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64*1024))
	if err != nil {
		return speechJSON{}, &task.Error{Code: "invalid_request", Message: "speech 请求无效或超过 64 KiB"}
	}
	if !utf8.Valid(data) {
		return speechJSON{}, &task.Error{Code: "invalid_request", Message: "speech 请求必须是 UTF-8"}
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return speechJSON{}, &task.Error{Code: "invalid_request", Message: "speech 请求必须是 JSON 对象"}
	}
	var request speechJSON
	request.ResponseFormat = "wav"
	request.Speed = 1
	seen := make(map[string]bool)
	for decoder.More() {
		token, err := decoder.Token()
		key, ok := token.(string)
		if err != nil || !ok {
			return speechJSON{}, &task.Error{Code: "invalid_request", Message: "speech 对象键无效"}
		}
		if seen[key] {
			return speechJSON{}, &task.Error{Code: "invalid_request", Message: key + " 字段不能重复"}
		}
		seen[key] = true
		var raw json.RawMessage
		if err := decoder.Decode(&raw); err != nil {
			return speechJSON{}, &task.Error{Code: "invalid_request", Message: key + " 字段 JSON 无效"}
		}
		switch key {
		case "model", "input", "voice", "response_format":
			var value string
			if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) || json.Unmarshal(raw, &value) != nil {
				return speechJSON{}, &task.Error{Code: "invalid_request", Message: key + " 必须是字符串"}
			}
			switch key {
			case "model":
				request.Model = value
			case "input":
				request.Input = value
			case "voice":
				request.Voice = value
			case "response_format":
				request.ResponseFormat = value
			}
		case "speed":
			if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) || json.Unmarshal(raw, &request.Speed) != nil ||
				math.IsNaN(request.Speed) || math.IsInf(request.Speed, 0) || request.Speed < 0.25 || request.Speed > 4 {
				return speechJSON{}, &task.Error{Code: "invalid_request", Message: "speed 必须是 0.25 到 4 的有限数值，且不能为 null"}
			}
		case "runtime_options":
			request.RuntimeOptions = raw
		default:
			return speechJSON{}, &task.Error{Code: "invalid_request", Message: "未知 speech 字段: " + key}
		}
	}
	if _, err := decoder.Token(); err != nil {
		return speechJSON{}, &task.Error{Code: "invalid_request", Message: "speech 对象未闭合"}
	}
	if token, err := decoder.Token(); !errors.Is(err, io.EOF) || token != nil {
		return speechJSON{}, &task.Error{Code: "invalid_request", Message: "speech 请求只能包含一个 JSON 对象"}
	}
	if !seen["model"] || request.Model == "" || !seen["voice"] || request.Voice == "" {
		return speechJSON{}, &task.Error{Code: "invalid_request", Message: "model 和 voice 必须是非空字符串", ModelID: request.Model}
	}
	if !seen["input"] || strings.TrimSpace(request.Input) == "" || strings.ContainsRune(request.Input, '\x00') ||
		utf8.RuneCountInString(request.Input) > 4096 {
		return speechJSON{}, &task.Error{Code: "invalid_request", Message: "input 必须是非空白、无 NUL 且不超过 4096 个 code point 的字符串", ModelID: request.Model}
	}
	if request.ResponseFormat != "wav" {
		return speechJSON{}, &task.Error{Code: "capability_unsupported", Message: "response_format 只支持 wav", ModelID: request.Model}
	}
	return request, nil
}

func readMultipartField(reader io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errors.New("multipart field exceeds size limit")
	}
	return data, nil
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
		var artifactErr *artifact.Error
		if errors.As(err, &artifactErr) {
			operationErr = &task.Error{Code: artifactErr.Code, Message: artifactErr.Message}
		} else {
			log.Printf("control operation: %v", err)
			writeError(w, http.StatusInternalServerError, "internal_error", "操作失败", "")
			return
		}
	}
	status := http.StatusInternalServerError
	switch operationErr.Code {
	case "invalid_request", "unsupported_option", "unauthorized_path":
		status = http.StatusBadRequest
	case "model_not_found", "task_not_found", "repository_not_found":
		status = http.StatusNotFound
	case "upstream_error":
		status = http.StatusBadGateway
	case "task_conflict", "instance_conflict", "model_loaded", "model_already_exists", "model_not_loaded", "model_not_downloaded", "cancelled":
		status = http.StatusConflict
	case "queue_full":
		status = http.StatusTooManyRequests
	case "unavailable", "worker_unavailable", "worker_not_ready", "worker_crashed":
		status = http.StatusServiceUnavailable
	case "queue_timeout", "inference_timeout":
		status = http.StatusGatewayTimeout
	case "artifact_too_large":
		status = http.StatusRequestEntityTooLarge
	case "capability_unsupported", "unsupported_audio_format", "inference_failed", "artifact_missing", "artifact_checksum_mismatch":
		status = http.StatusUnprocessableEntity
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
