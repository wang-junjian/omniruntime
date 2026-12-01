// Package download implements verified, resumable model file downloads.
package download

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/wang-junjian/omniruntime/internal/manifest"
	"github.com/wang-junjian/omniruntime/internal/model"
	"github.com/wang-junjian/omniruntime/internal/task"
)

const maxRetries = 3

// Config contains local storage and upstream transport settings.
type Config struct {
	ModelDir        string
	HuggingFaceBase string
	ModelScopeBase  string
	Version         string
	RetryBaseDelay  time.Duration
}

// Downloader resolves manifests through the registry and publishes only verified files.
type Downloader struct {
	registry  *model.Registry
	modelDir  string
	bases     map[string]*url.URL
	client    *http.Client
	userAgent string
	backoff   time.Duration
}

// New validates upstream bases without making network requests.
func New(registry *model.Registry, config Config) (*Downloader, error) {
	if config.Version == "" {
		config.Version = "0.1.0"
	}
	if config.RetryBaseDelay == 0 {
		config.RetryBaseDelay = 200 * time.Millisecond
	}
	if config.RetryBaseDelay < 0 {
		return nil, errors.New("retry base delay must not be negative")
	}
	huggingFace, err := parseBase(config.HuggingFaceBase)
	if err != nil {
		return nil, fmt.Errorf("Hugging Face base URL: %w", err)
	}
	modelScope, err := parseBase(config.ModelScopeBase)
	if err != nil {
		return nil, fmt.Errorf("ModelScope base URL: %w", err)
	}
	transport := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
	}
	return &Downloader{
		registry:  registry,
		modelDir:  config.ModelDir,
		bases:     map[string]*url.URL{"huggingface": huggingFace, "modelscope": modelScope},
		client:    &http.Client{Transport: transport},
		userAgent: "OmniRuntime/" + config.Version,
		backoff:   config.RetryBaseDelay,
	}, nil
}

// Download resumes partial files and atomically publishes every verified declaration.
func (d *Downloader) Download(ctx context.Context, modelID, provider string, progress task.ProgressFunc) error {
	view, found, err := d.registry.Get(modelID)
	if err != nil {
		return fmt.Errorf("observe model before download: %w", err)
	}
	if !found {
		return &task.Error{Code: "model_not_found", Message: "模型不存在", ModelID: modelID}
	}
	base := d.bases[provider]
	if base == nil {
		return &task.Error{Code: "invalid_request", Message: "不支持的上游 provider", ModelID: modelID}
	}
	if err := os.MkdirAll(d.modelDir, 0o700); err != nil {
		return fmt.Errorf("create model root: %w", err)
	}
	total, done, err := remainingProgress(view)
	if err != nil {
		return &task.Error{Code: "internal_error", Message: "模型声明的总大小无效", ModelID: modelID}
	}
	if err := d.requireSpace(total-done, modelID); err != nil {
		return err
	}
	if err := progress(done, total); err != nil {
		return err
	}

	for i, declaredPath := range view.Manifest.Files {
		if view.Files[i].Verified {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		integrity := view.Manifest.FileIntegrity[declaredPath]
		fileDone := done
		fileProgress := func(offset int64) error {
			return progress(fileDone+offset, total)
		}
		if err := d.downloadFile(ctx, base, provider, view.Manifest, declaredPath, integrity, fileProgress); err != nil {
			return err
		}
		done += integrity.SizeBytes
		if err := progress(done, total); err != nil {
			return err
		}
	}
	if _, err := availableDiskBytes(d.modelDir); err != nil {
		return fmt.Errorf("check disk space after download: %w", err)
	}
	if err := removeEmptyPartialRoot(d.partialRoot(modelID)); err != nil {
		return err
	}
	return nil
}

func (d *Downloader) downloadFile(ctx context.Context, base *url.URL, provider string, item manifest.Manifest, declaredPath string, integrity manifest.FileIntegrity, progress func(int64) error) error {
	repository := item.Source.HuggingFace
	if provider == "modelscope" {
		repository = item.Source.ModelScope
	}
	upstream, err := resolveURL(base, provider, repository, item.Source.Revision, declaredPath)
	if err != nil {
		return &task.Error{Code: "invalid_request", Message: "模型上游地址无效", ModelID: item.ID}
	}
	partialPath := filepath.Join(d.partialRoot(item.ID), filepath.FromSlash(declaredPath))
	finalPath := filepath.Join(d.modelDir, item.ID, filepath.FromSlash(declaredPath))
	if err := os.MkdirAll(filepath.Dir(partialPath), 0o700); err != nil {
		return fmt.Errorf("create partial directory: %w", err)
	}

	for attempt := 0; attempt <= maxRetries; attempt++ {
		offset, err := partialOffset(partialPath, integrity.SizeBytes)
		if err != nil {
			return err
		}
		if err := progress(offset); err != nil {
			return err
		}
		err = d.attempt(ctx, upstream, partialPath, finalPath, integrity, offset, progress)
		if err == nil {
			removeEmptyParents(filepath.Dir(partialPath), d.partialRoot(item.ID))
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var retry interface{ Retryable() bool }
		if !errors.As(err, &retry) || !retry.Retryable() || attempt == maxRetries {
			return err
		}
		timer := time.NewTimer(d.backoff * time.Duration(1<<attempt))
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	return errors.New("unreachable retry state")
}

func (d *Downloader) attempt(ctx context.Context, upstream *url.URL, partialPath, finalPath string, integrity manifest.FileIntegrity, offset int64, progress func(int64) error) error {
	file, err := os.OpenFile(partialPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("open partial file: %w", err)
	}
	closeFile := func() {
		if err := file.Close(); err != nil {
			d.client.CloseIdleConnections()
		}
	}

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, upstream.String(), nil)
	if err != nil {
		closeFile()
		return fmt.Errorf("create upstream request: %w", err)
	}
	request.Header.Set("User-Agent", d.userAgent)
	request.Header.Set("Accept", "application/octet-stream")
	request.Header.Set("Accept-Encoding", "identity")
	if offset > 0 {
		request.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
	}
	response, err := d.client.Do(request)
	if err != nil {
		closeFile()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return retryableError{error: &task.Error{Code: "upstream_error", Message: "上游连接失败"}}
	}
	defer response.Body.Close()

	if response.StatusCode == http.StatusRequestedRangeNotSatisfiable {
		closeFile()
		if offset == integrity.SizeBytes && contentRangeTotal(response.Header.Get("Content-Range")) == integrity.SizeBytes {
			return verifyAndPublish(ctx, partialPath, finalPath, integrity)
		}
		return &task.Error{Code: "upstream_error", Message: "上游拒绝断点续传范围"}
	}
	if response.StatusCode == http.StatusRequestTimeout || response.StatusCode == http.StatusTooManyRequests || response.StatusCode >= 500 {
		closeFile()
		return retryableError{error: &task.Error{Code: "upstream_error", Message: fmt.Sprintf("上游暂时不可用，HTTP %d", response.StatusCode)}}
	}
	if response.StatusCode != http.StatusOK && response.StatusCode != http.StatusPartialContent {
		closeFile()
		return &task.Error{Code: "upstream_error", Message: fmt.Sprintf("上游下载失败，HTTP %d", response.StatusCode)}
	}

	if response.StatusCode == http.StatusPartialContent {
		if err := validateContentRange(response.Header.Get("Content-Range"), offset, integrity.SizeBytes); err != nil {
			closeFile()
			return &task.Error{Code: "upstream_error", Message: "上游 Content-Range 无效"}
		}
		if _, err := file.Seek(offset, io.SeekStart); err != nil {
			closeFile()
			return fmt.Errorf("seek partial file: %w", err)
		}
	} else {
		if offset > 0 {
			if err := file.Truncate(0); err != nil {
				closeFile()
				return fmt.Errorf("reset partial file: %w", err)
			}
			offset = 0
			if err := progress(0); err != nil {
				closeFile()
				return err
			}
		}
		if _, err := file.Seek(0, io.SeekStart); err != nil {
			closeFile()
			return fmt.Errorf("rewind partial file: %w", err)
		}
	}

	writer := &boundedWriter{writer: file, remaining: integrity.SizeBytes - offset, offset: offset, progress: progress}
	written, copyErr := io.Copy(writer, response.Body)
	if copyErr == nil && offset+written != integrity.SizeBytes {
		copyErr = io.ErrUnexpectedEOF
	}
	if copyErr != nil {
		closeFile()
		if errors.Is(copyErr, errExpectedSizeExceeded) {
			_ = os.Remove(partialPath)
			return &task.Error{Code: "upstream_error", Message: "上游文件超过声明大小"}
		}
		if writer.progressErr != nil {
			return writer.progressErr
		}
		if writer.writeErr != nil && errors.Is(copyErr, writer.writeErr) {
			return fmt.Errorf("write partial file: %w", copyErr)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return retryableError{error: &task.Error{Code: "upstream_error", Message: "上游连接中断"}}
	}
	if err := file.Sync(); err != nil {
		closeFile()
		return fmt.Errorf("sync partial file: %w", err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close partial file: %w", err)
	}
	if err := progress(integrity.SizeBytes); err != nil {
		return err
	}
	return verifyAndPublish(ctx, partialPath, finalPath, integrity)
}

func verifyAndPublish(ctx context.Context, partialPath, finalPath string, integrity manifest.FileIntegrity) error {
	matches, err := matchesDigest(ctx, partialPath, integrity.SHA256)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("verify partial file: %w", err)
	}
	if !matches {
		if err := os.Remove(partialPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("discard checksum mismatch: %w", err)
		}
		return &task.Error{Code: "checksum_mismatch", Message: "文件 SHA-256 校验失败，未发布"}
	}
	if err := os.MkdirAll(filepath.Dir(finalPath), 0o700); err != nil {
		return fmt.Errorf("create model directory: %w", err)
	}
	if err := os.Rename(partialPath, finalPath); err != nil {
		return fmt.Errorf("publish verified model file: %w", err)
	}
	return nil
}

func (d *Downloader) requireSpace(required int64, modelID string) error {
	available, err := availableDiskBytes(d.modelDir)
	if err != nil {
		return &task.Error{Code: "resources_exhausted", Message: "无法检查可用磁盘空间", ModelID: modelID}
	}
	if required < 0 || available < uint64(required) {
		return &task.Error{Code: "resources_exhausted", Message: "可用磁盘空间不足", ModelID: modelID}
	}
	return nil
}

func (d *Downloader) partialRoot(modelID string) string {
	return filepath.Join(d.modelDir, ".partial", modelID)
}

func remainingProgress(view model.ModelView) (int64, int64, error) {
	var total, done int64
	for i, path := range view.Manifest.Files {
		size := view.Manifest.FileIntegrity[path].SizeBytes
		if size < 0 || total > int64(^uint64(0)>>1)-size {
			return 0, 0, errors.New("model size overflow")
		}
		total += size
		if view.Files[i].Verified {
			done += size
		}
	}
	return total, done, nil
}

func partialOffset(filename string, expected int64) (int64, error) {
	info, err := os.Lstat(filename)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("inspect partial file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return 0, errors.New("partial path is not a regular file")
	}
	if info.Size() > expected {
		if err := os.Remove(filename); err != nil {
			return 0, fmt.Errorf("discard oversized partial file: %w", err)
		}
		return 0, nil
	}
	return info.Size(), nil
}

type boundedWriter struct {
	writer      io.Writer
	remaining   int64
	offset      int64
	progress    func(int64) error
	progressErr error
	writeErr    error
}

var errExpectedSizeExceeded = errors.New("expected file size exceeded")

func (w *boundedWriter) Write(data []byte) (int, error) {
	var resultErr error
	if int64(len(data)) > w.remaining {
		data = data[:w.remaining]
		resultErr = errExpectedSizeExceeded
		w.writeErr = resultErr
	}
	n, writeErr := w.writer.Write(data)
	w.remaining -= int64(n)
	w.offset += int64(n)
	if writeErr != nil {
		w.writeErr = writeErr
		resultErr = writeErr
	}
	if n > 0 {
		if err := w.progress(w.offset); err != nil {
			w.progressErr = err
			if resultErr == nil {
				resultErr = err
			}
		}
	}
	return n, resultErr
}

func matchesDigest(ctx context.Context, filename, expected string) (bool, error) {
	file, err := os.Open(filename)
	if err != nil {
		return false, err
	}
	defer file.Close()
	digest := sha256.New()
	buffer := make([]byte, 1024*1024)
	for {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		n, err := file.Read(buffer)
		if n > 0 {
			if _, writeErr := digest.Write(buffer[:n]); writeErr != nil {
				return false, writeErr
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return false, err
		}
	}
	return hex.EncodeToString(digest.Sum(nil)) == expected, nil
}

type retryableError struct {
	error
}

func (e retryableError) Unwrap() error { return e.error }
func (retryableError) Retryable() bool { return true }

func parseBase(raw string) (*url.URL, error) {
	parsed, err := url.Parse(raw)
	if err != nil {
		return nil, err
	}
	if (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, errors.New("must be an HTTP(S) base URL without credentials, query, or fragment")
	}
	return parsed, nil
}

func resolveURL(base *url.URL, provider, repository, revision, declaredPath string) (*url.URL, error) {
	repo, err := escapeSegments(repository)
	if err != nil {
		return nil, err
	}
	files, err := escapeSegments(declaredPath)
	if err != nil {
		return nil, err
	}
	if revision == "" || strings.ContainsAny(revision, "\\?#") {
		return nil, errors.New("invalid revision")
	}
	resolved := *base
	providerPrefix := ""
	if provider == "modelscope" {
		providerPrefix = "/models"
	} else if provider != "huggingface" {
		return nil, errors.New("invalid provider")
	}
	rawPath := strings.TrimSuffix(base.EscapedPath(), "/") + providerPrefix + "/" + repo + "/resolve/" + url.PathEscape(revision) + "/" + files
	decodedPath, err := url.PathUnescape(rawPath)
	if err != nil {
		return nil, err
	}
	resolved.Path = decodedPath
	resolved.RawPath = rawPath
	return &resolved, nil
}

func escapeSegments(value string) (string, error) {
	if value == "" || strings.TrimSpace(value) != value || strings.ContainsAny(value, "\\?#") {
		return "", errors.New("invalid upstream path")
	}
	segments := strings.Split(value, "/")
	escaped := make([]string, len(segments))
	for i, segment := range segments {
		if segment == "" || segment == "." || segment == ".." {
			return "", errors.New("invalid upstream path segment")
		}
		escaped[i] = url.PathEscape(segment)
	}
	return strings.Join(escaped, "/"), nil
}

var contentRangePattern = regexp.MustCompile(`^bytes ([0-9]+)-([0-9]+)/([0-9]+)$`)

func validateContentRange(value string, offset, expected int64) error {
	matches := contentRangePattern.FindStringSubmatch(value)
	if matches == nil {
		return errors.New("missing Content-Range")
	}
	start, startErr := strconv.ParseInt(matches[1], 10, 64)
	end, endErr := strconv.ParseInt(matches[2], 10, 64)
	total, totalErr := strconv.ParseInt(matches[3], 10, 64)
	if startErr != nil || endErr != nil || totalErr != nil {
		return errors.New("invalid Content-Range number")
	}
	if start != offset || total != expected || end < start || end >= total || end-start+1 > expected-offset {
		return errors.New("unexpected Content-Range")
	}
	return nil
}

func contentRangeTotal(value string) int64 {
	if !strings.HasPrefix(value, "bytes */") {
		return -1
	}
	total, err := strconv.ParseInt(strings.TrimPrefix(value, "bytes */"), 10, 64)
	if err != nil {
		return -1
	}
	return total
}

func removeEmptyPartialRoot(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect partial root: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("partial root is not a directory")
	}
	entries, err := os.ReadDir(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read partial root: %w", err)
	}
	if len(entries) > 0 {
		return nil
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove empty partial root: %w", err)
	}
	return nil
}

func removeEmptyParents(dir, root string) {
	for dir != root && dir != filepath.Dir(dir) {
		if err := os.Remove(dir); err != nil {
			return
		}
		dir = filepath.Dir(dir)
	}
}
