package llama_test

import (
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/wang-junjian/omniruntime/internal/llama"
)

const testAlias = "30ca01f3-f86f-4d58-9455-4ba1fa7ceaf2"

func TestStreamParserPreservesDeltasAcrossReadsAndCRLF(t *testing.T) {
	stream := ": comment\r\n" + chatChunk("{\"role\":\"assistant\",\"content\":null}", "null") +
		"data: {\"id\":\"upstream\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"" + testAlias + "\",\r\n" +
		"data: \"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"你\"}}]}\r\n\r\n" +
		chatChunk("{\"role\":\"assistant\",\"content\":\"好\"}", "null") +
		chatChunk("{\"content\":\"！\"}", "null") +
		chatChunk("{}", `"stop"`) +
		"data: [DONE]\r\n\r\n"
	parser := llama.NewStreamParser(iotest.OneByteReader(strings.NewReader(stream)), testAlias)
	for i, expected := range []llama.ChatDelta{
		{Role: "assistant"},
		{Content: "你"},
		{Content: "好"},
		{Content: "！"},
		{FinishReason: "stop"},
	} {
		delta, err := parser.Next()
		if err != nil {
			t.Fatalf("Next(%d) error = %v", i, err)
		}
		if delta != expected {
			t.Errorf("Next(%d) = %+v, want %+v", i, delta, expected)
		}
	}
	if _, err := parser.Next(); !errors.Is(err, io.EOF) {
		t.Fatalf("final Next() error = %v, want EOF", err)
	}
}

func TestStreamParserRejectsInvalidTerminalAndChunkSequences(t *testing.T) {
	first := chatChunk("{\"role\":\"assistant\",\"content\":\"ok\"}", "null")
	finish := chatChunk("{}", `"length"`)
	tests := map[string]string{
		"empty":              "",
		"EOF before finish":  first,
		"EOF before DONE":    first + finish,
		"DONE before finish": first + "data: [DONE]\n\n",
		"chunk after finish": first + finish + chatChunk("{\"content\":\"late\"}", "null") + "data: [DONE]\n\n",
		"data after DONE":    first + finish + "data: [DONE]\n\nextra",
		"wrong alias":        strings.Replace(first+finish+"data: [DONE]\n\n", `"model":"`+testAlias+`"`, `"model":"other"`, 1),
		"missing first role": chatChunk("{\"content\":\"ok\"}", "null") + finish + "data: [DONE]\n\n",
		"multiple choices":   chatChunk("{\"role\":\"assistant\",\"content\":\"ok\"}", "null") + strings.Replace(finish, `"index":0`, `"index":0},{"index":1`, 1) + "data: [DONE]\n\n",
		"null delta":         chatChunk("null", "null"),
		"null role":          strings.Replace(first, `"role":"assistant"`, `"role":null`, 1),
		"tool call":          chatChunk("{\"role\":\"assistant\",\"tool_calls\":[]}", "null"),
		"duplicate key":      strings.Replace(first, `"role":"assistant"`, `"role":"assistant","role":"assistant"`, 1),
		"bad finish":         first + chatChunk("{}", `"cancelled"`) + "data: [DONE]\n\n",
	}
	for name, stream := range tests {
		t.Run(name, func(t *testing.T) {
			parser := llama.NewStreamParser(strings.NewReader(stream), testAlias)
			var err error
			for err == nil {
				_, err = parser.Next()
			}
			if errors.Is(err, io.EOF) {
				t.Fatal("parser accepted an invalid stream")
			}
		})
	}
}

func TestStreamParserRejectsInvalidUTF8AndOversizedLines(t *testing.T) {
	for name, data := range map[string][]byte{
		"UTF8": append([]byte("data: "), 0xff, '\n', '\n'),
		"line": []byte("data: " + strings.Repeat("x", 1<<20) + "\n\n"),
	} {
		t.Run(name, func(t *testing.T) {
			parser := llama.NewStreamParser(strings.NewReader(string(data)), testAlias)
			if _, err := parser.Next(); err == nil || errors.Is(err, io.EOF) {
				t.Fatalf("Next() error = %v, want validation error", err)
			}
		})
	}
}

func chatChunk(delta, finishReason string) string {
	return "data: {\"id\":\"upstream\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"" + testAlias + "\",\"choices\":[{\"index\":0,\"delta\":" + delta + ",\"finish_reason\":" + finishReason + "}]}\n\n"
}
