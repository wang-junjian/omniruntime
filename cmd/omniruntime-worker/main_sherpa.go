//go:build sherpa_onnx && cgo

package main

/*
#cgo LDFLAGS: -lsherpa-onnx-c-api
#include <sherpa-onnx/c-api/c-api.h>
#include <stdlib.h>
*/
import "C"

import (
	"context"
	"log"
	"os"
	"strings"
	"time"
	"unsafe"

	"github.com/wang-junjian/omniruntime/internal/wav"
	"github.com/wang-junjian/omniruntime/internal/worker"
)

func main() {
	config := worker.ParseFlags()
	config.Engine = &sherpaEngine{modelRoot: config.ModelRoot, inputRoot: config.InputRoot}
	if err := worker.Serve(config); err != nil {
		log.Printf("worker stopped: %v", err)
		os.Exit(1)
	}
}

type sherpaEngine struct {
	modelRoot  string
	inputRoot  string
	recognizer *C.SherpaOnnxOfflineRecognizer
	options    worker.LoadOptions
}

func (e *sherpaEngine) Implementation() string { return "sherpa-onnx" }
func (e *sherpaEngine) Version() string        { return "2.0.3" }

func (e *sherpaEngine) Load(_ context.Context, request worker.LoadRequest) (worker.LoadResult, error) {
	if request.Manifest.Implementation != "sherpa-onnx" || request.Manifest.Layout != "sherpa-onnx-package" ||
		request.Manifest.Capability != "asr" || request.Manifest.Runtime != "onnx" {
		return worker.LoadResult{}, &worker.Error{Code: "capability_unsupported", Message: "只支持 sherpa-onnx ONNX ASR 布局"}
	}
	if e.recognizer != nil {
		return worker.LoadResult{}, &worker.Error{Code: "instance_conflict", Message: "recognizer 已存在"}
	}
	if request.Resources.NumThreads < 1 || request.Resources.NumThreads > 32 || request.Resources.Provider != "cpu" ||
		request.Resources.MaxConcurrency != 1 || request.Resources.QueueCapacity != 0 {
		return worker.LoadResult{}, &worker.Error{Code: "invalid_request", Message: "worker 只支持 CPU、1 到 32 线程和单执行槽"}
	}
	if request.Model.Root != worker.ArtifactModel || request.Model.Path != request.Manifest.ID || request.Model.MIMEType != "application/x-directory" {
		return worker.LoadResult{}, &worker.Error{Code: "unauthorized_path", Message: "模型 artifact 不属于当前 manifest"}
	}
	var declaredBytes int64
	for _, name := range request.Manifest.Files {
		declaredBytes += request.Manifest.FileIntegrity[name].SizeBytes
	}
	if declaredBytes != request.Model.SizeBytes {
		return worker.LoadResult{}, &worker.Error{Code: "artifact_missing", Message: "模型 artifact 声明大小不匹配"}
	}
	modelPath, err := worker.ResolveModelFile(e.modelRoot, request.Manifest.ID, "model.int8.onnx", request.Manifest.FileIntegrity["model.int8.onnx"])
	if err != nil {
		return worker.LoadResult{}, err
	}
	tokensPath, err := worker.ResolveModelFile(e.modelRoot, request.Manifest.ID, "tokens.txt", request.Manifest.FileIntegrity["tokens.txt"])
	if err != nil {
		return worker.LoadResult{}, err
	}
	language := request.Options.LanguageHint
	if language == "" {
		language = "auto"
	}
	switch language {
	case "auto", "zh", "en", "ja", "ko", "yue":
	default:
		return worker.LoadResult{}, &worker.Error{Code: "invalid_request", Message: "SenseVoice language_hint 无效"}
	}

	cModel := C.CString(modelPath)
	defer C.free(unsafe.Pointer(cModel))
	cTokens := C.CString(tokensPath)
	defer C.free(unsafe.Pointer(cTokens))
	cProvider := C.CString("cpu")
	defer C.free(unsafe.Pointer(cProvider))
	cDecoding := C.CString("greedy_search")
	defer C.free(unsafe.Pointer(cDecoding))
	cLanguage := C.CString(language)
	defer C.free(unsafe.Pointer(cLanguage))

	var config C.SherpaOnnxOfflineRecognizerConfig
	config.feat_config.sample_rate = 16000
	config.feat_config.feature_dim = 80
	config.model_config.sense_voice.model = cModel
	config.model_config.sense_voice.language = cLanguage
	config.model_config.sense_voice.use_itn = 1
	config.model_config.tokens = cTokens
	config.model_config.num_threads = C.int(request.Resources.NumThreads)
	config.model_config.provider = cProvider
	config.decoding_method = cDecoding

	recognizer := C.SherpaOnnxCreateOfflineRecognizer(&config)
	if recognizer == nil {
		return worker.LoadResult{}, &worker.Error{Code: "inference_failed", Message: "创建 OfflineRecognizer 失败"}
	}
	e.recognizer = recognizer
	e.options = worker.LoadOptions{LanguageHint: language}
	return worker.LoadResult{
		InstanceID:     request.InstanceID,
		Capabilities:   []string{"asr"},
		WorkerVersion:  e.Version(),
		MaxConcurrency: 1,
		QueueCapacity:  0,
		Options:        e.options,
	}, nil
}

func (e *sherpaEngine) Infer(ctx context.Context, request worker.InferRequest) (worker.InferenceResult, error) {
	if e.recognizer == nil {
		return worker.InferenceResult{}, &worker.Error{Code: "model_not_loaded", Message: "recognizer 未加载"}
	}
	if err := ctx.Err(); err != nil {
		return worker.InferenceResult{}, err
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
		return worker.InferenceResult{}, &worker.Error{Code: "unsupported_audio_format", Message: "只支持完整的 16 kHz 单声道 16-bit PCM WAV"}
	}
	if err := ctx.Err(); err != nil {
		return worker.InferenceResult{}, err
	}

	stream := C.SherpaOnnxCreateOfflineStream(e.recognizer)
	if stream == nil {
		return worker.InferenceResult{}, &worker.Error{Code: "inference_failed", Message: "创建 stream 失败"}
	}
	defer C.SherpaOnnxDestroyOfflineStream(stream)
	started := time.Now()
	C.SherpaOnnxAcceptWaveformOffline(stream, C.int(audio.SampleRate), (*C.float)(unsafe.Pointer(&audio.Samples[0])), C.int(len(audio.Samples)))
	C.SherpaOnnxDecodeOfflineStream(e.recognizer, stream)
	inferenceMS := time.Since(started).Milliseconds()
	if err := ctx.Err(); err != nil {
		return worker.InferenceResult{}, err
	}
	result := C.SherpaOnnxGetOfflineStreamResult(stream)
	if result == nil {
		return worker.InferenceResult{}, &worker.Error{Code: "inference_failed", Message: "识别结果为空"}
	}
	defer C.SherpaOnnxDestroyOfflineRecognizerResult(result)
	text := C.GoString(result.text)
	language := C.GoString(result.lang)
	if strings.HasPrefix(language, "<|") && strings.HasSuffix(language, "|>") {
		language = strings.TrimSuffix(strings.TrimPrefix(language, "<|"), "|>")
	}
	if language == "" && e.options.LanguageHint != "auto" {
		language = e.options.LanguageHint
	}
	if language == "auto" {
		language = ""
	}
	if err := ctx.Err(); err != nil {
		return worker.InferenceResult{}, err
	}
	return worker.InferenceResult{
		Output: worker.InferenceOutput{
			Text:     text,
			Language: language,
			Usage: worker.InferenceUsage{
				InputAudioMS: int64(len(audio.Samples)) * 1000 / int64(audio.SampleRate),
			},
		},
		Metrics: worker.InferenceMetrics{InferenceMS: inferenceMS},
	}, nil
}

func (e *sherpaEngine) Close() error {
	if e.recognizer != nil {
		C.SherpaOnnxDestroyOfflineRecognizer(e.recognizer)
		e.recognizer = nil
	}
	return nil
}
