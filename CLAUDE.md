# OmniRuntime 开发规则

## 范围与契约

- `docs/design.md` 定义产品方向，不要通过修改它扩大范围。历史验收结果保存在 `docs/acceptance/`。
- 当前已交付模型管理、ONNX ASR/TTS、GGUF LLM/ASR、MLX TTS、管理页面、TTS Playground、SSE，以及 GGUF LLM 的 SSE/WebSocket 文本流。
- LLM 只实现 `POST /v1/chat/completions` 的 `stream:true` SSE；`GET /v1/audio/stream` 只提供 `omniruntime.v1` WebSocket GGUF 文本与图像输入流。ASR/TTS 不伪装成原生流式能力。
- 不实现非流式聊天、Chat Playground、模型搜索、流式 ASR/TTS、VAD、diarization、音频转码、音色克隆、工具调用、OpenAI Realtime、多实例池或 worker v1 `/v1/stream`。
- ONNX/MLX 通过独立 worker；GGUF 由主服务直接管理 llama-server。未配置真实后端时返回 `worker_unavailable`，不假成功。
- API 以 `docs/api/openapi.yaml` 为准，worker 与 llama/WebSocket 协议以 `docs/worker-protocol.md` 为准。字段、大小、超时和错误码等细节不在本文件重复维护。

## 架构边界

- Go 是模型与业务状态的唯一所有者。`internal/manifest` 严格校验外部 JSON；`internal/model` 拥有注册表和文件观察；`internal/task` 拥有任务状态机、持久化与订阅；`internal/control` 负责控制操作编排；`internal/download` 负责真实 HTTP 下载。
- `internal/runtime` 唯一拥有 worker/llama-server 进程、实例状态、推理队列、reservation 和执行槽。推理收敛与清理只能有唯一负责路径；公开流必须复用 `runtime.ChatStream`，不能绕过执行租约。
- `internal/llama` 只处理已验证的上游 HTTP、SSE 和 typed Error，不拥有进程。`internal/httpapi` 只负责传输、公开 DTO 和错误映射。`internal/websocket` 只实现 RFC 6455，不拥有推理状态。
- `internal/artifact` 拥有输入/输出 artifact、校验、原子发布、租约和清理；`internal/wav` 提供严格 RIFF PCM16 处理。
- `internal/worker` 定义严格 worker v1 DTO、client 和进程服务器。主服务不 import C；真实 ONNX worker 只在 `sherpa_onnx && cgo` 标签下调用官方 C API。
- `cmd/` 只放进程入口和 fixture；fixture 必须显式标识且不能冒充真实能力。Python MLX worker 只做本地加载、推理、取消和 WAV 发布，不拥有 Go 状态，不下载模型。
- Go 只使用标准库。Web 不新增依赖，只读取同源 API。

## 必须保持的行为

- 正式文件只有大小和 SHA-256 均匹配才算通过校验；每次查询重新计算。下载先写入 `.partial`，校验后原子发布；取消或中断保留可续传 partial，校验失败的 partial 必须删除。
- 活动下载/删除优先决定文件状态；无活动任务且全部文件通过校验才是 `downloaded`，最近下载失败且文件不完整时为 `download_failed`，取消不算失败。
- 重启将遗留 queued/running 任务标为 `service_restarted`，不自动重放。删除只清理 manifest 文件、对应 partial 和空目录，保留未知文件。
- Load 必须重新校验文件并核对真实 health、协议、capability、implementation 和实例身份；TTS 另核对采样率与 speaker，GGUF 另核对 models alias 和真实/fixture 版本。Unload 幂等，并以 kill、同步 Wait/reap 为最终释放边界；delete 先安全停止再删文件。
- llama-server 固定单执行槽并保留私有 `/slots`，禁止 `--no-slots`。socket、进程记录、受控环境、重启身份核对和槽释放规则严格遵循 worker 协议第 14 节；进程身份不符不得 kill。
- 主服务是唯一推理等待队列，必须有界并记录真实排队时间。调用方取消或超时后，执行槽、reservation 和 artifact 仍需等后台收敛再释放；ChatStream 必须关闭上游并确认槽空闲，迟到事件不能发布。
- 输入和输出使用内部 UUID 请求目录。worker 与主服务按职责验证归属、普通文件、大小和 SHA-256；TTS 在 HTTP 200 前验证 PCM16 WAV 和实际采样率。成功输出通过租约交接并幂等清理，迟到输出删除，仍在发送的已交付输出不能因 unload 被删除。
- 公开请求严格按契约解析，拒绝重复、未知、尾随或不支持的内容，不转发上游私有字段。SSE/WebSocket 的顺序、背压、deadline、关闭码和清理规则按契约实现；WebSocket 取消或断连只调用 `ChatStream.Close`，不直接释放 lease。
- API 失败显示真实错误和重试入口，未实现功能不能做成可点击按钮。默认测试只使用临时目录和本地上游，不访问公网。

## 开发命令

启动或停止完整本地服务；脚本可从任意目录调用，停止操作必须幂等且只能终止 PID 文件对应且身份匹配的仓库进程。

```sh
scripts/run-local.sh
scripts/stop-local.sh
```

运行默认验收；失败时保留日志和 partial 文件。

```sh
scripts/verify.sh
```

手动运行 Go 检查。

```sh
gofmt -w cmd internal
go test ./...
go test -race ./...
go vet ./...
go build ./cmd/omniruntime
go build ./cmd/omniruntime-fixture-worker
go build ./cmd/omniruntime-fixture-llama-server
go build ./cmd/omniruntime-worker
```

在 `web/` 运行 Web 检查。standalone rewrites 在构建时固化 Go 地址，地址变化后必须重新构建。

```sh
pnpm install
pnpm lint
OMNIRUNTIME_API_URL=http://127.0.0.1:8080 pnpm build
```

真实模型验收独立运行，不由默认验收覆盖，也不重复下载权重。第三方版本和校验值以对应脚本为准。

```sh
scripts/verify-real-download.sh
scripts/fetch-sherpa-onnx.sh
scripts/build-onnx-worker.sh
scripts/fetch-llama-cpp.sh
scripts/verify-real-onnx-asr.sh
scripts/verify-real-onnx-tts.sh
scripts/verify-real-gguf-llm.sh
scripts/verify-real-mlx-tts.sh
```

## Git 工作流

- 默认直接在当前分支开发。未经用户明确要求，不创建或切换分支。

## 交付要求

交付说明列出实际运行的命令和结果；未运行的检查明确写为未运行。fixture 通过不代表真实模型通过，未运行对应真实验收不得声称已实测真实下载或推理。
