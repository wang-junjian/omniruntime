// Package llama implements the HTTP and SSE boundary of one llama-server endpoint.
package llama

// ImageURL identifies one inline image accepted by llama-server.
type ImageURL struct {
	URL string `json:"url"`
}

// ContentPart is one OpenAI-compatible text or inline-image content part.
type ContentPart struct {
	Type     string    `json:"type"`
	Text     string    `json:"text,omitempty"`
	ImageURL *ImageURL `json:"image_url,omitempty"`
}

// Message is one validated text or multimodal message accepted by llama-server.
type Message struct {
	Role    string `json:"role"`
	Content any    `json:"content"`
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
