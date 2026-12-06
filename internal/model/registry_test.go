package model_test

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/wang-junjian/omniruntime/internal/manifest"
	"github.com/wang-junjian/omniruntime/internal/model"
)

var (
	modelContent  = []byte{1, 2, 3}
	tokensContent = []byte{4, 5}
)

func TestRegistrySortsAndFindsModels(t *testing.T) {
	registry := model.NewRegistry([]manifest.Manifest{
		fixtureManifest("z-model"),
		fixtureManifest("a-model"),
	}, t.TempDir())

	views, err := registry.List()
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	if len(views) != 2 || views[0].Manifest.ID != "a-model" || views[1].Manifest.ID != "z-model" {
		t.Fatalf("List() order = %+v, want a-model, z-model", views)
	}
	view, found, err := registry.Get("z-model")
	if err != nil || !found {
		t.Fatalf("Get() found = %v, error = %v", found, err)
	}
	if view.Manifest.ID != "z-model" {
		t.Errorf("Get() ID = %q, want z-model", view.Manifest.ID)
	}
	if _, found, err := registry.Get("missing"); err != nil || found {
		t.Errorf("Get(missing) found = %v, error = %v", found, err)
	}
}

func TestRegistryVerifiesDeclaredFileContents(t *testing.T) {
	modelDir := t.TempDir()
	registry := model.NewRegistry([]manifest.Manifest{fixtureManifest("model-a")}, modelDir)

	assertView(t, registry, model.StatusNotDownloaded, []model.FileView{
		{Path: "model.onnx", Present: false, Verified: false, SizeBytes: 0},
		{Path: "tokens.txt", Present: false, Verified: false, SizeBytes: 0},
	})

	writeModelFile(t, modelDir, "model-a", "model.onnx", modelContent)
	assertView(t, registry, model.StatusNotDownloaded, []model.FileView{
		{Path: "model.onnx", Present: true, Verified: true, SizeBytes: 3},
		{Path: "tokens.txt", Present: false, Verified: false, SizeBytes: 0},
	})

	writeModelFile(t, modelDir, "model-a", "tokens.txt", tokensContent)
	assertView(t, registry, model.StatusDownloaded, []model.FileView{
		{Path: "model.onnx", Present: true, Verified: true, SizeBytes: 3},
		{Path: "tokens.txt", Present: true, Verified: true, SizeBytes: 2},
	})

	writeModelFile(t, modelDir, "model-a", "model.onnx", []byte{9, 9, 9})
	assertView(t, registry, model.StatusNotDownloaded, []model.FileView{
		{Path: "model.onnx", Present: true, Verified: false, SizeBytes: 3},
		{Path: "tokens.txt", Present: true, Verified: true, SizeBytes: 2},
	})

	writeModelFile(t, modelDir, "model-a", "model.onnx", []byte{1, 2})
	assertView(t, registry, model.StatusNotDownloaded, []model.FileView{
		{Path: "model.onnx", Present: true, Verified: false, SizeBytes: 2},
		{Path: "tokens.txt", Present: true, Verified: true, SizeBytes: 2},
	})
}

func TestRegistryDoesNotTreatDirectoryAsModelFile(t *testing.T) {
	modelDir := t.TempDir()
	registry := model.NewRegistry([]manifest.Manifest{fixtureManifest("model-a")}, modelDir)
	writeModelFile(t, modelDir, "model-a", "model.onnx", modelContent)
	if err := os.MkdirAll(filepath.Join(modelDir, "model-a", "tokens.txt"), 0o700); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}

	assertView(t, registry, model.StatusNotDownloaded, []model.FileView{
		{Path: "model.onnx", Present: true, Verified: true, SizeBytes: 3},
		{Path: "tokens.txt", Present: false, Verified: false, SizeBytes: 0},
	})
}

func TestRegistryManifestCannotBeMutatedThroughView(t *testing.T) {
	registry := model.NewRegistry([]manifest.Manifest{fixtureManifest("model-a")}, t.TempDir())
	view, found, err := registry.Get("model-a")
	if err != nil || !found {
		t.Fatalf("Get() found = %v, error = %v", found, err)
	}
	expectedIntegrity := view.Manifest.FileIntegrity["model.onnx"]
	view.Manifest.Files[0] = "changed"
	view.Manifest.FileIntegrity["model.onnx"] = manifest.FileIntegrity{SizeBytes: 99, SHA256: "changed"}

	again, found, err := registry.Get("model-a")
	if err != nil || !found {
		t.Fatalf("second Get() found = %v, error = %v", found, err)
	}
	if again.Manifest.Files[0] != "model.onnx" {
		t.Errorf("registry file = %q, want model.onnx", again.Manifest.Files[0])
	}
	if again.Manifest.FileIntegrity["model.onnx"] != expectedIntegrity {
		t.Errorf("registry integrity = %+v, want %+v", again.Manifest.FileIntegrity["model.onnx"], expectedIntegrity)
	}
}

func TestRegistryAddsAndReplacesLiveManifests(t *testing.T) {
	registry := model.NewRegistry([]manifest.Manifest{fixtureManifest("b-model")}, t.TempDir())
	if !registry.Add(fixtureManifest("a-model")) {
		t.Fatal("Add() rejected a new model")
	}
	if registry.Add(fixtureManifest("a-model")) {
		t.Fatal("Add() accepted a duplicate model")
	}
	updated := fixtureManifest("a-model")
	updated.Name = "Updated"
	if !registry.Replace("a-model", updated) {
		t.Fatal("Replace() rejected an existing model")
	}
	if registry.Replace("a-model", fixtureManifest("other-id")) {
		t.Fatal("Replace() accepted a changed model ID")
	}
	view, found, err := registry.Get("a-model")
	if err != nil || !found || view.Manifest.Name != "Updated" {
		t.Fatalf("Get() = %+v, found = %v, error = %v", view, found, err)
	}
	views, err := registry.List()
	if err != nil || len(views) != 2 || views[0].Manifest.ID != "a-model" || views[1].Manifest.ID != "b-model" {
		t.Fatalf("List() = %+v, error = %v", views, err)
	}
}

func assertView(t *testing.T, registry *model.Registry, status model.Status, files []model.FileView) {
	t.Helper()
	view, found, err := registry.Get("model-a")
	if err != nil || !found {
		t.Fatalf("Get() found = %v, error = %v", found, err)
	}
	if view.Status != status {
		t.Errorf("status = %q, want %q", view.Status, status)
	}
	if len(view.Files) != len(files) {
		t.Fatalf("len(files) = %d, want %d", len(view.Files), len(files))
	}
	for i := range files {
		if view.Files[i] != files[i] {
			t.Errorf("files[%d] = %+v, want %+v", i, view.Files[i], files[i])
		}
	}
}

func writeModelFile(t *testing.T, modelDir, id, name string, content []byte) {
	t.Helper()
	dir := filepath.Join(modelDir, id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), content, 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
}

func fixtureManifest(id string) manifest.Manifest {
	return manifest.Manifest{
		ID:             id,
		Name:           "Test model",
		Capability:     manifest.CapabilityASR,
		Runtime:        manifest.RuntimeONNX,
		Implementation: "sherpa-onnx",
		Layout:         "sherpa-onnx-package",
		Files:          []string{"model.onnx", "tokens.txt"},
		FileIntegrity: map[string]manifest.FileIntegrity{
			"model.onnx": fileIntegrity(modelContent),
			"tokens.txt": fileIntegrity(tokensContent),
		},
	}
}

func fileIntegrity(content []byte) manifest.FileIntegrity {
	digest := sha256.Sum256(content)
	return manifest.FileIntegrity{SizeBytes: int64(len(content)), SHA256: hex.EncodeToString(digest[:])}
}
