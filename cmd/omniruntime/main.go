package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/wang-junjian/omniruntime/internal/artifact"
	"github.com/wang-junjian/omniruntime/internal/control"
	"github.com/wang-junjian/omniruntime/internal/download"
	"github.com/wang-junjian/omniruntime/internal/httpapi"
	"github.com/wang-junjian/omniruntime/internal/manifest"
	"github.com/wang-junjian/omniruntime/internal/model"
	"github.com/wang-junjian/omniruntime/internal/runtime"
	"github.com/wang-junjian/omniruntime/internal/task"
)

func main() {
	if err := run(); err != nil {
		log.Printf("omniruntime stopped: %v", err)
		os.Exit(1)
	}
}

func run() error {
	listen := flag.String("listen", "127.0.0.1:8080", "HTTP listen address")
	manifestDir := flag.String("manifest-dir", "models/manifests", "directory containing model manifests")
	modelDir := flag.String("model-dir", "data/models", "directory containing downloaded models")
	taskDir := flag.String("task-dir", "data/tasks", "directory containing durable task records")
	artifactDir := flag.String("artifact-dir", "data/artifacts", "directory containing input audio artifacts")
	runtimeDir := flag.String("runtime-dir", "data/runtime", "directory containing worker diagnostics")
	workerBinary := flag.String("worker-binary", "", "path to the real ONNX worker executable")
	fixtureBinary := flag.String("fixture-worker-binary", "", "path to the fixture worker executable")
	llamaBinary := flag.String("llama-binary", "", "path to the real llama-server executable")
	fixtureLlamaBinary := flag.String("fixture-llama-binary", "", "path to the fixture llama-server executable")
	mlxPython := flag.String("mlx-python", "", "path to the Python executable for MLX workers")
	mlxWorkerScript := flag.String("mlx-worker-script", "", "path to the Python MLX worker script")
	downloadWorkers := flag.Int("download-workers", 1, "number of concurrent task workers")
	queueCapacity := flag.Int("task-queue-capacity", 8, "maximum queued tasks")
	maxConcurrency := flag.Int("max-concurrency", 1, "maximum concurrent inference per instance")
	inferenceQueue := flag.Int("queue-capacity", 8, "maximum queued inference requests per instance")
	inferenceTimeout := flag.Duration("inference-timeout", 60*time.Second, "maximum inference duration per request")
	huggingFaceBase := flag.String("huggingface-base-url", "https://huggingface.co", "Hugging Face base URL")
	modelScopeBase := flag.String("modelscope-base-url", "https://modelscope.cn", "ModelScope base URL")
	flag.Parse()

	manifests, err := manifest.LoadDir(*manifestDir)
	if err != nil {
		return fmt.Errorf("load manifests: %w", err)
	}
	registry := model.NewRegistry(manifests, *modelDir)
	tasks, err := task.NewManager(task.Config{Dir: *taskDir, Workers: *downloadWorkers, QueueCapacity: *queueCapacity})
	if err != nil {
		return fmt.Errorf("initialize task manager: %w", err)
	}
	defer tasks.Close()

	artifacts, err := artifact.NewStore(*artifactDir)
	if err != nil {
		return fmt.Errorf("initialize artifact store: %w", err)
	}

	runtimeManager, err := runtime.NewManager(runtime.Config{
		WorkerBinary:       *workerBinary,
		FixtureBinary:      *fixtureBinary,
		LlamaBinary:        *llamaBinary,
		FixtureLlamaBinary: *fixtureLlamaBinary,
		MLXPython:          *mlxPython,
		MLXWorkerScript:    *mlxWorkerScript,
		ModelDir:           *modelDir,
		ArtifactDir:        *artifactDir,
		RuntimeDir:         *runtimeDir,
		MaxConcurrency:     *maxConcurrency,
		QueueCapacity:      *inferenceQueue,
		InferTimeout:       *inferenceTimeout,
	}, artifacts)
	if err != nil {
		return fmt.Errorf("initialize runtime manager: %w", err)
	}

	downloader, err := download.New(registry, download.Config{
		ModelDir: *modelDir, HuggingFaceBase: *huggingFaceBase, ModelScopeBase: *modelScopeBase,
	})
	if err != nil {
		return fmt.Errorf("initialize downloader: %w", err)
	}
	service := control.New(registry, tasks, runtimeManager, artifacts, downloader, *modelDir, *manifestDir)
	listener, err := net.Listen("tcp", *listen)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", *listen, err)
	}
	defer listener.Close()

	runContext, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()
	if err := tasks.Start(runContext, service); err != nil {
		return fmt.Errorf("start task manager: %w", err)
	}
	server := &http.Server{
		Handler:           httpapi.New(service, tasks, runtimeManager, artifacts),
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	serveErrors := make(chan error, 1)
	go func() {
		serveErrors <- server.Serve(listener)
	}()
	log.Printf("loaded %d models; listening on http://%s", len(manifests), listener.Addr())

	select {
	case err := <-serveErrors:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return fmt.Errorf("serve HTTP: %w", err)
	case <-runContext.Done():
		log.Print("shutting down")
	}
	tasks.Close()

	shutdownContext, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	shutdownErr := server.Shutdown(shutdownContext)
	if shutdownErr != nil {
		_ = server.Close()
	}
	runtimeErr := runtimeManager.Close(context.Background())
	serveErr := <-serveErrors
	if shutdownErr != nil {
		return fmt.Errorf("graceful shutdown: %w", shutdownErr)
	}
	if runtimeErr != nil {
		return fmt.Errorf("runtime close: %w", runtimeErr)
	}
	if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
		return fmt.Errorf("serve HTTP: %w", serveErr)
	}
	return nil
}
