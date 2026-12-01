# 任务 001：阶段 0 契约与阶段 1 基础骨架

## 范围

本任务交付以下能力。

- 严格 manifest 解析、校验和按 ID 索引的不可变注册表。
- `GET /healthz`、`GET /readyz`、`GET /api/models` 和 `GET /api/models/{id}`。
- 基于实际普通文件大小和 SHA-256 的 `not_downloaded` 和 `downloaded` 状态。
- 每个声明文件的 `present`、`verified` 和 `size_bytes`。
- SenseVoice Small ONNX 的固定 revision 真实 manifest 和文件完整性元数据。
- 语言无关 worker 协议 v1 和当前、后续 API 契约。
- Next.js “我的模型”清单，展示真实 API 数据。
- Go 和 Next.js 的构建、测试与真实 HTTP 验收脚本。

## 架构契约

1. Go 拥有模型状态。Next.js 只显示 API 返回值。
2. manifest 在启动时解析。坏 JSON、未知字段、缺少必填项、非法枚举、重复 ID 和不安全路径都会阻止启动。
3. `name`、`implementation`、`layout` 和 `license` 去除空白后非空。`source` 至少声明一个非空上游仓库和固定 `revision`。
4. `files` 声明安全相对路径。`file_integrity` 的键集合必须与 `files` 完全一致，每项包含大于零的 `size_bytes` 和 64 位小写 SHA-256。
5. `defaults` 和 `runtime_options_schema` 必须存在，可以是空对象。`resources.disk_mb` 必须大于零，`ram_mb` 可省略。
6. runtime 只接受 `onnx`、`gguf` 和 `mlx`。capability 使用 `internal/manifest` 和 OpenAPI 中的同一组枚举。
7. 注册表按 ID 排序。返回的 manifest 不允许被调用方修改，`file_integrity` 也必须深拷贝。
8. `model-dir/<id>/` 下全部声明文件都是普通文件，且实际大小与 SHA-256 均匹配时，状态才是 `downloaded`。
9. 文件部分存在、大小不符或内容不符时状态仍为 `not_downloaded`。文件列表仍报告真实存在情况、大小和 `verified`。
10. `present` 只表示普通文件存在。`verified` 只表示大小和 SHA-256 均通过校验。大小或内容不符不返回服务错误，真实 IO 错误才返回错误。
11. 统一错误结构为 `{"error":{"code":"...","message":"...","model_id":"可选"}}`。
12. OpenAPI 中的 `planned` 端点不在 Go 中注册。
13. 浏览器只请求同源地址。Next.js rewrites 将请求转发到 `OMNIRUNTIME_API_URL`。standalone rewrites 在构建时固化，Go 地址变化后需要重新构建。

## 验收命令

在仓库根目录运行首选验收命令。

```sh
scripts/verify.sh
```

脚本可从任意当前目录调用。它检查 `gofmt`、Go 测试、临时 Go 构建、Web lint 和 Web 构建，再启动真实 Go 与 standalone 服务。脚本断言 `healthz`、`readyz`、模型列表、详情、404、405、生产页面和同源 `/api/models` 代理。构建和 standalone 启动使用同一个 `OMNIRUNTIME_API_URL`。

默认验收端口为 Go `18080` 和 Web `13000`。需要修改时设置 `OMNIRUNTIME_VERIFY_GO_PORT` 和 `OMNIRUNTIME_VERIFY_WEB_PORT`。脚本使用临时模型目录，不下载模型。失败时保留并打印日志路径。

手动验收时，在仓库根目录运行 Go 服务。

```sh
gofmt -w cmd internal
go test ./...
go build ./cmd/omniruntime
go run ./cmd/omniruntime
```

在另一个终端请求四个端点。

```sh
curl -i http://127.0.0.1:8080/healthz
curl -i http://127.0.0.1:8080/readyz
curl -i http://127.0.0.1:8080/api/models
curl -i http://127.0.0.1:8080/api/models/sensevoice-small-onnx
```

在 `web/` 安装、检查并启动 UI。

```sh
pnpm install
pnpm lint
OMNIRUNTIME_API_URL=http://127.0.0.1:8080 pnpm dev
```

验证 Next.js 同源重写。

```sh
curl -i http://127.0.0.1:3000/api/models
```

验收不下载 SenseVoice 模型。默认页面应显示“未下载”“文件缺失”和零字节实际文件大小。同尺寸错误内容和错误大小必须显示“校验失败”，不能显示“已下载”。

## 测试边界

- 使用临时目录和小 JSON fixture，不下载真实大模型。
- 覆盖有效 manifest、坏 JSON、必填字段、空默认对象、枚举、重复 ID、重复文件和路径逃逸。
- 覆盖 `file_integrity` 缺失、键不匹配、非法大小、非法摘要和深拷贝。
- 覆盖注册表排序、详情查询、文件不存在、部分存在、正确内容、同尺寸错误内容、错误大小和目录。
- HTTP 测试断言 `verified`，并覆盖列表、详情、404、405、healthz 和 readyz。
- 不使用 mock 模型数据替代真实服务验收。

## 后续排除项

本任务不实现模型搜索、下载、删除、加载、卸载、异步任务、SSE、WebSocket 数据面、worker 生命周期、推理、Playground 或性能结论。

本任务不声称已经实测 SenseVoice 推理。`docs/worker-protocol.md` 和 OpenAPI 的后续操作只是契约。
