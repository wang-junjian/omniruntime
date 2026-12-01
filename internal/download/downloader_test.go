package download_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wang-junjian/omniruntime/internal/download"
	"github.com/wang-junjian/omniruntime/internal/manifest"
	"github.com/wang-junjian/omniruntime/internal/model"
	"github.com/wang-junjian/omniruntime/internal/task"
)

var alphaContent = []byte("0123456789abcdefghijklmnopqrstuvwxyz")

func TestDownloaderProviderURLsAndVerifiedFiles(t *testing.T) {
	for _, test := range []struct {
		provider string
		path     string
	}{
		{provider: "huggingface", path: "/org/repo/resolve/fixture-revision/nested/model.bin"},
		{provider: "modelscope", path: "/models/ms-org/ms-repo/resolve/fixture-revision/nested/model.bin"},
	} {
		t.Run(test.provider, func(t *testing.T) {
			fixture := newFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != test.path {
					t.Errorf("upstream path = %q, want %q", r.URL.Path, test.path)
				}
				if got := r.Header.Get("User-Agent"); got != "OmniRuntime/0.1.0" {
					t.Errorf("User-Agent = %q", got)
				}
				if got := r.Header.Get("Accept-Encoding"); got != "identity" {
					t.Errorf("Accept-Encoding = %q, want identity", got)
				}
				_, _ = w.Write(alphaContent)
			}))
			if err := fixture.downloader.Download(context.Background(), "model-a", test.provider, discardProgress); err != nil {
				t.Fatalf("Download() error = %v", err)
			}
			assertFile(t, filepath.Join(fixture.modelDir, "model-a", "nested", "model.bin"), alphaContent)
			view, _, err := fixture.registry.Get("model-a")
			if err != nil || view.Status != model.StatusDownloaded || !view.Files[0].Verified {
				t.Errorf("model view = %+v, %v", view, err)
			}
		})
	}
}

func TestDownloaderSkipsCurrentVerifiedFile(t *testing.T) {
	var requests atomic.Int32
	fixture := newFixture(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		requests.Add(1)
	}))
	if err := os.MkdirAll(filepath.Join(fixture.modelDir, "model-a", "nested"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fixture.modelDir, "model-a", "nested", "model.bin"), alphaContent, 0o600); err != nil {
		t.Fatal(err)
	}
	var progressValues []int64
	if err := fixture.downloader.Download(context.Background(), "model-a", "huggingface", func(done, total int64) error {
		progressValues = append(progressValues, done)
		if total != int64(len(alphaContent)) {
			t.Errorf("total = %d", total)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if requests.Load() != 0 || len(progressValues) == 0 || progressValues[len(progressValues)-1] != int64(len(alphaContent)) {
		t.Errorf("requests = %d, progress = %v", requests.Load(), progressValues)
	}
}

func TestDownloaderResumesWithRange(t *testing.T) {
	fixture := newFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Range"); got != "bytes=7-" {
			t.Errorf("Range = %q, want bytes=7-", got)
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes 7-%d/%d", len(alphaContent)-1, len(alphaContent)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(alphaContent[7:])
	}))
	writePartial(t, fixture.modelDir, alphaContent[:7])
	var progressMu sync.Mutex
	var progressValues []int64
	if err := fixture.downloader.Download(context.Background(), "model-a", "huggingface", func(done, _ int64) error {
		progressMu.Lock()
		progressValues = append(progressValues, done)
		progressMu.Unlock()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	assertFile(t, filepath.Join(fixture.modelDir, "model-a", "nested", "model.bin"), alphaContent)
	progressMu.Lock()
	defer progressMu.Unlock()
	if len(progressValues) < 3 || progressValues[0] != 0 || progressValues[1] != 7 || progressValues[len(progressValues)-1] != int64(len(alphaContent)) {
		t.Errorf("progress = %v, want resumed bytes counted once", progressValues)
	}
}

func TestDownloaderResetsPartialWhenServerReturns200(t *testing.T) {
	fixture := newFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") == "" {
			t.Error("initial request did not attempt to resume")
		}
		_, _ = w.Write(alphaContent)
	}))
	writePartial(t, fixture.modelDir, []byte("incorrect-partial"))
	if err := fixture.downloader.Download(context.Background(), "model-a", "huggingface", discardProgress); err != nil {
		t.Fatal(err)
	}
	assertFile(t, filepath.Join(fixture.modelDir, "model-a", "nested", "model.bin"), alphaContent)
}

func TestDownloaderVerifiesCompletePartialAfter416(t *testing.T) {
	fixture := newFixture(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", len(alphaContent)))
		w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
	}))
	writePartial(t, fixture.modelDir, alphaContent)
	if err := fixture.downloader.Download(context.Background(), "model-a", "huggingface", discardProgress); err != nil {
		t.Fatal(err)
	}
	assertFile(t, filepath.Join(fixture.modelDir, "model-a", "nested", "model.bin"), alphaContent)
}

func TestDownloaderRetriesInterruptedBodyAndResumes(t *testing.T) {
	var requests atomic.Int32
	fixture := newFixture(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempt := requests.Add(1)
		if attempt == 1 {
			w.Header().Set("Content-Length", strconv.Itoa(len(alphaContent)))
			_, _ = w.Write(alphaContent[:9])
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(alphaContent)-9))
		if got := r.Header.Get("Range"); got != "bytes=9-" {
			t.Errorf("retry Range = %q, want bytes=9-", got)
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes 9-%d/%d", len(alphaContent)-1, len(alphaContent)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(alphaContent[9:])
	}))
	if err := fixture.downloader.Download(context.Background(), "model-a", "huggingface", discardProgress); err != nil {
		t.Fatalf("Download() after interrupted body error = %v", err)
	}
	if requests.Load() != 2 {
		t.Errorf("requests = %d, want 2", requests.Load())
	}
	assertFile(t, filepath.Join(fixture.modelDir, "model-a", "nested", "model.bin"), alphaContent)
}

func TestDownloaderRetryPolicy(t *testing.T) {
	for _, test := range []struct {
		name         string
		status       int
		wantRequests int32
		wantCode     string
	}{
		{name: "retry 500 three times", status: 500, wantRequests: 4, wantCode: "upstream_error"},
		{name: "retry 429", status: 429, wantRequests: 4, wantCode: "upstream_error"},
		{name: "do not retry 404", status: 404, wantRequests: 1, wantCode: "upstream_error"},
		{name: "do not retry 403", status: 403, wantRequests: 1, wantCode: "upstream_error"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var requests atomic.Int32
			fixture := newFixture(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				w.WriteHeader(test.status)
			}))
			err := fixture.downloader.Download(context.Background(), "model-a", "huggingface", discardProgress)
			if !isTaskCode(err, test.wantCode) || requests.Load() != test.wantRequests {
				t.Errorf("Download() error = %v, requests = %d; want %s and %d", err, requests.Load(), test.wantCode, test.wantRequests)
			}
		})
	}
}

func TestDownloaderRejectsChecksumAndOversizedBody(t *testing.T) {
	for _, test := range []struct {
		name     string
		content  []byte
		wantCode string
	}{
		{name: "checksum mismatch", content: []byte(strings.Repeat("x", len(alphaContent))), wantCode: "checksum_mismatch"},
		{name: "oversized body", content: append(append([]byte(nil), alphaContent...), 1), wantCode: "upstream_error"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var requests atomic.Int32
			fixture := newFixture(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				_, _ = w.Write(test.content)
			}))
			err := fixture.downloader.Download(context.Background(), "model-a", "huggingface", discardProgress)
			if !isTaskCode(err, test.wantCode) || requests.Load() != 1 {
				t.Errorf("Download() error = %v, requests = %d", err, requests.Load())
			}
			if _, statErr := os.Stat(filepath.Join(fixture.modelDir, "model-a", "nested", "model.bin")); !errors.Is(statErr, os.ErrNotExist) {
				t.Errorf("invalid final file was published: %v", statErr)
			}
			if _, statErr := os.Stat(filepath.Join(fixture.modelDir, ".partial", "model-a", "nested", "model.bin")); !errors.Is(statErr, os.ErrNotExist) {
				t.Errorf("invalid partial file was retained: %v", statErr)
			}
		})
	}
}

func TestDownloaderCancellationStopsHTTPAndRetainsPartial(t *testing.T) {
	content := make([]byte, 256*1024)
	for i := range content {
		content[i] = byte(i % 251)
	}
	fixture := newFixtureWithContent(t, content, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(content)))
		_, _ = w.Write(content[:1024])
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	ctx, cancel := context.WithCancel(context.Background())
	progress := func(done, _ int64) error {
		if done > 0 {
			cancel()
		}
		return nil
	}
	err := fixture.downloader.Download(ctx, "model-a", "huggingface", progress)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Download() error = %v, want context.Canceled", err)
	}
	info, statErr := os.Stat(filepath.Join(fixture.modelDir, ".partial", "model-a", "nested", "model.bin"))
	if statErr != nil || info.Size() <= 0 || info.Size() >= int64(len(content)) {
		t.Errorf("partial file = %+v, %v; want resumable bytes", info, statErr)
	}
	if _, statErr := os.Stat(filepath.Join(fixture.modelDir, "model-a", "nested", "model.bin")); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("cancelled file was published: %v", statErr)
	}
}

type fixture struct {
	modelDir   string
	registry   *model.Registry
	downloader *download.Downloader
}

func newFixture(t *testing.T, handler http.Handler) fixture {
	return newFixtureWithContent(t, alphaContent, handler)
}

func newFixtureWithContent(t *testing.T, content []byte, handler http.Handler) fixture {
	t.Helper()
	modelDir := t.TempDir()
	registry := model.NewRegistry([]manifest.Manifest{fixtureManifest(content)}, modelDir)
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	downloader, err := download.New(registry, download.Config{
		ModelDir: modelDir, HuggingFaceBase: server.URL, ModelScopeBase: server.URL,
		Version: "0.1.0", RetryBaseDelay: time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	return fixture{modelDir: modelDir, registry: registry, downloader: downloader}
}

func fixtureManifest(content []byte) manifest.Manifest {
	digest := sha256.Sum256(content)
	return manifest.Manifest{
		ID: "model-a", Name: "Fixture", Capability: manifest.CapabilityASR, Runtime: manifest.RuntimeONNX,
		Implementation: "fixture", Layout: "generic",
		Source: manifest.Source{HuggingFace: "org/repo", ModelScope: "ms-org/ms-repo", Revision: "fixture-revision"},
		Files:  []string{"nested/model.bin"},
		FileIntegrity: map[string]manifest.FileIntegrity{
			"nested/model.bin": {SizeBytes: int64(len(content)), SHA256: hex.EncodeToString(digest[:])},
		},
	}
}

func writePartial(t *testing.T, modelDir string, content []byte) {
	t.Helper()
	filename := filepath.Join(modelDir, ".partial", "model-a", "nested", "model.bin")
	if err := os.MkdirAll(filepath.Dir(filename), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filename, content, 0o600); err != nil {
		t.Fatal(err)
	}
}

func assertFile(t *testing.T, filename string, expected []byte) {
	t.Helper()
	actual, err := os.ReadFile(filename)
	if err != nil {
		t.Fatal(err)
	}
	if string(actual) != string(expected) {
		t.Errorf("file content length = %d, want %d", len(actual), len(expected))
	}
}

func discardProgress(int64, int64) error { return nil }

func isTaskCode(err error, code string) bool {
	var taskErr *task.Error
	return errors.As(err, &taskErr) && taskErr.Code == code
}
