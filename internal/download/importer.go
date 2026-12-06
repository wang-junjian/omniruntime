package download

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/wang-junjian/omniruntime/internal/manifest"
	"github.com/wang-junjian/omniruntime/internal/task"
)

const repositoryMetadataLimit = 16 * 1024 * 1024

var (
	repositorySegmentPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	remoteSHA256Pattern      = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)
	modelIDSafePattern       = regexp.MustCompile(`[^a-z0-9._-]+`)
)

type repositoryAddress struct {
	provider   string
	repository string
	revision   string
	file       string
}

type remoteFile struct {
	Path   string
	Size   int64
	SHA256 string
}

type repositoryMetadata struct {
	provider      string
	repository    string
	name          string
	revision      string
	license       string
	pipeline      string
	tags          []string
	languages     []string
	contextLength int
	files         []remoteFile
}

// Import reads public repository metadata and builds a verified GGUF, ONNX, or MLX manifest.
func (d *Downloader) Import(ctx context.Context, rawURL string) (manifest.Manifest, error) {
	address, err := d.parseRepositoryAddress(rawURL)
	if err != nil {
		return manifest.Manifest{}, err
	}
	var metadata repositoryMetadata
	switch address.provider {
	case "huggingface":
		metadata, err = d.fetchHuggingFace(ctx, address)
	case "modelscope":
		metadata, err = d.fetchModelScope(ctx, address)
	default:
		err = unsupportedRepository("仅支持 Hugging Face 和 ModelScope 模型地址")
	}
	if err != nil {
		return manifest.Manifest{}, err
	}
	if err := d.ensureImportFileHashes(ctx, &metadata); err != nil {
		return manifest.Manifest{}, err
	}
	item, err := buildImportedManifest(metadata, address.file)
	if err != nil {
		return manifest.Manifest{}, err
	}
	if err := manifest.Validate(item); err != nil {
		return manifest.Manifest{}, unsupportedRepository("自动生成的模型配置无效：" + err.Error())
	}
	return item, nil
}

func (d *Downloader) parseRepositoryAddress(raw string) (repositoryAddress, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Scheme == "" || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return repositoryAddress{}, &task.Error{Code: "invalid_request", Message: "请输入完整的 Hugging Face 或 ModelScope 模型地址，不要附带查询参数"}
	}
	provider := ""
	providers := []string{"huggingface", "modelscope"}
	if strings.HasPrefix(parsed.Path, "/models/") {
		providers = []string{"modelscope", "huggingface"}
	}
	for _, name := range providers {
		base := d.bases[name]
		if base != nil && parsed.Scheme == base.Scheme && sameRepositoryHost(parsed, base) {
			provider = name
			break
		}
	}
	if provider == "" {
		return repositoryAddress{}, unsupportedRepository("地址不受支持，请使用 huggingface.co 或 modelscope.cn 的公开模型页面地址")
	}
	parts := strings.Split(strings.Trim(parsed.Path, "/"), "/")
	if provider == "modelscope" && len(parts) > 0 && parts[0] == "models" {
		parts = parts[1:]
	}
	if len(parts) < 2 || !repositorySegmentPattern.MatchString(parts[0]) || !repositorySegmentPattern.MatchString(parts[1]) || parts[0] == "." || parts[0] == ".." || parts[1] == "." || parts[1] == ".." {
		return repositoryAddress{}, &task.Error{Code: "invalid_request", Message: "模型地址应包含组织和仓库名称，例如 https://huggingface.co/org/model"}
	}
	address := repositoryAddress{provider: provider, repository: parts[0] + "/" + parts[1]}
	if provider == "huggingface" {
		address.revision = "main"
	} else {
		address.revision = "master"
	}
	rest := parts[2:]
	if len(rest) == 0 || len(rest) == 1 && rest[0] == "files" {
		return address, nil
	}
	if len(rest) >= 2 && (rest[0] == "tree" || rest[0] == "blob" || rest[0] == "resolve") {
		if rest[1] == "" || strings.ContainsAny(rest[1], `/\\?#`) {
			return repositoryAddress{}, &task.Error{Code: "invalid_request", Message: "模型地址中的 revision 无效"}
		}
		address.revision = rest[1]
		if rest[0] != "tree" && len(rest) > 2 {
			address.file = strings.Join(rest[2:], "/")
		}
		return address, nil
	}
	return repositoryAddress{}, &task.Error{Code: "invalid_request", Message: "无法识别该模型页面地址，请使用仓库首页或支持的模型文件地址"}
}

func sameRepositoryHost(input, base *url.URL) bool {
	left := strings.TrimPrefix(strings.ToLower(input.Hostname()), "www.")
	right := strings.TrimPrefix(strings.ToLower(base.Hostname()), "www.")
	return left == right && input.Port() == base.Port()
}

type huggingFaceMetadata struct {
	ID       string   `json:"id"`
	SHA      string   `json:"sha"`
	Private  bool     `json:"private"`
	Gated    bool     `json:"gated"`
	Pipeline string   `json:"pipeline_tag"`
	Tags     []string `json:"tags"`
	CardData struct {
		License string `json:"license"`
	} `json:"cardData"`
	GGUF struct {
		ContextLength int `json:"context_length"`
	} `json:"gguf"`
	Siblings []struct {
		Name string `json:"rfilename"`
		Size int64  `json:"size"`
		LFS  *struct {
			SHA256 string `json:"sha256"`
			Size   int64  `json:"size"`
		} `json:"lfs"`
	} `json:"siblings"`
}

func (d *Downloader) fetchHuggingFace(ctx context.Context, address repositoryAddress) (repositoryMetadata, error) {
	segments := []string{"api", "models", strings.Split(address.repository, "/")[0], strings.Split(address.repository, "/")[1]}
	if address.revision != "main" {
		segments = append(segments, "revision", address.revision)
	}
	endpoint := d.bases[address.provider].JoinPath(segments...)
	query := endpoint.Query()
	query.Set("blobs", "true")
	endpoint.RawQuery = query.Encode()
	var response huggingFaceMetadata
	if err := d.fetchRepositoryJSON(ctx, endpoint, &response); err != nil {
		return repositoryMetadata{}, err
	}
	if response.Private || response.Gated {
		return repositoryMetadata{}, unsupportedRepository("私有或需要授权的仓库暂不支持自动导入")
	}
	metadata := repositoryMetadata{
		provider: address.provider, repository: address.repository, name: path.Base(address.repository), revision: response.SHA,
		license: response.CardData.License, pipeline: response.Pipeline, tags: response.Tags, contextLength: response.GGUF.ContextLength,
	}
	if metadata.revision == "" {
		metadata.revision = address.revision
	}
	for _, file := range response.Siblings {
		item := remoteFile{Path: file.Name, Size: file.Size}
		if file.LFS != nil {
			item.Size = file.LFS.Size
			item.SHA256 = file.LFS.SHA256
		}
		metadata.files = append(metadata.files, item)
	}
	for _, tag := range response.Tags {
		if strings.HasPrefix(tag, "language:") && len(tag) > len("language:") {
			metadata.languages = append(metadata.languages, strings.TrimPrefix(tag, "language:"))
		}
		if metadata.license == "" && strings.HasPrefix(tag, "license:") {
			metadata.license = strings.TrimPrefix(tag, "license:")
		}
	}
	return metadata, nil
}

type modelScopeFilesResponse struct {
	Code    int    `json:"Code"`
	Success bool   `json:"Success"`
	Message string `json:"Message"`
	Data    struct {
		Files []struct {
			Path   string `json:"Path"`
			Size   int64  `json:"Size"`
			SHA256 string `json:"Sha256"`
			Type   string `json:"Type"`
		} `json:"Files"`
	} `json:"Data"`
}

type modelScopeInfoResponse struct {
	Code    int    `json:"Code"`
	Success bool   `json:"Success"`
	Message string `json:"Message"`
	Data    struct {
		Name     string   `json:"Name"`
		License  string   `json:"License"`
		Tags     []string `json:"Tags"`
		Language []string `json:"Language"`
	} `json:"Data"`
}

func (d *Downloader) fetchModelScope(ctx context.Context, address repositoryAddress) (repositoryMetadata, error) {
	parts := strings.Split(address.repository, "/")
	filesEndpoint := d.bases[address.provider].JoinPath("api", "v1", "models", parts[0], parts[1], "repo", "files")
	query := filesEndpoint.Query()
	query.Set("Revision", address.revision)
	query.Set("Recursive", "true")
	filesEndpoint.RawQuery = query.Encode()
	var filesResponse modelScopeFilesResponse
	if err := d.fetchRepositoryJSON(ctx, filesEndpoint, &filesResponse); err != nil {
		return repositoryMetadata{}, err
	}
	if !filesResponse.Success || filesResponse.Code != http.StatusOK {
		return repositoryMetadata{}, unsupportedRepository("ModelScope 无法读取该仓库：" + filesResponse.Message)
	}
	infoEndpoint := d.bases[address.provider].JoinPath("api", "v1", "models", parts[0], parts[1])
	var infoResponse modelScopeInfoResponse
	if err := d.fetchRepositoryJSON(ctx, infoEndpoint, &infoResponse); err != nil {
		return repositoryMetadata{}, err
	}
	if !infoResponse.Success || infoResponse.Code != http.StatusOK {
		return repositoryMetadata{}, unsupportedRepository("ModelScope 无法读取模型信息：" + infoResponse.Message)
	}
	metadata := repositoryMetadata{
		provider: address.provider, repository: address.repository, name: infoResponse.Data.Name, revision: address.revision,
		license: infoResponse.Data.License, tags: infoResponse.Data.Tags, languages: infoResponse.Data.Language,
	}
	if metadata.name == "" {
		metadata.name = parts[1]
	}
	for _, file := range filesResponse.Data.Files {
		if file.Type == "blob" {
			metadata.files = append(metadata.files, remoteFile{Path: file.Path, Size: file.Size, SHA256: file.SHA256})
		}
	}
	return metadata, nil
}

func (d *Downloader) fetchRepositoryJSON(ctx context.Context, endpoint *url.URL, target any) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
	if err != nil {
		return fmt.Errorf("create repository metadata request: %w", err)
	}
	request.Header.Set("User-Agent", d.userAgent)
	request.Header.Set("Accept", "application/json")
	response, err := d.client.Do(request)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return &task.Error{Code: "upstream_error", Message: "连接模型仓库失败，请检查网络后重试"}
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusNotFound {
		return &task.Error{Code: "repository_not_found", Message: "模型仓库不存在，或当前账号无权访问"}
	}
	if response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden {
		return unsupportedRepository("私有或需要授权的仓库暂不支持自动导入")
	}
	if response.StatusCode != http.StatusOK {
		return &task.Error{Code: "upstream_error", Message: fmt.Sprintf("读取模型仓库失败，HTTP %d", response.StatusCode)}
	}
	decoder := json.NewDecoder(io.LimitReader(response.Body, repositoryMetadataLimit))
	if err := decoder.Decode(target); err != nil {
		return &task.Error{Code: "upstream_error", Message: "模型仓库返回了无法识别的元数据"}
	}
	return nil
}

func buildGGUFImportedManifest(metadata repositoryMetadata, requestedFile string) (manifest.Manifest, error) {
	var models, projectors []remoteFile
	for _, file := range metadata.files {
		if !strings.EqualFold(path.Ext(file.Path), ".gguf") {
			continue
		}
		if strings.Contains(strings.ToLower(path.Base(file.Path)), "mmproj") {
			projectors = append(projectors, file)
		} else if !strings.Contains(strings.ToLower(path.Base(file.Path)), "dspark") {
			models = append(models, file)
		}
	}
	if len(models) == 0 {
		return manifest.Manifest{}, unsupportedRepository("暂不支持该仓库：未发现可导入的 GGUF 语言模型文件")
	}
	sort.Slice(models, func(i, j int) bool { return models[i].Path < models[j].Path })
	sort.Slice(projectors, func(i, j int) bool { return projectors[i].Path < projectors[j].Path })
	selected := models[0]
	if requestedFile != "" {
		index := slices.IndexFunc(models, func(file remoteFile) bool { return file.Path == requestedFile })
		if index < 0 {
			return manifest.Manifest{}, unsupportedRepository("指定文件不是可导入的 GGUF 语言模型，或该文件不在此 revision 中")
		}
		selected = models[index]
	} else {
		selected = selectModelFile(models)
	}
	multimodal := len(projectors) > 0 || metadata.pipeline == "image-text-to-text" || hasMetadataTag(metadata.tags, "image-text-to-text", "multimodal")
	if multimodal && len(projectors) == 0 {
		return manifest.Manifest{}, unsupportedRepository("该仓库声明支持图像输入，但缺少 llama.cpp 所需的 mmproj GGUF 文件")
	}
	files := []remoteFile{selected}
	if multimodal {
		files = append(files, selectProjectorFile(projectors, quantization(selected.Path)))
	}
	item := manifest.Manifest{
		ID: importedModelID(metadata.name, selected.Path), Name: importedModelName(metadata.name, selected.Path, multimodal),
		Capability: manifest.CapabilityLLM, Runtime: manifest.RuntimeGGUF, Implementation: "llama.cpp", Layout: manifest.LayoutGGUFSingleFile,
		Source: manifest.Source{Revision: metadata.revision}, Files: make([]string, 0, len(files)), FileIntegrity: make(map[string]manifest.FileIntegrity, len(files)),
		Capabilities:         manifest.Capabilities{Streaming: true, Languages: uniqueNonempty(metadata.languages), VoiceClone: false},
		Defaults:             map[string]json.RawMessage{"num_threads": json.RawMessage(`4`), "context_size": json.RawMessage(`8192`), "provider": json.RawMessage(`"cpu"`)},
		RuntimeOptionsSchema: map[string]manifest.RuntimeOptionSchema{}, License: displayLicense(metadata.license),
	}
	if item.Source.Revision == "" {
		return manifest.Manifest{}, unsupportedRepository("仓库没有返回可固定的 revision")
	}
	if metadata.provider == "huggingface" {
		item.Source.HuggingFace = metadata.repository
	} else {
		item.Source.ModelScope = metadata.repository
	}
	if multimodal {
		item.Layout = manifest.LayoutGGUFMultimodal
		item.Capabilities.InputModalities = []string{manifest.InputText, manifest.InputImage}
	}
	if metadata.contextLength > 0 && metadata.contextLength < 8192 {
		item.Defaults["context_size"] = json.RawMessage(fmt.Sprintf("%d", metadata.contextLength))
	}
	var totalBytes int64
	for _, file := range files {
		if file.Size <= 0 || !remoteSHA256Pattern.MatchString(file.SHA256) {
			return manifest.Manifest{}, unsupportedRepository(fmt.Sprintf("文件 %s 缺少准确的字节数或 SHA-256，无法安全自动导入", file.Path))
		}
		item.Files = append(item.Files, file.Path)
		item.FileIntegrity[file.Path] = manifest.FileIntegrity{SizeBytes: file.Size, SHA256: strings.ToLower(file.SHA256)}
		totalBytes += file.Size
	}
	item.Resources.DiskMB = (totalBytes + 1024*1024 - 1) / (1024 * 1024)
	return item, nil
}

func selectModelFile(files []remoteFile) remoteFile {
	preferred := []string{"q4_k_m", "q4_0", "q4_k_s", "q5_k_m", "q5_0", "q4_1", "iq4_xs", "q6_k", "q8_0", "bf16", "f16"}
	for _, quant := range preferred {
		for _, file := range files {
			if quantization(file.Path) == quant && !strings.Contains(strings.ToLower(file.Path), "thinking") {
				return file
			}
		}
	}
	return files[0]
}

func selectProjectorFile(files []remoteFile, modelQuant string) remoteFile {
	preferred := append([]string{modelQuant, "q8_0", "f16", "bf16"}, "q4_k_m", "q4_0")
	for _, quant := range preferred {
		for _, file := range files {
			if quantization(file.Path) == quant {
				return file
			}
		}
	}
	return files[0]
}

func quantization(filename string) string {
	normalized := strings.ToLower(strings.NewReplacer("-", "_", ".", "_").Replace(path.Base(filename)))
	known := []string{"iq4_xs", "iq3_xxs", "iq3_xs", "iq3_m", "iq4_nl", "q4_k_m", "q4_k_s", "q5_k_m", "q5_k_s", "q4_0", "q4_1", "q5_0", "q5_1", "q6_k", "q8_0", "bf16", "f16", "f32"}
	for _, quant := range known {
		if strings.Contains(normalized, "_"+quant+"_") || strings.HasSuffix(normalized, "_"+quant+"_gguf") {
			return quant
		}
	}
	return ""
}

func importedModelID(repositoryName, filename string) string {
	base := strings.ToLower(repositoryName)
	base = strings.TrimSuffix(base, "-gguf")
	base = strings.ReplaceAll(base, "_", "-")
	base = modelIDSafePattern.ReplaceAllString(base, "-")
	base = strings.Trim(base, "-.")
	quant := quantization(filename)
	if quant != "" {
		base += "-" + quant
	}
	if base == "" {
		base = "imported-model"
	}
	return base + "-gguf"
}

func importedModelName(repositoryName, filename string, multimodal bool) string {
	name := repositoryName
	if quant := quantization(filename); quant != "" {
		name += " " + strings.ToUpper(quant)
	}
	name += " GGUF"
	if multimodal {
		name += "（图像 + 文本）"
	}
	return name
}

func displayLicense(license string) string {
	switch strings.ToLower(strings.TrimSpace(license)) {
	case "apache-2.0":
		return "Apache-2.0"
	case "mit":
		return "MIT"
	case "":
		return "未声明"
	default:
		return strings.TrimSpace(license)
	}
}

func hasMetadataTag(tags []string, expected ...string) bool {
	for _, tag := range tags {
		if slices.Contains(expected, strings.ToLower(tag)) {
			return true
		}
	}
	return false
}

func uniqueNonempty(values []string) []string {
	result := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value != "" && !slices.Contains(result, value) {
			result = append(result, value)
		}
	}
	return result
}

func unsupportedRepository(message string) error {
	return &task.Error{Code: "capability_unsupported", Message: message}
}
