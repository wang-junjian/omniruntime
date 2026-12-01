package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"strconv"
	"time"

	"github.com/wang-junjian/omniruntime/internal/wav"
	"github.com/wang-junjian/omniruntime/internal/worker"
)

func main() {
	config := worker.ParseFlags()
	config.Engine = &fixtureEngine{inputRoot: config.InputRoot}
	if err := worker.Serve(config); err != nil {
		log.Printf("fixture worker stopped: %v", err)
		os.Exit(1)
	}
}

type fixtureEngine struct {
	inputRoot string
	options   worker.LoadOptions
}

func (e *fixtureEngine) Implementation() string {
	return "fixture-only"
}

func (e *fixtureEngine) Version() string {
	return "fixture-1.0"
}

func (e *fixtureEngine) Load(ctx context.Context, request worker.LoadRequest) (worker.LoadResult, error) {
	if request.Manifest.Implementation != "fixture-only" {
		return worker.LoadResult{}, &worker.Error{Code: "capability_unsupported", Message: "fixture worker 只接受 fixture-only manifest"}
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
	return worker.LoadResult{
		InstanceID:     request.InstanceID,
		Capabilities:   []string{"asr"},
		WorkerVersion:  e.Version(),
		MaxConcurrency: 1,
		QueueCapacity:  0,
		Options:        request.Options,
	}, nil
}

func (e *fixtureEngine) Infer(ctx context.Context, request worker.InferRequest) (worker.InferenceResult, error) {
	started := time.Now()
	if os.Getenv("OMNIRUNTIME_FIXTURE_CRASH_INFER") == "1" {
		os.Exit(2)
	}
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
	text := fmt.Sprintf("FIXTURE 识别文本 samples=%d lang=%s", len(audio.Samples), e.options.LanguageHint)
	return worker.InferenceResult{
		Output: worker.InferenceOutput{
			Text:     text,
			Language: e.options.LanguageHint,
			Usage: worker.InferenceUsage{
				InputAudioMS: int64(len(audio.Samples)) * 1000 / int64(audio.SampleRate),
			},
		},
		Metrics: worker.InferenceMetrics{InferenceMS: time.Since(started).Milliseconds()},
	}, nil
}

func (e *fixtureEngine) Close() error {
	return nil
}

func fixtureDuration(name string) time.Duration {
	value, err := strconv.Atoi(os.Getenv(name))
	if err != nil || value <= 0 {
		return 0
	}
	return time.Duration(value) * time.Millisecond
}
