package wav_test

import (
	"bytes"
	"encoding/binary"
	"io"
	"math"
	"testing"

	"github.com/wang-junjian/omniruntime/internal/wav"
)

func TestDecodePCMWithVariableChunks(t *testing.T) {
	input := makeWAV([]byte{0, 0, 255, 127, 0, 128}, nil)
	input = withChunkBeforeFmt(input, "JUNK", []byte{1, 2, 3})
	audio, err := wav.Decode(bytes.NewReader(input))
	if err != nil {
		t.Fatal(err)
	}
	if audio.SampleRate != 16000 || len(audio.Samples) != 3 {
		t.Fatalf("audio = %+v", audio)
	}
	if audio.Samples[0] != 0 || audio.Samples[1] < 0.999 || audio.Samples[2] != -1 {
		t.Errorf("samples = %v", audio.Samples)
	}
}

func TestDecodeRejectsInvalidOrTruncatedAudio(t *testing.T) {
	valid := makeWAV([]byte{1, 0}, nil)
	tests := []struct {
		name  string
		input func() []byte
	}{
		{name: "truncated data", input: func() []byte { return valid[:len(valid)-1] }},
		{name: "empty data", input: func() []byte { return makeWAV(nil, nil) }},
		{name: "odd sample data", input: func() []byte { return makeWAV([]byte{1}, nil) }},
		{name: "compressed", input: func() []byte {
			return makeWAV([]byte{1, 0}, func(data []byte) { binary.LittleEndian.PutUint16(data[20:22], 3) })
		}},
		{name: "stereo", input: func() []byte {
			return makeWAV([]byte{1, 0}, func(data []byte) { binary.LittleEndian.PutUint16(data[22:24], 2) })
		}},
		{name: "wrong rate", input: func() []byte {
			return makeWAV([]byte{1, 0}, func(data []byte) { binary.LittleEndian.PutUint32(data[24:28], 8000) })
		}},
		{name: "wrong byte rate", input: func() []byte {
			return makeWAV([]byte{1, 0}, func(data []byte) { binary.LittleEndian.PutUint32(data[28:32], 1) })
		}},
		{name: "wrong block align", input: func() []byte {
			return makeWAV([]byte{1, 0}, func(data []byte) { binary.LittleEndian.PutUint16(data[32:34], 4) })
		}},
		{name: "wrong width", input: func() []byte {
			return makeWAV([]byte{1, 0}, func(data []byte) { binary.LittleEndian.PutUint16(data[34:36], 8) })
		}},
		{name: "declared data exceeds file", input: func() []byte {
			data := bytes.Clone(valid)
			binary.LittleEndian.PutUint32(data[40:44], 100)
			return data
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := wav.Decode(bytes.NewReader(test.input())); err == nil {
				t.Fatal("Decode succeeded, want error")
			}
		})
	}
}

func TestWriteAndInspectPCM16(t *testing.T) {
	var buffer bytes.Buffer
	if err := wav.WritePCM16(&buffer, 24000, []float32{-2, -1, 0, 1, 2}); err != nil {
		t.Fatal(err)
	}
	info, err := wav.InspectPCM16(bytes.NewReader(buffer.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	if info.SampleRate != 24000 || info.Samples != 5 || info.DurationMS != 0 {
		t.Fatalf("info = %+v", info)
	}
	data := buffer.Bytes()
	if got := int16(binary.LittleEndian.Uint16(data[44:46])); got != -32768 {
		t.Fatalf("first clamped sample = %d", got)
	}
	if got := int16(binary.LittleEndian.Uint16(data[len(data)-2:])); got != 32767 {
		t.Fatalf("last clamped sample = %d", got)
	}
	withExtra := withChunkBeforeFmt(buffer.Bytes(), "JUNK", []byte{1, 2, 3})
	if _, err := wav.InspectPCM16(bytes.NewReader(withExtra)); err != nil {
		t.Fatal(err)
	}
	if _, err := wav.InspectPCM16(bytes.NewReader(append(buffer.Bytes(), 0))); err == nil {
		t.Fatal("InspectPCM16 accepted trailing bytes")
	}
}

func TestWritePCM16RejectsNonFiniteAndEmptySamples(t *testing.T) {
	for _, samples := range [][]float32{nil, {float32(math.NaN())}, {float32(math.Inf(1))}} {
		if err := wav.WritePCM16(io.Discard, 24000, samples); err == nil {
			t.Fatalf("WritePCM16(%v) succeeded", samples)
		}
	}
}

func makeWAV(pcm []byte, mutate func([]byte)) []byte {
	data := make([]byte, 44+len(pcm))
	copy(data[0:4], "RIFF")
	binary.LittleEndian.PutUint32(data[4:8], uint32(len(data)-8))
	copy(data[8:12], "WAVE")
	copy(data[12:16], "fmt ")
	binary.LittleEndian.PutUint32(data[16:20], 16)
	binary.LittleEndian.PutUint16(data[20:22], 1)
	binary.LittleEndian.PutUint16(data[22:24], 1)
	binary.LittleEndian.PutUint32(data[24:28], 16000)
	binary.LittleEndian.PutUint32(data[28:32], 32000)
	binary.LittleEndian.PutUint16(data[32:34], 2)
	binary.LittleEndian.PutUint16(data[34:36], 16)
	copy(data[36:40], "data")
	binary.LittleEndian.PutUint32(data[40:44], uint32(len(pcm)))
	copy(data[44:], pcm)
	if mutate != nil {
		mutate(data)
	}
	return data
}

func withChunkBeforeFmt(input []byte, name string, payload []byte) []byte {
	chunk := make([]byte, 8+len(payload)+len(payload)%2)
	copy(chunk[0:4], name)
	binary.LittleEndian.PutUint32(chunk[4:8], uint32(len(payload)))
	copy(chunk[8:], payload)
	result := make([]byte, 0, len(input)+len(chunk))
	result = append(result, input[:12]...)
	result = append(result, chunk...)
	result = append(result, input[12:]...)
	binary.LittleEndian.PutUint32(result[4:8], uint32(len(result)-8))
	return result
}
