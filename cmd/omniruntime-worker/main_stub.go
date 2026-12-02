//go:build !sherpa_onnx || !cgo

package main

import (
	"context"
	"log"
	"os"

	"github.com/wang-junjian/omniruntime/internal/worker"
)

func main() {
	config := worker.ParseFlags()
	config.Engine = &stubEngine{}
	if err := worker.Serve(config); err != nil {
		log.Printf("worker stopped: %v", err)
		os.Exit(1)
	}
}

type stubEngine struct{}

func (e *stubEngine) Implementation() string { return "sherpa-onnx" }
func (e *stubEngine) Version() string        { return "unavailable" }
func (e *stubEngine) Capabilities() []string { return []string{"asr", "tts"} }
func (e *stubEngine) Load(_ context.Context, _ worker.LoadRequest) (worker.LoadResult, error) {
	return worker.LoadResult{}, &worker.Error{Code: "native_support_not_built", Message: "worker 未使用 sherpa_onnx && cgo 构建标签编译"}
}
func (e *stubEngine) Infer(_ context.Context, _ worker.InferRequest) (worker.InferenceResult, error) {
	return worker.InferenceResult{}, &worker.Error{Code: "native_support_not_built", Message: "原生推理支持未编译"}
}
func (e *stubEngine) Close() error { return nil }
