package httpapi

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/wang-junjian/omniruntime/internal/artifact"
	"github.com/wang-junjian/omniruntime/internal/manifest"
	"github.com/wang-junjian/omniruntime/internal/runtime"
	"github.com/wang-junjian/omniruntime/internal/task"
)

const (
	maxChatBodyBytes   = 16 << 20
	maxChatImageBytes  = 12 << 20
	maxChatContentPart = 16
)

type chatJSON struct {
	Model       string
	Messages    []chatMessageJSON
	Temperature *float64
	TopP        *float64
	MaxTokens   *int32
	Stop        []string
}

type chatContentPartJSON struct {
	Type     string
	Text     string
	ImageURL string
}

type chatMessageJSON struct {
	Role    string
	Content string
	Parts   []chatContentPartJSON
}

func (r chatJSON) runtimeRequest(requestID string) runtime.ChatRequest {
	messages := make([]runtime.ChatMessage, len(r.Messages))
	for i, message := range r.Messages {
		parts := make([]runtime.ChatContentPart, len(message.Parts))
		for j, part := range message.Parts {
			parts[j] = runtime.ChatContentPart{Type: part.Type, Text: part.Text, ImageURL: part.ImageURL}
		}
		messages[i] = runtime.ChatMessage{Role: message.Role, Content: message.Content, Parts: parts}
	}
	return runtime.ChatRequest{
		ModelID: r.Model, RequestID: requestID, Messages: messages,
		Temperature: r.Temperature, TopP: r.TopP, MaxTokens: r.MaxTokens, Stop: append([]string(nil), r.Stop...),
	}
}

func chatHasImages(messages []chatMessageJSON) bool {
	for _, message := range messages {
		for _, part := range message.Parts {
			if part.Type == "image_url" {
				return true
			}
		}
	}
	return false
}

func decodeChatJSON(w http.ResponseWriter, r *http.Request) (chatJSON, error) {
	mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" || params["charset"] != "" && !strings.EqualFold(params["charset"], "utf-8") {
		return chatJSON{}, chatInvalid("Content-Type 必须是 UTF-8 application/json", "")
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxChatBodyBytes))
	if err != nil {
		return chatJSON{}, chatInvalid("chat 请求无效或超过 16 MiB", "")
	}
	if !utf8.Valid(data) {
		return chatJSON{}, chatInvalid("chat 请求必须是 UTF-8", "")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return chatJSON{}, chatInvalid("chat 请求必须是 JSON 对象", "")
	}
	var request chatJSON
	seen := make(map[string]bool)
	for decoder.More() {
		token, err := decoder.Token()
		key, ok := token.(string)
		if err != nil || !ok {
			return chatJSON{}, chatInvalid("chat 对象键无效", request.Model)
		}
		if seen[key] {
			return chatJSON{}, chatInvalid(key+" 字段不能重复", request.Model)
		}
		seen[key] = true
		var raw json.RawMessage
		if err := decoder.Decode(&raw); err != nil {
			return chatJSON{}, chatInvalid(key+" 字段 JSON 无效", request.Model)
		}
		if isNullJSON(raw) && key != "runtime_options" {
			return chatJSON{}, chatInvalid(key+" 不能为 null", request.Model)
		}
		switch key {
		case "model":
			value, err := requiredJSONString(raw)
			if err != nil || value == "" || strings.ContainsRune(value, '\x00') {
				return chatJSON{}, chatInvalid("model 必须是非空且无 NUL 的字符串", request.Model)
			}
			request.Model = value
		case "messages":
			messages, err := decodeChatMessages(raw, request.Model)
			if err != nil {
				return chatJSON{}, err
			}
			request.Messages = messages
		case "stream":
			var stream bool
			if err := json.Unmarshal(raw, &stream); err != nil {
				return chatJSON{}, chatInvalid("stream 必须是 true", request.Model)
			}
			if !stream {
				return chatJSON{}, chatUnsupported("只支持 stream: true", request.Model)
			}
		case "temperature":
			value, err := chatNumber(raw, 0, 2)
			if err != nil {
				return chatJSON{}, chatInvalid("temperature 必须是 0 到 2 的有限数值", request.Model)
			}
			request.Temperature = &value
		case "top_p":
			value, err := chatNumber(raw, 0, 1)
			if err != nil {
				return chatJSON{}, chatInvalid("top_p 必须是 0 到 1 的有限数值", request.Model)
			}
			request.TopP = &value
		case "max_tokens":
			value, err := chatMaxTokens(raw)
			if err != nil {
				return chatJSON{}, chatInvalid("max_tokens 必须是不超过 int32 上限的正整数", request.Model)
			}
			request.MaxTokens = &value
		case "stop":
			stop, err := decodeChatStop(raw)
			if err != nil {
				return chatJSON{}, chatInvalid("stop 必须是非空字符串或最多四个非空字符串", request.Model)
			}
			request.Stop = stop
		case "runtime_options":
			if isNullJSON(raw) {
				continue
			}
			var options map[string]json.RawMessage
			if err := json.Unmarshal(raw, &options); err != nil || options == nil {
				return chatJSON{}, chatInvalid("runtime_options 必须是对象或 null", request.Model)
			}
			if len(options) != 0 {
				return chatJSON{}, chatUnsupported("聊天不支持 per-request runtime_options", request.Model)
			}
		default:
			if knownUnsupportedChatField(key) {
				return chatJSON{}, chatUnsupported(key+" 字段尚未实现", request.Model)
			}
			return chatJSON{}, chatInvalid("未知 chat 字段: "+key, request.Model)
		}
	}
	if _, err := decoder.Token(); err != nil {
		return chatJSON{}, chatInvalid("chat 对象未闭合", request.Model)
	}
	if token, err := decoder.Token(); !errors.Is(err, io.EOF) || token != nil {
		return chatJSON{}, chatInvalid("chat 请求只能包含一个 JSON 对象", request.Model)
	}
	if !seen["model"] || !seen["messages"] {
		return chatJSON{}, chatInvalid("model 和 messages 必填", request.Model)
	}
	if !seen["stream"] {
		return chatJSON{}, chatUnsupported("只支持 stream: true", request.Model)
	}
	return request, nil
}

func decodeChatMessages(raw json.RawMessage, modelID string) ([]chatMessageJSON, error) {
	var encoded []json.RawMessage
	if err := json.Unmarshal(raw, &encoded); err != nil || encoded == nil || len(encoded) < 1 || len(encoded) > 64 {
		return nil, chatInvalid("messages 必须是包含 1 到 64 项的数组", modelID)
	}
	messages := make([]chatMessageJSON, len(encoded))
	hasContent := false
	for i, rawMessage := range encoded {
		message, err := decodeChatMessage(rawMessage, modelID)
		if err != nil {
			return nil, err
		}
		messages[i] = message
		hasContent = hasContent || strings.TrimSpace(message.Content) != ""
		for _, part := range message.Parts {
			hasContent = hasContent || strings.TrimSpace(part.Text) != "" || part.ImageURL != ""
		}
	}
	if !hasContent {
		return nil, chatInvalid("messages 至少需要一项非空白文本或一张图片", modelID)
	}
	return messages, nil
}

func decodeChatMessage(raw json.RawMessage, modelID string) (chatMessageJSON, error) {
	if isNullJSON(raw) {
		return chatMessageJSON{}, chatInvalid("message 不能为 null", modelID)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return chatMessageJSON{}, chatInvalid("message 必须是 JSON 对象", modelID)
	}
	var message chatMessageJSON
	seen := make(map[string]bool)
	for decoder.More() {
		token, err := decoder.Token()
		key, ok := token.(string)
		if err != nil || !ok {
			return chatMessageJSON{}, chatInvalid("message 对象键无效", modelID)
		}
		if seen[key] {
			return chatMessageJSON{}, chatInvalid("message."+key+" 字段不能重复", modelID)
		}
		seen[key] = true
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return chatMessageJSON{}, chatInvalid("message."+key+" 字段 JSON 无效", modelID)
		}
		if isNullJSON(value) {
			return chatMessageJSON{}, chatInvalid("message."+key+" 不能为 null", modelID)
		}
		switch key {
		case "role":
			role, err := requiredJSONString(value)
			if err != nil || role != "system" && role != "developer" && role != "user" && role != "assistant" {
				return chatMessageJSON{}, chatInvalid("message.role 必须是 system、developer、user 或 assistant", modelID)
			}
			message.Role = role
		case "content":
			content, parts, err := decodeChatContent(value, message.Role, modelID)
			if err != nil {
				return chatMessageJSON{}, err
			}
			message.Content = content
			message.Parts = parts
		default:
			if key == "name" || key == "tool_calls" || key == "tool_call_id" {
				return chatMessageJSON{}, chatUnsupported("message."+key+" 字段尚未实现", modelID)
			}
			return chatMessageJSON{}, chatInvalid("未知 message 字段: "+key, modelID)
		}
	}
	if _, err := decoder.Token(); err != nil {
		return chatMessageJSON{}, chatInvalid("message 对象未闭合", modelID)
	}
	if !seen["role"] || !seen["content"] {
		return chatMessageJSON{}, chatInvalid("message.role 和 message.content 必填", modelID)
	}
	if message.Role != "user" && chatHasImages([]chatMessageJSON{message}) {
		return chatMessageJSON{}, chatInvalid("图片只能放在 user 消息中", modelID)
	}
	return message, nil
}

func decodeChatContent(raw json.RawMessage, role, modelID string) (string, []chatContentPartJSON, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		content, err := requiredJSONString(raw)
		if err != nil || strings.ContainsRune(content, '\x00') {
			return "", nil, chatInvalid("message.content 必须是字符串或 content part 数组，且不能包含 NUL", modelID)
		}
		return content, nil, nil
	}
	var encoded []json.RawMessage
	if err := json.Unmarshal(raw, &encoded); err != nil || encoded == nil || len(encoded) < 1 || len(encoded) > maxChatContentPart {
		return "", nil, chatInvalid("多模态 content 必须包含 1 到 16 个 part", modelID)
	}
	parts := make([]chatContentPartJSON, len(encoded))
	for i, rawPart := range encoded {
		part, err := decodeChatContentPart(rawPart, role, modelID)
		if err != nil {
			return "", nil, err
		}
		parts[i] = part
	}
	return "", parts, nil
}

func decodeChatContentPart(raw json.RawMessage, role, modelID string) (chatContentPartJSON, error) {
	fields, err := decodeAudioStreamObject(raw)
	if err != nil {
		return chatContentPartJSON{}, chatInvalid("content part 必须是无重复键的 JSON 对象", modelID)
	}
	kind, err := audioStreamString(fields, "type", true)
	if err != nil {
		return chatContentPartJSON{}, chatInvalid("content part.type 必须是 text 或 image_url", modelID)
	}
	switch kind {
	case "text":
		if err := audioStreamKnownFields(fields, "type", "text"); err != nil {
			return chatContentPartJSON{}, chatInvalid("text part 只能包含 type 和 text", modelID)
		}
		text, err := audioStreamString(fields, "text", true)
		if err != nil || strings.ContainsRune(text, '\x00') {
			return chatContentPartJSON{}, chatInvalid("text part.text 必须是无 NUL 的字符串", modelID)
		}
		return chatContentPartJSON{Type: kind, Text: text}, nil
	case "image_url":
		if err := audioStreamKnownFields(fields, "type", "image_url"); err != nil {
			return chatContentPartJSON{}, chatInvalid("image_url part 只能包含 type 和 image_url", modelID)
		}
		image, err := audioStreamObjectField(fields, "image_url", true)
		if err != nil || audioStreamKnownFields(image, "url") != nil {
			return chatContentPartJSON{}, chatInvalid("image_url 只能包含 url", modelID)
		}
		url, err := audioStreamString(image, "url", true)
		if err != nil || !validChatImageURL(url) {
			return chatContentPartJSON{}, chatInvalid("图片 url 必须是非空、有效且不超过 12 MiB 的 PNG/JPEG base64 data URL", modelID)
		}
		return chatContentPartJSON{Type: kind, ImageURL: url}, nil
	default:
		return chatContentPartJSON{}, chatInvalid("content part.type 必须是 text 或 image_url", modelID)
	}
}

func validChatImageURL(url string) bool {
	prefixEnd := strings.Index(url, ";base64,")
	if prefixEnd < 0 || url[:prefixEnd] != "data:image/png" && url[:prefixEnd] != "data:image/jpeg" {
		return false
	}
	encoded := url[prefixEnd+len(";base64,"):]
	if encoded == "" || len(encoded) > base64.StdEncoding.EncodedLen(maxChatImageBytes) {
		return false
	}
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	return err == nil && len(decoded) > 0 && len(decoded) <= maxChatImageBytes
}

func requiredJSONString(raw json.RawMessage) (string, error) {
	if isNullJSON(raw) {
		return "", errors.New("null string")
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", err
	}
	return value, nil
}

func chatNumber(raw json.RawMessage, minimum, maximum float64) (float64, error) {
	var value float64
	if err := json.Unmarshal(raw, &value); err != nil || math.IsNaN(value) || math.IsInf(value, 0) || value < minimum || value > maximum {
		return 0, errors.New("number outside supported range")
	}
	return value, nil
}

func chatMaxTokens(raw json.RawMessage) (int32, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return 0, err
	}
	number, ok := value.(json.Number)
	if !ok {
		return 0, errors.New("not a number")
	}
	parsed, err := number.Int64()
	if err != nil || parsed < 1 || parsed > math.MaxInt32 {
		return 0, errors.New("not a positive int32")
	}
	return int32(parsed), nil
}

func decodeChatStop(raw json.RawMessage) ([]string, error) {
	if value, err := requiredJSONString(raw); err == nil {
		if value == "" || strings.ContainsRune(value, '\x00') {
			return nil, errors.New("empty stop string")
		}
		return []string{value}, nil
	}
	var encoded []json.RawMessage
	if err := json.Unmarshal(raw, &encoded); err != nil || encoded == nil || len(encoded) > 4 {
		return nil, errors.New("invalid stop array")
	}
	stop := make([]string, len(encoded))
	for i, rawValue := range encoded {
		value, err := requiredJSONString(rawValue)
		if err != nil || value == "" || strings.ContainsRune(value, '\x00') {
			return nil, errors.New("invalid stop string")
		}
		stop[i] = value
	}
	return stop, nil
}

func knownUnsupportedChatField(key string) bool {
	switch key {
	case "tools", "tool_choice", "response_format", "n", "logprobs", "top_logprobs", "stream_options", "modalities", "audio", "functions", "function_call", "presence_penalty", "frequency_penalty", "logit_bias", "parallel_tool_calls", "seed", "user":
		return true
	default:
		return false
	}
}

func isNullJSON(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

type chatCompletionChunk struct {
	ID      string             `json:"id"`
	Object  string             `json:"object"`
	Created int64              `json:"created"`
	Model   string             `json:"model"`
	Choices []chatPublicChoice `json:"choices"`
}

type chatPublicChoice struct {
	Index        int             `json:"index"`
	Delta        chatPublicDelta `json:"delta"`
	FinishReason *string         `json:"finish_reason"`
}

type chatPublicDelta struct {
	Role    string  `json:"role,omitempty"`
	Content *string `json:"content,omitempty"`
}

func (h *Handler) chat(w http.ResponseWriter, r *http.Request) {
	request, err := decodeChatJSON(w, r)
	if err != nil {
		writeOperationError(w, err)
		return
	}
	item, found := h.service.ModelManifest(request.Model)
	if !found {
		writeError(w, http.StatusNotFound, "model_not_found", "模型不存在", request.Model)
		return
	}
	if item.Capability != manifest.CapabilityLLM || item.Runtime != manifest.RuntimeGGUF || (item.Layout != manifest.LayoutGGUFSingleFile && item.Layout != manifest.LayoutGGUFMultimodal) {
		writeError(w, http.StatusUnprocessableEntity, "capability_unsupported", "该模型不是 GGUF LLM 模型", request.Model)
		return
	}
	if chatHasImages(request.Messages) && !item.Capabilities.SupportsInput(manifest.InputImage) {
		writeError(w, http.StatusUnprocessableEntity, "capability_unsupported", "该模型不支持图像输入", request.Model)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "internal_error", "响应不支持 SSE flush", request.Model)
		return
	}
	requestID, err := artifact.NewRequestID()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", "生成请求 ID 失败", request.Model)
		return
	}
	stream, metadata, err := h.runtime.Chat(r.Context(), request.runtimeRequest(requestID))
	if err != nil {
		writeOperationError(w, err)
		return
	}
	defer stream.Close()

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.Header().Set("X-OmniRuntime-Request-Id", requestID)
	w.Header().Set("X-OmniRuntime-Instance-Id", metadata.InstanceID)
	w.Header().Set("X-OmniRuntime-Queue-Ms", fmt.Sprintf("%d", metadata.QueueMS))
	w.Header().Set("X-OmniRuntime-Implementation", metadata.Implementation)
	w.WriteHeader(http.StatusOK)
	controller := http.NewResponseController(w)
	created := time.Now().Unix()
	for {
		delta, err := stream.Next(r.Context())
		if errors.Is(err, io.EOF) {
			_ = writeChatSSE(w, controller, flusher, []byte("[DONE]"))
			return
		}
		if err != nil {
			if r.Context().Err() != nil {
				return
			}
			var operationErr *task.Error
			if !errors.As(err, &operationErr) {
				operationErr = &task.Error{Code: "internal_error", Message: "chat 流式响应失败", ModelID: request.Model}
			}
			encoded, marshalErr := json.Marshal(errorBody{Error: *operationErr})
			if marshalErr == nil {
				_ = writeChatSSE(w, controller, flusher, encoded)
			}
			return
		}
		if r.Context().Err() != nil {
			return
		}
		publicDelta := chatPublicDelta{Role: delta.Role}
		content := delta.Content
		if delta.Role != "" || delta.Content != "" || delta.FinishReason == "" {
			publicDelta.Content = &content
		}
		var finishReason *string
		if delta.FinishReason != "" {
			finishReason = &delta.FinishReason
		}
		chunk := chatCompletionChunk{
			ID: "chatcmpl-" + requestID, Object: "chat.completion.chunk", Created: created, Model: request.Model,
			Choices: []chatPublicChoice{{Index: 0, Delta: publicDelta, FinishReason: finishReason}},
		}
		encoded, err := json.Marshal(chunk)
		if err != nil || writeChatSSE(w, controller, flusher, encoded) != nil {
			return
		}
	}
}

func writeChatSSE(w io.Writer, controller *http.ResponseController, flusher http.Flusher, data []byte) error {
	if err := controller.SetWriteDeadline(time.Now().Add(10 * time.Second)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return err
	}
	if _, err := fmt.Fprintf(w, "data: %s\n\n", data); err != nil {
		return err
	}
	flusher.Flush()
	return nil
}

func chatInvalid(message, modelID string) error {
	return &task.Error{Code: "invalid_request", Message: message, ModelID: modelID}
}

func chatUnsupported(message, modelID string) error {
	return &task.Error{Code: "capability_unsupported", Message: message, ModelID: modelID}
}
