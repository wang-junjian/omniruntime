package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
)

const maxResponseBytes = 4 * 1024 * 1024

// Client calls one worker process over loopback HTTP.
type Client struct {
	baseURL string
	http    *http.Client
}

// NewClient creates a protocol client without a total request timeout.
func NewClient(baseURL string) *Client {
	return &Client{baseURL: baseURL, http: &http.Client{}}
}

// Error is returned when the worker reports a protocol error.
type Error struct {
	Code          string
	Message       string
	Retryable     bool
	RetryAfterMS  int64
	DiagnosticRef string
	StatusCode    int
}

func (e *Error) Error() string {
	return fmt.Sprintf("worker %s: %s", e.Code, e.Message)
}

// Health queries the worker health endpoint.
func (c *Client) Health(ctx context.Context) (Health, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/v1/health", nil)
	if err != nil {
		return Health{}, err
	}
	var health Health
	if err := c.do(req, "", "", &health); err != nil {
		return Health{}, err
	}
	return health, nil
}

// Load constructs the worker recognizer.
func (c *Client) Load(ctx context.Context, request LoadRequest) (LoadResult, error) {
	var result LoadResult
	if err := c.post(ctx, "/v1/load", request.Envelope, request, &result); err != nil {
		return LoadResult{}, err
	}
	return result, nil
}

// Unload marks the worker draining and requests cancellation of active inference.
func (c *Client) Unload(ctx context.Context, request UnloadRequest) (UnloadResult, error) {
	var result UnloadResult
	if err := c.post(ctx, "/v1/unload", request.Envelope, request, &result); err != nil {
		return UnloadResult{}, err
	}
	return result, nil
}

// Infer executes one synchronous inference.
func (c *Client) Infer(ctx context.Context, request InferRequest) (InferenceResult, error) {
	var result InferenceResult
	if err := c.post(ctx, "/v1/infer", request.Envelope, request, &result); err != nil {
		return InferenceResult{}, err
	}
	return result, nil
}

// Cancel requests cancellation of one inference.
func (c *Client) Cancel(ctx context.Context, request CancelRequest) (CancelResult, error) {
	var result CancelResult
	if err := c.post(ctx, "/v1/cancel", request.Envelope, request, &result); err != nil {
		return CancelResult{}, err
	}
	return result, nil
}

func (c *Client) post(ctx context.Context, path string, envelope Envelope, body any, result any) error {
	data, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("encode worker request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	return c.do(req, envelope.RequestID, envelope.InstanceID, result)
}

func (c *Client) do(req *http.Request, requestID, instanceID string, result any) error {
	response, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(response.Body, maxResponseBytes+1))
	if err != nil {
		return fmt.Errorf("read worker response: %w", err)
	}
	if len(payload) > maxResponseBytes {
		return errors.New("worker response exceeds 4 MiB")
	}
	var envelope Response
	if err := json.Unmarshal(payload, &envelope); err != nil {
		return fmt.Errorf("decode worker response: %w", err)
	}
	if envelope.ProtocolVersion != ProtocolVersion {
		return fmt.Errorf("worker response protocol_version = %q", envelope.ProtocolVersion)
	}
	if envelope.RequestID != requestID || envelope.InstanceID != instanceID {
		return errors.New("worker response correlation IDs do not match request")
	}
	if envelope.Error != nil {
		return &Error{
			Code:          envelope.Error.Code,
			Message:       envelope.Error.Message,
			Retryable:     envelope.Error.Retryable,
			RetryAfterMS:  envelope.Error.RetryAfterMS,
			DiagnosticRef: envelope.Error.DiagnosticRef,
			StatusCode:    response.StatusCode,
		}
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("worker returned HTTP %d without error body", response.StatusCode)
	}
	if result != nil {
		if len(envelope.Result) == 0 {
			return errors.New("worker success response has no result")
		}
		if err := json.Unmarshal(envelope.Result, result); err != nil {
			return fmt.Errorf("decode worker result: %w", err)
		}
	}
	return nil
}
