# OmniRuntime

OmniRuntime 是本机 AI 模型运行时。当前实现阶段 0 契约、阶段 1 基础骨架、阶段 2 模型管理、阶段 3 真实 ASR 闭环、阶段 4 Kokoro TTS、阶段 5 GGUF LLM、阶段 6 MLX TTS 和阶段 7 自定义流式管道。

服务可以读取真实 manifest，校验文件大小和 SHA-256，从 Hugging Face 或 ModelScope 下载固定 revision 文件，管理异步下载/加载/卸载/删除任务，并通过 SSE 发布进度。已加载的 ONNX ASR/TTS 模型通过独立 Go+cgo worker 调用 sherpa-onnx C API，VoxCPM2 MLX 通过独立 Python worker 调用 MLX，二者复用 `POST /v1/audio/transcriptions`、`POST /v1/audio/speech` 和带 WAV 上传/播放的 Playground。主服务直接监督真实 llama-server，通过 `POST /v1/chat/completions` 提供 `stream:true` SSE，通过 `POST /v1/audio/transcriptions` 提供带 mmproj 的 GGUF ASR 转写，并通过 `GET /v1/audio/stream` 提供带 Credit 背压的 WebSocket 文本流。

未配置真实后端时模型管理仍可用，load 返回 `worker_unavailable`。fixture worker 和独立 fixture llama-server 仅用于离线验收，返回带 `FIXTURE` 的确定性文本、测试 WAV 或流式聊天增量。

## 目录

```text
cmd/omniruntime       Go 服务入口
internal/manifest     manifest 类型、解析和校验
internal/model        注册表和正式文件观察
internal/task         任务状态机、持久化、取消和订阅
internal/download     真实 HTTP 下载和校验发布
internal/control      模型与任务控制服务
internal/runtime      常驻后端、推理队列和进程生命周期
internal/worker       worker HTTP 协议、client 和服务器
internal/llama        llama-server UNIX socket HTTP 和严格上游 SSE
internal/artifact     UUID 输入/输出 artifact、完整性校验和输出租约
internal/wav          严格 PCM WAV 解码、流式检查和 writer
internal/httpapi      REST、SSE 和公开 WebSocket 会话
internal/websocket    RFC 6455 握手、分片和控制帧
workers/mlx-python    VoxCPM2 MLX Python worker 与 fixture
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
- 默认验收使用 Ruby 标准库解析 YAML，并用系统 Python 3 运行 MLX fixture；不需要安装 MLX。
- 真实 MLX 仅支持 macOS arm64，需要 Python 3.12 和 `workers/mlx-python/requirements.txt` 中的依赖。

真实 VoxCPM2 环境可按以下方式准备，启动脚本会使用 `.venv-mlx/bin/python`，但不会自动安装这份依赖。

```sh
python3.12 -m venv .venv-mlx
.venv-mlx/bin/python -m pip install -r workers/mlx-python/requirements.txt
```

## 一条命令启动本地服务

在 macOS arm64 上，从任意当前目录执行仓库内的启动脚本。

```sh
scripts/run-local.sh
```

脚本会准备 `third_party/sherpa-onnx/` 和 `third_party/llama.cpp/`，构建 `bin/omniruntime-worker` 和 `bin/omniruntime`，安装 Web 依赖并构建 standalone，然后启动 Go 和 Web。首次运行需要从公网下载 sherpa-onnx 和 llama.cpp b13024。启动不会下载或加载模型，只准备真实 ASR/TTS/LLM 推理能力。请在 UI 中下载并加载模型。

打开 `http://127.0.0.1:3000`。Go 默认监听 `127.0.0.1:8080`。可通过 `OMNIRUNTIME_GO_PORT` 和 `OMNIRUNTIME_WEB_PORT` 修改端口。脚本会用对应的 `OMNIRUNTIME_API_URL` 构建 Web，因此修改 Go 端口后无需手动修正 rewrites。

```sh
OMNIRUNTIME_GO_PORT=18080 OMNIRUNTIME_WEB_PORT=13000 scripts/run-local.sh
```

脚本在前台运行，日志写入 `data/local/go.log` 和 `data/local/web.log`。按 Ctrl-C 停止两个服务。也可以在另一个终端重复执行安全的停止命令。

```sh
scripts/stop-local.sh
```

停止脚本只处理 `data/local/web.pid` 和 `data/local/go.pid` 中记录且命令匹配的进程，先停 Web，再等待 Go 回收真实 worker。每个服务有 30 秒优雅停止时间，超时后只升级终止记录的 PID 及其直接子进程。PID 文件缺失、过期或不匹配时只清理文件，不按进程名终止其他服务。

## 手动启动 Go 服务

仅需要模型管理时，在仓库根目录运行。

```sh
go run ./cmd/omniruntime
```

这种方式不包含真实后端，load 返回 `worker_unavailable`，不能进行真实 ASR/TTS/LLM 推理。真实 ONNX ASR/TTS 需要执行 `scripts/fetch-sherpa-onnx.sh` 和 `scripts/build-onnx-worker.sh`，再提供 `-worker-binary bin/omniruntime-worker`。真实 GGUF ASR/LLM 需要执行 `scripts/fetch-llama-cpp.sh`，再提供 `-llama-binary third_party/llama.cpp/llama-server`。真实 MLX 需要准备 `.venv-mlx`，再提供 `-mlx-python` 和 `-mlx-worker-script`。

默认配置如下。

| flag | 默认值 | 用途 |
| --- | --- | --- |
| `-listen` | `127.0.0.1:8080` | HTTP 监听地址 |
| `-manifest-dir` | `models/manifests` | manifest 目录 |
| `-model-dir` | `data/models` | 正式模型和 partial 根目录 |
| `-task-dir` | `data/tasks` | 每任务 JSON 文件目录 |
| `-download-workers` | `1` | 并发任务 worker 数 |
| `-task-queue-capacity` | `8` | 排队任务上限 |
| `-artifact-dir` | `data/artifacts` | 输入音频 artifact 根目录 |
| `-runtime-dir` | `data/runtime` | worker 诊断和运行目录 |
| `-worker-binary` | 空 | 真实 ONNX worker 可执行文件路径 |
| `-fixture-worker-binary` | 空 | ONNX fixture worker 可执行文件路径 |
| `-llama-binary` | 空 | 真实 llama-server 可执行文件路径 |
| `-fixture-llama-binary` | 空 | fixture llama-server 可执行文件路径 |
| `-mlx-python` | 空 | MLX Python 可执行文件路径 |
| `-mlx-worker-script` | 空 | MLX Python worker 脚本路径 |
| `-max-concurrency` | `1` | 每实例并发推理数 |
| `-queue-capacity` | `8` | 每实例排队推理请求数 |
| `-huggingface-base-url` | `https://huggingface.co` | Hugging Face base URL |
| `-modelscope-base-url` | `https://modelscope.cn` | ModelScope base URL |

完整启动示例。真实推理要求先准备 `bin/omniruntime-worker`、`third_party/llama.cpp/llama-server` 和可选的 `.venv-mlx`。

```sh
go run ./cmd/omniruntime \
  -listen 127.0.0.1:8080 \
  -manifest-dir models/manifests \
  -model-dir data/models \
  -task-dir data/tasks \
  -artifact-dir data/artifacts \
  -runtime-dir data/runtime \
  -worker-binary bin/omniruntime-worker \
  -llama-binary third_party/llama.cpp/llama-server \
  -mlx-python .venv-mlx/bin/python \
  -mlx-worker-script workers/mlx-python/worker.py \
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

- **我的模型**只需粘贴 Hugging Face 或 ModelScope 仓库地址即可自动识别并添加 GGUF、ONNX 或 MLX 模型。当前支持 GGUF LLM、SenseVoice/Kokoro ONNX 和 VoxCPM2 MLX，自动选择量化文件、mmproj 或后端所需根目录文件，生成 revision、能力、许可证、文件大小与 SHA-256 配置；不支持的架构或布局会显示具体原因。每个模型以独立卡片展示下载与运行状态、文件信息和可复制的 OpenAI 兼容调用示例。高级编辑仍可维护完整 manifest，保存原子写入 `<id>.json` 并立即刷新注册表；活动任务或已加载模型禁止编辑。页面也可创建下载、加载、卸载和删除任务，显示活动任务进度、文件校验和真实错误。
- **任务**列出持久化任务，支持取消 queued 或 running 任务。
- **Playground**的 ASR 区域向已加载实例上传 16 kHz 单声道 16-bit PCM WAV，显示文本和实测耗时。独立 TTS 区域读取 manifest voices，提交最多 4096 code point 的文本和 speed，播放 WAV 并显示 output audio、queue、inference、total、实现和实例。Kokoro 接受 0.25 至 4 的 speed，VoxCPM2 当前只接受 1。
- 下载源缺省时选择唯一可用源。两个源都存在时使用 Hugging Face。
- 删除前需要确认。已加载模型会先安全卸载。声明文件和该模型 partial 目录会删除，未知文件保留。

浏览器只请求同源地址。Next.js rewrites 将 `/api/*`、`/v1/*`、`/healthz` 和 `/readyz` 转发到 `OMNIRUNTIME_API_URL`。standalone rewrites 在构建时固化。Go 地址变化后重新构建 Web。

## API 操作

`POST /api/models/import` 接受 `{"url":"https://huggingface.co/org/model"}`，自动读取公开仓库元数据并创建 GGUF、ONNX 或 MLX 模型配置。支持 Hugging Face 与 ModelScope 仓库首页和受支持的模型文件地址：GGUF LLM 优先选择 Q4_K_M，存在 mmproj 时声明图像与文本输入；ONNX 识别 SenseVoice ASR 与 Kokoro TTS 的 sherpa-onnx 根目录布局；MLX 识别 VoxCPM2 TTS 的五个必需文件。Hugging Face 普通 Git 辅助文件没有 SHA-256 时，会下载不超过 16 MiB 的必需小文件并计算校验值，不会下载大型权重。缺少必需文件、布局不受支持或无法安全生成校验值时返回 422 `capability_unsupported`，不会留下不完整配置。

`POST /api/models` 接受完整 Manifest 并返回 201 ModelView，用于高级创建。`PUT /api/models/{id}` 完整更新配置并返回 200 ModelView，路径 ID 必须与 `manifest.id` 相同。创建、导入和更新都会严格校验并原子写入 manifest 文件；重复 ID 返回 409 `model_already_exists`，活动任务或未卸载模型返回 409。详细字段见 `docs/api/openapi.yaml`。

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

加载已下载模型，然后上传 16 kHz 单声道 16-bit PCM WAV。

```sh
curl -i -X POST http://127.0.0.1:8080/api/models/sensevoice-small-onnx/load \
  -H 'Content-Type: application/json' \
  --data '{"runtime_options":{"language_hint":"auto"}}'

curl -i -X POST http://127.0.0.1:8080/v1/audio/transcriptions \
  -F 'model=sensevoice-small-onnx' \
  -F 'response_format=verbose_json' \
  -F 'file=@/path/to/audio.wav'
```

`verbose_json` 返回真实实例 ID、实现名称、音频时长和 queue、inference、total 耗时。`language` 只接受与 load 配置一致的值。推理 `runtime_options` 只接受缺省、null 或空对象。重复、未知和未实现的 multipart 字段会返回错误。

加载 Kokoro 后合成 WAV。

```sh
curl -i -X POST http://127.0.0.1:8080/api/models/kokoro-int8-multi-lang-v1_0-onnx/load \
  -H 'Content-Type: application/json' \
  --data '{}'

curl -X POST http://127.0.0.1:8080/v1/audio/speech \
  -H 'Content-Type: application/json' \
  --data '{"model":"kokoro-int8-multi-lang-v1_0-onnx","input":"Hello from OmniRuntime. 你好，世界。","voice":"default","response_format":"wav","speed":1}' \
  --output speech.wav
```

speech 请求严格拒绝重复键、未知字段和尾随 JSON。input 必须非空白、无 NUL 且不超过 4096 个 Unicode code point。voice 当前只接受 manifest 声明的 `default`。speed 缺省为 1，显式 null 无效。成功响应是 `audio/wav`，指标、实现和 SHA-256 位于 `X-OmniRuntime-*` 响应头。输出文件在响应结束或写失败后清理，不把 WAV 全量读入主服务内存。

加载 Qwen3.5 或 MiniCPM-V 多模态 GGUF 后请求真实流式聊天。

```sh
curl -i -X POST http://127.0.0.1:8080/api/models/qwen3.5-0.8b-q4_0-gguf/load \
  -H 'Content-Type: application/json' \
  --data '{}'

curl -N -X POST http://127.0.0.1:8080/v1/chat/completions \
  -H 'Content-Type: application/json' \
  --data '{"model":"qwen3.5-0.8b-q4_0-gguf","messages":[{"role":"user","content":"你好"}],"stream":true,"max_tokens":128}'
```

chat 请求体最大 16 MiB，只支持显式 `stream:true`。messages 包含 1 至 64 个消息；纯文本 content 使用字符串，多模态 user content 使用 text 与 image_url part 数组。图片使用 PNG/JPEG base64 data URL，单张解码后不超过 12 MiB，且只有 manifest 声明 `input_modalities:["text","image"]` 的模型会接受。temperature 范围为 0 至 2，top_p 范围为 0 至 1，max_tokens 是不超过 int32 上限的正整数，stop 是一个非空字符串或最多四个非空字符串。工具、非流式和其他未实现字段返回 `capability_unsupported`。

Playground 的“文本与图像对话”区域支持选择已加载 GGUF LLM、附加 PNG/JPEG 图片、预览、取消和流式显示回答。两款多模态模型的主权重与 mmproj 均下载到默认 `data/models/<model-id>/`，只有全部文件通过固定大小和 SHA-256 校验后才会显示为已下载。

成功响应首 chunk 包含 `role:"assistant"` 和 `content:""`。内容增量保持上游顺序，成功终态为 finish chunk、唯一 `data: [DONE]` 和 EOF。主服务固定公开 ID、created 和 model，不转发上游 `system_fingerprint`、timings 或 usage。HTTP 200 后错误只发送一个 error data 帧，不发送 `[DONE]`。每次写出后 Flush，写期限为 10 秒。

LLM 固定一个执行槽。正常 `[DONE]` 前，以及取消、超时和写失败后的后台清理，都会通过私有 UNIX socket 的 `GET /slots` 确认唯一槽 `is_processing=false`。客户端断开只表示 HTTP 请求结束，不表示原生生成已经停止。

已加载的 GGUF LLM 也可以连接 `ws://127.0.0.1:8080/v1/audio/stream`，子协议为 `omniruntime.v1`。客户端发送 `start` 后接收 `accepted`、多个 `text_delta` 和一个 `completed` 或 `error`。`start` 使用 manifest model 和 chat messages，支持文本、多模态 content 以及 chat 的 temperature、top_p、max_tokens 和 stop。Credit 按 UTF-8 字节数限制未确认输出，额度不足时暂停拉取上游。`credit` 和 `cancel` 控制帧必须匹配 accepted 中的请求和实例 ID。

公开文本帧上限为 16 MiB，初始和未偿 Credit 上限为 16 MiB，背压和写 deadline 均为 10 秒。客户端 deadlines 可取 1 至 600000 ms，服务端采用客户端值与自身配置中的较短值。当前只支持 GGUF LLM 文本输出，不接收音频二进制帧，也不把非流式 ASR/TTS 包装成原生流。完整 JSON 示例见 `docs/worker-protocol.md` 第 15 节。

卸载模型。

```sh
curl -i -X POST http://127.0.0.1:8080/api/models/sensevoice-small-onnx/unload
```

订阅 SSE。

```sh
curl -N http://127.0.0.1:8080/api/events
```

事件类型为 `task.updated`、`runtime.updated` 和 `system.notice`。任务事件携带完整 TaskView。runtime 事件携带模型 ID 和 RuntimeView。连接建立会发送 REST 同步通知，空闲时发送 heartbeat 注释。服务不支持事件回放。客户端在连接、断开和收到系统通知后通过 REST 同步。

以下路径仍为 planned，不会返回成功。

- `GET /api/models/search`
- 非流式聊天、Chat Playground、流式 ASR/TTS、OpenAI Realtime 和 worker v1 `/v1/stream`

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

默认验收不访问公网，也不下载真实大模型。它执行 gofmt 检查、`go test ./...`、Python worker 语法与 6 个标准库单元测试、`go vet ./...`、Go、fixture worker 与 fixture llama-server 构建、`pnpm lint`、`pnpm build` 和 OpenAPI YAML 引用检查。

Go 行为测试覆盖以下阶段 3/4/5/6/7 边界。

- queue full、queue timeout 和 inference timeout 后的执行槽、输入和迟到输出清理时机。
- worker crash、load 失败与取消后的 reap，以及调用方已取消的 unload 仍完成进程和请求清理。
- multipart 重复、未知、未实现和超限字段，以及 speech 重复键、未知字段、文本、voice、speed、response_format 和 runtime_options。
- UUID artifact 目录、SHA-256、worker 协议关联和严格 WAV chunk 解析。
- TTS 损坏输出拒绝、输出采样率与 load 一致性、成功租约跨 unload、响应提前 EOF 和幂等清理。
- MLX Python 的 Metal provider、两次同实例 48 kHz WAV、取消收敛与槽复用、活动推理卸载 Wait 和输出清理。
- llama-server health/alias、真实/fixture 版本、原子进程记录、记录写失败 kill 加 Wait、重启身份核对和身份不符不误杀。
- chat 首增量、两次同实例、queue full/timeout、首帧前后取消、总超时、写失败、崩溃和 fixture handler 退出前的槽保留。
- 上游 SSE 任意 Read 分片、CRLF、多 data 行、初始 content:null、严格终态和 1 MiB 上限。
- WebSocket Credit 暂停与恢复、背压超时、取消、断连、客户端 deadline、上游异常和槽复用。
- RFC 6455 掩码、分片文本、Ping/Pong、非法帧、大小上限和扩展长度。

脚本随后启动 Node 内置 HTTP 本地上游、真实 Go、ONNX/MLX fixture worker、独立 fixture llama-server 和 standalone 服务。集成测试覆盖以下行为。

- 首次异常断流后的有限重试和 Range 续传。
- Hugging Face 和 ModelScope URL。
- 下载、进度 SSE、REST 查询、取消后重试和删除。
- 进程中断后的 `service_restarted` 与真实文件恢复。
- fixture 常驻加载、两次同实例转写、真实 implementation 和耗时、非法 WAV、卸载与删除。
- TTS fixture 下载和加载、两次同实例 24 kHz PCM16 WAV、严格 speech 参数错误、响应 SHA/指标和输出清理。
- tiny MLX 下载、Python fixture 加载、两次同实例 48 kHz PCM16 WAV、卸载和输出清理。
- tiny GGUF 下载、独立 fixture llama-server 加载、两次同实例 stream:true SSE、严格参数错误、首帧后取消、slots 收敛和槽复用。
- 直接连接 Go 的 WebSocket 文本、连续序号、Credit 背压恢复、取消后的 queue_full 和同实例槽复用。
- standalone Playground、同源 ASR multipart、ONNX/MLX TTS JSON/WAV 和 LLM 流式转发。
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
go build ./cmd/omniruntime-fixture-worker
go build ./cmd/omniruntime-fixture-llama-server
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

2026-12-01 已完成真实 Hugging Face 下载、两个文件的 SHA-256 校验和删除验收。实际环境、命令和结果见 [阶段 2 验收记录](docs/acceptance/002-model-management.md)。

## 真实 SenseVoice ONNX ASR 验收

准备官方 sherpa-onnx v2.0.3 完整 `osx-arm64-shared` 包并构建独立 worker。fetch 脚本固定完整包 SHA-256 `14afb4ed15dc4f376c69be5a795039824e47f5ffcfc2488556f796ecaf420d07`，build 脚本检查 ASR/TTS 所需符号。no-tts 包的 TTS 导出符号是不可用 stub，不能用于 Kokoro。

```sh
scripts/fetch-sherpa-onnx.sh
scripts/build-onnx-worker.sh
```

构建脚本把包内 `include` 和 `lib` 的绝对路径写入 cgo 参数，并设置绝对 LC_RPATH。默认 stub worker 不需要 sherpa-onnx。

提供本地 WAV 和必须出现在识别文本中的参考片段，单独运行真实验收。

```sh
OMNIRUNTIME_REAL_WAV=/path/to/audio.wav \
OMNIRUNTIME_REAL_EXPECTED_TEXT='参考文本' \
scripts/verify-real-onnx-asr.sh
```

脚本默认下载真实模型。如果模型已经下载，可通过 `OMNIRUNTIME_REAL_MODEL_DIR` 指定包含 `sensevoice-small-onnx/` 的模型根目录。Go 和真实 worker 仍会重新校验文件，脚本只跳过公网下载。

```sh
OMNIRUNTIME_REAL_MODEL_DIR=/path/to/models \
OMNIRUNTIME_REAL_WAV=/path/to/audio.wav \
OMNIRUNTIME_REAL_EXPECTED_TEXT='参考文本' \
scripts/verify-real-onnx-asr.sh
```

脚本执行两次同实例推理，断言文本、实现和指标，并在卸载后检查 worker PID 退出、runtime stopped 和 artifact 清理。任何断言或等待超时都会失败。默认验收不会调用此脚本。

2026-12-01 已通过真实 SenseVoice 两次同实例 REST 转写、卸载进程回收和 Chrome Playground 上传。实际音频、文本、耗时、公网下载失败记录和截图见 [阶段 3 验收记录](docs/acceptance/003-onnx-asr.md)。

## 真实 Kokoro ONNX TTS 验收

使用同一个完整 shared 包构建的真实 worker，运行独立脚本。

```sh
OMNIRUNTIME_REAL_MODEL_DIR=/path/to/models \
OMNIRUNTIME_REAL_WORKER=/path/to/omniruntime-worker \
scripts/verify-real-onnx-tts.sh
```

`OMNIRUNTIME_REAL_MODEL_DIR` 指向包含 `kokoro-int8-multi-lang-v1_0-onnx/` 的模型根目录。省略时脚本通过真实下载任务取得五文件。无论预置或下载，Go 和 worker 都重新校验固定 revision 下五文件的大小和 SHA-256。

可通过 `OMNIRUNTIME_REAL_TTS_TEXT` 修改输入。脚本执行两次同实例合成，要求 WAV 为有效非零单声道 PCM16，记录实际采样率，检查响应 SHA-256、实例、实现和指标，并在卸载后确认 worker PID 退出、runtime stopped、输入和输出目录为空。默认验收不会调用此脚本。

实际命令、运行结果和限制见 [阶段 4 验收记录](docs/acceptance/004-kokoro-tts.md)。

## 真实多模态 GGUF LLM 验收

准备 llama.cpp b13024 固定 macOS arm64 归档。

```sh
scripts/fetch-llama-cpp.sh
```

fetch 脚本固定 commit `2ed8d0971bdc7b488dd58d21fd6ce1a0dc2b5737`、归档大小 17089101 字节和 SHA-256 `275b536fe986487c7f69520e4f1e7296069da98a462576ff74ea340c4ab42ad1`。归档根目录 `llama-b13024` 安装到 `third_party/llama.cpp/`，保留同目录动态库。

分别运行真实 Qwen3.5 和 MiniCPM-V 验收；下面复用默认模型目录，不重复下载或删除权重。

```sh
OMNIRUNTIME_REAL_MODEL_DIR="$PWD/data/models" \
scripts/verify-real-gguf-llm.sh

OMNIRUNTIME_REAL_MODEL_DIR="$PWD/data/models" \
OMNIRUNTIME_REAL_LLM_MODEL_ID=minicpm-v-4.7-1b-q4_k_m-gguf \
scripts/verify-real-gguf-llm.sh
```

默认模型 ID 为 `qwen3.5-0.8b-q4_0-gguf`，可通过 `OMNIRUNTIME_REAL_LLM_MODEL_ID` 切换。`OMNIRUNTIME_REAL_MODEL_DIR` 指向包含对应模型 ID 子目录的模型根目录；省略时脚本通过真实下载任务取得固定 revision GGUF。`OMNIRUNTIME_REAL_LLAMA_SERVER` 可覆盖 llama-server 路径，`OMNIRUNTIME_REAL_LLM_GO_PORT` 默认 18092。

脚本按 manifest 核对主 GGUF 和 mmproj 的数量、固定大小与 SHA-256，加载真实 llama-server，生成 64×64 红色 PNG，分别执行文本和图像的 SSE 与 WebSocket 正常流，并保留首增量后取消和第二次同实例流检查。WebSocket 使用 `omniruntime.v1`，校验连续 sequence、UTF-8 `byte_length`、完成帧和 1000 关闭。两种协议的取消检查都通过进程记录中的短 UNIX socket 查询私有 `/slots`，要求唯一槽回到 `is_processing=false`，再验证执行槽复用。卸载后检查 PID 退出、进程记录和 socket 目录清理。

默认验收不会运行真实多模态 LLM 脚本。fixture 成功不代表真实 LLM 已验收。旧 Qwen2.5 的 SSE 结果见 [阶段 5 验收记录](docs/acceptance/005-gguf-llm.md)，旧文本流的回归记录见 [阶段 7 验收记录](docs/acceptance/007-custom-stream.md)。


## 真实 VoxCPM2 MLX TTS 验收

准备 `.venv-mlx` 和包含 `voxcpm2-8bit-mlx/` 的本地模型根目录后，运行独立脚本。

```sh
OMNIRUNTIME_REAL_MLX_MODEL_DIR=/path/to/models \
OMNIRUNTIME_REAL_MLX_PYTHON=/path/to/python3.12 \
scripts/verify-real-mlx-tts.sh
```

脚本不执行下载。Go 与 Python worker 重新校验固定 revision 下五个文件的大小和 SHA-256，加载真实 MLX 模型，执行两次同实例合成，要求 48 kHz 单声道 PCM16 非静音 WAV，检查响应 SHA-256、实例、`implementation=python` 和指标，并在卸载后确认 Python PID 退出、runtime stopped 和 artifact 清理。

本次复用的模型总大小为 3,225,461,623 字节。真实结果、耗时和未评测边界见 [阶段 6 验收记录](docs/acceptance/006-mlx.md)。默认验收只运行标准库 MLX fixture，不导入 MLX，也不运行真实模型。
