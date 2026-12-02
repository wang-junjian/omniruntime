package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/wang-junjian/omniruntime/internal/artifact"
	"github.com/wang-junjian/omniruntime/internal/wav"
	"github.com/wang-junjian/omniruntime/internal/worker"
)

func main() {
	config := worker.ParseFlags()
	outputs, err := artifact.NewOutputStore(filepath.Join(config.RuntimeRoot, "output"))
	if err != nil {
		log.Printf("initialize fixture output store: %v", err)
		os.Exit(1)
	}
	config.Engine = &fixtureEngine{inputRoot: config.InputRoot, outputs: outputs}
	if err := worker.Serve(config); err != nil {
		log.Printf("fixture worker stopped: %v", err)
		os.Exit(1)
	}
}

type fixtureEngine struct {
	inputRoot  string
	outputs    *artifact.OutputStore
	options    worker.LoadOptions
	capability string
	voices     map[string]int32
	sampleRate int
}

func (e *fixtureEngine) Implementation() string { return "fixture-only" }
func (e *fixtureEngine) Version() string        { return "fixture-1.0" }
func (e *fixtureEngine) Capabilities() []string { return []string{"asr", "tts"} }

func (e *fixtureEngine) Load(ctx context.Context, request worker.LoadRequest) (worker.LoadResult, error) {
	if request.Manifest.Implementation != "fixture-only" {
		return worker.LoadResult{}, &worker.Error{Code: "capability_unsupported", Message: "fixture worker 只接受 fixture-only manifest"}
	}
	capability := string(request.Manifest.Capability)
	if capability != "asr" && capability != "tts" {
		return worker.LoadResult{}, &worker.Error{Code: "capability_unsupported", Message: "fixture worker 只支持 ASR 和 TTS"}
	}
	if delay := fixtureDuration("OMNIRUNTIME_FIXTURE_LOAD_DELAY_MS"); delay > 0 {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return worker.LoadResult{}, ctx.Err()
		}
	}
	if os.Getenv("OMNIRUNTIME_FIXTURE_LOAD_ERROR") == "1" {
		return worker.LoadResult{}, &worker.Error{Code: "inference_failed", Message: "fixture load 按测试配置失败"}
	}
	e.options = request.Options
	e.capability = capability
	e.voices = make(map[string]int32, len(request.Manifest.Capabilities.Voices))
	numSpeakers := 0
	for _, voice := range request.Manifest.Capabilities.Voices {
		e.voices[voice.ID] = voice.SpeakerID
		numSpeakers = max(numSpeakers, int(voice.SpeakerID)+1)
	}
	result := worker.LoadResult{
		InstanceID: request.InstanceID, Capabilities: []string{capability}, WorkerVersion: e.Version(),
		MaxConcurrency: 1, QueueCapacity: 0, Options: request.Options,
	}
	if capability == "tts" {
		e.sampleRate = 24000
		result.SampleRate = e.sampleRate
		result.NumSpeakers = numSpeakers
	}
	return result, nil
}

func (e *fixtureEngine) Infer(ctx context.Context, request worker.InferRequest) (worker.InferenceResult, error) {
	started := time.Now()
	if os.Getenv("OMNIRUNTIME_FIXTURE_CRASH_INFER") == "1" {
		os.Exit(2)
	}
	if string(request.Capability) != e.capability {
		return worker.InferenceResult{}, &worker.Error{Code: "capability_unsupported", Message: "请求 capability 与 load 不一致"}
	}
	if delay := fixtureDuration("OMNIRUNTIME_FIXTURE_DELAY_MS"); delay > 0 {
		if os.Getenv("OMNIRUNTIME_FIXTURE_IGNORE_CANCEL") == "1" {
			time.Sleep(delay)
		} else {
			select {
			case <-ctx.Done():
				return worker.InferenceResult{}, ctx.Err()
			case <-time.After(delay):
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return worker.InferenceResult{}, err
	}
	if request.Capability == "tts" {
		return e.synthesize(ctx, request, started)
	}
	return e.transcribe(request, started)
}

func (e *fixtureEngine) transcribe(request worker.InferRequest, started time.Time) (worker.InferenceResult, error) {
	if len(request.Input.Artifacts) != 1 {
		return worker.InferenceResult{}, &worker.Error{Code: "invalid_request", Message: "需要恰好一个音频 artifact"}
	}
	file, err := worker.ResolveArtifact(e.inputRoot, request.RequestID, request.Input.Artifacts[0])
	if err != nil {
		return worker.InferenceResult{}, err
	}
	audio, err := wav.Decode(file)
	file.Close()
	if err != nil {
		return worker.InferenceResult{}, &worker.Error{Code: "unsupported_audio_format", Message: "只支持 16 kHz 单声道 16-bit PCM WAV"}
	}
	text := fmt.Sprintf("FIXTURE 识别文本 samples=%d lang=%s", len(audio.Samples), e.options.LanguageHint)
	return worker.InferenceResult{
		Output: worker.InferenceOutput{
			Text: text, Language: e.options.LanguageHint,
			Usage: worker.InferenceUsage{InputAudioMS: int64(len(audio.Samples)) * 1000 / int64(audio.SampleRate)},
		},
		Metrics: worker.InferenceMetrics{InferenceMS: time.Since(started).Milliseconds()},
	}, nil
}

func (e *fixtureEngine) synthesize(ctx context.Context, request worker.InferRequest, started time.Time) (worker.InferenceResult, error) {
	speakerID, ok := e.voices[request.StandardOptions.Voice]
	if !ok || request.StandardOptions.Speed == nil || *request.StandardOptions.Speed < 0.25 ||
		*request.StandardOptions.Speed > 4 || math.IsNaN(*request.StandardOptions.Speed) || math.IsInf(*request.StandardOptions.Speed, 0) ||
		request.StandardOptions.ResponseFormat != "wav" || len(request.Input.Artifacts) != 0 ||
		strings.TrimSpace(request.Input.Text) == "" || strings.ContainsRune(request.Input.Text, '\x00') {
		return worker.InferenceResult{}, &worker.Error{Code: "invalid_request", Message: "TTS fixture 请求参数无效"}
	}
	speed := *request.StandardOptions.Speed
	digest := sha256.Sum256([]byte(request.Input.Text))
	frequency := 330 + float64(digest[0]) + float64(speakerID)*40
	sampleRate := e.sampleRate
	if override := os.Getenv("OMNIRUNTIME_FIXTURE_OUTPUT_SAMPLE_RATE"); override != "" {
		parsed, err := strconv.Atoi(override)
		if err != nil || parsed <= 0 {
			return worker.InferenceResult{}, &worker.Error{Code: "inference_failed", Message: "fixture 输出采样率开关无效"}
		}
		sampleRate = parsed
	}
	count := int(float64(sampleRate) * 0.2 / speed)
	samples := make([]float32, count)
	for index := range samples {
		samples[index] = 0.2 * float32(math.Sin(2*math.Pi*frequency*float64(index)/float64(sampleRate)))
	}
	staged, err := e.outputs.Stage(request.InstanceID, request.RequestID)
	if err != nil {
		return worker.InferenceResult{}, err
	}
	defer staged.Close()
	if os.Getenv("OMNIRUNTIME_FIXTURE_OUTPUT_INVALID_WAV") == "1" {
		_, err = staged.Write([]byte("not a WAV"))
	} else {
		err = wav.WritePCM16(staged, sampleRate, samples)
	}
	if err != nil {
		return worker.InferenceResult{}, err
	}
	ref, err := staged.Commit()
	if err != nil {
		return worker.InferenceResult{}, err
	}
	if os.Getenv("OMNIRUNTIME_FIXTURE_OUTPUT_BAD_SHA") == "1" {
		ref.SHA256 = strings.Repeat("0", 64)
	}
	if err := ctx.Err(); err != nil {
		return worker.InferenceResult{}, err
	}
	return worker.InferenceResult{
		Output: worker.InferenceOutput{
			Artifacts: []worker.ArtifactRef{{
				Root: worker.ArtifactOutput, Path: ref.Path, MIMEType: ref.MIMEType, SizeBytes: ref.SizeBytes, SHA256: ref.SHA256,
			}},
			Usage: worker.InferenceUsage{OutputAudioMS: int64(len(samples)) * 1000 / int64(sampleRate)},
		},
		Metrics: worker.InferenceMetrics{InferenceMS: time.Since(started).Milliseconds()},
	}, nil
}

func (e *fixtureEngine) Close() error { return nil }

func fixtureDuration(name string) time.Duration {
	value, err := strconv.Atoi(os.Getenv(name))
	if err != nil || value <= 0 {
		return 0
	}
	return time.Duration(value) * time.Millisecond
}
