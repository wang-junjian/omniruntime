package worker

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/wang-junjian/omniruntime/internal/artifact"
	"github.com/wang-junjian/omniruntime/internal/manifest"
)

// ResolveArtifact opens and verifies the one input WAV owned by requestID.
func ResolveArtifact(root, requestID string, ref ArtifactRef) (*os.File, error) {
	if ref.Root != ArtifactInput || ref.MIMEType != "audio/wav" || !artifact.ValidRequestID(requestID) || ref.Path != requestID+"/input.wav" {
		return nil, &Error{Code: "unauthorized_path", Message: "输入 artifact 不属于指定请求"}
	}
	filename, err := resolveRegularPath(root, ref.Path)
	if err != nil {
		return nil, err
	}
	file, err := os.Open(filename)
	if err != nil {
		return nil, &Error{Code: "artifact_missing", Message: "输入 artifact 不存在"}
	}
	if err := verifyFile(file, ref.SizeBytes, ref.SHA256); err != nil {
		file.Close()
		return nil, err
	}
	return file, nil
}

// ResolveModelFile verifies one declared model file before native code opens it.
func ResolveModelFile(root, modelID, name string, integrity manifest.FileIntegrity) (string, error) {
	if modelID == "" || modelID == "." || modelID == ".." || filepath.Base(modelID) != modelID || strings.Contains(modelID, `/`) || strings.Contains(modelID, `\`) {
		return "", &Error{Code: "unauthorized_path", Message: "模型 ID 无效"}
	}
	filename, err := resolveRegularPath(root, modelID+"/"+name)
	if err != nil {
		return "", err
	}
	file, err := os.Open(filename)
	if err != nil {
		return "", &Error{Code: "artifact_missing", Message: "模型文件不存在"}
	}
	defer file.Close()
	if err := verifyFile(file, integrity.SizeBytes, integrity.SHA256); err != nil {
		return "", err
	}
	return filename, nil
}

func resolveRegularPath(root, name string) (string, error) {
	if root == "" || name == "" || strings.ContainsRune(name, '\x00') || strings.Contains(name, `\`) || filepath.IsAbs(name) {
		return "", &Error{Code: "unauthorized_path", Message: "artifact 路径无效"}
	}
	clean := filepath.Clean(name)
	if clean != name || clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", &Error{Code: "unauthorized_path", Message: "artifact 路径越过授权根目录"}
	}
	canonicalRoot, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	canonicalRoot, err = filepath.EvalSymlinks(canonicalRoot)
	if err != nil {
		return "", &Error{Code: "artifact_missing", Message: "artifact 根目录不存在"}
	}
	resolved, err := filepath.EvalSymlinks(filepath.Join(canonicalRoot, clean))
	if err != nil {
		return "", &Error{Code: "artifact_missing", Message: "artifact 不存在"}
	}
	relative, err := filepath.Rel(canonicalRoot, resolved)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return "", &Error{Code: "unauthorized_path", Message: "artifact 符号链接越过授权根目录"}
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", &Error{Code: "artifact_missing", Message: "artifact 不存在"}
	}
	if !info.Mode().IsRegular() {
		return "", &Error{Code: "artifact_missing", Message: "artifact 不是普通文件"}
	}
	return resolved, nil
}

func verifyFile(file *os.File, size int64, expectedSHA256 string) error {
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return &Error{Code: "artifact_missing", Message: "artifact 不是普通文件"}
	}
	if size <= 0 || info.Size() != size {
		return &Error{Code: "artifact_missing", Message: "artifact 大小不匹配"}
	}
	if len(expectedSHA256) != 64 || strings.ToLower(expectedSHA256) != expectedSHA256 {
		return &Error{Code: "artifact_checksum_mismatch", Message: "artifact SHA-256 无效"}
	}
	if _, err := hex.DecodeString(expectedSHA256); err != nil {
		return &Error{Code: "artifact_checksum_mismatch", Message: "artifact SHA-256 无效"}
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return err
	}
	if hex.EncodeToString(hash.Sum(nil)) != expectedSHA256 {
		return &Error{Code: "artifact_checksum_mismatch", Message: "artifact SHA-256 不匹配"}
	}
	_, err = file.Seek(0, io.SeekStart)
	return err
}
