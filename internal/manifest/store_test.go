package manifest_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/wang-junjian/omniruntime/internal/manifest"
)

func TestWriteFilePersistsValidatedManifest(t *testing.T) {
	dir := t.TempDir()
	var item manifest.Manifest
	if err := json.Unmarshal([]byte(validManifest("model-a")), &item); err != nil {
		t.Fatal(err)
	}
	if err := manifest.WriteFile(dir, item); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	loaded, err := manifest.LoadDir(dir)
	if err != nil || len(loaded) != 1 || loaded[0].ID != "model-a" {
		t.Fatalf("LoadDir() = %+v, error = %v", loaded, err)
	}

	item.Name = "Updated"
	if err := manifest.WriteFile(dir, item); err != nil {
		t.Fatalf("WriteFile(update) error = %v", err)
	}
	loaded, err = manifest.LoadDir(dir)
	if err != nil || loaded[0].Name != "Updated" {
		t.Fatalf("updated manifest = %+v, error = %v", loaded, err)
	}
	item.Name = "  "
	if err := manifest.WriteFile(dir, item); err == nil {
		t.Fatal("WriteFile(invalid) error = nil")
	}
	data, err := os.ReadFile(filepath.Join(dir, "model-a.json"))
	if err != nil || !json.Valid(data) {
		t.Fatalf("manifest after rejected update = %q, error = %v", data, err)
	}
	loaded, err = manifest.LoadDir(dir)
	if err != nil || loaded[0].Name != "Updated" {
		t.Fatalf("manifest changed after rejected update = %+v, error = %v", loaded, err)
	}
}
