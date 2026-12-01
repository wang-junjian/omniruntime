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

	"github.com/wang-junjian/omniruntime/internal/control"
	"github.com/wang-junjian/omniruntime/internal/download"
	"github.com/wang-junjian/omniruntime/internal/httpapi"
	"github.com/wang-junjian/omniruntime/internal/manifest"
	"github.com/wang-junjian/omniruntime/internal/model"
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
	downloadWorkers := flag.Int("download-workers", 1, "number of concurrent task workers")
	queueCapacity := flag.Int("task-queue-capacity", 8, "maximum queued tasks")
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
	downloader, err := download.New(registry, download.Config{
		ModelDir: *modelDir, HuggingFaceBase: *huggingFaceBase, ModelScopeBase: *modelScopeBase,
	})
	if err != nil {
		return fmt.Errorf("initialize downloader: %w", err)
	}
	service := control.New(registry, tasks, downloader, *modelDir)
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
		Handler:           httpapi.New(service, tasks),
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
	if err := server.Shutdown(shutdownContext); err != nil {
		return fmt.Errorf("graceful shutdown: %w", err)
	}
	if err := <-serveErrors; err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("serve HTTP: %w", err)
	}
	return nil
}
