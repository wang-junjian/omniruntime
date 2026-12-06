# OmniRuntime 开发规则

## 当前范围

当前交付包含阶段 0 契约、阶段 1 基础骨架、阶段 2 模型管理、阶段 3 真实 ASR 闭环、阶段 4 Kokoro TTS、阶段 5 GGUF LLM、阶段 6 VoxCPM2 MLX TTS 和阶段 7 自定义流式管道。实现真实 HTTP 下载、断点续传、有限重试、取消、持久化任务、SSE、加载、卸载、删除、重启恢复、独立 worker ASR/TTS 推理、主服务直接监督的 llama-server 流式聊天、管理页面、独立 TTS Playground 和 GGUF LLM WebSocket 文本流。

LLM 实现 `POST /v1/chat/completions` 的真实 `stream:true` SSE 和 `GET /v1/audio/stream` 的 `omniruntime.v1` WebSocket 文本流。不要实现非流式聊天、Chat Playground、模型搜索、流式 ASR、流式 TTS、VAD、diarization、音频转码、音色克隆、工具调用、OpenAI Realtime、多实例池或 worker v1 `/v1/stream`。ONNX 与 MLX 加载与卸载通过真实 worker 协议完成；GGUF 由主服务直接管理 llama-server。未配置对应真实后端时返回 `worker_unavailable`，不假成功。

`docs/design.md` 定义产品方向。`tasks/007-custom-stream.md` 定义当前验收范围。不要修改 `docs/design.md` 来扩大当前范围。

## 数据与架构

- Go 是模型状态的唯一所有者。
- `internal/manifest` 严格校验外部 JSON。业务代码只接收已验证类型。
- `internal/model` 拥有不可变注册表和正式文件观察。每次查询都重新计算大小和 SHA-256。
- `internal/task` 拥有任务状态机、每模型活动任务索引、有界队列、取消、持久化和订阅。Kind 为 download/load/unload/delete。
- `internal/control` 组合注册表、任务管理器与 runtime.Manager，执行下载、加载、卸载和删除。
- `internal/download` 负责上游 URL、真实 HTTP、partial 文件和校验后原子发布。
- `internal/runtime` 拥有 worker 与 llama-server 进程、实例 ID、运行状态、主服务推理队列和执行槽。私有 `instanceBackend` 判别 worker-v1 和直接 llama。`executionLease` 统一执行槽和 reservation。唯一 `runInference` 拥有 ASR/TTS RPC 收敛与最终清理；`Manager.Synthesize` 在交接前验证输出 WAV。唯一 ChatStream 上游读取 goroutine 拥有流式 lease 和后台清理。重启 map 为空。
- `internal/llama` 只负责已验证的 UNIX socket 配置、上游 health/models/slots/chat HTTP、严格 SSE parser 和 typed Error，不拥有进程。
- `internal/artifact` 拥有输入音频流式写入、SHA-256、原子发布、UUID 请求目录清理，以及 `runtime-dir/output/<instance>/<request>/output.wav` 的 worker 输出发布和租约。
- `internal/wav` 提供真实 worker 与 fixture 共用的严格 RIFF PCM16 解码、流式检查和 writer。
- `internal/worker` 定义严格 v1 HTTP DTO、client 和进程服务器。主服务不 import C。
- `internal/websocket` 只负责 RFC 6455 握手、帧、分片、控制帧、掩码和 deadline，不拥有推理状态。
- `internal/httpapi` 只负责 HTTP、SSE、公开 WebSocket DTO、Credit 会话和统一错误映射。公开流只复用 `runtime.ChatStream`，不拥有 llama 执行槽。
- `cmd/omniruntime` 只负责 flag、进程启动和优雅停止。
- `cmd/omniruntime-worker` 是独立真实 Go+cgo worker，仅在 `sherpa_onnx && cgo` 标签下调用官方 C API。
- `cmd/omniruntime-fixture-worker` 是独立 ONNX fixture worker，只接受 `implementation=fixture-only`。
- `cmd/omniruntime-fixture-llama-server` 是独立 GGUF fixture llama-server，必须显式携带 `--fixture-only`，并实现 `/slots`。
- `workers/mlx-python` 是独立 VoxCPM2 worker，真实实现只负责本地模型加载、推理、取消和 WAV 发布；`fixture-only` 只用 Python 标准库。Python 不拥有 Go 业务状态，不下载模型。
- Go 只使用标准库。Web 不新增依赖，只读取同源 API。

## 真实性规则

- 禁止用 mock 下载、静态模型数据或模拟推理冒充真实能力。
- 正式文件只有大小和 SHA-256 均匹配时才是 `verified`。
- 活动下载或删除优先决定模型文件状态。没有活动任务时，文件全部通过校验才是 `downloaded`。
- 最近一次下载失败且文件未全部通过校验时，状态为 `download_failed`。取消不算失败。
- 下载先写入 `model-dir/.partial/<id>/`。只有校验通过才原子重命名到正式路径。
- 取消和进程中断保留可续传 partial。校验失败的 partial 必须删除，不能复用。
- 重启时把遗留 queued/running 任务标为 `service_restarted` 失败，不自动重放。
- 删除只处理 manifest 声明的文件、该模型 partial 目录和空目录。保留未知文件。
- ONNX Load 只有真实 worker `/v1/load` 成功且 health 的协议、manifest capability、ONNX、implementation 和实例 ID 匹配才 ready。TTS 还必须核对 load 采样率和 speaker 映射。GGUF Load 重新校验唯一 GGUF 文件，核对 llama-server health、`/v1/models` alias 和真实/fixture 版本。所有 Unload 幂等，必须确认进程 Wait。
- llama-server 使用 `/tmp/omniruntime-<instance-uuid>/s.sock`，目录 0700，固定 `--parallel 1` 并保留私有 `/slots`，禁止 `--no-slots`。进程环境只包含受控 PATH、TMPDIR、动态库路径和必要 fixture 开关。记录写失败必须 kill 加同步 Wait。重启通过 `ps` 核对 executable、完整 args 和唯一 alias，身份不符不得 kill。
- 主服务是唯一推理等待队列，使用 QueueTimeout 并计算 queue_ms。worker `max_concurrency=1`、`queue_capacity=0`；LLM 同样固定一个执行槽，reservation 上限为 1+QueueCapacity。
- 调用方取消或 inference timeout 后可以返回错误，但执行槽、reservation 和 artifact 必须等后台收敛后释放。ASR/TTS 等待 worker RPC。ChatStream 的唯一上游读取 goroutine 必须关闭响应体，并通过私有 `GET /slots` 确认唯一槽 `is_processing=false` 后释放 lease。正常公开 `[DONE]` 前也必须确认槽空闲。transient slots 错误不能提前释放；WaitDone 是另一最终边界。迟到事件不能发布。
- Unload 不在 active native decode 时销毁 recognizer。kill 加 Wait 是最终释放边界；load 失败、取消、delete 和 Close 都必须确认 reap。llama unload 先拒绝新 reservation，再 kill 加 Wait，最后等待 Idle。
- ready/loading/unloading 时禁止 download。delete 在同一任务内先安全停止并 reap worker，再删除文件。
- API 失败时显示真实错误和重试入口。未实现功能不能做成可点击按钮。
- 输入 artifact 只使用内部 UUID 请求目录。worker 解码前验证请求归属、普通文件、大小和 SHA-256。启动清理保留未知目录。
- TTS 输出由 worker 原子发布，主服务在 HTTP 200 前验证 UUID 归属、普通文件、25 MiB 大小上限、SHA-256 和流式 PCM16 WAV，并核对实际采样率与 load 一致。成功结果用租约转交 HTTP，Close 幂等清理；超时或取消在后台等待 RPC 收敛后删除迟到输出。unload 不删除仍在发送的已交付输出。
- 转写 multipart 拒绝重复、未知和未实现字段。language 必须与 load 配置一致，per-request runtime_options 只接受缺省、null 或空对象。
- speech JSON 拒绝重复、未知和尾随键值。input 非空白、无 NUL 且最多 4096 code point；voice 只接受 manifest voices；response_format 只支持 wav；speed 缺省 1，范围 0.25 到 4，显式 null 无效。
- chat JSON 最大 16 MiB，只支持显式 `stream:true`。content 支持字符串或最多 16 个 OpenAI 风格 text/image_url part；图片只接受 user 消息中的 PNG/JPEG base64 data URL，解码后单张最大 12 MiB，远程 URL 和非多模态模型均被拒绝。严格拒绝重复、未知、尾随 JSON、无效 UTF-8、NUL 和显式 null，runtime_options 只接受缺省、null 或空对象。公开首 chunk 为 assistant role 和空 content。真实 b13024 初始 role chunk 的 content:null 只允许出现在该初始 chunk。不得公开转发上游 ID、model、system_fingerprint、timings、usage 或扩展字段。
- 上游 SSE 单行和事件最大 1 MiB，支持任意 Read 分片、CRLF、注释和多 data 行。只允许一个 index 0 choice，finish_reason 只支持 stop 或 length。成功顺序为 finish chunk、唯一 `[DONE]` 和 EOF。HTTP 200 后错误只发送一个 error data 帧，不写 `[DONE]`，每次写出后 Flush 并设置 10 秒写 deadline。
- 公开 WebSocket 固定 `omniruntime.v1` 和 JSON protocol_version 1.0，一个连接只处理一个 GGUF LLM 请求。start 使用 manifest model，不接受客户端实例 ID；文本和图像消息复用 chat 校验。输出顺序为 accepted、text_delta、completed 或 error，sequence 从 1 连续递增。当前禁止音频二进制帧和 ASR/TTS 应用层伪流式。
- WebSocket 文本帧最大 16 MiB，初始和未偿 Credit 最大 16 MiB。Credit 按 UTF-8 字节扣除，额度不足时停止拉取 ChatStream，10 秒未恢复返回 backpressure_timeout。start、Credit 和写操作均有 10 秒期限。客户端 deadlines 不超过 600000 ms，并与服务配置取较短值。
- WebSocket 取消、断连、背压超时和写失败只调用 ChatStream.Close，不直接释放 lease。完成或错误终态后以 1000 关闭；协议关闭码为 4000 至 4003。Go 只使用标准库实现 RFC 6455，不新增 WebSocket 依赖。
- fixture 页面必须明示实现为 fixture-only，不存储音频或文本。
- 默认测试使用临时目录和小文件本地上游，不访问公网。

## 开发命令

在 macOS arm64 上启动完整本地服务。

```sh
scripts/run-local.sh
```

脚本可从任意当前目录调用。它准备 `third_party/sherpa-onnx/` 和 `third_party/llama.cpp/`，构建 `bin/omniruntime-worker` 和 `bin/omniruntime`，构建 standalone Web，并以前台方式运行 Go 和 Web。`OMNIRUNTIME_GO_PORT` 和 `OMNIRUNTIME_WEB_PORT` 分别设置 Go 和 Web 端口。启动只准备真实推理能力，不自动下载或加载模型。

按 Ctrl-C 停止，或在另一个终端运行。

```sh
scripts/stop-local.sh
```

停止脚本必须保持幂等。只允许根据 `data/local/web.pid` 和 `data/local/go.pid` 停止命令身份匹配的仓库内进程，先停 Web，再等待 Go 优雅关闭并回收 worker。禁止按全局进程名终止服务。

在仓库根目录运行默认验收。

```sh
scripts/verify.sh
```

脚本可从任意当前目录调用。它检查 Go 和 Web 构建，启动本地上游、真实 Go、独立 ASR/TTS fixture worker、独立 fixture llama-server 与 standalone 服务，验收下载、续传、取消、加载、两次同实例 ASR/TTS/LLM 推理、真实 WAV、chat stream:true SSE、WebSocket Credit 背压、参数错误、取消后槽复用、输出清理、卸载、删除、重启恢复、REST、SSE 和 WebSocket。失败时保留日志和 partial 文件。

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

仅启动模型管理服务。未传对应真实后端时 load 返回 `worker_unavailable`。真实 ASR/TTS 需要准备 `bin/omniruntime-worker` 并传入 `-worker-binary`。真实 GGUF LLM 需要准备 `third_party/llama.cpp/llama-server` 并传入 `-llama-binary`。

```sh
go run ./cmd/omniruntime \
  -listen 127.0.0.1:8080 \
  -manifest-dir models/manifests \
  -model-dir data/models \
  -task-dir data/tasks \
  -artifact-dir data/artifacts \
  -runtime-dir data/runtime
```

在 `web/` 运行 Web 检查。

```sh
pnpm install
pnpm lint
OMNIRUNTIME_API_URL=http://127.0.0.1:8080 pnpm build
```

standalone rewrites 在构建时固化 Go 地址。Go 地址变化后需要重新构建。

真实 SenseVoice ASR、Kokoro TTS、Qwen3.5/MiniCPM-V 多模态 GGUF LLM 和 VoxCPM2 MLX TTS 是独立验收。默认验收不会运行它们。sherpa-onnx 使用官方 v2.0.3 完整 shared 包，no-tts 包虽导出符号但 native TTS 为不可用 stub。llama.cpp 固定 b13024、commit `2ed8d0971bdc7b488dd58d21fd6ce1a0dc2b5737` 和 macOS arm64 归档 SHA-256。VoxCPM2 使用 `.venv-mlx` 和本地五文件 manifest，Python 进程 offline，真实验收不重复下载权重。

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

## 交付要求

交付说明列出实际运行的命令和结果。未运行的检查明确写为未运行。不要声称已经实测真实模型下载或推理，除非对应真实验收已经运行并通过。
