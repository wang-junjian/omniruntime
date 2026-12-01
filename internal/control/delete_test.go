package control

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestRemoveIfEmptyPreservesNonDirectoriesAndNonEmptyDirectories(t *testing.T) {
	root := t.TempDir()
	regularFile := filepath.Join(root, "regular-file")
	if err := os.WriteFile(regularFile, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	emptyTarget := filepath.Join(root, "empty-target")
	if err := os.Mkdir(emptyTarget, 0o700); err != nil {
		t.Fatal(err)
	}
	symlink := filepath.Join(root, "symlink")
	if err := os.Symlink(emptyTarget, symlink); err != nil {
		t.Fatal(err)
	}
	nonEmptyDirectory := filepath.Join(root, "non-empty")
	if err := os.Mkdir(nonEmptyDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nonEmptyDirectory, "unknown.bin"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, path := range []string{regularFile, symlink, nonEmptyDirectory} {
		removed, err := removeIfEmpty(path)
		if err != nil || removed {
			t.Errorf("removeIfEmpty(%s) = %v, %v; want preserved without error", path, removed, err)
		}
		if _, err := os.Lstat(path); err != nil {
			t.Errorf("preserved path %s is unavailable: %v", path, err)
		}
	}

	emptyDirectory := filepath.Join(root, "empty")
	if err := os.Mkdir(emptyDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	removed, err := removeIfEmpty(emptyDirectory)
	if err != nil || !removed {
		t.Fatalf("removeIfEmpty(empty directory) = %v, %v; want removed", removed, err)
	}
	if _, err := os.Lstat(emptyDirectory); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("empty directory still exists: %v", err)
	}
}
