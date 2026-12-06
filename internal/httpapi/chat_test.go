package httpapi

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/wang-junjian/omniruntime/internal/task"
)

func TestDecodeChatJSONNormalizesValidatedRequest(t *testing.T) {
	body := `{"model":"qwen","messages":[{"role":"system","content":"规则"},{"role":"user","content":"你好"}],"stream":true,"temperature":0,"top_p":1,"max_tokens":128,"stop":"结束","runtime_options":null}`
	request := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json; charset=utf-8")
	parsed, err := decodeChatJSON(httptest.NewRecorder(), request)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Model != "qwen" || len(parsed.Messages) != 2 || parsed.Temperature == nil || *parsed.Temperature != 0 || parsed.TopP == nil || *parsed.TopP != 1 || parsed.MaxTokens == nil || *parsed.MaxTokens != 128 || len(parsed.Stop) != 1 || parsed.Stop[0] != "结束" {
		t.Fatalf("parsed request = %+v", parsed)
	}
	converted := parsed.runtimeRequest("request-id")
	if converted.ModelID != "qwen" || converted.RequestID != "request-id" || len(converted.Messages) != 2 || converted.Messages[1].Content != "你好" {
		t.Fatalf("runtime request = %+v", converted)
	}
}

func TestDecodeChatJSONAcceptsTextAndInlineImages(t *testing.T) {
	body := `{"model":"multimodal","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,aGVsbG8="}},{"type":"text","text":"描述图片"}]}],"stream":true}`
	request := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	parsed, err := decodeChatJSON(httptest.NewRecorder(), request)
	if err != nil {
		t.Fatal(err)
	}
	converted := parsed.runtimeRequest("request-id")
	parts := converted.Messages[0].Parts
	if len(parts) != 2 || parts[0].ImageURL == "" || parts[1].Text != "描述图片" || !chatHasImages(parsed.Messages) {
		t.Fatalf("multimodal request = %+v", converted)
	}
}

func TestDecodeChatJSONRejectsInvalidAndUnsupportedFields(t *testing.T) {
	valid := `{"model":"qwen","messages":[{"role":"user","content":"你好"}],"stream":true}`
	tests := []struct {
		name string
		body string
		code string
	}{
		{name: "duplicate top level", body: `{"model":"qwen","model":"qwen","messages":[{"role":"user","content":"你好"}],"stream":true}`, code: "invalid_request"},
		{name: "duplicate message", body: `{"model":"qwen","messages":[{"role":"user","role":"user","content":"你好"}],"stream":true}`, code: "invalid_request"},
		{name: "unknown", body: strings.Replace(valid, `"stream":true`, `"unknown":1,"stream":true`, 1), code: "invalid_request"},
		{name: "trailing", body: valid + `{}`, code: "invalid_request"},
		{name: "null", body: strings.Replace(valid, `"stream":true`, `"stream":null`, 1), code: "invalid_request"},
		{name: "missing stream", body: strings.Replace(valid, `,"stream":true`, ``, 1), code: "capability_unsupported"},
		{name: "false stream", body: strings.Replace(valid, `"stream":true`, `"stream":false`, 1), code: "capability_unsupported"},
		{name: "tools", body: strings.Replace(valid, `"stream":true`, `"tools":[],"stream":true`, 1), code: "capability_unsupported"},
		{name: "object content", body: strings.Replace(valid, `"content":"你好"`, `"content":{"type":"text","text":"你好"}`, 1), code: "invalid_request"},
		{name: "unknown content part", body: strings.Replace(valid, `"content":"你好"`, `"content":[{"type":"video","url":"x"}]`, 1), code: "invalid_request"},
		{name: "invalid image", body: strings.Replace(valid, `"content":"你好"`, `"content":[{"type":"image_url","image_url":{"url":"https://example.com/a.png"}}]`, 1), code: "invalid_request"},
		{name: "image in assistant", body: strings.Replace(valid, `"role":"user","content":"你好"`, `"role":"assistant","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,aGVsbG8="}}]`, 1), code: "invalid_request"},
		{name: "empty messages", body: strings.Replace(valid, `[{"role":"user","content":"你好"}]`, `[]`, 1), code: "invalid_request"},
		{name: "blank messages", body: strings.Replace(valid, `"你好"`, `"  "`, 1), code: "invalid_request"},
		{name: "NUL content", body: strings.Replace(valid, `"你好"`, `"a\u0000b"`, 1), code: "invalid_request"},
		{name: "temperature", body: strings.Replace(valid, `"stream":true`, `"temperature":2.1,"stream":true`, 1), code: "invalid_request"},
		{name: "top p", body: strings.Replace(valid, `"stream":true`, `"top_p":1.1,"stream":true`, 1), code: "invalid_request"},
		{name: "fractional max tokens", body: strings.Replace(valid, `"stream":true`, `"max_tokens":1.5,"stream":true`, 1), code: "invalid_request"},
		{name: "zero max tokens", body: strings.Replace(valid, `"stream":true`, `"max_tokens":0,"stream":true`, 1), code: "invalid_request"},
		{name: "large max tokens", body: strings.Replace(valid, `"stream":true`, `"max_tokens":2147483648,"stream":true`, 1), code: "invalid_request"},
		{name: "too many stops", body: strings.Replace(valid, `"stream":true`, `"stop":["a","b","c","d","e"],"stream":true`, 1), code: "invalid_request"},
		{name: "empty stop", body: strings.Replace(valid, `"stream":true`, `"stop":"","stream":true`, 1), code: "invalid_request"},
		{name: "runtime options", body: strings.Replace(valid, `"stream":true`, `"runtime_options":{"x":1},"stream":true`, 1), code: "capability_unsupported"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(test.body))
			request.Header.Set("Content-Type", "application/json")
			_, err := decodeChatJSON(httptest.NewRecorder(), request)
			assertChatErrorCode(t, err, test.code)
		})
	}
}

func TestDecodeChatJSONRejectsWrongContentTypeUTF8AndLargeBody(t *testing.T) {
	for _, test := range []struct {
		name        string
		contentType string
		body        []byte
	}{
		{name: "content type", contentType: "text/plain", body: []byte(`{}`)},
		{name: "UTF8", contentType: "application/json", body: []byte{'{', '"', 0xff, '"', ':', '1', '}'}},
		{name: "size", contentType: "application/json", body: []byte(strings.Repeat(" ", maxChatBodyBytes+1))},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(string(test.body)))
			request.Header.Set("Content-Type", test.contentType)
			_, err := decodeChatJSON(httptest.NewRecorder(), request)
			assertChatErrorCode(t, err, "invalid_request")
		})
	}
}

func assertChatErrorCode(t *testing.T, err error, code string) {
	t.Helper()
	var taskErr *task.Error
	if !errors.As(err, &taskErr) || taskErr.Code != code {
		t.Fatalf("error = %v, want %s", err, code)
	}
}
