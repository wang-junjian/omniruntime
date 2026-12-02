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
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
	"unsafe"

	"github.com/wang-junjian/omniruntime/internal/artifact"
	"github.com/wang-junjian/omniruntime/internal/wav"
	"github.com/wang-junjian/omniruntime/internal/worker"
)

func main() {
	config := worker.ParseFlags()
	outputs, err := artifact.NewOutputStore(filepath.Join(config.RuntimeRoot, "output"))
	if err != nil {
		log.Printf("initialize output store: %v", err)
		os.Exit(1)
	}
	config.Engine = &sherpaEngine{modelRoot: config.ModelRoot, inputRoot: config.InputRoot, outputs: outputs}
	if err := worker.Serve(config); err != nil {
		log.Printf("worker stopped: %v", err)
		os.Exit(1)
	}
}

type sherpaEngine struct {
	modelRoot  string
	inputRoot  string
	outputs    *artifact.OutputStore
	recognizer *C.SherpaOnnxOfflineRecognizer
	tts        *C.SherpaOnnxOfflineTts
	options    worker.LoadOptions
	capability string
	voices     map[string]int32
	sampleRate int
}

func (e *sherpaEngine) Implementation() string { return "sherpa-onnx" }
func (e *sherpaEngine) Version() string        { return "2.0.3" }
func (e *sherpaEngine) Capabilities() []string { return []string{"asr", "tts"} }

func (e *sherpaEngine) Load(_ context.Context, request worker.LoadRequest) (worker.LoadResult, error) {
	capability := string(request.Manifest.Capability)
	if request.Manifest.Implementation != "sherpa-onnx" || request.Manifest.Layout != "sherpa-onnx-package" ||
		(capability != "asr" && capability != "tts") || request.Manifest.Runtime != "onnx" {
		return worker.LoadResult{}, &worker.Error{Code: "capability_unsupported", Message: "只支持 sherpa-onnx ONNX ASR 和 TTS 布局"}
	}
	if e.recognizer != nil || e.tts != nil {
		return worker.LoadResult{}, &worker.Error{Code: "instance_conflict", Message: "模型引擎已存在"}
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
	if capability == "tts" {
		return e.loadTTS(request)
	}
	return e.loadASR(request)
}

func (e *sherpaEngine) loadASR(request worker.LoadRequest) (worker.LoadResult, error) {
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
	e.capability = "asr"
	e.options = worker.LoadOptions{LanguageHint: language}
	return worker.LoadResult{
		InstanceID: request.InstanceID, Capabilities: []string{"asr"}, WorkerVersion: e.Version(),
		MaxConcurrency: 1, QueueCapacity: 0, Options: e.options,
	}, nil
}

func (e *sherpaEngine) loadTTS(request worker.LoadRequest) (worker.LoadResult, error) {
	paths := make(map[string]string, 5)
	for _, name := range []string{"model.int8.onnx", "voices.bin", "tokens.txt", "lexicon-us-en.txt", "lexicon-zh.txt"} {
		filename, err := worker.ResolveModelFile(e.modelRoot, request.Manifest.ID, name, request.Manifest.FileIntegrity[name])
		if err != nil {
			return worker.LoadResult{}, err
		}
		paths[name] = filename
	}
	cModel := C.CString(paths["model.int8.onnx"])
	defer C.free(unsafe.Pointer(cModel))
	cVoices := C.CString(paths["voices.bin"])
	defer C.free(unsafe.Pointer(cVoices))
	cTokens := C.CString(paths["tokens.txt"])
	defer C.free(unsafe.Pointer(cTokens))
	cLexicon := C.CString(paths["lexicon-us-en.txt"] + "," + paths["lexicon-zh.txt"])
	defer C.free(unsafe.Pointer(cLexicon))
	cProvider := C.CString(request.Resources.Provider)
	defer C.free(unsafe.Pointer(cProvider))

	var config C.SherpaOnnxOfflineTtsConfig
	config.model.kokoro.model = cModel
	config.model.kokoro.voices = cVoices
	config.model.kokoro.tokens = cTokens
	config.model.kokoro.lexicon = cLexicon
	config.model.kokoro.length_scale = 1
	config.model.num_threads = C.int(request.Resources.NumThreads)
	config.model.provider = cProvider
	config.max_num_sentences = 2
	tts := C.SherpaOnnxCreateOfflineTts(&config)
	if tts == nil {
		return worker.LoadResult{}, &worker.Error{Code: "inference_failed", Message: "创建 Kokoro OfflineTts 失败"}
	}
	sampleRate := int(C.SherpaOnnxOfflineTtsSampleRate(tts))
	numSpeakers := int(C.SherpaOnnxOfflineTtsNumSpeakers(tts))
	if sampleRate <= 0 {
		C.SherpaOnnxDestroyOfflineTts(tts)
		return worker.LoadResult{}, &worker.Error{Code: "inference_failed", Message: "Kokoro 未报告有效输出采样率"}
	}
	voices := make(map[string]int32, len(request.Manifest.Capabilities.Voices))
	for _, voice := range request.Manifest.Capabilities.Voices {
		if int(voice.SpeakerID) >= numSpeakers {
			C.SherpaOnnxDestroyOfflineTts(tts)
			return worker.LoadResult{}, &worker.Error{Code: "inference_failed", Message: "Kokoro speaker 数不覆盖 manifest voices"}
		}
		voices[voice.ID] = voice.SpeakerID
	}
	e.tts = tts
	e.capability = "tts"
	e.voices = voices
	e.sampleRate = sampleRate
	return worker.LoadResult{
		InstanceID: request.InstanceID, Capabilities: []string{"tts"}, WorkerVersion: e.Version(),
		MaxConcurrency: 1, QueueCapacity: 0, Options: request.Options,
		SampleRate: sampleRate, NumSpeakers: numSpeakers,
	}, nil
}

func (e *sherpaEngine) Infer(ctx context.Context, request worker.InferRequest) (worker.InferenceResult, error) {
	if string(request.Capability) != e.capability {
		return worker.InferenceResult{}, &worker.Error{Code: "capability_unsupported", Message: "请求 capability 与 load 不一致"}
	}
	if err := ctx.Err(); err != nil {
		return worker.InferenceResult{}, err
	}
	if request.Capability == "tts" {
		return e.synthesize(ctx, request)
	}
	return e.transcribe(ctx, request)
}

func (e *sherpaEngine) transcribe(ctx context.Context, request worker.InferRequest) (worker.InferenceResult, error) {
	if e.recognizer == nil {
		return worker.InferenceResult{}, &worker.Error{Code: "model_not_loaded", Message: "recognizer 未加载"}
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
			Text: text, Language: language,
			Usage: worker.InferenceUsage{InputAudioMS: int64(len(audio.Samples)) * 1000 / int64(audio.SampleRate)},
		},
		Metrics: worker.InferenceMetrics{InferenceMS: inferenceMS},
	}, nil
}

func (e *sherpaEngine) synthesize(ctx context.Context, request worker.InferRequest) (worker.InferenceResult, error) {
	if e.tts == nil {
		return worker.InferenceResult{}, &worker.Error{Code: "model_not_loaded", Message: "Kokoro TTS 未加载"}
	}
	speakerID, ok := e.voices[request.StandardOptions.Voice]
	speed := request.StandardOptions.Speed
	if !ok || speed == nil || *speed < 0.25 || *speed > 4 || math.IsNaN(*speed) || math.IsInf(*speed, 0) ||
		request.StandardOptions.ResponseFormat != "wav" || len(request.Input.Artifacts) != 0 ||
		!utf8.ValidString(request.Input.Text) || strings.TrimSpace(request.Input.Text) == "" ||
		strings.ContainsRune(request.Input.Text, '\x00') || utf8.RuneCountInString(request.Input.Text) > 4096 {
		return worker.InferenceResult{}, &worker.Error{Code: "invalid_request", Message: "Kokoro TTS 请求参数无效"}
	}
	cText := C.CString(request.Input.Text)
	defer C.free(unsafe.Pointer(cText))
	var generation C.SherpaOnnxGenerationConfig
	generation.sid = C.int32_t(speakerID)
	generation.speed = C.float(*speed)
	generation.silence_scale = 0.2
	started := time.Now()
	audio := C.SherpaOnnxOfflineTtsGenerateWithConfig(e.tts, cText, &generation, nil, nil)
	if audio == nil {
		return worker.InferenceResult{}, &worker.Error{Code: "inference_failed", Message: "Kokoro 生成结果为空"}
	}
	defer C.SherpaOnnxDestroyOfflineTtsGeneratedAudio(audio)
	if audio.samples == nil || audio.n <= 0 {
		return worker.InferenceResult{}, &worker.Error{Code: "inference_failed", Message: "Kokoro 未生成 PCM samples"}
	}
	if int(audio.sample_rate) != e.sampleRate {
		return worker.InferenceResult{}, &worker.Error{Code: "inference_failed", Message: "Kokoro 生成采样率与 load 不一致"}
	}
	if int64(audio.n)*2+44 > wav.MaxBytes {
		return worker.InferenceResult{}, &artifact.Error{Code: "artifact_too_large", Message: "输出 WAV 超过 25 MiB 上限"}
	}
	if err := ctx.Err(); err != nil {
		return worker.InferenceResult{}, err
	}
	staged, err := e.outputs.Stage(request.InstanceID, request.RequestID)
	if err != nil {
		return worker.InferenceResult{}, err
	}
	defer staged.Close()
	samples := unsafe.Slice((*float32)(unsafe.Pointer(audio.samples)), int(audio.n))
	if err := wav.WritePCM16(staged, int(audio.sample_rate), samples); err != nil {
		return worker.InferenceResult{}, err
	}
	ref, err := staged.Commit()
	if err != nil {
		return worker.InferenceResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return worker.InferenceResult{}, err
	}
	return worker.InferenceResult{
		Output: worker.InferenceOutput{
			Artifacts: []worker.ArtifactRef{{
				Root: worker.ArtifactOutput, Path: ref.Path, MIMEType: ref.MIMEType, SizeBytes: ref.SizeBytes, SHA256: ref.SHA256,
			}},
			Usage: worker.InferenceUsage{OutputAudioMS: int64(audio.n) * 1000 / int64(audio.sample_rate)},
		},
		Metrics: worker.InferenceMetrics{InferenceMS: time.Since(started).Milliseconds()},
	}, nil
}

func (e *sherpaEngine) Close() error {
	if e.recognizer != nil {
		C.SherpaOnnxDestroyOfflineRecognizer(e.recognizer)
		e.recognizer = nil
	}
	if e.tts != nil {
		C.SherpaOnnxDestroyOfflineTts(e.tts)
		e.tts = nil
	}
	return nil
}
