package artifact

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/wang-junjian/omniruntime/internal/wav"
)

// OutputRef identifies one committed worker WAV without importing the worker protocol.
type OutputRef struct {
	InstanceID string
	RequestID  string
	Path       string
	MIMEType   string
	SizeBytes  int64
	SHA256     string
}

// OutputStore owns worker outputs beneath runtime-dir/output.
type OutputStore struct {
	root               string
	afterInstanceCheck func()
}

// NewOutputStore creates an output root. The main service calls Cleanup once at startup.
func NewOutputStore(root string) (*OutputStore, error) {
	if root == "" {
		return nil, errors.New("output root is required")
	}
	absolute, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("resolve output root: %w", err)
	}
	if err := os.MkdirAll(absolute, 0o700); err != nil {
		return nil, fmt.Errorf("create output root: %w", err)
	}
	canonical, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return nil, fmt.Errorf("resolve output root symlinks: %w", err)
	}
	return &OutputStore{root: canonical}, nil
}

// Root returns the canonical output root.
func (s *OutputStore) Root() string {
	return s.root
}

// Cleanup removes stale UUID instance directories and preserves unknown entries.
func (s *OutputStore) Cleanup() error {
	entries, err := os.ReadDir(s.root)
	if err != nil {
		return fmt.Errorf("read output root: %w", err)
	}
	for _, entry := range entries {
		if entry.IsDir() && ValidRequestID(entry.Name()) {
			if err := os.RemoveAll(filepath.Join(s.root, entry.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

// StagedOutput is a temporary output file with a streaming digest.
type StagedOutput struct {
	store    *OutputStore
	instance string
	request  string
	tempPath string
	file     *os.File
	hash     hash.Hash
	size     int64
	done     bool
}

// Stage creates one request directory owned by instanceID and requestID.
func (s *OutputStore) Stage(instanceID, requestID string) (*StagedOutput, error) {
	if !ValidRequestID(instanceID) || !ValidRequestID(requestID) {
		return nil, &Error{Code: "unauthorized_path", Message: "输出实例和请求 ID 必须是内部 UUID"}
	}
	instanceDir := filepath.Join(s.root, instanceID)
	requestDir := filepath.Join(instanceDir, requestID)
	for retry := false; ; retry = true {
		if err := os.Mkdir(instanceDir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, fmt.Errorf("create output instance directory: %w", err)
		}
		info, err := os.Lstat(instanceDir)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return nil, &Error{Code: "unauthorized_path", Message: "输出实例目录不是普通目录"}
		}
		if s.afterInstanceCheck != nil {
			s.afterInstanceCheck()
		}
		if err := os.Mkdir(requestDir, 0o700); err != nil {
			// A concurrent removal can delete the empty instance after its check.
			if retry || !errors.Is(err, os.ErrNotExist) {
				return nil, fmt.Errorf("create output request directory: %w", err)
			}
			continue
		}
		temp, err := os.CreateTemp(requestDir, ".output-*.tmp")
		if err != nil {
			return nil, fmt.Errorf("create output staging file: %w", err)
		}
		if err := temp.Chmod(0o600); err != nil {
			temp.Close()
			os.Remove(temp.Name())
			return nil, err
		}
		return &StagedOutput{
			store: s, instance: instanceID, request: requestID, tempPath: temp.Name(), file: temp, hash: sha256.New(),
		}, nil
	}
}

// Write implements io.Writer and enforces the 25 MiB output limit.
func (s *StagedOutput) Write(p []byte) (int, error) {
	if s.done {
		return 0, errors.New("output staging closed")
	}
	if s.size+int64(len(p)) > wav.MaxBytes {
		return 0, &Error{Code: "artifact_too_large", Message: "输出 WAV 超过 25 MiB 上限"}
	}
	n, err := s.file.Write(p)
	if n > 0 {
		s.hash.Write(p[:n])
		s.size += int64(n)
	}
	return n, err
}

// Commit syncs, closes, and atomically publishes output.wav.
func (s *StagedOutput) Commit() (OutputRef, error) {
	if s.done {
		return OutputRef{}, errors.New("output staging already committed or closed")
	}
	if err := s.file.Sync(); err != nil {
		s.Close()
		return OutputRef{}, err
	}
	if err := s.file.Close(); err != nil {
		s.Close()
		return OutputRef{}, err
	}
	if s.size <= 0 {
		s.Close()
		return OutputRef{}, errors.New("output file is empty")
	}
	if err := os.Rename(s.tempPath, filepath.Join(s.store.root, s.instance, s.request, "output.wav")); err != nil {
		s.Close()
		return OutputRef{}, fmt.Errorf("publish output artifact: %w", err)
	}
	s.done = true
	return OutputRef{
		InstanceID: s.instance,
		RequestID:  s.request,
		Path:       s.instance + "/" + s.request + "/output.wav",
		MIMEType:   "audio/wav",
		SizeBytes:  s.size,
		SHA256:     hex.EncodeToString(s.hash.Sum(nil)),
	}, nil
}

// Close removes an uncommitted temporary file. It is safe to call repeatedly.
func (s *StagedOutput) Close() {
	if s.done {
		return
	}
	s.done = true
	if s.file != nil {
		s.file.Close()
	}
	os.Remove(s.tempPath)
}

// Output is a verified open WAV lease. Close removes its request directory once.
type Output struct {
	File  *os.File
	Ref   OutputRef
	Audio wav.Info
	store *OutputStore
	once  sync.Once
	err   error
}

// Open verifies UUID ownership, path, regular file, size, SHA-256, and streamed PCM16 WAV.
func (s *OutputStore) Open(ref OutputRef) (*Output, error) {
	if !ValidRequestID(ref.InstanceID) || !ValidRequestID(ref.RequestID) ||
		ref.Path != ref.InstanceID+"/"+ref.RequestID+"/output.wav" {
		return nil, &Error{Code: "unauthorized_path", Message: "输出 artifact 不属于指定实例和请求"}
	}
	if ref.MIMEType != "audio/wav" {
		return nil, &Error{Code: "unsupported_audio_format", Message: "输出 artifact 必须是 audio/wav"}
	}
	filename, err := s.resolve(ref.Path)
	if err != nil {
		return nil, err
	}
	file, err := os.Open(filename)
	if err != nil {
		return nil, &Error{Code: "artifact_missing", Message: "输出 artifact 不存在"}
	}
	fail := func(err error) (*Output, error) {
		file.Close()
		return nil, err
	}
	info, err := file.Stat()
	if err != nil {
		return fail(err)
	}
	if !info.Mode().IsRegular() || ref.SizeBytes <= 0 || info.Size() != ref.SizeBytes {
		return fail(&Error{Code: "artifact_missing", Message: "输出 artifact 不是普通文件或大小已变化"})
	}
	if ref.SizeBytes > wav.MaxBytes {
		return fail(&Error{Code: "artifact_too_large", Message: "输出 artifact 超过 25 MiB 上限"})
	}
	if len(ref.SHA256) != 64 || strings.ToLower(ref.SHA256) != ref.SHA256 {
		return fail(&Error{Code: "artifact_checksum_mismatch", Message: "输出 artifact SHA-256 无效"})
	}
	if _, err := hex.DecodeString(ref.SHA256); err != nil {
		return fail(&Error{Code: "artifact_checksum_mismatch", Message: "输出 artifact SHA-256 无效"})
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return fail(err)
	}
	if hex.EncodeToString(hash.Sum(nil)) != ref.SHA256 {
		return fail(&Error{Code: "artifact_checksum_mismatch", Message: "输出 artifact SHA-256 不匹配"})
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return fail(err)
	}
	audio, err := wav.InspectPCM16(file)
	if err != nil {
		return fail(&Error{Code: "unsupported_audio_format", Message: "输出不是完整的单声道 PCM16 WAV: " + err.Error()})
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return fail(err)
	}
	return &Output{File: file, Ref: ref, Audio: audio, store: s}, nil
}

// Close closes the descriptor and deletes only this request's output directory.
func (o *Output) Close() error {
	o.once.Do(func() {
		if o.File != nil {
			o.err = o.File.Close()
		}
		if err := o.store.RemoveRequest(o.Ref.InstanceID, o.Ref.RequestID); o.err == nil {
			o.err = err
		}
	})
	return o.err
}

// RemoveRequest idempotently deletes one UUID request directory without following symlinked parents.
func (s *OutputStore) RemoveRequest(instanceID, requestID string) error {
	if !ValidRequestID(instanceID) || !ValidRequestID(requestID) {
		return &Error{Code: "unauthorized_path", Message: "输出实例和请求 ID 必须是内部 UUID"}
	}
	instanceDir := filepath.Join(s.root, instanceID)
	info, err := os.Lstat(instanceDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return &Error{Code: "unauthorized_path", Message: "输出实例目录不是普通目录"}
	}
	requestDir := filepath.Join(instanceDir, requestID)
	info, err = os.Lstat(requestDir)
	if err == nil {
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return &Error{Code: "unauthorized_path", Message: "输出请求目录不是普通目录"}
		}
		if err := os.RemoveAll(requestDir); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Remove(instanceDir); err == nil || errors.Is(err, os.ErrNotExist) {
		return nil
	} else if entries, readErr := os.ReadDir(instanceDir); readErr == nil && len(entries) > 0 {
		return nil
	} else {
		return err
	}
}

func (s *OutputStore) resolve(rel string) (string, error) {
	resolved, err := filepath.EvalSymlinks(filepath.Join(s.root, rel))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", &Error{Code: "artifact_missing", Message: "输出 artifact 不存在"}
		}
		return "", err
	}
	relative, err := filepath.Rel(s.root, resolved)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return "", &Error{Code: "unauthorized_path", Message: "输出 artifact 符号链接越过授权根目录"}
	}
	return resolved, nil
}
