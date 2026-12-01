// Package control composes model observations and asynchronous task execution.
package control

import (
	"context"
	"errors"

	"github.com/wang-junjian/omniruntime/internal/download"
	"github.com/wang-junjian/omniruntime/internal/manifest"
	"github.com/wang-junjian/omniruntime/internal/model"
	"github.com/wang-junjian/omniruntime/internal/task"
)

// Service owns control-plane decisions. Registry and Manager remain the state owners.
type Service struct {
	registry   *model.Registry
	tasks      *task.Manager
	downloader *download.Downloader
	modelDir   string
}

// New creates the composed model control service.
func New(registry *model.Registry, tasks *task.Manager, downloader *download.Downloader, modelDir string) *Service {
	return &Service{registry: registry, tasks: tasks, downloader: downloader, modelDir: modelDir}
}

// ListModels returns file truth overlaid with current task truth.
func (s *Service) ListModels() ([]model.ModelView, error) {
	views, err := s.registry.List()
	if err != nil {
		return nil, err
	}
	for i := range views {
		s.applyTaskState(&views[i])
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
	return view, true, nil
}

// CreateDownload selects an available provider and creates a durable queued task.
func (s *Service) CreateDownload(modelID, provider string) (task.View, error) {
	item, found := s.registry.Manifest(modelID)
	if !found {
		return task.View{}, &task.Error{Code: "model_not_found", Message: "模型不存在", ModelID: modelID}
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
	if _, found := s.registry.Manifest(modelID); !found {
		return task.View{}, &task.Error{Code: "model_not_found", Message: "模型不存在", ModelID: modelID}
	}
	return s.tasks.Enqueue(task.Spec{Kind: task.KindDelete, ModelID: modelID})
}

// Execute runs a managed job and reports absolute progress through Manager.
func (s *Service) Execute(ctx context.Context, job task.Job, progress task.ProgressFunc) error {
	switch job.View.Kind {
	case task.KindDownload:
		return s.downloader.Download(ctx, job.View.ModelID, job.Provider, progress)
	case task.KindDelete:
		item, found := s.registry.Manifest(job.View.ModelID)
		if !found {
			return &task.Error{Code: "model_not_found", Message: "模型不存在", ModelID: job.View.ModelID}
		}
		return deleteModelFiles(ctx, s.modelDir, item)
	default:
		return &task.Error{Code: "invalid_request", Message: "不支持的任务类型", ModelID: job.View.ModelID}
	}
}

func (s *Service) applyTaskState(view *model.ModelView) {
	if kind, active := s.tasks.ActiveKind(view.Manifest.ID); active {
		if kind == task.KindDownload {
			view.Status = model.StatusDownloading
		} else {
			view.Status = model.StatusDeleting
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
