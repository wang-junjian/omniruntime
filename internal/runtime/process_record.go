package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/wang-junjian/omniruntime/internal/artifact"
)

type llamaProcessRecord struct {
	Version    string   `json:"version"`
	PID        int      `json:"pid"`
	InstanceID string   `json:"instance_id"`
	Executable string   `json:"executable"`
	Args       []string `json:"args"`
	SocketDir  string   `json:"socket_dir"`
}

func writeLlamaProcessRecord(filename string, record llamaProcessRecord) error {
	directory := filepath.Dir(filename)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return err
	}
	temporary, err := os.CreateTemp(directory, "."+record.InstanceID+".tmp-")
	if err != nil {
		return err
	}
	temporaryName := temporary.Name()
	defer os.Remove(temporaryName)
	if err := temporary.Chmod(0o600); err != nil {
		temporary.Close()
		return err
	}
	if err := json.NewEncoder(temporary).Encode(record); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	return os.Rename(temporaryName, filename)
}

func (m *Manager) recoverLlamaProcesses() error {
	directory := filepath.Join(m.config.RuntimeDir, "process")
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return fmt.Errorf("create llama process record directory: %w", err)
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		return fmt.Errorf("read llama process records: %w", err)
	}
	for _, entry := range entries {
		filename := filepath.Join(directory, entry.Name())
		if entry.IsDir() {
			return fmt.Errorf("llama process record path is a directory: %s", filename)
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("llama process record is not a regular file: %s", filename)
		}
		if filepath.Ext(entry.Name()) != ".json" {
			if strings.HasPrefix(entry.Name(), ".") && strings.Contains(entry.Name(), ".tmp-") {
				if err := os.Remove(filename); err != nil {
					return err
				}
				continue
			}
			return fmt.Errorf("unknown llama process record entry: %s", filename)
		}
		record, err := readLlamaProcessRecord(filename)
		if err != nil {
			return err
		}
		if err := m.recoverLlamaProcess(filename, record); err != nil {
			return err
		}
	}
	return nil
}

func readLlamaProcessRecord(filename string) (llamaProcessRecord, error) {
	data, err := os.ReadFile(filename)
	if err != nil {
		return llamaProcessRecord{}, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var record llamaProcessRecord
	if err := decoder.Decode(&record); err != nil {
		return llamaProcessRecord{}, fmt.Errorf("invalid llama process record %s: %w", filename, err)
	}
	if token, err := decoder.Token(); !errors.Is(err, io.EOF) || token != nil {
		return llamaProcessRecord{}, fmt.Errorf("invalid trailing JSON in llama process record %s", filename)
	}
	expectedSocketDir := filepath.Join("/tmp", "omniruntime-"+record.InstanceID)
	aliasCount := 0
	for i, arg := range record.Args {
		if arg != "--alias" {
			continue
		}
		aliasCount++
		if i+1 >= len(record.Args) || record.Args[i+1] != record.InstanceID {
			return llamaProcessRecord{}, fmt.Errorf("invalid llama process record alias in %s", filename)
		}
	}
	if strings.TrimSuffix(filepath.Base(filename), ".json") != record.InstanceID || !artifact.ValidRequestID(record.InstanceID) ||
		record.Version == "" || record.PID <= 0 || !filepath.IsAbs(record.Executable) || len(record.Args) == 0 ||
		record.SocketDir != expectedSocketDir || aliasCount != 1 {
		return llamaProcessRecord{}, fmt.Errorf("invalid llama process record identity in %s", filename)
	}
	return record, nil
}

func (m *Manager) recoverLlamaProcess(filename string, record llamaProcessRecord) error {
	alive, err := processAlive(record.PID)
	if err != nil {
		return fmt.Errorf("inspect llama process %d: %w", record.PID, err)
	}
	if alive {
		matches, err := llamaProcessIdentityMatches(record)
		if err != nil {
			return err
		}
		if !matches {
			return fmt.Errorf("llama process record %s does not match live PID %d; process left running", filename, record.PID)
		}
		if err := syscall.Kill(record.PID, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			return fmt.Errorf("kill recovered llama process %d: %w", record.PID, err)
		}
		deadline := time.Now().Add(m.config.UnloadTimeout)
		for {
			alive, err = processAlive(record.PID)
			if err != nil {
				return err
			}
			if !alive {
				break
			}
			if !time.Now().Before(deadline) {
				return fmt.Errorf("recovered llama process %d did not exit", record.PID)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	if err := os.Remove(filename); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.RemoveAll(record.SocketDir); err != nil {
		return err
	}
	return nil
}

func processAlive(pid int) (bool, error) {
	err := syscall.Kill(pid, 0)
	if err == nil || errors.Is(err, syscall.EPERM) {
		return true, nil
	}
	if errors.Is(err, syscall.ESRCH) {
		return false, nil
	}
	return false, err
}

func llamaProcessIdentityMatches(record llamaProcessRecord) (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, "ps", "-p", strconv.Itoa(record.PID), "-o", "command=").Output()
	if err != nil {
		alive, aliveErr := processAlive(record.PID)
		if aliveErr != nil {
			return false, aliveErr
		}
		if !alive {
			return false, nil
		}
		return false, fmt.Errorf("inspect llama process identity for PID %d: %w", record.PID, err)
	}
	actual := strings.TrimSpace(string(output))
	expected := strings.TrimSpace(record.Executable + " " + strings.Join(record.Args, " "))
	return actual == expected, nil
}
