// Package llama implements the HTTP and SSE boundary of one llama-server endpoint.
package llama

// Message is one text message accepted by llama-server.
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// ChatRequest is the upstream-only streaming chat DTO.
type ChatRequest struct {
	Model       string    `json:"model"`
	Messages    []Message `json:"messages"`
	Stream      bool      `json:"stream"`
	Temperature *float64  `json:"temperature,omitempty"`
	TopP        *float64  `json:"top_p,omitempty"`
	MaxTokens   *int32    `json:"max_tokens,omitempty"`
	Stop        []string  `json:"stop,omitempty"`
}

// ChatDelta contains the only upstream fields forwarded by the runtime.
type ChatDelta struct {
	Role         string
	Content      string
	FinishReason string
}
