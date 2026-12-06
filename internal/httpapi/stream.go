package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/wang-junjian/omniruntime/internal/artifact"
	"github.com/wang-junjian/omniruntime/internal/manifest"
	"github.com/wang-junjian/omniruntime/internal/runtime"
	"github.com/wang-junjian/omniruntime/internal/task"
	"github.com/wang-junjian/omniruntime/internal/websocket"
)

const (
	audioStreamProtocol          = "omniruntime.v1"
	audioStreamMaxTextBytes      = 16 << 20
	audioStreamMaxCreditBytes    = 16 << 20
	audioStreamStartTimeout      = 10 * time.Second
	audioStreamBackpressureLimit = 10 * time.Second
)

var (
	errAudioStreamClientGone = errors.New("audio stream client disconnected")
	errAudioStreamCancelled  = errors.New("audio stream cancelled")
)

type audioStreamProtocolFailure struct{ code int }

func (e *audioStreamProtocolFailure) Error() string { return "audio stream protocol failure" }

type audioStreamStart struct {
	RequestID   string
	ModelID     string
	Chat        chatJSON
	QueueMS     int64
	InferenceMS int64
	Credit      int64
}

type audioStreamControl struct {
	kind       string
	additional int64
}

type audioStreamControlResult struct {
	control audioStreamControl
	err     error
}

type audioStreamSession struct {
	handler  *Handler
	conn     *websocket.Conn
	start    audioStreamStart
	ctx      context.Context
	cancel   context.CancelCauseFunc
	controls chan audioStreamControlResult
	instance atomic.Value
	sequence int64
}

func (h *Handler) audioStream(w http.ResponseWriter, r *http.Request) {
	conn, err := websocket.Upgrade(w, r, audioStreamProtocol)
	if err != nil {
		if errors.Is(err, websocket.ErrHandshake) {
			writeError(w, http.StatusBadRequest, "invalid_request", "必须使用 omniruntime.v1 WebSocket Upgrade", "")
		} else {
			log.Printf("upgrade audio stream: %v", err)
		}
		return
	}
	defer conn.CloseNetwork()

	start, closeCode, err := readAudioStreamStart(conn)
	if err != nil {
		if closeCode != 0 {
			_ = conn.Close(closeCode, "")
		}
		return
	}
	ctx, cancel := context.WithCancelCause(r.Context())
	defer cancel(nil)
	session := &audioStreamSession{
		handler: h, conn: conn, start: start, ctx: ctx, cancel: cancel,
		controls: make(chan audioStreamControlResult, 1),
	}
	go session.readControls()

	stream, metadata, err := h.openAudioStream(ctx, start)
	if err != nil {
		session.finishOpenError(err)
		return
	}
	defer stream.Close()
	session.instance.Store(metadata.InstanceID)
	if err := session.writeFrame("accepted", metadata.InstanceID, nil); err != nil {
		return
	}
	session.run(stream, metadata)
}

func readAudioStreamStart(conn *websocket.Conn) (audioStreamStart, int, error) {
	_ = conn.SetReadDeadline(time.Now().Add(audioStreamStartTimeout))
	opcode, payload, err := conn.ReadMessage(audioStreamMaxTextBytes)
	_ = conn.SetReadDeadline(time.Time{})
	if err != nil {
		return audioStreamStart{}, audioStreamReadCloseCode(err, true), err
	}
	if opcode != websocket.TextMessage {
		return audioStreamStart{}, 4001, errors.New("start must be a text frame")
	}
	fields, err := decodeAudioStreamObject(payload)
	if err != nil {
		return audioStreamStart{}, 4001, err
	}
	protocolVersion, err := audioStreamString(fields, "protocol_version", true)
	if err != nil {
		return audioStreamStart{}, 4001, err
	}
	if protocolVersion != "1.0" {
		return audioStreamStart{}, 4000, errors.New("unsupported protocol version")
	}
	start, closeCode, err := parseAudioStreamStart(fields)
	return start, closeCode, err
}

func parseAudioStreamStart(fields map[string]json.RawMessage) (audioStreamStart, int, error) {
	invalid := func(err error) (audioStreamStart, int, error) {
		return audioStreamStart{}, 4001, err
	}
	if err := audioStreamKnownFields(fields, "type", "protocol_version", "request_id", "idempotency_key", "model", "capability", "input", "standard_options", "runtime_options", "deadlines", "initial_credit_bytes"); err != nil {
		return invalid(err)
	}
	kind, err := audioStreamString(fields, "type", true)
	if err != nil || kind != "start" {
		return invalid(errors.New("first frame must be start"))
	}
	requestID, err := audioStreamString(fields, "request_id", true)
	if err != nil || !artifact.ValidRequestID(requestID) {
		return invalid(errors.New("invalid stream request_id"))
	}
	idempotencyKey, err := audioStreamString(fields, "idempotency_key", true)
	if err != nil || idempotencyKey != requestID {
		return invalid(errors.New("idempotency_key must equal request_id"))
	}
	modelID, err := audioStreamString(fields, "model", true)
	if err != nil || modelID == "" || strings.ContainsRune(modelID, '\x00') {
		return invalid(errors.New("invalid stream model"))
	}
	capability, err := audioStreamString(fields, "capability", true)
	if err != nil || capability != string(manifest.CapabilityLLM) {
		return invalid(errors.New("stream capability must be llm"))
	}
	credit, err := audioStreamInteger(fields, "initial_credit_bytes", true)
	if err != nil || credit < 0 {
		return invalid(errors.New("invalid initial_credit_bytes"))
	}
	if credit > audioStreamMaxCreditBytes {
		return audioStreamStart{}, 4002, errors.New("initial credit exceeds limit")
	}

	var chat chatJSON
	chat.Model = modelID
	input, err := audioStreamObjectField(fields, "input", true)
	if err != nil || len(input) != 1 {
		return invalid(errors.New("input must contain only messages"))
	}
	messages, err := decodeChatMessages(input["messages"], modelID)
	if err != nil {
		return invalid(err)
	}
	for _, message := range messages {
		chat.Messages = append(chat.Messages, chatMessageJSON{Role: message.Role, Content: message.Content, Parts: message.Parts})
	}
	standardOptions, err := audioStreamObjectField(fields, "standard_options", false)
	if err != nil {
		return invalid(err)
	}
	if err := parseAudioStreamStandardOptions(standardOptions, &chat); err != nil {
		return invalid(err)
	}
	if err := validateAudioStreamRuntimeOptions(fields["runtime_options"]); err != nil {
		return invalid(err)
	}
	queueMS, inferenceMS, err := parseAudioStreamDeadlines(fields["deadlines"])
	if err != nil {
		return invalid(err)
	}
	return audioStreamStart{RequestID: requestID, ModelID: modelID, Chat: chat, QueueMS: queueMS, InferenceMS: inferenceMS, Credit: credit}, 0, nil
}

func parseAudioStreamStandardOptions(fields map[string]json.RawMessage, chat *chatJSON) error {
	if err := audioStreamKnownFields(fields, "temperature", "top_p", "max_tokens", "stop"); err != nil {
		return err
	}
	for key, raw := range fields {
		if isNullJSON(raw) {
			return errors.New("standard option cannot be null")
		}
		switch key {
		case "temperature":
			value, err := chatNumber(raw, 0, 2)
			if err != nil {
				return errors.New("invalid temperature")
			}
			chat.Temperature = &value
		case "top_p":
			value, err := chatNumber(raw, 0, 1)
			if err != nil {
				return errors.New("invalid top_p")
			}
			chat.TopP = &value
		case "max_tokens":
			value, err := chatMaxTokens(raw)
			if err != nil {
				return errors.New("invalid max_tokens")
			}
			chat.MaxTokens = &value
		case "stop":
			value, err := decodeChatStop(raw)
			if err != nil {
				return errors.New("invalid stop")
			}
			chat.Stop = value
		}
	}
	return nil
}

func validateAudioStreamRuntimeOptions(raw json.RawMessage) error {
	if len(raw) == 0 || isNullJSON(raw) {
		return nil
	}
	options, err := decodeAudioStreamObject(raw)
	if err != nil || len(options) != 0 {
		return errors.New("runtime_options must be null or an empty object")
	}
	return nil
}

func parseAudioStreamDeadlines(raw json.RawMessage) (int64, int64, error) {
	fields, err := decodeAudioStreamObject(raw)
	if err != nil {
		return 0, 0, errors.New("deadlines must be an object")
	}
	if err := audioStreamKnownFields(fields, "queue_timeout_ms", "inference_timeout_ms"); err != nil {
		return 0, 0, err
	}
	queueMS, err := audioStreamInteger(fields, "queue_timeout_ms", true)
	if err != nil || queueMS < 1 || queueMS > 600000 {
		return 0, 0, errors.New("invalid queue_timeout_ms")
	}
	inferenceMS, err := audioStreamInteger(fields, "inference_timeout_ms", true)
	if err != nil || inferenceMS < 1 || inferenceMS > 600000 {
		return 0, 0, errors.New("invalid inference_timeout_ms")
	}
	return queueMS, inferenceMS, nil
}

func (h *Handler) openAudioStream(ctx context.Context, start audioStreamStart) (*runtime.ChatStream, runtime.ChatMetadata, error) {
	item, found := h.service.ModelManifest(start.ModelID)
	if !found {
		return nil, runtime.ChatMetadata{}, &task.Error{Code: "model_not_found", Message: "模型不存在", ModelID: start.ModelID}
	}
	if item.Capability != manifest.CapabilityLLM || item.Runtime != manifest.RuntimeGGUF || (item.Layout != manifest.LayoutGGUFSingleFile && item.Layout != manifest.LayoutGGUFMultimodal) {
		return nil, runtime.ChatMetadata{}, &task.Error{Code: "capability_unsupported", Message: "当前自定义流只支持 GGUF LLM", ModelID: start.ModelID}
	}
	if chatHasImages(start.Chat.Messages) && !item.Capabilities.SupportsInput(manifest.InputImage) {
		return nil, runtime.ChatMetadata{}, &task.Error{Code: "capability_unsupported", Message: "该模型不支持图像输入", ModelID: start.ModelID}
	}
	request := start.Chat.runtimeRequest(start.RequestID)
	request.QueueTimeout = time.Duration(start.QueueMS) * time.Millisecond
	request.InferenceTimeout = time.Duration(start.InferenceMS) * time.Millisecond
	return h.runtime.Chat(ctx, request)
}

func (s *audioStreamSession) readControls() {
	for {
		opcode, payload, err := s.conn.ReadMessage(audioStreamMaxTextBytes)
		if err != nil {
			s.reportControlError(err)
			return
		}
		if opcode != websocket.TextMessage {
			s.reportControlError(&audioStreamProtocolFailure{code: 4001})
			return
		}
		fields, err := decodeAudioStreamObject(payload)
		if err == nil {
			var protocolVersion string
			protocolVersion, err = audioStreamString(fields, "protocol_version", true)
			if err == nil && protocolVersion != "1.0" {
				err = &audioStreamProtocolFailure{code: 4000}
			}
		}
		var control audioStreamControl
		if err == nil {
			control, err = s.parseControl(fields)
		}
		if err != nil {
			s.reportControlError(err)
			return
		}
		select {
		case s.controls <- audioStreamControlResult{control: control}:
		case <-s.ctx.Done():
			return
		}
		if control.kind == "cancel" {
			s.cancel(errAudioStreamCancelled)
			return
		}
	}
}

func (s *audioStreamSession) parseControl(fields map[string]json.RawMessage) (audioStreamControl, error) {
	kind, err := audioStreamString(fields, "type", true)
	if err != nil || kind != "credit" && kind != "cancel" {
		return audioStreamControl{}, &audioStreamProtocolFailure{code: 4001}
	}
	allowed := []string{"type", "protocol_version", "request_id", "model_instance_id"}
	if kind == "credit" {
		allowed = append(allowed, "additional_bytes")
	}
	if err := audioStreamKnownFields(fields, allowed...); err != nil {
		return audioStreamControl{}, &audioStreamProtocolFailure{code: 4001}
	}
	requestID, requestErr := audioStreamString(fields, "request_id", true)
	instanceID, instanceErr := audioStreamString(fields, "model_instance_id", true)
	knownInstance, _ := s.instance.Load().(string)
	if requestErr != nil || instanceErr != nil || requestID != s.start.RequestID || instanceID == "" || instanceID != knownInstance {
		return audioStreamControl{}, &audioStreamProtocolFailure{code: 4001}
	}
	control := audioStreamControl{kind: kind}
	if kind == "credit" {
		additional, err := audioStreamInteger(fields, "additional_bytes", true)
		if err != nil || additional < 1 {
			return audioStreamControl{}, &audioStreamProtocolFailure{code: 4001}
		}
		control.additional = additional
	}
	return control, nil
}

func (s *audioStreamSession) reportControlError(err error) {
	select {
	case s.controls <- audioStreamControlResult{err: err}:
	default:
	}
	var protocolErr *audioStreamProtocolFailure
	if errors.As(err, &protocolErr) {
		s.cancel(err)
		return
	}
	var transportErr *websocket.ProtocolError
	if errors.As(err, &transportErr) {
		s.cancel(&audioStreamProtocolFailure{code: audioStreamReadCloseCode(err, false)})
		return
	}
	s.cancel(errAudioStreamClientGone)
}

func (s *audioStreamSession) run(stream *runtime.ChatStream, metadata runtime.ChatMetadata) {
	started := time.Now()
	credit := s.start.Credit
	finishReason := ""
	var firstOutputMS int64 = -1
	for {
		delta, err := stream.Next(s.ctx)
		var controlsOK bool
		credit, controlsOK = s.drainControls(metadata.InstanceID, credit)
		if !controlsOK {
			return
		}
		if errors.Is(err, io.EOF) {
			metrics := audioStreamMetrics{
				QueueMS: metadata.QueueMS, InferenceMS: time.Since(started).Milliseconds(), TimeToFirstOutputMS: firstOutputMS,
			}
			if metrics.TimeToFirstOutputMS < 0 {
				metrics.TimeToFirstOutputMS = 0
			}
			output := map[string]any{"artifacts": []any{}, "usage": map[string]any{}, "finish_reason": finishReason}
			if err := s.writeFrame("completed", metadata.InstanceID, map[string]any{"output": output, "metrics": metrics}); err != nil {
				return
			}
			_ = s.conn.Close(1000, "")
			return
		}
		if err != nil {
			s.finishStreamError(err, metadata.InstanceID)
			return
		}
		if delta.FinishReason != "" {
			finishReason = delta.FinishReason
		}
		if delta.Content == "" {
			continue
		}
		blockedSince := time.Now()
		for int64(len(delta.Content)) > credit {
			remaining := audioStreamBackpressureLimit - time.Since(blockedSince)
			if remaining <= 0 {
				s.finishStreamError(&task.Error{Code: "backpressure_timeout", Message: "下游未及时提供 credit", ModelID: s.start.ModelID}, metadata.InstanceID)
				return
			}
			timer := time.NewTimer(remaining)
			select {
			case result := <-s.controls:
				timer.Stop()
				var controlOK bool
				credit, controlOK = s.applyControl(result, metadata.InstanceID, credit)
				if !controlOK {
					return
				}
			case <-timer.C:
				s.finishStreamError(&task.Error{Code: "backpressure_timeout", Message: "下游未及时提供 credit", ModelID: s.start.ModelID}, metadata.InstanceID)
				return
			case <-s.ctx.Done():
				s.finishStreamError(s.ctx.Err(), metadata.InstanceID)
				return
			}
		}
		credit -= int64(len(delta.Content))
		if firstOutputMS < 0 {
			firstOutputMS = time.Since(started).Milliseconds()
		}
		if err := s.writeFrame("text_delta", metadata.InstanceID, map[string]any{"text": delta.Content, "byte_length": len(delta.Content)}); err != nil {
			return
		}
	}
}

func (s *audioStreamSession) drainControls(instanceID string, credit int64) (int64, bool) {
	for {
		select {
		case result := <-s.controls:
			var ok bool
			credit, ok = s.applyControl(result, instanceID, credit)
			if !ok {
				return credit, false
			}
		default:
			return credit, true
		}
	}
}

func (s *audioStreamSession) applyControl(result audioStreamControlResult, instanceID string, credit int64) (int64, bool) {
	if result.err != nil {
		s.finishControlError(result.err, instanceID)
		return credit, false
	}
	if result.control.kind == "cancel" {
		s.finishStreamError(&task.Error{Code: "cancelled", Message: "请求已取消", ModelID: s.start.ModelID}, instanceID)
		return credit, false
	}
	if result.control.additional > audioStreamMaxCreditBytes-credit {
		s.closeProtocol(4002)
		return credit, false
	}
	return credit + result.control.additional, true
}

type audioStreamMetrics struct {
	QueueMS             int64 `json:"queue_ms"`
	InferenceMS         int64 `json:"inference_ms"`
	TimeToFirstOutputMS int64 `json:"time_to_first_output_ms"`
}

func (s *audioStreamSession) finishOpenError(err error) {
	if s.finishIfControlStopped("") {
		return
	}
	instanceID := s.handler.runtime.View(s.start.ModelID).InstanceID
	if writeErr := s.writeError(err, instanceID); writeErr == nil {
		_ = s.conn.Close(1000, "")
	}
}

func (s *audioStreamSession) finishStreamError(err error, instanceID string) {
	if s.finishIfControlStopped(instanceID) {
		return
	}
	if writeErr := s.writeError(err, instanceID); writeErr == nil {
		_ = s.conn.Close(1000, "")
	}
}

func (s *audioStreamSession) finishControlError(err error, instanceID string) {
	var protocolErr *audioStreamProtocolFailure
	if errors.As(err, &protocolErr) {
		s.closeProtocol(protocolErr.code)
		return
	}
	s.cancel(err)
	s.finishIfControlStopped(instanceID)
}

func (s *audioStreamSession) finishIfControlStopped(instanceID string) bool {
	cause := context.Cause(s.ctx)
	if cause == nil {
		return false
	}
	var protocolErr *audioStreamProtocolFailure
	if errors.As(cause, &protocolErr) {
		s.closeProtocol(protocolErr.code)
		return true
	}
	if errors.Is(cause, errAudioStreamCancelled) {
		if err := s.writeError(&task.Error{Code: "cancelled", Message: "请求已取消", ModelID: s.start.ModelID}, instanceID); err == nil {
			_ = s.conn.Close(1000, "")
		}
		return true
	}
	return true
}

func (s *audioStreamSession) closeProtocol(code int) {
	_ = s.conn.Close(code, "")
}

func (s *audioStreamSession) writeError(err error, instanceID string) error {
	var operationErr *task.Error
	if !errors.As(err, &operationErr) {
		operationErr = &task.Error{Code: "internal_error", Message: "自定义流式请求失败", ModelID: s.start.ModelID}
	}
	return s.writeFrame("error", instanceID, map[string]any{"error": operationErr})
}

func (s *audioStreamSession) writeFrame(kind, instanceID string, fields map[string]any) error {
	s.sequence++
	payload := map[string]any{
		"type": kind, "protocol_version": "1.0", "request_id": s.start.RequestID,
		"model_instance_id": instanceID, "sequence": s.sequence,
	}
	for key, value := range fields {
		payload[key] = value
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return s.conn.WriteMessage(websocket.TextMessage, encoded)
}

func audioStreamReadCloseCode(err error, starting bool) int {
	var protocolErr *websocket.ProtocolError
	if errors.As(err, &protocolErr) {
		if protocolErr.Code == 1009 {
			return 4002
		}
		return 4001
	}
	var networkErr net.Error
	if starting && errors.As(err, &networkErr) && networkErr.Timeout() {
		return 4003
	}
	return 4001
}

func decodeAudioStreamObject(data []byte) (map[string]json.RawMessage, error) {
	if !json.Valid(data) {
		return nil, errors.New("invalid JSON frame")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return nil, errors.New("frame must be a JSON object")
	}
	fields := make(map[string]json.RawMessage)
	for decoder.More() {
		token, err := decoder.Token()
		key, ok := token.(string)
		if err != nil || !ok {
			return nil, errors.New("invalid frame key")
		}
		if _, duplicate := fields[key]; duplicate {
			return nil, fmt.Errorf("duplicate frame field %s", key)
		}
		var raw json.RawMessage
		if err := decoder.Decode(&raw); err != nil {
			return nil, err
		}
		fields[key] = raw
	}
	if _, err := decoder.Token(); err != nil {
		return nil, err
	}
	if token, err := decoder.Token(); !errors.Is(err, io.EOF) || token != nil {
		return nil, errors.New("frame must contain one JSON object")
	}
	return fields, nil
}

func audioStreamKnownFields(fields map[string]json.RawMessage, allowed ...string) error {
	known := make(map[string]bool, len(allowed))
	for _, key := range allowed {
		known[key] = true
	}
	for key := range fields {
		if !known[key] {
			return fmt.Errorf("unknown stream field %s", key)
		}
	}
	return nil
}

func audioStreamString(fields map[string]json.RawMessage, key string, required bool) (string, error) {
	raw, found := fields[key]
	if !found {
		if required {
			return "", fmt.Errorf("missing %s", key)
		}
		return "", nil
	}
	return requiredJSONString(raw)
}

func audioStreamInteger(fields map[string]json.RawMessage, key string, required bool) (int64, error) {
	raw, found := fields[key]
	if !found {
		if required {
			return 0, fmt.Errorf("missing %s", key)
		}
		return 0, nil
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return 0, err
	}
	number, ok := value.(json.Number)
	if !ok {
		return 0, errors.New("not an integer")
	}
	return number.Int64()
}

func audioStreamObjectField(fields map[string]json.RawMessage, key string, required bool) (map[string]json.RawMessage, error) {
	raw, found := fields[key]
	if !found {
		if required {
			return nil, fmt.Errorf("missing %s", key)
		}
		return map[string]json.RawMessage{}, nil
	}
	return decodeAudioStreamObject(raw)
}
