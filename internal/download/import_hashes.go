package download

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"

	"github.com/wang-junjian/omniruntime/internal/task"
)

const importAuxiliaryFileLimit = 16 * 1024 * 1024

var importAuxiliaryFileNames = map[string]struct{}{
	"tokens.txt": {}, "config.json": {}, "special_tokens_map.json": {}, "tokenizer.json": {}, "tokenizer_config.json": {},
}

// ensureImportFileHashes computes hashes for small non-LFS auxiliary files.
// Hugging Face exposes SHA-256 for LFS weights, but not for ordinary Git blobs.
func (d *Downloader) ensureImportFileHashes(ctx context.Context, metadata *repositoryMetadata) error {
	if !metadataMentions(*metadata, "sensevoice") && !metadataMentions(*metadata, "kokoro") && !metadataMentions(*metadata, "voxcpm2") {
		return nil
	}
	if !hasRemoteExtension(metadata.files, ".onnx") && !hasRemoteExtension(metadata.files, ".safetensors") {
		return nil
	}
	for index := range metadata.files {
		file := &metadata.files[index]
		if file.SHA256 != "" || file.Size <= 0 {
			continue
		}
		if _, needed := importAuxiliaryFileNames[file.Path]; !needed {
			continue
		}
		if file.Size > importAuxiliaryFileLimit {
			return unsupportedRepository(fmt.Sprintf("文件 %s 缺少 SHA-256，且超过自动计算校验值所需的 16 MiB 上限", file.Path))
		}
		digest, err := d.hashImportFile(ctx, *metadata, *file)
		if err != nil {
			return err
		}
		file.SHA256 = digest
	}
	return nil
}

func (d *Downloader) hashImportFile(ctx context.Context, metadata repositoryMetadata, file remoteFile) (string, error) {
	endpoint, err := resolveURL(d.bases[metadata.provider], metadata.provider, metadata.repository, metadata.revision, file.Path)
	if err != nil {
		return "", &task.Error{Code: "invalid_request", Message: "模型辅助文件地址无效"}
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return "", fmt.Errorf("create auxiliary file request: %w", err)
	}
	request.Header.Set("User-Agent", d.userAgent)
	request.Header.Set("Accept", "application/octet-stream")
	response, err := d.client.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", &task.Error{Code: "upstream_error", Message: "下载辅助文件计算 SHA-256 失败：" + file.Path}
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden {
		return "", unsupportedRepository("读取辅助文件需要授权，暂不支持自动导入")
	}
	if response.StatusCode != http.StatusOK {
		return "", &task.Error{Code: "upstream_error", Message: fmt.Sprintf("读取辅助文件 %s 失败，HTTP %d", file.Path, response.StatusCode)}
	}
	if response.ContentLength >= 0 && response.ContentLength != file.Size {
		return "", &task.Error{Code: "upstream_error", Message: "辅助文件字节数与仓库元数据不一致：" + file.Path}
	}
	hasher := sha256.New()
	written, err := io.Copy(hasher, io.LimitReader(response.Body, file.Size+1))
	if err != nil {
		return "", &task.Error{Code: "upstream_error", Message: "读取辅助文件计算 SHA-256 失败：" + file.Path}
	}
	if written != file.Size {
		return "", &task.Error{Code: "upstream_error", Message: "辅助文件实际字节数与仓库元数据不一致：" + file.Path}
	}
	return hex.EncodeToString(hasher.Sum(nil)), nil
}
