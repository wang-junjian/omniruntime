package httpapi_test

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/wang-junjian/omniruntime/internal/artifact"
	"github.com/wang-junjian/omniruntime/internal/task"
)

const audioStreamProtocol = "omniruntime.v1"

type audioStreamTestFrame struct {
	Type            string          `json:"type"`
	ProtocolVersion string          `json:"protocol_version"`
	RequestID       string          `json:"request_id"`
	InstanceID      string          `json:"model_instance_id,omitempty"`
	Sequence        int64           `json:"sequence,omitempty"`
	Text            string          `json:"text,omitempty"`
	ByteLength      int64           `json:"byte_length,omitempty"`
	Output          json.RawMessage `json:"output,omitempty"`
	Metrics         struct {
		QueueMS             int64 `json:"queue_ms"`
		InferenceMS         int64 `json:"inference_ms"`
		TimeToFirstOutputMS int64 `json:"time_to_first_output_ms"`
	} `json:"metrics,omitempty"`
	Error task.Error `json:"error,omitempty"`
}

func TestAudioStreamCreditControlsRealTextDeltas(t *testing.T) {
	t.Setenv("OMNIRUNTIME_FIXTURE_LLAMA_CHUNK_DELAY_MS", "20")
	fixture, item := newChatAPIFixture(t)
	client := dialAudioStream(t, fixture.server.URL)
	defer client.close()
	start := newAudioStreamStart(t, item.ID, 8)
	client.writeJSON(t, start)

	accepted := client.readJSON(t)
	assertAudioStreamEnvelope(t, accepted, "accepted", start.RequestID, fixture.runtime.View(item.ID).InstanceID, 1)
	first := client.readJSON(t)
	assertAudioStreamEnvelope(t, first, "text_delta", start.RequestID, accepted.InstanceID, 2)
	if first.Text != "FIXTURE " || first.ByteLength != 8 {
		t.Fatalf("first delta = %+v", first)
	}
	client.expectReadTimeout(t, 100*time.Millisecond)

	client.writeJSON(t, audioStreamCredit(start, accepted.InstanceID, 6))
	second := client.readJSON(t)
	assertAudioStreamEnvelope(t, second, "text_delta", start.RequestID, accepted.InstanceID, 3)
	if second.Text != "流式" || second.ByteLength != 6 {
		t.Fatalf("second delta = %+v", second)
	}
	client.writeJSON(t, audioStreamCredit(start, accepted.InstanceID, 6))
	third := client.readJSON(t)
	assertAudioStreamEnvelope(t, third, "text_delta", start.RequestID, accepted.InstanceID, 4)
	if third.Text != "响应" || third.ByteLength != 6 {
		t.Fatalf("third delta = %+v", third)
	}
	completed := client.readJSON(t)
	assertAudioStreamEnvelope(t, completed, "completed", start.RequestID, accepted.InstanceID, 5)
	var output struct {
		FinishReason string `json:"finish_reason"`
	}
	if err := json.Unmarshal(completed.Output, &output); err != nil || output.FinishReason != "stop" {
		t.Fatalf("completed output = %s, %v", completed.Output, err)
	}
	if completed.Metrics.QueueMS < 0 || completed.Metrics.InferenceMS < 0 || completed.Metrics.TimeToFirstOutputMS < 0 {
		t.Fatalf("completed metrics = %+v", completed.Metrics)
	}
	if code, _ := client.readClose(t); code != 1000 {
		t.Fatalf("close code = %d", code)
	}
}

func TestAudioStreamBackpressureTimeoutIsTerminal(t *testing.T) {
	fixture, item := newChatAPIFixture(t)
	client := dialAudioStream(t, fixture.server.URL)
	defer client.close()
	start := newAudioStreamStart(t, item.ID, 0)
	client.writeJSON(t, start)
	accepted := client.readJSON(t)
	terminal := client.readJSON(t)
	assertAudioStreamEnvelope(t, terminal, "error", start.RequestID, accepted.InstanceID, 2)
	if terminal.Error.Code != "backpressure_timeout" {
		t.Fatalf("terminal error = %+v", terminal.Error)
	}
	if code, _ := client.readClose(t); code != 1000 {
		t.Fatalf("close code = %d", code)
	}
}

func TestAudioStreamCancelAndDisconnectPreserveExecutionLease(t *testing.T) {
	for _, test := range []struct {
		name      string
		interrupt func(*testing.T, *audioStreamTestClient, audioStreamStart, audioStreamTestFrame)
	}{
		{name: "cancel", interrupt: func(t *testing.T, client *audioStreamTestClient, start audioStreamStart, accepted audioStreamTestFrame) {
			client.writeJSON(t, audioStreamCancel(start, accepted.InstanceID))
			terminal := client.readJSON(t)
			if terminal.Type != "error" || terminal.Error.Code != "cancelled" {
				t.Fatalf("cancel terminal = %+v", terminal)
			}
		}},
		{name: "disconnect", interrupt: func(t *testing.T, client *audioStreamTestClient, _ audioStreamStart, _ audioStreamTestFrame) {
			client.close()
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("OMNIRUNTIME_FIXTURE_LLAMA_CHUNK_DELAY_MS", "150")
			t.Setenv("OMNIRUNTIME_FIXTURE_LLAMA_IGNORE_DISCONNECT", "1")
			fixture, item := newChatAPIFixture(t)
			client := dialAudioStream(t, fixture.server.URL)
			start := newAudioStreamStart(t, item.ID, 1<<20)
			client.writeJSON(t, start)
			accepted := client.readJSON(t)
			if delta := client.readJSON(t); delta.Type != "text_delta" {
				t.Fatalf("first delta = %+v", delta)
			}
			test.interrupt(t, client, start, accepted)
			client.close()

			blocked := dialAudioStream(t, fixture.server.URL)
			blockedStart := newAudioStreamStart(t, item.ID, 1<<20)
			blocked.writeJSON(t, blockedStart)
			terminal := blocked.readJSON(t)
			if terminal.Type != "error" || terminal.Error.Code != "queue_full" {
				t.Fatalf("request before upstream convergence = %+v", terminal)
			}
			blocked.close()

			var reused *audioStreamTestClient
			for deadline := time.Now().Add(4 * time.Second); time.Now().Before(deadline); {
				candidate := dialAudioStream(t, fixture.server.URL)
				candidateStart := newAudioStreamStart(t, item.ID, 1<<20)
				candidate.writeJSON(t, candidateStart)
				frame := candidate.readJSON(t)
				if frame.Type == "accepted" {
					reused = candidate
					break
				}
				if frame.Type != "error" || frame.Error.Code != "queue_full" {
					t.Fatalf("retry terminal = %+v", frame)
				}
				candidate.close()
				time.Sleep(20 * time.Millisecond)
			}
			if reused == nil {
				t.Fatal("execution slot was not reusable after upstream convergence")
			}
			defer reused.close()
			for {
				frame := reused.readJSON(t)
				if frame.Type == "completed" {
					break
				}
				if frame.Type != "text_delta" {
					t.Fatalf("reused stream frame = %+v", frame)
				}
			}
		})
	}
}

func TestAudioStreamProtocolErrorsAndUpstreamFailure(t *testing.T) {
	t.Run("unsupported protocol", func(t *testing.T) {
		fixture, item := newChatAPIFixture(t)
		client := dialAudioStream(t, fixture.server.URL)
		defer client.close()
		start := newAudioStreamStart(t, item.ID, 1)
		start.ProtocolVersion = "2.0"
		client.writeJSON(t, start)
		if code, _ := client.readClose(t); code != 4000 {
			t.Fatalf("close code = %d", code)
		}
	})
	t.Run("credit before start", func(t *testing.T) {
		fixture, item := newChatAPIFixture(t)
		client := dialAudioStream(t, fixture.server.URL)
		defer client.close()
		start := newAudioStreamStart(t, item.ID, 1)
		client.writeJSON(t, audioStreamCredit(start, "", 1))
		if code, _ := client.readClose(t); code != 4001 {
			t.Fatalf("close code = %d", code)
		}
	})
	t.Run("excess initial credit", func(t *testing.T) {
		fixture, item := newChatAPIFixture(t)
		client := dialAudioStream(t, fixture.server.URL)
		defer client.close()
		start := newAudioStreamStart(t, item.ID, 16*1024*1024+1)
		client.writeJSON(t, start)
		if code, _ := client.readClose(t); code != 4002 {
			t.Fatalf("close code = %d", code)
		}
	})
	t.Run("excess queued credit before first delta", func(t *testing.T) {
		t.Setenv("OMNIRUNTIME_FIXTURE_LLAMA_CHUNK_DELAY_MS", "150")
		fixture, item := newChatAPIFixture(t)
		client := dialAudioStream(t, fixture.server.URL)
		defer client.close()
		start := newAudioStreamStart(t, item.ID, 16*1024*1024)
		client.writeJSON(t, start)
		accepted := client.readJSON(t)
		client.writeJSON(t, audioStreamCredit(start, accepted.InstanceID, 1))
		if code, _ := client.readClose(t); code != 4002 {
			t.Fatalf("close code = %d", code)
		}
	})
	t.Run("upstream failure", func(t *testing.T) {
		t.Setenv("OMNIRUNTIME_FIXTURE_LLAMA_OMIT_DONE", "1")
		fixture, item := newChatAPIFixture(t)
		client := dialAudioStream(t, fixture.server.URL)
		defer client.close()
		start := newAudioStreamStart(t, item.ID, 1<<20)
		client.writeJSON(t, start)
		client.readJSON(t)
		for {
			frame := client.readJSON(t)
			if frame.Type == "error" {
				if frame.Error.Code != "inference_failed" {
					t.Fatalf("terminal error = %+v", frame.Error)
				}
				break
			}
			if frame.Type != "text_delta" {
				t.Fatalf("unexpected frame = %+v", frame)
			}
		}
	})
}

func TestAudioStreamHonorsInferenceDeadline(t *testing.T) {
	t.Setenv("OMNIRUNTIME_FIXTURE_LLAMA_CHUNK_DELAY_MS", "150")
	t.Setenv("OMNIRUNTIME_FIXTURE_LLAMA_IGNORE_DISCONNECT", "1")
	fixture, item := newChatAPIFixture(t)
	client := dialAudioStream(t, fixture.server.URL)
	defer client.close()
	start := newAudioStreamStart(t, item.ID, 1<<20)
	start.Deadlines["inference_timeout_ms"] = 50
	client.writeJSON(t, start)
	client.readJSON(t)
	terminal := client.readJSON(t)
	if terminal.Type != "error" || terminal.Error.Code != "inference_timeout" {
		t.Fatalf("deadline terminal = %+v", terminal)
	}
}

type audioStreamStart struct {
	Type               string                     `json:"type"`
	ProtocolVersion    string                     `json:"protocol_version"`
	RequestID          string                     `json:"request_id"`
	IdempotencyKey     string                     `json:"idempotency_key"`
	Model              string                     `json:"model"`
	Capability         string                     `json:"capability"`
	Input              map[string]any             `json:"input"`
	StandardOptions    map[string]any             `json:"standard_options"`
	RuntimeOptions     map[string]json.RawMessage `json:"runtime_options"`
	Deadlines          map[string]int64           `json:"deadlines"`
	InitialCreditBytes int64                      `json:"initial_credit_bytes"`
}

func newAudioStreamStart(t *testing.T, model string, credit int64) audioStreamStart {
	t.Helper()
	requestID, err := artifact.NewRequestID()
	if err != nil {
		t.Fatal(err)
	}
	return audioStreamStart{
		Type: "start", ProtocolVersion: "1.0", RequestID: requestID, IdempotencyKey: requestID,
		Model: model, Capability: "llm", Input: map[string]any{"messages": []map[string]string{{"role": "user", "content": "hello"}}},
		StandardOptions: map[string]any{"max_tokens": 32}, RuntimeOptions: map[string]json.RawMessage{},
		Deadlines: map[string]int64{"queue_timeout_ms": 5000, "inference_timeout_ms": 60000}, InitialCreditBytes: credit,
	}
}

func audioStreamCredit(start audioStreamStart, instanceID string, additional int64) map[string]any {
	return map[string]any{
		"type": "credit", "protocol_version": "1.0", "request_id": start.RequestID,
		"model_instance_id": instanceID, "additional_bytes": additional,
	}
}

func audioStreamCancel(start audioStreamStart, instanceID string) map[string]any {
	return map[string]any{
		"type": "cancel", "protocol_version": "1.0", "request_id": start.RequestID,
		"model_instance_id": instanceID,
	}
}

func assertAudioStreamEnvelope(t *testing.T, frame audioStreamTestFrame, kind, requestID, instanceID string, sequence int64) {
	t.Helper()
	if frame.Type != kind || frame.ProtocolVersion != "1.0" || frame.RequestID != requestID || frame.InstanceID != instanceID || frame.Sequence != sequence {
		t.Fatalf("frame = %+v, want type=%s request=%s instance=%s sequence=%d", frame, kind, requestID, instanceID, sequence)
	}
}

type audioStreamTestClient struct {
	conn   net.Conn
	reader *bufio.Reader
}

func dialAudioStream(t *testing.T, baseURL string) *audioStreamTestClient {
	t.Helper()
	parsed, err := url.Parse(baseURL)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.DialTimeout("tcp", parsed.Host, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	client := &audioStreamTestClient{conn: conn, reader: bufio.NewReader(conn)}
	keyBytes := make([]byte, 16)
	if _, err := rand.Read(keyBytes); err != nil {
		conn.Close()
		t.Fatal(err)
	}
	key := base64.StdEncoding.EncodeToString(keyBytes)
	if _, err := fmt.Fprintf(conn, "GET /v1/audio/stream HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Protocol: %s\r\n\r\n", parsed.Host, key, audioStreamProtocol); err != nil {
		conn.Close()
		t.Fatal(err)
	}
	request, err := http.NewRequest(http.MethodGet, baseURL+"/v1/audio/stream", nil)
	if err != nil {
		conn.Close()
		t.Fatal(err)
	}
	if err := conn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		conn.Close()
		t.Fatal(err)
	}
	response, err := http.ReadResponse(client.reader, request)
	if err != nil {
		conn.Close()
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusSwitchingProtocols || response.Header.Get("Sec-WebSocket-Protocol") != audioStreamProtocol {
		response.Body.Close()
		conn.Close()
		t.Fatalf("upgrade response = %s, headers = %+v", response.Status, response.Header)
	}
	if err := conn.SetReadDeadline(time.Time{}); err != nil {
		conn.Close()
		t.Fatal(err)
	}
	return client
}

func (c *audioStreamTestClient) writeJSON(t *testing.T, value any) {
	t.Helper()
	payload, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.writeFrame(1, payload); err != nil {
		t.Fatal(err)
	}
}

func (c *audioStreamTestClient) writeFrame(opcode byte, payload []byte) error {
	var frame bytes.Buffer
	frame.WriteByte(0x80 | opcode)
	length := len(payload)
	switch {
	case length < 126:
		frame.WriteByte(0x80 | byte(length))
	case length <= 65535:
		frame.WriteByte(0x80 | 126)
		_ = binary.Write(&frame, binary.BigEndian, uint16(length))
	default:
		frame.WriteByte(0x80 | 127)
		_ = binary.Write(&frame, binary.BigEndian, uint64(length))
	}
	mask := [4]byte{1, 2, 3, 4}
	frame.Write(mask[:])
	for index, value := range payload {
		frame.WriteByte(value ^ mask[index%4])
	}
	if err := c.conn.SetWriteDeadline(time.Now().Add(2 * time.Second)); err != nil {
		return err
	}
	_, err := c.conn.Write(frame.Bytes())
	return err
}

func (c *audioStreamTestClient) readJSON(t *testing.T) audioStreamTestFrame {
	t.Helper()
	opcode, payload, err := c.readMessage(15 * time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if opcode == 8 {
		t.Fatalf("unexpected close before data: %x", payload)
	}
	if opcode != 1 {
		t.Fatalf("opcode = %d, payload = %x", opcode, payload)
	}
	var frame audioStreamTestFrame
	if err := json.Unmarshal(payload, &frame); err != nil {
		t.Fatal(err)
	}
	return frame
}

func (c *audioStreamTestClient) readClose(t *testing.T) (int, string) {
	t.Helper()
	opcode, payload, err := c.readMessage(2 * time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if opcode != 8 || len(payload) < 2 {
		t.Fatalf("close frame opcode=%d payload=%x", opcode, payload)
	}
	return int(binary.BigEndian.Uint16(payload[:2])), string(payload[2:])
}

func (c *audioStreamTestClient) readMessage(timeout time.Duration) (byte, []byte, error) {
	if err := c.conn.SetReadDeadline(time.Now().Add(timeout)); err != nil {
		return 0, nil, err
	}
	for {
		first, err := c.reader.ReadByte()
		if err != nil {
			return 0, nil, err
		}
		second, err := c.reader.ReadByte()
		if err != nil {
			return 0, nil, err
		}
		opcode := first & 0x0f
		length := uint64(second & 0x7f)
		if length == 126 {
			var extended uint16
			if err := binary.Read(c.reader, binary.BigEndian, &extended); err != nil {
				return 0, nil, err
			}
			length = uint64(extended)
		} else if length == 127 {
			if err := binary.Read(c.reader, binary.BigEndian, &length); err != nil {
				return 0, nil, err
			}
		}
		if second&0x80 != 0 {
			return 0, nil, errors.New("server frame must not be masked")
		}
		payload := make([]byte, length)
		if _, err := io.ReadFull(c.reader, payload); err != nil {
			return 0, nil, err
		}
		if opcode == 9 {
			if err := c.writeFrame(10, payload); err != nil {
				return 0, nil, err
			}
			continue
		}
		return opcode, payload, nil
	}
}

func (c *audioStreamTestClient) expectReadTimeout(t *testing.T, timeout time.Duration) {
	t.Helper()
	_, _, err := c.readMessage(timeout)
	var networkErr net.Error
	if !errors.As(err, &networkErr) || !networkErr.Timeout() {
		t.Fatalf("read without credit = %v, want timeout", err)
	}
}

func (c *audioStreamTestClient) close() {
	_ = c.conn.Close()
}

func TestAudioStreamRequiresWebSocketUpgrade(t *testing.T) {
	fixture := newAPIFixture(t, nil, "http://127.0.0.1", false, 1)
	response := request(t, http.MethodGet, fixture.server.URL+"/v1/audio/stream", nil)
	assertAPIError(t, response, http.StatusBadRequest, "invalid_request", "")
	if !strings.Contains(response.Header.Get("Content-Type"), "application/json") {
		t.Fatalf("content type = %q", response.Header.Get("Content-Type"))
	}
}
