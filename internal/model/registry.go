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

// Registry has a fixed manifest set. File state is read on every query.
type Registry struct {
	modelDir string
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
	views := make([]ModelView, len(r.entries))
	for i := range r.entries {
		view, err := r.view(r.entries[i])
		if err != nil {
			return nil, err
		}
		views[i] = view
	}
	return views, nil
}

// Get returns one model by its exact manifest ID.
func (r *Registry) Get(id string) (ModelView, bool, error) {
	index, ok := r.byID[id]
	if !ok {
		return ModelView{}, false, nil
	}
	view, err := r.view(r.entries[index])
	if err != nil {
		return ModelView{}, true, err
	}
	return view, true, nil
}

// Manifest returns an immutable manifest copy without inspecting file contents.
func (r *Registry) Manifest(id string) (manifest.Manifest, bool) {
	index, ok := r.byID[id]
	if !ok {
		return manifest.Manifest{}, false
	}
	return r.entries[index].Clone(), true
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
