// Package control composes model observations, tasks, and runtime state.
package control

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/wang-junjian/omniruntime/internal/artifact"
	"github.com/wang-junjian/omniruntime/internal/download"
	"github.com/wang-junjian/omniruntime/internal/manifest"
	"github.com/wang-junjian/omniruntime/internal/model"
	"github.com/wang-junjian/omniruntime/internal/runtime"
	"github.com/wang-junjian/omniruntime/internal/task"
	"github.com/wang-junjian/omniruntime/internal/worker"
)

// Service owns control-plane decisions. Registry, Manager and Runtime remain state owners.
type Service struct {
	registry    *model.Registry
	tasks       *task.Manager
	runtime     *runtime.Manager
	artifacts   *artifact.Store
	downloader  *download.Downloader
	modelDir    string
	manifestDir string
	manifestMu  sync.Mutex
}

// New creates the composed model control service.
func New(registry *model.Registry, tasks *task.Manager, rt *runtime.Manager, artifacts *artifact.Store, downloader *download.Downloader, modelDir, manifestDir string) *Service {
	return &Service{registry: registry, tasks: tasks, runtime: rt, artifacts: artifacts, downloader: downloader, modelDir: modelDir, manifestDir: manifestDir}
}

// ModelManifest returns an immutable manifest copy without reading model files.
func (s *Service) ModelManifest(id string) (manifest.Manifest, bool) {
	return s.registry.Manifest(id)
}

// ListModels returns file truth overlaid with task and runtime truth.
func (s *Service) ListModels() ([]model.ModelView, error) {
	views, err := s.registry.List()
	if err != nil {
		return nil, err
	}
	for i := range views {
		s.applyTaskState(&views[i])
		s.applyRuntimeState(&views[i])
	}
	return views, nil
}

// GetModel returns one model with its current observable state.
func (s *Service) GetModel(id string) (model.ModelView, bool, error) {
	view, found, err := s.registry.Get(id)
	if !found || err != nil {
		return view, found, err
	}
	s.applyTaskState(&view)
	s.applyRuntimeState(&view)
	return view, true, nil
}

// ImportModel inspects a public model repository and persists the generated manifest.
func (s *Service) ImportModel(ctx context.Context, rawURL string) (model.ModelView, error) {
	item, err := s.downloader.Import(ctx, rawURL)
	if err != nil {
		return model.ModelView{}, err
	}
	return s.CreateModel(item)
}

// CreateModel validates and persists a new model manifest.
func (s *Service) CreateModel(item manifest.Manifest) (model.ModelView, error) {
	s.manifestMu.Lock()
	defer s.manifestMu.Unlock()
	if err := manifest.Validate(item); err != nil {
		return model.ModelView{}, &task.Error{Code: "invalid_request", Message: "模型配置无效：" + err.Error(), ModelID: item.ID}
	}
	if _, found := s.registry.Manifest(item.ID); found {
		return model.ModelView{}, &task.Error{Code: "model_already_exists", Message: "模型 ID 已存在", ModelID: item.ID}
	}
	filename := filepath.Join(s.manifestDir, item.ID+".json")
	if _, err := os.Lstat(filename); err == nil {
		return model.ModelView{}, &task.Error{Code: "model_already_exists", Message: "同名 manifest 文件已存在", ModelID: item.ID}
	} else if !errors.Is(err, os.ErrNotExist) {
		return model.ModelView{}, err
	}
	if err := manifest.WriteFile(s.manifestDir, item); err != nil {
		return model.ModelView{}, err
	}
	if !s.registry.Add(item) {
		return model.ModelView{}, &task.Error{Code: "model_already_exists", Message: "模型 ID 已存在", ModelID: item.ID}
	}
	view, _, err := s.GetModel(item.ID)
	return view, err
}

// UpdateModel replaces a model manifest while no model operation is active.
func (s *Service) UpdateModel(id string, item manifest.Manifest) (model.ModelView, error) {
	s.manifestMu.Lock()
	defer s.manifestMu.Unlock()
	if id != item.ID {
		return model.ModelView{}, &task.Error{Code: "invalid_request", Message: "模型 ID 创建后不可修改", ModelID: id}
	}
	if err := manifest.Validate(item); err != nil {
		return model.ModelView{}, &task.Error{Code: "invalid_request", Message: "模型配置无效：" + err.Error(), ModelID: id}
	}
	if _, found := s.registry.Manifest(id); !found {
		return model.ModelView{}, &task.Error{Code: "model_not_found", Message: "模型不存在", ModelID: id}
	}
	if _, active := s.tasks.ActiveKind(id); active {
		return model.ModelView{}, &task.Error{Code: "task_conflict", Message: "模型有正在执行的任务，完成后才能编辑配置", ModelID: id}
	}
	if state := s.runtime.View(id); state.Status == runtime.StatusReady || state.Status == runtime.StatusLoading || state.Status == runtime.StatusUnloading {
		return model.ModelView{}, &task.Error{Code: "model_loaded", Message: "请先卸载模型，再编辑配置", ModelID: id}
	}
	if err := manifest.WriteFile(s.manifestDir, item); err != nil {
		return model.ModelView{}, err
	}
	if !s.registry.Replace(id, item) {
		return model.ModelView{}, &task.Error{Code: "model_not_found", Message: "模型不存在", ModelID: id}
	}
	view, _, err := s.GetModel(id)
	return view, err
}

// CreateDownload selects an available provider and creates a durable queued task.
func (s *Service) CreateDownload(modelID, provider string) (task.View, error) {
	s.manifestMu.Lock()
	defer s.manifestMu.Unlock()
	item, found := s.registry.Manifest(modelID)
	if !found {
		return task.View{}, &task.Error{Code: "model_not_found", Message: "模型不存在", ModelID: modelID}
	}
	if rt := s.runtime.View(modelID); rt.Status == runtime.StatusReady || rt.Status == runtime.StatusLoading || rt.Status == runtime.StatusUnloading {
		return task.View{}, &task.Error{Code: "model_loaded", Message: "模型已加载或正在加载，禁止下载", ModelID: modelID}
	}
	selected, err := selectProvider(item.Source, provider)
	if err != nil {
		return task.View{}, &task.Error{Code: "invalid_request", Message: err.Error(), ModelID: modelID}
	}
	total, err := manifestBytes(item)
	if err != nil {
		return task.View{}, &task.Error{Code: "internal_error", Message: "模型声明的总大小无效", ModelID: modelID}
	}
	return s.tasks.Enqueue(task.Spec{Kind: task.KindDownload, ModelID: modelID, Provider: selected, BytesTotal: total})
}

// CreateDelete creates an idempotent file deletion task.
func (s *Service) CreateDelete(modelID string) (task.View, error) {
	s.manifestMu.Lock()
	defer s.manifestMu.Unlock()
	if _, found := s.registry.Manifest(modelID); !found {
		return task.View{}, &task.Error{Code: "model_not_found", Message: "模型不存在", ModelID: modelID}
	}
	return s.tasks.Enqueue(task.Spec{Kind: task.KindDelete, ModelID: modelID})
}

// LoadRequest contains model runtime options.
type LoadRequest struct {
	RuntimeOptions json.RawMessage `json:"runtime_options,omitempty"`
}

// CreateLoad validates files and creates a load task.
func (s *Service) CreateLoad(modelID string, request LoadRequest) (task.View, error) {
	s.manifestMu.Lock()
	defer s.manifestMu.Unlock()
	item, found := s.registry.Manifest(modelID)
	if !found {
		return task.View{}, &task.Error{Code: "model_not_found", Message: "模型不存在", ModelID: modelID}
	}
	supportedONNX := (item.Capability == manifest.CapabilityASR || item.Capability == manifest.CapabilityTTS) && item.Runtime == manifest.RuntimeONNX
	supportedGGUFLLM := item.Capability == manifest.CapabilityLLM && item.Runtime == manifest.RuntimeGGUF && (item.Layout == manifest.LayoutGGUFSingleFile || item.Layout == manifest.LayoutGGUFMultimodal)
	supportedGGUFASR := item.Capability == manifest.CapabilityASR && item.Runtime == manifest.RuntimeGGUF && item.Layout == manifest.LayoutGGUFASR
	supportedMLX := item.Capability == manifest.CapabilityTTS && item.Runtime == manifest.RuntimeMLX && item.Layout == "mlx-voxcpm2"
	if !supportedONNX && !supportedGGUFLLM && !supportedGGUFASR && !supportedMLX {
		return task.View{}, &task.Error{Code: "capability_unsupported", Message: "该模型不是受支持的 ONNX ASR/TTS、GGUF ASR/LLM 或 MLX TTS 模型", ModelID: modelID}
	}
	if rt := s.runtime.View(modelID); rt.Status == runtime.StatusReady {
		return task.View{}, &task.Error{Code: "instance_conflict", Message: "模型已加载", ModelID: modelID}
	}
	view, _, err := s.registry.Get(modelID)
	if err != nil {
		return task.View{}, err
	}
	if view.Status != model.StatusDownloaded {
		return task.View{}, &task.Error{Code: "model_not_downloaded", Message: "模型文件未完整下载", ModelID: modelID}
	}
	options, err := s.parseLoadOptions(item, request.RuntimeOptions)
	if err != nil {
		return task.View{}, err
	}
	data, _ := json.Marshal(options)
	return s.tasks.Enqueue(task.Spec{Kind: task.KindLoad, ModelID: modelID, Options: data})
}

// CreateUnload creates an idempotent unload task.
func (s *Service) CreateUnload(modelID string) (task.View, error) {
	s.manifestMu.Lock()
	defer s.manifestMu.Unlock()
	if _, found := s.registry.Manifest(modelID); !found {
		return task.View{}, &task.Error{Code: "model_not_found", Message: "模型不存在", ModelID: modelID}
	}
	return s.tasks.Enqueue(task.Spec{Kind: task.KindUnload, ModelID: modelID})
}

// Execute runs a managed job and reports progress through Manager.
func (s *Service) Execute(ctx context.Context, job task.Job, progress task.ProgressFunc) error {
	switch job.View.Kind {
	case task.KindDownload:
		return s.downloader.Download(ctx, job.View.ModelID, job.Provider, progress)
	case task.KindDelete:
		item, found := s.registry.Manifest(job.View.ModelID)
		if !found {
			return &task.Error{Code: "model_not_found", Message: "模型不存在", ModelID: job.View.ModelID}
		}
		if err := s.runtime.Unload(ctx, job.View.ModelID); err != nil {
			return &task.Error{Code: "worker_crashed", Message: "删除前停止 worker 失败", ModelID: job.View.ModelID}
		}
		return deleteModelFiles(ctx, s.modelDir, item)
	case task.KindLoad:
		item, found := s.registry.Manifest(job.View.ModelID)
		if !found {
			return &task.Error{Code: "model_not_found", Message: "模型不存在", ModelID: job.View.ModelID}
		}
		view, _, err := s.registry.Get(job.View.ModelID)
		if err != nil {
			return err
		}
		if view.Status != model.StatusDownloaded {
			return &task.Error{Code: "model_not_downloaded", Message: "模型文件未完整下载", ModelID: job.View.ModelID}
		}
		var options worker.LoadOptions
		if len(job.Options) > 0 {
			if err := json.Unmarshal(job.Options, &options); err != nil {
				return &task.Error{Code: "invalid_request", Message: "加载选项无效", ModelID: job.View.ModelID}
			}
		}
		_, err = s.runtime.Load(ctx, item, options)
		return err
	case task.KindUnload:
		return s.runtime.Unload(ctx, job.View.ModelID)
	default:
		return &task.Error{Code: "invalid_request", Message: "不支持的任务类型", ModelID: job.View.ModelID}
	}
}

func (s *Service) applyTaskState(view *model.ModelView) {
	if kind, active := s.tasks.ActiveKind(view.Manifest.ID); active {
		switch kind {
		case task.KindDownload:
			view.Status = model.StatusDownloading
		case task.KindDelete:
			view.Status = model.StatusDeleting
		case task.KindLoad:
			view.Status = model.StatusDownloaded
		case task.KindUnload:
			view.Status = model.StatusDownloaded
		}
		return
	}
	if view.Status == model.StatusDownloaded {
		return
	}
	if latest, ok := s.tasks.LatestDownload(view.Manifest.ID); ok && latest.Status == task.StatusFailed {
		view.Status = model.StatusDownloadFailed
		return
	}
	view.Status = model.StatusNotDownloaded
}

func (s *Service) applyRuntimeState(view *model.ModelView) {
	view.Runtime = s.runtime.View(view.Manifest.ID)
}

func (s *Service) parseLoadOptions(item manifest.Manifest, raw json.RawMessage) (worker.LoadOptions, error) {
	options := worker.LoadOptions{LanguageHint: "auto"}
	if item.Capability == manifest.CapabilityTTS {
		options.LanguageHint = ""
	}
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return options, nil
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var input map[string]json.RawMessage
	if err := decoder.Decode(&input); err != nil {
		return options, &task.Error{Code: "invalid_request", Message: "runtime_options 必须是对象", ModelID: item.ID}
	}
	for key := range input {
		if _, ok := item.RuntimeOptionsSchema[key]; !ok {
			return options, &task.Error{Code: "capability_unsupported", Message: fmt.Sprintf("不支持的 runtime option: %s", key), ModelID: item.ID}
		}
	}
	if value, ok := input["language_hint"]; ok {
		var hint string
		if err := json.Unmarshal(value, &hint); err != nil {
			return options, &task.Error{Code: "invalid_request", Message: "language_hint 必须是字符串", ModelID: item.ID}
		}
		valid := false
		for _, enumValue := range item.RuntimeOptionsSchema["language_hint"].Enum {
			var language string
			if err := json.Unmarshal(enumValue, &language); err == nil && hint == language {
				valid = true
				break
			}
		}
		if !valid {
			return options, &task.Error{Code: "invalid_request", Message: "language_hint 不在允许列表中", ModelID: item.ID}
		}
		options.LanguageHint = hint
	}
	return options, nil
}

func selectProvider(source manifest.Source, requested string) (string, error) {
	if requested != "" {
		if requested != "huggingface" && requested != "modelscope" {
			return "", errors.New("provider 只允许 huggingface 或 modelscope")
		}
		if repository(source, requested) == "" {
			return "", errors.New("该模型未声明所选 provider")
		}
		return requested, nil
	}
	if source.HuggingFace != "" {
		return "huggingface", nil
	}
	if source.ModelScope != "" {
		return "modelscope", nil
	}
	return "", errors.New("模型没有可用下载源")
}

func repository(source manifest.Source, provider string) string {
	if provider == "huggingface" {
		return source.HuggingFace
	}
	return source.ModelScope
}

func manifestBytes(item manifest.Manifest) (int64, error) {
	const maxInt64 = int64(^uint64(0) >> 1)
	var total int64
	for _, path := range item.Files {
		size := item.FileIntegrity[path].SizeBytes
		if size < 0 || total > maxInt64-size {
			return 0, errors.New("model size overflow")
		}
		total += size
	}
	return total, nil
}
