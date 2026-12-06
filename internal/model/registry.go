// Package model owns the immutable model registry and observable file state.
package model

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"sync"

	"github.com/wang-junjian/omniruntime/internal/manifest"
	"github.com/wang-junjian/omniruntime/internal/runtime"
)

// Status is the complete set of model states exposed by the control service.
type Status string

const (
	StatusNotDownloaded  Status = "not_downloaded"
	StatusDownloading    Status = "downloading"
	StatusDownloaded     Status = "downloaded"
	StatusDeleting       Status = "deleting"
	StatusDownloadFailed Status = "download_failed"
)

// FileView reports the current state of one declared model file.
type FileView struct {
	Path      string `json:"path"`
	Present   bool   `json:"present"`
	Verified  bool   `json:"verified"`
	SizeBytes int64  `json:"size_bytes"`
}

// ModelView combines the immutable manifest with current on-disk observations.
type ModelView struct {
	Manifest manifest.Manifest `json:"manifest"`
	Status   Status            `json:"status"`
	Files    []FileView        `json:"files"`
	Runtime  runtime.View      `json:"runtime"`
}

// Registry owns the live manifest set. File state is read on every query.
type Registry struct {
	modelDir string
	mu       sync.RWMutex
	entries  []manifest.Manifest
	byID     map[string]int
}

// NewRegistry builds an ID index and sorts public results by ID.
func NewRegistry(manifests []manifest.Manifest, modelDir string) *Registry {
	entries := make([]manifest.Manifest, len(manifests))
	byID := make(map[string]int, len(manifests))
	for i, m := range manifests {
		entries[i] = m.Clone()
	}
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].ID < entries[j].ID
	})
	for i := range entries {
		byID[entries[i].ID] = i
	}
	return &Registry{modelDir: modelDir, entries: entries, byID: byID}
}

// List returns all models sorted by manifest ID.
func (r *Registry) List() ([]ModelView, error) {
	r.mu.RLock()
	entries := make([]manifest.Manifest, len(r.entries))
	for i := range r.entries {
		entries[i] = r.entries[i].Clone()
	}
	r.mu.RUnlock()
	views := make([]ModelView, len(entries))
	for i := range entries {
		view, err := r.view(entries[i])
		if err != nil {
			return nil, err
		}
		views[i] = view
	}
	return views, nil
}

// Get returns one model by its exact manifest ID.
func (r *Registry) Get(id string) (ModelView, bool, error) {
	r.mu.RLock()
	index, ok := r.byID[id]
	if !ok {
		r.mu.RUnlock()
		return ModelView{}, false, nil
	}
	item := r.entries[index].Clone()
	r.mu.RUnlock()
	view, err := r.view(item)
	if err != nil {
		return ModelView{}, true, err
	}
	return view, true, nil
}

// Manifest returns an immutable manifest copy without inspecting file contents.
func (r *Registry) Manifest(id string) (manifest.Manifest, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	index, ok := r.byID[id]
	if !ok {
		return manifest.Manifest{}, false
	}
	return r.entries[index].Clone(), true
}

// Add inserts a new manifest and keeps the public ID ordering stable.
func (r *Registry) Add(item manifest.Manifest) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.byID[item.ID]; exists {
		return false
	}
	r.entries = append(r.entries, item.Clone())
	sort.Slice(r.entries, func(i, j int) bool {
		return r.entries[i].ID < r.entries[j].ID
	})
	for i := range r.entries {
		r.byID[r.entries[i].ID] = i
	}
	return true
}

// Replace updates a manifest without changing its stable model ID.
func (r *Registry) Replace(id string, item manifest.Manifest) bool {
	if id != item.ID {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	index, exists := r.byID[id]
	if !exists {
		return false
	}
	r.entries[index] = item.Clone()
	return true
}

func (r *Registry) view(item manifest.Manifest) (ModelView, error) {
	m := item.Clone()
	files := make([]FileView, len(m.Files))
	status := StatusDownloaded
	for i, declaredPath := range m.Files {
		files[i] = FileView{Path: declaredPath}
		filename := filepath.Join(r.modelDir, m.ID, filepath.FromSlash(declaredPath))
		info, err := os.Lstat(filename)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				status = StatusNotDownloaded
				continue
			}
			return ModelView{}, fmt.Errorf("inspect files for model %q: %w", m.ID, err)
		}
		if !info.Mode().IsRegular() {
			status = StatusNotDownloaded
			continue
		}
		files[i].Present = true
		files[i].SizeBytes = info.Size()
		expected := m.FileIntegrity[declaredPath]
		if info.Size() != expected.SizeBytes {
			status = StatusNotDownloaded
			continue
		}
		verified, err := verifyFile(filename, expected.SHA256)
		if err != nil {
			return ModelView{}, fmt.Errorf("verify file %q for model %q: %w", declaredPath, m.ID, err)
		}
		files[i].Verified = verified
		if !verified {
			status = StatusNotDownloaded
		}
	}
	return ModelView{Manifest: m, Status: status, Files: files}, nil
}

func verifyFile(filename, expectedSHA256 string) (bool, error) {
	file, err := os.Open(filename)
	if err != nil {
		return false, err
	}
	digest := sha256.New()
	_, copyErr := io.Copy(digest, file)
	closeErr := file.Close()
	if copyErr != nil {
		return false, copyErr
	}
	if closeErr != nil {
		return false, closeErr
	}
	return hex.EncodeToString(digest.Sum(nil)) == expectedSHA256, nil
}
