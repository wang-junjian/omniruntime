package control

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/wang-junjian/omniruntime/internal/manifest"
)

func deleteModelFiles(ctx context.Context, modelDir string, item manifest.Manifest) error {
	modelRoot := filepath.Join(modelDir, item.ID)
	for _, declaredPath := range item.Files {
		if err := ctx.Err(); err != nil {
			return err
		}
		filename := filepath.Join(modelRoot, filepath.FromSlash(declaredPath))
		info, err := os.Lstat(filename)
		if err == nil && info.Mode().IsRegular() {
			if err := os.Remove(filename); err != nil && !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("delete declared model file: %w", err)
			}
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("inspect declared model file: %w", err)
		}
		if err := removeEmptyDirectories(ctx, filepath.Dir(filename), modelRoot); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.RemoveAll(filepath.Join(modelDir, ".partial", item.ID)); err != nil {
		return fmt.Errorf("delete model partial directory: %w", err)
	}
	return removeModelRootIfEmpty(modelRoot)
}

func removeEmptyDirectories(ctx context.Context, dir, root string) error {
	for dir != root && dir != filepath.Dir(dir) {
		if err := ctx.Err(); err != nil {
			return err
		}
		removed, err := removeIfEmpty(dir)
		if err != nil {
			return err
		}
		if !removed {
			return nil
		}
		dir = filepath.Dir(dir)
	}
	return nil
}

func removeModelRootIfEmpty(root string) error {
	_, err := removeIfEmpty(root)
	return err
}

func removeIfEmpty(path string) (bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("inspect model directory before delete: %w", err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return false, nil
	}
	if err := os.Remove(path); err == nil {
		return true, nil
	} else if errors.Is(err, os.ErrNotExist) {
		return true, nil
	} else {
		entries, readErr := os.ReadDir(path)
		if readErr == nil && len(entries) > 0 {
			return false, nil
		}
		if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
			return false, fmt.Errorf("inspect model directory after delete: %w", readErr)
		}
		return false, fmt.Errorf("remove empty model directory: %w", err)
	}
}
