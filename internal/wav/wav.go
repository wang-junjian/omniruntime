// Package wav decodes the PCM WAV subset accepted by stage 3 ASR.
package wav

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
)

// MaxBytes is the shared input and output WAV limit.
const MaxBytes = 25 * 1024 * 1024

// Audio contains interleaved PCM samples converted to [-1, 1].
type Audio struct {
	Samples    []float32
	SampleRate int
}

// Decode requires 16 kHz, mono, 16-bit integer PCM and complete RIFF chunks.
func Decode(r io.Reader) (Audio, error) {
	data, err := io.ReadAll(io.LimitReader(r, MaxBytes+1))
	if err != nil {
		return Audio{}, err
	}
	if len(data) > MaxBytes {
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

// Info describes verified mono PCM16 WAV content.
type Info struct {
	SampleRate int
	Samples    int64
	DurationMS int64
}

// InspectPCM16 streams through a complete RIFF file and validates its PCM layout.
func InspectPCM16(r io.Reader) (Info, error) {
	var header [12]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return Info{}, errors.New("truncated RIFF header")
	}
	if string(header[0:4]) != "RIFF" || string(header[8:12]) != "WAVE" {
		return Info{}, errors.New("not RIFF/WAVE")
	}
	riffSize := uint64(binary.LittleEndian.Uint32(header[4:8]))
	if riffSize < 4 || riffSize+8 > uint64(MaxBytes) {
		return Info{}, errors.New("RIFF size is invalid or exceeds 25 MiB")
	}
	remaining := int64(riffSize - 4)
	var format [16]byte
	haveFormat := false
	dataBytes := int64(-1)
	for remaining > 0 {
		if remaining < 8 {
			return Info{}, errors.New("truncated chunk header")
		}
		var chunk [8]byte
		if _, err := io.ReadFull(r, chunk[:]); err != nil {
			return Info{}, errors.New("truncated chunk header")
		}
		remaining -= 8
		size := int64(binary.LittleEndian.Uint32(chunk[4:8]))
		if size > remaining {
			return Info{}, errors.New("truncated chunk payload")
		}
		switch string(chunk[0:4]) {
		case "fmt ":
			if haveFormat || size < 16 {
				return Info{}, errors.New("missing, duplicate, or truncated fmt chunk")
			}
			if _, err := io.ReadFull(r, format[:]); err != nil {
				return Info{}, errors.New("truncated fmt chunk")
			}
			if err := discardN(r, size-16); err != nil {
				return Info{}, err
			}
			haveFormat = true
		case "data":
			if dataBytes >= 0 {
				return Info{}, errors.New("duplicate data chunk")
			}
			dataBytes = size
			if err := discardN(r, size); err != nil {
				return Info{}, err
			}
		default:
			if err := discardN(r, size); err != nil {
				return Info{}, err
			}
		}
		remaining -= size
		if size%2 != 0 {
			if remaining < 1 {
				return Info{}, errors.New("missing chunk padding")
			}
			if err := discardN(r, 1); err != nil {
				return Info{}, err
			}
			remaining--
		}
	}
	var trailing [1]byte
	if n, err := r.Read(trailing[:]); n != 0 || err == nil {
		return Info{}, errors.New("trailing bytes after RIFF")
	} else if !errors.Is(err, io.EOF) {
		return Info{}, err
	}
	if !haveFormat {
		return Info{}, errors.New("missing fmt chunk")
	}
	if binary.LittleEndian.Uint16(format[0:2]) != 1 ||
		binary.LittleEndian.Uint16(format[2:4]) != 1 ||
		binary.LittleEndian.Uint16(format[12:14]) != 2 ||
		binary.LittleEndian.Uint16(format[14:16]) != 16 {
		return Info{}, errors.New("WAV must be mono integer PCM16")
	}
	sampleRate := binary.LittleEndian.Uint32(format[4:8])
	if sampleRate == 0 || uint64(binary.LittleEndian.Uint32(format[8:12])) != uint64(sampleRate)*2 {
		return Info{}, errors.New("WAV sample rate or byte rate is invalid")
	}
	if dataBytes <= 0 || dataBytes%2 != 0 {
		return Info{}, errors.New("PCM data must contain complete non-empty samples")
	}
	samples := dataBytes / 2
	return Info{SampleRate: int(sampleRate), Samples: samples, DurationMS: samples * 1000 / int64(sampleRate)}, nil
}

// WritePCM16 writes one canonical mono RIFF PCM16 WAV without retaining a second audio copy.
func WritePCM16(w io.Writer, sampleRate int, samples []float32) error {
	if sampleRate <= 0 || uint64(sampleRate)*2 > uint64(^uint32(0)) {
		return errors.New("invalid PCM sample rate")
	}
	if len(samples) == 0 || int64(len(samples))*2+44 > MaxBytes {
		return errors.New("PCM samples are empty or exceed 25 MiB")
	}
	dataBytes := len(samples) * 2
	var header [44]byte
	copy(header[0:4], "RIFF")
	binary.LittleEndian.PutUint32(header[4:8], uint32(36+dataBytes))
	copy(header[8:12], "WAVE")
	copy(header[12:16], "fmt ")
	binary.LittleEndian.PutUint32(header[16:20], 16)
	binary.LittleEndian.PutUint16(header[20:22], 1)
	binary.LittleEndian.PutUint16(header[22:24], 1)
	binary.LittleEndian.PutUint32(header[24:28], uint32(sampleRate))
	binary.LittleEndian.PutUint32(header[28:32], uint32(sampleRate)*2)
	binary.LittleEndian.PutUint16(header[32:34], 2)
	binary.LittleEndian.PutUint16(header[34:36], 16)
	copy(header[36:40], "data")
	binary.LittleEndian.PutUint32(header[40:44], uint32(dataBytes))
	if err := writeAll(w, header[:]); err != nil {
		return err
	}
	buffer := make([]byte, 32*1024)
	for len(samples) > 0 {
		count := min(len(samples), len(buffer)/2)
		for index, sample := range samples[:count] {
			value := float64(sample)
			if math.IsNaN(value) || math.IsInf(value, 0) {
				return errors.New("PCM sample is not finite")
			}
			value = max(-1, min(1, value))
			scaled := math.Round(value * 32768)
			scaled = max(-32768, min(32767, scaled))
			binary.LittleEndian.PutUint16(buffer[index*2:index*2+2], uint16(int16(scaled)))
		}
		if err := writeAll(w, buffer[:count*2]); err != nil {
			return err
		}
		samples = samples[count:]
	}
	return nil
}

func discardN(r io.Reader, count int64) error {
	if count == 0 {
		return nil
	}
	_, err := io.CopyN(io.Discard, r, count)
	if err != nil {
		return errors.New("truncated chunk payload")
	}
	return nil
}

func writeAll(w io.Writer, data []byte) error {
	for len(data) > 0 {
		n, err := w.Write(data)
		if err != nil {
			return err
		}
		if n <= 0 {
			return io.ErrShortWrite
		}
		data = data[n:]
	}
	return nil
}
