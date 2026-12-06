package llama

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"os/exec"
	"path/filepath"
	"strings"
)

const maxResponseBytes = 1 << 20

// ServerConfig identifies one private llama-server UNIX socket and instance alias.
type ServerConfig struct {
	SocketPath string
	InstanceID string
}

// Client calls llama-server without owning its process or instance state.
type Client struct {
	config ServerConfig
	http   *http.Client
}

// Error is an upstream HTTP or protocol error.
type Error struct {
	Code       string
	Message    string
	StatusCode int
}

func (e *Error) Error() string {
	return fmt.Sprintf("llama %s: %s", e.Code, e.Message)
}

// NewClient validates the socket configuration and disables proxies and redirects.
func NewClient(config ServerConfig) (*Client, error) {
	if !filepath.IsAbs(config.SocketPath) || config.InstanceID == "" {
		return nil, errors.New("llama server config requires an absolute socket path and instance ID")
	}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", config.SocketPath)
		},
	}
	return &Client{
		config: config,
		http: &http.Client{
			Transport: transport,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}, nil
}

// Health requires a successful llama-server health response.
func (c *Client) Health(ctx context.Context) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://localhost/health", nil)
	if err != nil {
		return err
	}
	response, err := c.http.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if err := requireSuccess(response); err != nil {
		return err
	}
	_, err = io.Copy(io.Discard, io.LimitReader(response.Body, maxResponseBytes+1))
	return err
}

// Models returns the model IDs reported by llama-server.
func (c *Client) Models(ctx context.Context) ([]string, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://localhost/v1/models", nil)
	if err != nil {
		return nil, err
	}
	response, err := c.http.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if err := requireSuccess(response); err != nil {
		return nil, err
	}
	var payload struct {
		Object string `json:"object"`
		Data   []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := decodeBoundedJSON(response.Body, &payload); err != nil {
		return nil, fmt.Errorf("decode llama models: %w", err)
	}
	if payload.Object != "list" {
		return nil, errors.New("llama models response is not a list")
	}
	ids := make([]string, len(payload.Data))
	for i, model := range payload.Data {
		ids[i] = model.ID
	}
	return ids, nil
}

// Slot reports whether llama-server is still processing native work.
type Slot struct {
	ID           int  `json:"id"`
	IsProcessing bool `json:"is_processing"`
}

// Slots returns the private processing state of all llama-server slots.
func (c *Client) Slots(ctx context.Context) ([]Slot, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://localhost/slots", nil)
	if err != nil {
		return nil, err
	}
	response, err := c.http.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if err := requireSuccess(response); err != nil {
		return nil, err
	}
	var slots []Slot
	if err := decodeBoundedJSON(response.Body, &slots); err != nil {
		return nil, err
	}
	return slots, nil
}

// Chat starts one upstream streaming completion and transfers body ownership to the caller.
func (c *Client) Chat(ctx context.Context, chat ChatRequest) (io.ReadCloser, error) {
	if chat.Model != c.config.InstanceID || !chat.Stream || len(chat.Messages) == 0 {
		return nil, errors.New("invalid upstream llama chat request")
	}
	body, err := json.Marshal(chat)
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://localhost/v1/chat/completions", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := c.http.Do(request)
	if err != nil {
		return nil, err
	}
	if err := requireSuccess(response); err != nil {
		response.Body.Close()
		return nil, err
	}
	mediaType, _, err := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if err != nil || mediaType != "text/event-stream" {
		response.Body.Close()
		return nil, errors.New("llama chat response is not text/event-stream")
	}
	return response.Body, nil
}

func decodeBoundedJSON(reader io.Reader, target any) error {
	data, err := io.ReadAll(io.LimitReader(reader, maxResponseBytes+1))
	if err != nil {
		return err
	}
	if len(data) > maxResponseBytes {
		return errors.New("llama response exceeds 1 MiB")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(target); err != nil {
		return err
	}
	if token, err := decoder.Token(); !errors.Is(err, io.EOF) || token != nil {
		return errors.New("llama response contains trailing JSON")
	}
	return nil
}

// QueryVersion runs a bounded version command and enforces real/fixture separation.
func QueryVersion(ctx context.Context, executable string, environment []string, fixture bool) (string, error) {
	args := []string{"--version"}
	if fixture {
		args = []string{"--fixture-only", "--version"}
	}
	command := exec.CommandContext(ctx, executable, args...)
	command.Env = append([]string(nil), environment...)
	var stdout limitedBuffer
	stdout.limit = 16 * 1024
	command.Stdout = &stdout
	command.Stderr = &stdout
	if err := command.Run(); err != nil {
		return "", fmt.Errorf("query llama-server version: %w", err)
	}
	version := strings.TrimSpace(stdout.String())
	if version == "" {
		return "", errors.New("llama-server returned an empty version")
	}
	isFixture := strings.Contains(strings.ToLower(version), "fixture-only")
	if fixture != isFixture {
		return "", errors.New("llama-server version does not match real/fixture selection")
	}
	return version, nil
}

func requireSuccess(response *http.Response) error {
	if response.StatusCode >= 200 && response.StatusCode < 300 {
		return nil
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, maxResponseBytes))
	return &Error{Code: "upstream_http_error", Message: fmt.Sprintf("llama-server returned HTTP %d", response.StatusCode), StatusCode: response.StatusCode}
}

type limitedBuffer struct {
	bytes.Buffer
	limit int
}

func (b *limitedBuffer) Write(data []byte) (int, error) {
	if b.Len()+len(data) > b.limit {
		return 0, errors.New("llama-server version output exceeds limit")
	}
	return b.Buffer.Write(data)
}
