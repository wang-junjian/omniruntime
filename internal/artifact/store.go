// Package artifact owns streaming input files and their lifecycle.
package artifact

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const maxAudioBytes = 25 * 1024 * 1024

// Store owns the input root directory and per-request artifacts.
type Store struct {
	root string
}

// NewStore creates the artifact root and removes stale UUID request directories.
func NewStore(root string) (*Store, error) {
	if root == "" {
		return nil, errors.New("artifact root is required")
	}
	absolute, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("resolve artifact root: %w", err)
	}
	if err := os.MkdirAll(absolute, 0o700); err != nil {
		return nil, fmt.Errorf("create artifact root: %w", err)
	}
	canonical, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return nil, fmt.Errorf("resolve artifact root symlinks: %w", err)
	}
	s := &Store{root: canonical}
	if err := s.Cleanup(); err != nil {
		return nil, err
	}
	return s, nil
}

// Root returns the absolute artifact root path.
func (s *Store) Root() string {
	return s.root
}

// StagedInput is an unfinished upload invisible until Commit succeeds.
type StagedInput struct {
	store     *Store
	requestID string
	tempPath  string
	file      *os.File
	hash      hash.Hash
	size      int64
	done      bool
}

// Stage begins streaming one request input into a temporary file.
func (s *Store) Stage(requestID string) (*StagedInput, error) {
	if !ValidRequestID(requestID) {
		return nil, &Error{Code: "unauthorized_path", Message: "请求 ID 必须是内部 UUID"}
	}
	dir := filepath.Join(s.root, requestID)
	if err := os.Mkdir(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create request directory: %w", err)
	}
	temp, err := os.CreateTemp(dir, ".input-*.tmp")
	if err != nil {
		return nil, fmt.Errorf("create staging file: %w", err)
	}
	if err := temp.Chmod(0o600); err != nil {
		temp.Close()
		os.Remove(temp.Name())
		return nil, err
	}
	return &StagedInput{
		store:     s,
		requestID: requestID,
		tempPath:  temp.Name(),
		file:      temp,
		hash:      sha256.New(),
	}, nil
}

// Commit finishes the file, verifies limits, and atomically publishes input.wav.
func (s *StagedInput) Commit() (Ref, error) {
	if s.done {
		return Ref{}, errors.New("staging already committed or closed")
	}
	if err := s.file.Sync(); err != nil {
		s.Close()
		return Ref{}, err
	}
	if err := s.file.Close(); err != nil {
		s.Close()
		return Ref{}, err
	}
	if s.size <= 0 {
		s.Close()
		return Ref{}, errors.New("audio file is empty")
	}
	finalPath := filepath.Join(s.store.root, s.requestID, "input.wav")
	if err := os.Rename(s.tempPath, finalPath); err != nil {
		s.Close()
		return Ref{}, fmt.Errorf("publish input artifact: %w", err)
	}
	s.done = true
	return Ref{
		RequestID: s.requestID,
		Path:      s.requestID + "/input.wav",
		SizeBytes: s.size,
		SHA256:    hex.EncodeToString(s.hash.Sum(nil)),
	}, nil
}

// Close removes the temporary file if Commit was not called.
func (s *StagedInput) Close() {
	if s.done {
		return
	}
	s.done = true
	if s.file != nil {
		s.file.Close()
	}
	os.Remove(s.tempPath)
}

// Write implements io.Writer and enforces the audio size limit.
func (s *StagedInput) Write(p []byte) (int, error) {
	if s.done {
		return 0, errors.New("staging closed")
	}
	if s.size+int64(len(p)) > maxAudioBytes {
		return 0, &Error{Code: "artifact_too_large", Message: "音频文件超过 25 MiB 上限"}
	}
	n, err := s.file.Write(p)
	if n > 0 {
		s.hash.Write(p[:n])
		s.size += int64(n)
	}
	return n, err
}

// Ref is a committed input artifact reference.
type Ref struct {
	RequestID string
	Path      string
	SizeBytes int64
	SHA256    string
}

// Open verifies identity, size, and SHA-256 before returning a file positioned at byte zero.
func (s *Store) Open(ref Ref) (*os.File, error) {
	if !ValidRequestID(ref.RequestID) || ref.Path != ref.RequestID+"/input.wav" {
		return nil, &Error{Code: "unauthorized_path", Message: "输入 artifact 不属于指定请求"}
	}
	filename, err := s.resolve(ref.Path)
	if err != nil {
		return nil, err
	}
	file, err := os.Open(filename)
	if err != nil {
		return nil, &Error{Code: "artifact_missing", Message: "输入 artifact 不存在"}
	}
	if err := verifyOpenFile(file, ref.SizeBytes, ref.SHA256); err != nil {
		file.Close()
		return nil, err
	}
	return file, nil
}

// RemoveRequest deletes one UUID request directory after the worker no longer reads it.
func (s *Store) RemoveRequest(requestID string) error {
	if !ValidRequestID(requestID) {
		return &Error{Code: "unauthorized_path", Message: "请求 ID 必须是内部 UUID"}
	}
	return os.RemoveAll(filepath.Join(s.root, requestID))
}

// Cleanup removes stale UUID request directories and preserves unknown entries.
func (s *Store) Cleanup() error {
	entries, err := os.ReadDir(s.root)
	if err != nil {
		return fmt.Errorf("read artifact root: %w", err)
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

func (s *Store) resolve(rel string) (string, error) {
	if rel == "" || strings.ContainsRune(rel, '\x00') || strings.Contains(rel, `\`) || filepath.IsAbs(rel) {
		return "", &Error{Code: "unauthorized_path", Message: "artifact 路径无效"}
	}
	clean := filepath.Clean(rel)
	if clean != rel || clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", &Error{Code: "unauthorized_path", Message: "artifact 路径越过授权根目录"}
	}
	resolved, err := filepath.EvalSymlinks(filepath.Join(s.root, clean))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", &Error{Code: "artifact_missing", Message: "输入 artifact 不存在"}
		}
		return "", err
	}
	relative, err := filepath.Rel(s.root, resolved)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return "", &Error{Code: "unauthorized_path", Message: "artifact 符号链接越过授权根目录"}
	}
	return resolved, nil
}

func verifyOpenFile(file *os.File, size int64, expectedSHA256 string) error {
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return &Error{Code: "artifact_missing", Message: "输入 artifact 不是普通文件"}
	}
	if size <= 0 || info.Size() != size {
		return &Error{Code: "artifact_missing", Message: "输入 artifact 大小已变化"}
	}
	if len(expectedSHA256) != 64 {
		return &Error{Code: "artifact_checksum_mismatch", Message: "输入 artifact 缺少 SHA-256"}
	}
	if _, err := hex.DecodeString(expectedSHA256); err != nil || strings.ToLower(expectedSHA256) != expectedSHA256 {
		return &Error{Code: "artifact_checksum_mismatch", Message: "输入 artifact SHA-256 无效"}
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return err
	}
	if hex.EncodeToString(hash.Sum(nil)) != expectedSHA256 {
		return &Error{Code: "artifact_checksum_mismatch", Message: "输入 artifact SHA-256 不匹配"}
	}
	_, err = file.Seek(0, io.SeekStart)
	return err
}

// ValidRequestID reports whether value is a canonical 128-bit UUID.
func ValidRequestID(value string) bool {
	if len(value) != 36 || value[8] != '-' || value[13] != '-' || value[18] != '-' || value[23] != '-' {
		return false
	}
	for index, character := range value {
		if index == 8 || index == 13 || index == 18 || index == 23 {
			continue
		}
		if !strings.ContainsRune("0123456789abcdef", character) {
			return false
		}
	}
	return true
}

// Error is an artifact boundary error with a stable code.
type Error struct {
	Code    string
	Message string
}

func (e *Error) Error() string {
	return e.Message
}

// NewRequestID returns a random version 4 request identifier.
func NewRequestID() (string, error) {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", err
	}
	value[6] = (value[6] & 0x0f) | 0x40
	value[8] = (value[8] & 0x3f) | 0x80
	encoded := hex.EncodeToString(value[:])
	return encoded[0:8] + "-" + encoded[8:12] + "-" + encoded[12:16] + "-" + encoded[16:20] + "-" + encoded[20:32], nil
}
