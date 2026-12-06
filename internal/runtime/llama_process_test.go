package runtime

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wang-junjian/omniruntime/internal/artifact"
	"github.com/wang-junjian/omniruntime/internal/worker"
)

func TestLlamaProcessRecordWriteFailureKillsAndWaits(t *testing.T) {
	fixture := newLlamaRuntimeFixture(t, Config{})
	instanceID, err := artifact.NewRequestID()
	if err != nil {
		t.Fatal(err)
	}
	executable, err := canonicalExecutable(fixtureLlamaBinary)
	if err != nil {
		t.Fatal(err)
	}
	processRoot := filepath.Join(fixture.runtimeDir, "process")
	if err := os.RemoveAll(processRoot); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(processRoot, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	instance := &Instance{
		ModelID: fixture.manifest.ID, ID: instanceID, WaitDone: make(chan struct{}),
		Resources: worker.Resources{NumThreads: 1, Provider: "cpu", MaxConcurrency: 1},
		backend: instanceBackend{
			kind: backendLlama, socketDir: filepath.Join("/tmp", "omniruntime-"+instanceID),
			processRecordPath: filepath.Join(processRoot, instanceID+".json"),
		},
	}
	err = fixture.manager.startLlamaProcess(instance, executable, filepath.Join(fixture.modelDir, fixture.manifest.ID, "model.gguf"), "", 128, true, "fixture-only")
	if err == nil || !strings.Contains(err.Error(), "write llama process record") {
		t.Fatalf("start error = %v", err)
	}
	select {
	case <-instance.WaitDone:
	default:
		t.Fatal("record write failure returned before Wait")
	}
	if instance.Process.ProcessState == nil {
		t.Fatal("record write failure did not retain a waited process state")
	}
	if _, err := os.Stat(instance.backend.socketDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket directory remains: %v", err)
	}
}

func TestLlamaRestartRecoveryChecksIdentityAndReapsMatchingProcess(t *testing.T) {
	fixture := newLlamaRuntimeFixture(t, Config{UnloadTimeout: time.Second})
	loadLlamaFixture(t, fixture)
	instance := currentInstance(t, fixture.manager, fixture.manifest.ID)
	artifacts, err := artifact.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	recovered, err := NewManager(Config{
		ModelDir: fixture.modelDir, RuntimeDir: fixture.runtimeDir, FixtureLlamaBinary: fixtureLlamaBinary,
		UnloadTimeout: time.Second,
	}, artifacts)
	if err != nil {
		t.Fatal(err)
	}
	defer recovered.Close(context.Background())
	select {
	case <-instance.WaitDone:
	case <-time.After(2 * time.Second):
		t.Fatal("matching recovered process was not reaped")
	}
	if _, err := os.Stat(instance.backend.processRecordPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("recovered process record remains: %v", err)
	}
	if _, err := os.Stat(instance.backend.socketDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("recovered socket directory remains: %v", err)
	}
	if view := recovered.View(fixture.manifest.ID); view.Status != StatusStopped {
		t.Fatalf("restart replayed an instance: %+v", view)
	}
}

func TestLlamaRestartIdentityMismatchDoesNotKillProcess(t *testing.T) {
	fixture := newLlamaRuntimeFixture(t, Config{UnloadTimeout: 100 * time.Millisecond})
	command := exec.Command("sh", "-c", "exec sleep 30")
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = command.Process.Kill()
		_, _ = command.Process.Wait()
	}()
	instanceID, err := artifact.NewRequestID()
	if err != nil {
		t.Fatal(err)
	}
	executable, err := canonicalExecutable("/bin/sh")
	if err != nil {
		t.Fatal(err)
	}
	filename := filepath.Join(fixture.runtimeDir, "process", instanceID+".json")
	record := llamaProcessRecord{
		Version: "fixture-only", PID: command.Process.Pid, InstanceID: instanceID,
		Executable: executable, Args: []string{"--alias", instanceID},
		SocketDir: filepath.Join("/tmp", "omniruntime-"+instanceID),
	}
	if err := writeLlamaProcessRecord(filename, record); err != nil {
		t.Fatal(err)
	}
	artifacts, err := artifact.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_, err = NewManager(Config{RuntimeDir: fixture.runtimeDir, UnloadTimeout: 100 * time.Millisecond}, artifacts)
	if err == nil || !strings.Contains(err.Error(), "process left running") {
		t.Fatalf("restart error = %v", err)
	}
	alive, err := processAlive(command.Process.Pid)
	if err != nil || !alive {
		t.Fatalf("mismatched process was killed: alive=%v err=%v", alive, err)
	}
	if _, err := os.Stat(filename); err != nil {
		t.Fatalf("mismatched process record was removed: %v", err)
	}
}

func TestLlamaCrashAndManagerCloseConvergeChat(t *testing.T) {
	t.Run("crash", func(t *testing.T) {
		t.Setenv("OMNIRUNTIME_FIXTURE_LLAMA_CRASH_CHAT", "1")
		fixture := newLlamaRuntimeFixture(t, Config{})
		loadLlamaFixture(t, fixture)
		_, _, err := fixture.manager.Chat(context.Background(), newLlamaChatRequest(t, fixture.manifest.ID))
		assertTaskCode(t, err, "worker_crashed")
		waitFor(t, time.Second, func() bool {
			return fixture.manager.View(fixture.manifest.ID).Status == StatusFailed
		})
	})
	t.Run("close", func(t *testing.T) {
		t.Setenv("OMNIRUNTIME_FIXTURE_LLAMA_CHUNK_DELAY_MS", "500")
		t.Setenv("OMNIRUNTIME_FIXTURE_LLAMA_IGNORE_DISCONNECT", "1")
		fixture := newLlamaRuntimeFixture(t, Config{})
		loadLlamaFixture(t, fixture)
		stream, _, err := fixture.manager.Chat(context.Background(), newLlamaChatRequest(t, fixture.manifest.ID))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := stream.Next(context.Background()); err != nil {
			t.Fatal(err)
		}
		if err := fixture.manager.Close(context.Background()); err != nil {
			t.Fatal(err)
		}
		waitChatDone(t, stream)
	})
}
