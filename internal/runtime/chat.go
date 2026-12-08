package runtime

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/wang-junjian/omniruntime/internal/artifact"
	"github.com/wang-junjian/omniruntime/internal/llama"
	"github.com/wang-junjian/omniruntime/internal/manifest"
	"github.com/wang-junjian/omniruntime/internal/task"
)

// ChatContentPart is one validated text or inline-image part.
type ChatContentPart struct {
	Type     string
	Text     string
	ImageURL string
}

// ChatMessage is one validated text or multimodal message in a chat request.
type ChatMessage struct {
	Role    string
	Content string
	Parts   []ChatContentPart
}

// ChatRequest is the runtime-owned form of one validated streaming chat request.
type ChatRequest struct {
	ModelID          string
	RequestID        string
	Messages         []ChatMessage
	Temperature      *float64
	TopP             *float64
	MaxTokens        *int32
	Stop             []string
	QueueTimeout     time.Duration
	InferenceTimeout time.Duration
}

// ChatDelta is one validated upstream content or terminal delta.
type ChatDelta struct {
	Role         string
	Content      string
	FinishReason string
}

// ChatMetadata identifies the instance that owns a chat stream.
type ChatMetadata struct {
	RequestID      string
	InstanceID     string
	Implementation string
	QueueMS        int64
}

// ChatStream is a pull stream whose upstream reader owns the execution lease.
type ChatStream struct {
	events      chan ChatDelta
	terminal    chan struct{}
	done        chan struct{}
	ctx         context.Context
	cancel      context.CancelFunc
	instance    *Instance
	terminalErr error
}

// Next returns the next delta without publishing events learned after cancellation.
func (s *ChatStream) Next(ctx context.Context) (ChatDelta, error) {
	if err := s.contextError(); err != nil {
		return ChatDelta{}, err
	}
	select {
	case delta := <-s.events:
		if err := s.contextError(); err != nil {
			return ChatDelta{}, err
		}
		return delta, nil
	default:
	}
	select {
	case delta := <-s.events:
		if err := s.contextError(); err != nil {
			return ChatDelta{}, err
		}
		return delta, nil
	case <-s.terminal:
		select {
		case delta := <-s.events:
			if err := s.contextError(); err != nil {
				return ChatDelta{}, err
			}
			return delta, nil
		default:
		}
		if s.terminalErr != nil {
			return ChatDelta{}, s.terminalErr
		}
		return ChatDelta{}, io.EOF
	case <-ctx.Done():
		s.cancel()
		return ChatDelta{}, contextError(ctx, "inference_timeout", "推理执行超时", s.instance.ModelID)
	}
}

// Close requests cancellation. Done reports when background cleanup has finished.
func (s *ChatStream) Close() {
	s.cancel()
}

// Done closes after the upstream reader exits and releases its execution lease.
func (s *ChatStream) Done() <-chan struct{} {
	return s.done
}

func (s *ChatStream) contextError() error {
	if s.ctx.Err() == nil {
		return nil
	}
	return contextError(s.ctx, "inference_timeout", "推理执行超时", s.instance.ModelID)
}

// Chat acquires the sole LLM execution slot and starts one real upstream stream.
func (m *Manager) Chat(ctx context.Context, request ChatRequest) (*ChatStream, ChatMetadata, error) {
	if !artifact.ValidRequestID(request.RequestID) || len(request.Messages) == 0 {
		return nil, ChatMetadata{}, &task.Error{Code: "invalid_request", Message: "chat 请求参数无效", ModelID: request.ModelID}
	}
	queueTimeout := m.config.QueueTimeout
	if request.QueueTimeout > 0 && request.QueueTimeout < queueTimeout {
		queueTimeout = request.QueueTimeout
	}
	inferenceTimeout := m.config.InferTimeout
	if request.InferenceTimeout > 0 && request.InferenceTimeout < inferenceTimeout {
		inferenceTimeout = request.InferenceTimeout
	}
	lease, queueMS, err := m.acquireExecutionWithTimeout(ctx, request.ModelID, manifest.CapabilityLLM, "", "", queueTimeout)
	if err != nil {
		return nil, ChatMetadata{}, err
	}
	instance := lease.instance
	if instance.backend.kind != backendLlama || instance.backend.llama == nil {
		lease.release(nil)
		return nil, ChatMetadata{}, &task.Error{Code: "capability_unsupported", Message: "模型没有直接 llama 后端", ModelID: request.ModelID}
	}
	messages := make([]llama.Message, len(request.Messages))
	for i, message := range request.Messages {
		var content any = message.Content
		if len(message.Parts) > 0 {
			parts := make([]llama.ContentPart, len(message.Parts))
			for j, part := range message.Parts {
				parts[j] = llama.ContentPart{Type: part.Type, Text: part.Text}
				if part.ImageURL != "" {
					parts[j].ImageURL = &llama.ImageURL{URL: part.ImageURL}
				}
			}
			content = parts
		}
		messages[i] = llama.Message{Role: message.Role, Content: content}
	}
	streamCtx, cancel := context.WithTimeout(ctx, inferenceTimeout)
	body, err := instance.backend.llama.Chat(streamCtx, llama.ChatRequest{
		Model: instance.ID, Messages: messages, Stream: true,
		Temperature: request.Temperature, TopP: request.TopP, MaxTokens: request.MaxTokens,
		Stop: append([]string(nil), request.Stop...),
	})
	if err != nil {
		requestErr := m.llamaHeaderError(instance, streamCtx, err)
		cancel()
		go m.releaseLlamaLeaseAfterSlots(instance, lease, nil)
		return nil, ChatMetadata{}, requestErr
	}
	stream := &ChatStream{
		events: make(chan ChatDelta, 1), terminal: make(chan struct{}), done: make(chan struct{}),
		ctx: streamCtx, cancel: cancel, instance: instance,
	}
	metadata := ChatMetadata{
		RequestID: request.RequestID, InstanceID: instance.ID,
		Implementation: instance.Implementation, QueueMS: queueMS,
	}
	go m.readLlamaStream(stream, lease, body)
	return stream, metadata, nil
}

func (m *Manager) readLlamaStream(stream *ChatStream, lease *executionLease, body io.ReadCloser) {
	instance := stream.instance
	parser := llama.NewStreamParser(body, instance.ID)
	var terminalErr error
	normal := false
	for {
		delta, err := parser.Next()
		if err == nil {
			terminalErr = m.sendLlamaDelta(stream, ChatDelta{
				Role: delta.Role, Content: delta.Content, FinishReason: delta.FinishReason,
			})
			if terminalErr != nil {
				break
			}
			continue
		}
		if errors.Is(err, io.EOF) {
			if err := m.waitLlamaSlotIdle(stream.ctx, instance); err == nil && stream.ctx.Err() == nil {
				terminalErr = io.EOF
				normal = true
			} else if stream.ctx.Err() != nil {
				terminalErr = stream.contextError()
			} else {
				terminalErr = m.llamaRequestError(instance, stream.ctx, err)
			}
		} else {
			terminalErr = m.llamaRequestError(instance, stream.ctx, err)
		}
		break
	}
	_ = body.Close()
	stream.terminalErr = terminalErr
	close(stream.terminal)
	if !normal {
		_ = m.waitLlamaSlotIdle(context.Background(), instance)
	}
	lease.release(nil)
	close(stream.done)
}

func (m *Manager) sendLlamaDelta(stream *ChatStream, delta ChatDelta) error {
	if err := stream.contextError(); err != nil {
		return err
	}
	select {
	case stream.events <- delta:
		return stream.contextError()
	case <-stream.ctx.Done():
		return stream.contextError()
	case <-stream.instance.WaitDone:
		return m.workerCrashedError(stream.instance)
	}
}

func (m *Manager) releaseLlamaLeaseAfterSlots(instance *Instance, lease *executionLease, cleanup func()) {
	_ = m.waitLlamaSlotIdle(context.Background(), instance)
	lease.release(cleanup)
}

func (m *Manager) waitLlamaSlotIdle(ctx context.Context, instance *Instance) error {
	for {
		requestCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		slots, err := instance.backend.llama.Slots(requestCtx)
		cancel()
		if err == nil && len(slots) == 1 && slots[0].ID == 0 && !slots[0].IsProcessing {
			return nil
		}
		timer := time.NewTimer(10 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-instance.WaitDone:
			timer.Stop()
			return m.workerCrashedError(instance)
		case <-timer.C:
		}
	}
}

func (m *Manager) llamaHeaderError(instance *Instance, ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return m.llamaRequestError(instance, ctx, err)
	}
	var upstreamErr *llama.Error
	if errors.As(err, &upstreamErr) {
		return m.llamaRequestError(instance, ctx, err)
	}
	timer := time.NewTimer(50 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-instance.WaitDone:
		return m.workerCrashedError(instance)
	case <-ctx.Done():
		return m.llamaRequestError(instance, ctx, err)
	case <-timer.C:
		return m.llamaRequestError(instance, ctx, err)
	}
}

func (m *Manager) llamaRequestError(instance *Instance, ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return contextError(ctx, "inference_timeout", "推理执行超时", instance.ModelID)
	}
	select {
	case <-instance.WaitDone:
		return m.workerCrashedError(instance)
	default:
	}
	var upstreamErr *llama.Error
	if errors.As(err, &upstreamErr) {
		return &task.Error{Code: "inference_failed", Message: upstreamErr.Message, ModelID: instance.ModelID}
	}
	return &task.Error{Code: "inference_failed", Message: "llama-server 推理失败", ModelID: instance.ModelID}
}
