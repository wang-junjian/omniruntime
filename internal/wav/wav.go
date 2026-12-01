// Package wav decodes the PCM WAV subset accepted by stage 3 ASR.
package wav

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

const maxBytes = 25 * 1024 * 1024

// Audio contains interleaved PCM samples converted to [-1, 1].
type Audio struct {
	Samples    []float32
	SampleRate int
}

// Decode requires 16 kHz, mono, 16-bit integer PCM and complete RIFF chunks.
func Decode(r io.Reader) (Audio, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxBytes+1))
	if err != nil {
		return Audio{}, err
	}
	if len(data) > maxBytes {
		return Audio{}, errors.New("WAV exceeds 25 MiB")
	}
	if len(data) < 12 || string(data[0:4]) != "RIFF" || string(data[8:12]) != "WAVE" {
		return Audio{}, errors.New("not RIFF/WAVE")
	}
	riffSize := uint64(binary.LittleEndian.Uint32(data[4:8]))
	if riffSize < 4 || riffSize+8 != uint64(len(data)) {
		return Audio{}, errors.New("RIFF size does not match file length")
	}

	var format []byte
	var pcm []byte
	for position := 12; position < len(data); {
		if len(data)-position < 8 {
			return Audio{}, errors.New("truncated chunk header")
		}
		chunkSize := uint64(binary.LittleEndian.Uint32(data[position+4 : position+8]))
		start := position + 8
		end := uint64(start) + chunkSize
		if end > uint64(len(data)) {
			return Audio{}, errors.New("truncated chunk payload")
		}
		payload := data[start:int(end)]
		switch string(data[position : position+4]) {
		case "fmt ":
			if format != nil {
				return Audio{}, errors.New("duplicate fmt chunk")
			}
			format = payload
		case "data":
			if pcm != nil {
				return Audio{}, errors.New("duplicate data chunk")
			}
			pcm = payload
		}
		next := end + chunkSize%2
		if next > uint64(len(data)) {
			return Audio{}, errors.New("missing chunk padding")
		}
		position = int(next)
	}
	if len(format) < 16 {
		return Audio{}, errors.New("missing or truncated fmt chunk")
	}
	if pcm == nil {
		return Audio{}, errors.New("missing data chunk")
	}
	if binary.LittleEndian.Uint16(format[0:2]) != 1 {
		return Audio{}, errors.New("audio format is not integer PCM")
	}
	if binary.LittleEndian.Uint16(format[2:4]) != 1 {
		return Audio{}, errors.New("audio is not mono")
	}
	sampleRate := binary.LittleEndian.Uint32(format[4:8])
	if sampleRate != 16000 {
		return Audio{}, fmt.Errorf("sample rate is %d, want 16000", sampleRate)
	}
	if binary.LittleEndian.Uint32(format[8:12]) != 32000 {
		return Audio{}, errors.New("byte rate is not 32000")
	}
	if binary.LittleEndian.Uint16(format[12:14]) != 2 {
		return Audio{}, errors.New("block alignment is not 2")
	}
	if binary.LittleEndian.Uint16(format[14:16]) != 16 {
		return Audio{}, errors.New("sample width is not 16 bits")
	}
	if len(pcm) == 0 || len(pcm)%2 != 0 {
		return Audio{}, errors.New("PCM data must contain complete non-empty samples")
	}
	samples := make([]float32, len(pcm)/2)
	for index := range samples {
		value := int16(binary.LittleEndian.Uint16(pcm[index*2 : index*2+2]))
		samples[index] = float32(value) / 32768
	}
	return Audio{Samples: samples, SampleRate: int(sampleRate)}, nil
}
