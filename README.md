# OmniRuntime

OmniRuntime 是本机 AI 模型运行时。当前实现阶段 0 契约、阶段 1 基础骨架和阶段 2 模型管理。

服务可以读取真实 manifest，校验文件大小和 SHA-256，从 Hugging Face 或 ModelScope 下载固定 revision 文件，管理异步下载与删除任务，并通过 SSE 发布进度。模型加载、卸载、搜索、worker、推理和 Playground 尚未实现。

## 目录

```text
cmd/omniruntime       Go 服务入口
internal/manifest     manifest 类型、解析和校验
internal/model        注册表和正式文件观察
internal/task         任务状态机、持久化、取消和订阅
internal/download     真实 HTTP 下载和校验发布
internal/control      模型与任务控制服务
internal/httpapi      REST 和 SSE 路由
models/manifests      模型 manifest
docs                  设计、worker 协议和 OpenAPI
scripts               可重复运行的验收脚本
tasks                 阶段任务
web                   Next.js UI
```

## 环境

- Go 1.25 或更新版本。
- Node.js 24 或更新版本。
- pnpm 10 或更新版本。
- 默认验收使用 Ruby 标准库解析 YAML。不需要安装 Ruby gem。

## 启动 Go 服务

在仓库根目录运行。

```sh
go run ./cmd/omniruntime
```

默认配置如下。

| flag | 默认值 | 用途 |
| --- | --- | --- |
| `-listen` | `127.0.0.1:8080` | HTTP 监听地址 |
| `-manifest-dir` | `models/manifests` | manifest 目录 |
| `-model-dir` | `data/models` | 正式模型和 partial 根目录 |
| `-task-dir` | `data/tasks` | 每任务 JSON 文件目录 |
| `-download-workers` | `1` | 并发任务 worker 数 |
| `-task-queue-capacity` | `8` | 排队任务上限 |
| `-huggingface-base-url` | `https://huggingface.co` | Hugging Face base URL |
| `-modelscope-base-url` | `https://modelscope.cn` | ModelScope base URL |

完整启动示例。

```sh
go run ./cmd/omniruntime \
  -listen 127.0.0.1:8080 \
  -manifest-dir models/manifests \
  -model-dir data/models \
  -task-dir data/tasks \
  -download-workers 1 \
  -task-queue-capacity 8
```

服务默认只监听本机。manifest 或任务文件无效时拒绝启动。按 Ctrl-C 或发送 SIGTERM 会停止 HTTP 和下载，遗留活动在下次启动时标为 `service_restarted` 失败。

base URL flag 用于连接本机测试上游。生产使用时保留真实默认值。

## 启动 Web UI

在 `web/` 安装依赖并启动开发服务。

```sh
pnpm install
OMNIRUNTIME_API_URL=http://127.0.0.1:8080 pnpm dev
```

打开 `http://127.0.0.1:3000`。

- **我的模型**创建下载和删除任务，显示活动任务进度、文件校验和真实错误。
- **任务**列出持久化任务，支持取消 queued 或 running 任务。
- 下载源缺省时选择唯一可用源。两个源都存在时使用 Hugging Face。
- 删除前需要确认。声明文件和该模型 partial 目录会删除，未知文件保留。

浏览器只请求同源地址。Next.js rewrites 将 `/api/*`、`/healthz` 和 `/readyz` 转发到 `OMNIRUNTIME_API_URL`。standalone rewrites 在构建时固化。Go 地址变化后重新构建 Web。

## API 操作

创建 Hugging Face 下载任务。

```sh
curl -i -X POST http://127.0.0.1:8080/api/models/download \
  -H 'Content-Type: application/json' \
  --data '{"model_id":"sensevoice-small-onnx","provider":"huggingface"}'
```

省略 provider 使用缺省选择策略。响应为 202 和完整 TaskView。保存响应中的 `id` 查询任务。

```sh
curl -i http://127.0.0.1:8080/api/tasks
curl -i http://127.0.0.1:8080/api/tasks/<uuid>
curl -i 'http://127.0.0.1:8080/api/tasks?status=running&model_id=sensevoice-small-onnx'
```

取消任务。

```sh
curl -i -X POST http://127.0.0.1:8080/api/tasks/<uuid>/cancel
```

排队任务立即变为 cancelled。运行任务在 context 停止网络和写入后变为 cancelled。终态重复取消返回 200 和相同任务状态。取消保留可续传 partial，不计为 `download_failed`。

创建删除任务。

```sh
curl -i -X DELETE http://127.0.0.1:8080/api/models/sensevoice-small-onnx
```

删除任务只处理 manifest 声明的文件、该模型 partial 目录和空目录。正式模型根目录中的未知文件会保留。活动任务冲突返回 409，有界队列满返回 429 `queue_full`。

订阅 SSE。

```sh
curl -N http://127.0.0.1:8080/api/events
```

事件类型为 `task.updated` 和 `system.notice`。任务事件携带完整 TaskView。连接建立会发送 REST 同步通知，空闲时发送 heartbeat 注释。服务不支持事件回放。客户端在连接、断开和收到系统通知后通过 REST 同步。

以下路径仍为 planned，不会返回成功。

- `GET /api/models/search`
- `POST /api/models/{id}/load`
- `POST /api/models/{id}/unload`
- OpenAI 数据面和自定义音频流

完整契约见 `docs/api/openapi.yaml`。

## 下载和恢复语义

- 文件下载到 `data/models/.partial/<model-id>/`。
- 服务使用 Range 从已有 partial 大小继续下载。
- 网络错误、408、429 和 5xx 最多自动重试三次。
- 上游返回 200 时重置 partial。服务校验 206 Content-Range，并处理完整 partial 对应的 416。
- 网络中断和取消保留 partial。SHA-256 不符的 partial 会删除，不会发布或复用。
- 校验通过的文件原子重命名到 `data/models/<model-id>/`。
- 下载没有全局总超时。连接和响应头有超时。
- 下载前后检查可用磁盘空间。空间不足的任务错误码为 `resources_exhausted`。
- 重启不会根据旧任务字段宣布模型可用。每次模型查询重新校验正式文件。

## 构建与默认验收

在仓库根目录运行。

```sh
scripts/verify.sh
```

默认验收不访问公网，也不下载真实大模型。它执行 gofmt 检查、`go test ./...`、`go vet ./...`、Go 构建、`pnpm lint`、`pnpm build` 和 OpenAPI YAML 引用检查。

脚本随后启动 Node 内置 HTTP 本地上游、真实 Go 和 standalone 服务。集成测试覆盖以下行为。

- 首次异常断流后的有限重试和 Range 续传。
- Hugging Face 和 ModelScope URL。
- 下载、进度 SSE、REST 查询、取消后重试和删除。
- 进程中断后的 `service_restarted` 与真实文件恢复。
- 模型页、任务页、同源 API 和 SSE 转发。
- 404、405、Allow 头和删除时保留未知文件。

默认端口为 Go 18080、Web 13000、上游 18081。可通过 `OMNIRUNTIME_VERIFY_GO_PORT`、`OMNIRUNTIME_VERIFY_WEB_PORT` 和 `OMNIRUNTIME_VERIFY_UPSTREAM_PORT` 修改。脚本可从任意当前目录重跑。成功时清理进程和临时目录，失败时保留日志和 partial 路径。

手动检查 Go。

```sh
gofmt -w cmd internal
go test ./...
go test -race ./...
go vet ./...
go build ./cmd/omniruntime
```

手动检查 Web。

```sh
pnpm --dir web lint
OMNIRUNTIME_API_URL=http://127.0.0.1:8080 pnpm --dir web build
```

准备并启动 standalone。

```sh
cp -R web/.next/static web/.next/standalone/.next/
HOSTNAME=127.0.0.1 PORT=3000 node web/.next/standalone/server.js
```

## 真实 SenseVoice 公网验收

确认可以访问 Hugging Face 后，单独运行以下命令。默认验收不会调用它。

```sh
scripts/verify-real-download.sh
```

该脚本使用真实 SenseVoice manifest 和公网 Hugging Face。它下载 `model.int8.onnx` 与 `tokens.txt`，断言两个文件 verified 和模型 downloaded，然后执行真实删除任务并检查文件清理。

- `OMNIRUNTIME_REAL_GO_PORT` 设置 Go 端口，默认 18090。
- `OMNIRUNTIME_REAL_DOWNLOAD_TIMEOUT` 设置每个任务的等待秒数，默认 1800。
- 成功时清理进程和临时文件。
- 失败时保留 Go 日志和 partial 路径。

真实 manifest 固定 revision `2365baeacb507f821a0c8120fcee3d484dba7a07`。两个声明文件总计 239,549,735 字节。仓库不包含模型权重，默认测试不访问公网。

2026-12-01 已完成真实 Hugging Face 下载、两个文件的 SHA-256 校验和删除验收。实际环境、命令和结果见 [阶段 2 验收记录](docs/acceptance/002-model-management.md)。本阶段仍未执行模型加载或推理。
