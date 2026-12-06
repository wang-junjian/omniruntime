package manifest

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// Validate checks a manifest received at a write boundary.
func Validate(m Manifest) error {
	return m.validate()
}

// WriteFile validates and atomically writes the canonical manifest file.
func WriteFile(dir string, m Manifest) error {
	if err := m.validate(); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create manifest directory: %w", err)
	}
	file, err := os.CreateTemp(dir, "."+m.ID+"-*.tmp")
	if err != nil {
		return fmt.Errorf("create temporary manifest: %w", err)
	}
	temporary := file.Name()
	defer func() {
		_ = file.Close()
		_ = os.Remove(temporary)
	}()
	encoder := json.NewEncoder(file)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(m); err != nil {
		return fmt.Errorf("encode manifest: %w", err)
	}
	if err := file.Sync(); err != nil {
		return fmt.Errorf("sync manifest: %w", err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close manifest: %w", err)
	}
	filename := filepath.Join(dir, m.ID+".json")
	if err := os.Rename(temporary, filename); err != nil {
		return fmt.Errorf("publish manifest: %w", err)
	}
	return nil
}
