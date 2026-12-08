package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/wang-junjian/omniruntime/internal/llama"
	"github.com/wang-junjian/omniruntime/internal/manifest"
	"github.com/wang-junjian/omniruntime/internal/task"
	"github.com/wang-junjian/omniruntime/internal/worker"
)

type instanceBackendKind uint8

const (
	backendNone instanceBackendKind = iota
	backendWorkerV1
	backendLlama
)

type instanceBackend struct {
	kind              instanceBackendKind
	worker            *worker.Client
	llama             *llama.Client
	socketDir         string
	processRecordPath string
}

func isDirectLlama(model manifest.Manifest) bool {
	if model.Runtime != manifest.RuntimeGGUF {
		return false
	}
	return model.Capability == manifest.CapabilityLLM && (model.Layout == manifest.LayoutGGUFSingleFile || model.Layout == manifest.LayoutGGUFMultimodal) ||
		model.Capability == manifest.CapabilityASR && model.Layout == manifest.LayoutGGUFASR
}

func (m *Manager) loadLlama(ctx context.Context, model manifest.Manifest, instanceID string, options worker.LoadOptions) (View, error) {
	m.mu.Lock()
	if m.closing {
		m.mu.Unlock()
		return View{}, &task.Error{Code: "unavailable", Message: "服务正在停止", ModelID: model.ID}
	}
	if existing, ok := m.instances[model.ID]; ok && existing.State != StatusFailed {
		m.mu.Unlock()
		return View{}, &task.Error{Code: "instance_conflict", Message: "模型已有运行实例或生命周期操作", ModelID: model.ID}
	}
	m.mu.Unlock()

	executable, fixture, err := m.llamaExecutable(model)
	if err != nil {
		return View{}, err
	}
	executable, err = canonicalExecutable(executable)
	if err != nil {
		return View{}, &task.Error{Code: "worker_unavailable", Message: "llama-server 可执行文件无效", ModelID: model.ID}
	}
	modelFile, err := worker.ResolveModelFile(m.config.ModelDir, model.ID, model.Files[0], model.FileIntegrity[model.Files[0]])
	if err != nil {
		return View{}, mapWorkerError(err, model.ID)
	}
	mmprojFile := ""
	if model.Layout == manifest.LayoutGGUFMultimodal || model.Layout == manifest.LayoutGGUFASR {
		mmprojFile, err = worker.ResolveModelFile(m.config.ModelDir, model.ID, model.Files[1], model.FileIntegrity[model.Files[1]])
		if err != nil {
			return View{}, mapWorkerError(err, model.ID)
		}
	}
	resources, contextSize, err := llamaSettingsFor(model)
	if err != nil {
		return View{}, err
	}
	versionCtx, cancelVersion := context.WithTimeout(ctx, 5*time.Second)
	version, err := llama.QueryVersion(versionCtx, executable, llamaProcessEnvironment(executable, m.config.RuntimeDir, fixture), fixture)
	cancelVersion()
	if err != nil {
		if ctx.Err() != nil {
			return View{}, contextError(ctx, "worker_not_ready", "llama-server 版本查询超时", model.ID)
		}
		return View{}, &task.Error{Code: "worker_not_ready", Message: "llama-server 版本查询失败", ModelID: model.ID}
	}

	socketDir := filepath.Join("/tmp", "omniruntime-"+instanceID)
	idle := make(chan struct{})
	close(idle)
	instance := &Instance{
		ModelID: model.ID, ID: instanceID, State: StatusLoading, Capability: model.Capability,
		Voices: make(map[string]int32), Options: options, Resources: resources, ExecSem: make(chan struct{}, 1), Idle: idle, WaitDone: make(chan struct{}),
		backend: instanceBackend{
			kind: backendLlama, socketDir: socketDir,
			processRecordPath: filepath.Join(m.config.RuntimeDir, "process", instanceID+".json"),
		},
	}
	m.mu.Lock()
	m.instances[model.ID] = instance
	m.mu.Unlock()
	m.publish(model.ID)

	started := time.Now()
	if err := m.startLlamaProcess(instance, executable, modelFile, mmprojFile, contextSize, fixture, version); err != nil {
		return View{}, m.failLoad(instance, err)
	}
	loadCtx, cancelLoad := context.WithTimeout(ctx, m.config.LoadTimeout)
	defer cancelLoad()
	if err := m.waitLlamaReady(loadCtx, instance); err != nil {
		cause := &task.Error{Code: "worker_not_ready", Message: "llama-server 启动后未就绪或实例身份不匹配", ModelID: model.ID}
		if errors.Is(err, context.Canceled) {
			cause = &task.Error{Code: "cancelled", Message: "加载已取消", ModelID: model.ID}
		}
		return View{}, m.failLoad(instance, cause)
	}

	m.mu.Lock()
	instance.State = StatusReady
	instance.Implementation = model.Implementation
	instance.WorkerVersion = version
	instance.LoadDuration = time.Since(started)
	instance.LastError = nil
	m.mu.Unlock()
	m.publish(model.ID)
	go m.supervise(instance)
	return m.View(model.ID), nil
}

func (m *Manager) llamaExecutable(model manifest.Manifest) (string, bool, error) {
	switch model.Implementation {
	case "llama.cpp":
		if m.config.LlamaBinary == "" {
			return "", false, &task.Error{Code: "worker_unavailable", Message: "未配置真实 llama-server 可执行文件", ModelID: model.ID}
		}
		return m.config.LlamaBinary, false, nil
	case "fixture-only":
		if m.config.FixtureLlamaBinary == "" {
			return "", false, &task.Error{Code: "worker_unavailable", Message: "未配置 fixture llama-server 可执行文件", ModelID: model.ID}
		}
		return m.config.FixtureLlamaBinary, true, nil
	default:
		return "", false, &task.Error{Code: "capability_unsupported", Message: "不支持的 GGUF 实现", ModelID: model.ID}
	}
}

func canonicalExecutable(executable string) (string, error) {
	absolute, err := filepath.Abs(executable)
	if err != nil {
		return "", err
	}
	canonical, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(canonical)
	if err != nil || !info.Mode().IsRegular() {
		return "", errors.New("llama-server executable is not a regular file")
	}
	return canonical, nil
}

func llamaSettingsFor(model manifest.Manifest) (worker.Resources, int, error) {
	resources, err := resourcesFor(model, 1)
	if err != nil {
		return worker.Resources{}, 0, err
	}
	contextSize := 4096
	if raw, ok := model.Defaults["context_size"]; ok {
		if err := json.Unmarshal(raw, &contextSize); err != nil || string(raw) == "null" || contextSize < 1 || contextSize > 1<<20 {
			return worker.Resources{}, 0, &task.Error{Code: "invalid_request", Message: "defaults.context_size 必须是 1 到 1048576 的整数", ModelID: model.ID}
		}
	}
	return resources, contextSize, nil
}

func (m *Manager) startLlamaProcess(instance *Instance, executable, modelFile, mmprojFile string, contextSize int, fixture bool, version string) error {
	if err := os.Mkdir(instance.backend.socketDir, 0o700); err != nil {
		return fmt.Errorf("create private llama socket directory: %w", err)
	}
	removeSocketDir := true
	defer func() {
		if removeSocketDir {
			_ = os.RemoveAll(instance.backend.socketDir)
		}
	}()
	socketPath := filepath.Join(instance.backend.socketDir, "s.sock")
	client, err := llama.NewClient(llama.ServerConfig{SocketPath: socketPath, InstanceID: instance.ID})
	if err != nil {
		return err
	}
	diagnostic, err := os.OpenFile(filepath.Join(m.config.RuntimeDir, instance.ID+".log"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("create llama-server diagnostic: %w", err)
	}
	args := []string{
		"--model", modelFile,
		"--alias", instance.ID,
		"--host", socketPath,
		"--threads", strconv.Itoa(instance.Resources.NumThreads),
		"--threads-batch", strconv.Itoa(instance.Resources.NumThreads),
		"--ctx-size", strconv.Itoa(contextSize),
		"--parallel", "1",
		"--no-cont-batching",
		"--n-gpu-layers", "0",
		"--no-ui",
	}
	if mmprojFile != "" {
		args = append(args, "--mmproj", mmprojFile, "--reasoning", "off")
	}
	if fixture {
		args = append(args, "--fixture-only")
	}
	command := exec.Command(executable, args...)
	command.Env = llamaProcessEnvironment(executable, instance.backend.socketDir, fixture)
	command.Stdout = diagnostic
	command.Stderr = diagnostic
	if err := command.Start(); err != nil {
		diagnostic.Close()
		return fmt.Errorf("start llama-server process: %w", err)
	}
	m.mu.Lock()
	instance.Process = command
	instance.DiagnosticRef = instance.ID
	instance.backend.llama = client
	m.mu.Unlock()

	record := llamaProcessRecord{
		Version: version, PID: command.Process.Pid, InstanceID: instance.ID,
		Executable: executable, Args: args, SocketDir: instance.backend.socketDir,
	}
	if err := writeLlamaProcessRecord(instance.backend.processRecordPath, record); err != nil {
		killErr := command.Process.Kill()
		waitErr := command.Wait()
		_ = diagnostic.Close()
		m.mu.Lock()
		instance.WaitErr = waitErr
		close(instance.WaitDone)
		m.mu.Unlock()
		if killErr != nil && !errors.Is(killErr, os.ErrProcessDone) {
			return fmt.Errorf("write llama process record: %v; kill: %w", err, killErr)
		}
		return fmt.Errorf("write llama process record: %w", err)
	}
	removeSocketDir = false
	go func() {
		waitErr := command.Wait()
		_ = diagnostic.Close()
		_ = os.Remove(instance.backend.processRecordPath)
		_ = os.RemoveAll(instance.backend.socketDir)
		m.mu.Lock()
		instance.WaitErr = waitErr
		close(instance.WaitDone)
		m.mu.Unlock()
	}()
	return nil
}

func (m *Manager) waitLlamaReady(ctx context.Context, instance *Instance) error {
	ticker := time.NewTicker(m.config.HealthInterval)
	defer ticker.Stop()
	for {
		healthCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		err := instance.backend.llama.Health(healthCtx)
		if err == nil {
			var ids []string
			ids, err = instance.backend.llama.Models(healthCtx)
			if err == nil {
				cancel()
				if len(ids) != 1 || ids[0] != instance.ID {
					return errors.New("llama-server model alias does not match instance ID")
				}
				return nil
			}
		}
		cancel()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-instance.WaitDone:
			return errors.New("llama-server exited before readiness")
		case <-ticker.C:
		}
	}
}

func llamaProcessEnvironment(executable, temporaryDir string, fixture bool) []string {
	environment := []string{
		"PATH=/usr/bin:/bin:/usr/local/bin:/opt/homebrew/bin",
		"TMPDIR=" + temporaryDir,
		"DYLD_LIBRARY_PATH=" + filepath.Dir(executable),
	}
	if fixture {
		for _, value := range os.Environ() {
			if strings.HasPrefix(value, "OMNIRUNTIME_FIXTURE_LLAMA_") {
				environment = append(environment, value)
			}
		}
	}
	return environment
}
