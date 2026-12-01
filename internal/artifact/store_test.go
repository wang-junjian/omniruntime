package artifact_test

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wang-junjian/omniruntime/internal/artifact"
)

const (
	requestA = "3e6be04e-b9b0-4c46-a20f-a914edcf533b"
	requestB = "30ca01f3-f86f-4d58-9455-4ba1fa7ceaf2"
)

func TestStoreLifecycleVerifiesCommittedContent(t *testing.T) {
	store, err := artifact.NewStore(filepath.Join(t.TempDir(), "artifacts"))
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(store.Root()) {
		t.Fatalf("Root() = %q, want absolute", store.Root())
	}
	staged, err := store.Stage(requestA)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := staged.Write([]byte("audio")); err != nil {
		t.Fatal(err)
	}
	ref, err := staged.Commit()
	if err != nil {
		t.Fatal(err)
	}
	file, err := store.Open(ref)
	if err != nil {
		t.Fatal(err)
	}
	content, err := io.ReadAll(file)
	file.Close()
	if err != nil || string(content) != "audio" {
		t.Fatalf("Open content = %q, %v", content, err)
	}
	if err := os.WriteFile(filepath.Join(store.Root(), requestA, "input.wav"), []byte("AUDIO"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = store.Open(ref)
	assertCode(t, err, "artifact_checksum_mismatch")
	if err := store.RemoveRequest(requestA); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(store.Root(), requestA)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("request directory remains: %v", err)
	}
}

func TestStoreRejectsNonUUIDRequestDirectories(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "artifacts")
	store, err := artifact.NewStore(root)
	if err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(parent, "keep")
	if err := os.Mkdir(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"", "../keep", "/tmp", "not-a-uuid", strings.ToUpper(requestA)} {
		if _, err := store.Stage(id); err == nil {
			t.Errorf("Stage(%q) succeeded", id)
		}
		if err := store.RemoveRequest(id); err == nil {
			t.Errorf("RemoveRequest(%q) succeeded", id)
		}
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatalf("outside directory was changed: %v", err)
	}
}

func TestStoreCleanupPreservesUnknownEntries(t *testing.T) {
	root := filepath.Join(t.TempDir(), "artifacts")
	for _, directory := range []string{requestA, "unknown", "nested"} {
		if err := os.MkdirAll(filepath.Join(root, directory), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	unknownFile := filepath.Join(root, "unknown", "keep.txt")
	if err := os.WriteFile(unknownFile, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := artifact.NewStore(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(store.Root(), requestA)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("stale UUID directory remains: %v", err)
	}
	content, err := os.ReadFile(unknownFile)
	if err != nil || string(content) != "keep" {
		t.Errorf("unknown file = %q, %v", content, err)
	}
}

func TestOpenRejectsWrongIdentitySizeAndFileType(t *testing.T) {
	store, err := artifact.NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ref := commit(t, store, requestA, []byte("abc"))
	wrongIdentity := ref
	wrongIdentity.RequestID = requestB
	_, err = store.Open(wrongIdentity)
	assertCode(t, err, "unauthorized_path")
	wrongSize := ref
	wrongSize.SizeBytes++
	_, err = store.Open(wrongSize)
	assertCode(t, err, "artifact_missing")
	if err := os.Remove(filepath.Join(store.Root(), requestA, "input.wav")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(store.Root(), requestA, "input.wav"), 0o700); err != nil {
		t.Fatal(err)
	}
	_, err = store.Open(ref)
	assertCode(t, err, "artifact_missing")
}

func commit(t *testing.T, store *artifact.Store, id string, content []byte) artifact.Ref {
	t.Helper()
	staged, err := store.Stage(id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := staged.Write(content); err != nil {
		t.Fatal(err)
	}
	ref, err := staged.Commit()
	if err != nil {
		t.Fatal(err)
	}
	return ref
}

func assertCode(t *testing.T, err error, code string) {
	t.Helper()
	var artifactErr *artifact.Error
	if !errors.As(err, &artifactErr) || artifactErr.Code != code {
		t.Fatalf("error = %v, want %s", err, code)
	}
}
