package llama

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"
)

const maxSSEBytes = 1 << 20

// StreamParser validates one complete llama-server chat completion stream.
type StreamParser struct {
	reader    *bufio.Reader
	alias     string
	started   bool
	finished  bool
	completed bool
	pending   *ChatDelta
}

// NewStreamParser creates a strict parser for the expected instance alias.
func NewStreamParser(reader io.Reader, alias string) *StreamParser {
	return &StreamParser{reader: bufio.NewReaderSize(reader, 64*1024), alias: alias}
}

// Next returns one delta. A valid finish chunk and [DONE] are required before io.EOF.
func (p *StreamParser) Next() (ChatDelta, error) {
	if p.pending != nil {
		delta := *p.pending
		p.pending = nil
		return delta, nil
	}
	if p.completed {
		return ChatDelta{}, io.EOF
	}
	for {
		event, err := p.readEvent()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return ChatDelta{}, errors.New("llama stream ended before finish and [DONE]")
			}
			return ChatDelta{}, err
		}
		if event == "" {
			continue
		}
		if !utf8.ValidString(event) {
			return ChatDelta{}, errors.New("llama stream event is not UTF-8")
		}
		if event == "[DONE]" {
			if !p.finished {
				return ChatDelta{}, errors.New("llama stream sent [DONE] before finish_reason")
			}
			if _, err := p.reader.ReadByte(); !errors.Is(err, io.EOF) {
				if err == nil {
					return ChatDelta{}, errors.New("llama stream contains data after [DONE]")
				}
				return ChatDelta{}, fmt.Errorf("read after llama [DONE]: %w", err)
			}
			p.completed = true
			return ChatDelta{}, io.EOF
		}
		delta, err := p.parseChunk([]byte(event))
		if err != nil {
			return ChatDelta{}, err
		}
		return delta, nil
	}
}

func (p *StreamParser) readEvent() (string, error) {
	var data strings.Builder
	hasData := false
	for {
		line, err := readSSELine(p.reader)
		if err != nil {
			return "", err
		}
		if line == "" {
			if !hasData {
				data.Reset()
				continue
			}
			return data.String(), nil
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		field, value, found := strings.Cut(line, ":")
		if field != "data" {
			continue
		}
		if found {
			value = strings.TrimPrefix(value, " ")
		}
		additional := len(value)
		if hasData {
			additional++
		}
		if data.Len()+additional > maxSSEBytes {
			return "", errors.New("llama SSE event exceeds 1 MiB")
		}
		if hasData {
			data.WriteByte('\n')
		}
		data.WriteString(value)
		hasData = true
	}
}

func readSSELine(reader *bufio.Reader) (string, error) {
	var line []byte
	for {
		fragment, err := reader.ReadSlice('\n')
		if len(line)+len(fragment) > maxSSEBytes+1 {
			return "", errors.New("llama SSE line exceeds 1 MiB")
		}
		line = append(line, fragment...)
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err != nil {
			if errors.Is(err, io.EOF) && len(line) > 0 {
				return "", io.EOF
			}
			return "", err
		}
		line = bytes.TrimSuffix(line, []byte{'\n'})
		line = bytes.TrimSuffix(line, []byte{'\r'})
		return string(line), nil
	}
}

type upstreamChunk struct {
	ID                string           `json:"id"`
	Object            string           `json:"object"`
	Created           int64            `json:"created"`
	Model             string           `json:"model"`
	Choices           []upstreamChoice `json:"choices"`
	SystemFingerprint json.RawMessage  `json:"system_fingerprint,omitempty"`
	Usage             json.RawMessage  `json:"usage,omitempty"`
	Timings           json.RawMessage  `json:"timings,omitempty"`
}

type upstreamChoice struct {
	Index        int             `json:"index"`
	Delta        *upstreamDelta  `json:"delta"`
	FinishReason *string         `json:"finish_reason"`
	Logprobs     json.RawMessage `json:"logprobs,omitempty"`
}

type upstreamDelta struct {
	Role    json.RawMessage `json:"role"`
	Content json.RawMessage `json:"content"`
}

func (p *StreamParser) parseChunk(data []byte) (ChatDelta, error) {
	first := !p.started
	if p.finished {
		return ChatDelta{}, errors.New("llama stream contains a chunk after finish_reason")
	}
	if err := validateUniqueJSONKeys(data); err != nil {
		return ChatDelta{}, fmt.Errorf("invalid llama chunk: %w", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var chunk upstreamChunk
	if err := decoder.Decode(&chunk); err != nil {
		return ChatDelta{}, fmt.Errorf("invalid llama chunk: %w", err)
	}
	if chunk.ID == "" || chunk.Object != "chat.completion.chunk" || chunk.Created <= 0 || chunk.Model != p.alias {
		return ChatDelta{}, errors.New("llama chunk identity or object does not match the instance")
	}
	if len(chunk.SystemFingerprint) > 0 && !bytes.Equal(bytes.TrimSpace(chunk.SystemFingerprint), []byte("null")) {
		var fingerprint string
		if err := json.Unmarshal(chunk.SystemFingerprint, &fingerprint); err != nil {
			return ChatDelta{}, errors.New("llama system_fingerprint must be a string")
		}
	}
	if len(chunk.Timings) > 0 && !bytes.Equal(bytes.TrimSpace(chunk.Timings), []byte("null")) {
		var timings map[string]json.RawMessage
		if err := json.Unmarshal(chunk.Timings, &timings); err != nil || timings == nil {
			return ChatDelta{}, errors.New("llama timings must be an object")
		}
	}
	if len(chunk.Choices) != 1 || chunk.Choices[0].Index != 0 {
		return ChatDelta{}, errors.New("llama chunk must contain exactly one index 0 choice")
	}
	choice := chunk.Choices[0]
	if choice.Delta == nil {
		return ChatDelta{}, errors.New("llama choice delta must be an object")
	}
	delta := ChatDelta{}
	if len(choice.Delta.Role) > 0 {
		if bytes.Equal(bytes.TrimSpace(choice.Delta.Role), []byte("null")) || json.Unmarshal(choice.Delta.Role, &delta.Role) != nil {
			return ChatDelta{}, errors.New("llama delta role must be a string")
		}
	}
	if len(choice.Delta.Content) > 0 {
		if bytes.Equal(bytes.TrimSpace(choice.Delta.Content), []byte("null")) {
			if p.started || delta.Role != "assistant" {
				return ChatDelta{}, errors.New("llama delta content is null outside the initial role chunk")
			}
		} else if err := json.Unmarshal(choice.Delta.Content, &delta.Content); err != nil {
			return ChatDelta{}, errors.New("llama delta content must be a string")
		}
	}
	if !p.started {
		if delta.Role != "assistant" {
			return ChatDelta{}, errors.New("first llama delta must declare assistant role")
		}
		p.started = true
	} else {
		if delta.Role != "" && delta.Role != "assistant" {
			return ChatDelta{}, errors.New("llama delta role changed during the stream")
		}
		delta.Role = ""
	}
	if choice.FinishReason != nil {
		if *choice.FinishReason != "stop" && *choice.FinishReason != "length" {
			return ChatDelta{}, errors.New("llama finish_reason is not stop or length")
		}
		delta.FinishReason = *choice.FinishReason
		p.finished = true
	}
	if first && (delta.Content != "" || delta.FinishReason != "") {
		p.pending = &ChatDelta{Content: delta.Content, FinishReason: delta.FinishReason}
		delta.Content = ""
		delta.FinishReason = ""
	}
	return delta, nil
}

func validateUniqueJSONKeys(data []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := validateJSONValue(decoder); err != nil {
		return err
	}
	if token, err := decoder.Token(); !errors.Is(err, io.EOF) || token != nil {
		return errors.New("multiple JSON values")
	}
	return nil
}

func validateJSONValue(decoder *json.Decoder) error {
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := make(map[string]struct{})
		for decoder.More() {
			keyToken, err := decoder.Token()
			if err != nil {
				return err
			}
			key, ok := keyToken.(string)
			if !ok {
				return errors.New("object key is not a string")
			}
			if _, exists := seen[key]; exists {
				return fmt.Errorf("duplicate object key %q", key)
			}
			seen[key] = struct{}{}
			if err := validateJSONValue(decoder); err != nil {
				return err
			}
		}
		_, err = decoder.Token()
		return err
	case '[':
		for decoder.More() {
			if err := validateJSONValue(decoder); err != nil {
				return err
			}
		}
		_, err = decoder.Token()
		return err
	default:
		return fmt.Errorf("unexpected JSON delimiter %q", delim)
	}
}
