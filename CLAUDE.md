# OmniRuntime 开发规则

## 当前范围

当前交付包含阶段 0 契约、阶段 1 基础骨架、阶段 2 模型管理、阶段 3 真实 ASR 闭环和阶段 4 Kokoro TTS。实现真实 HTTP 下载、断点续传、有限重试、取消、持久化任务、SSE、加载、卸载、删除、重启恢复、独立 worker ASR/TTS 推理、管理页面和独立 TTS Playground。

不要实现 LLM、模型搜索、WebSocket 流、VAD、diarization、音频转码、音色克隆、流式 TTS 或多实例池。加载与卸载通过真实 worker 协议完成；未配置真实 worker 时返回 `worker_unavailable`，不假成功。

`docs/design.md` 定义产品方向。`tasks/004-kokoro-tts.md` 定义当前验收范围。不要修改 `docs/design.md` 来扩大当前范围。

## 数据与架构

- Go 是模型状态的唯一所有者。
- `internal/manifest` 严格校验外部 JSON。业务代码只接收已验证类型。
- `internal/model` 拥有不可变注册表和正式文件观察。每次查询都重新计算大小和 SHA-256。
- `internal/task` 拥有任务状态机、每模型活动任务索引、有界队列、取消、持久化和订阅。Kind 为 download/load/unload/delete。
- `internal/control` 组合注册表、任务管理器与 runtime.Manager，执行下载、加载、卸载和删除。
- `internal/download` 负责上游 URL、真实 HTTP、partial 文件和校验后原子发布。
- `internal/runtime` 拥有 worker 进程、实例 ID、运行状态、主服务推理队列和执行槽。唯一 `runInference` 拥有租约、RPC 收敛与已提交输入的最终清理。`Manager.Synthesize` 在交接前验证输出 WAV，成功输出租约由 HTTP 响应 Close。重启 map 为空。
- `internal/artifact` 拥有输入音频流式写入、SHA-256、原子发布、UUID 请求目录清理，以及 `runtime-dir/output/<instance>/<request>/output.wav` 的 worker 输出发布和租约。
- `internal/wav` 提供真实 worker 与 fixture 共用的严格 RIFF PCM16 解码、流式检查和 writer。
- `internal/worker` 定义严格 v1 HTTP DTO、client 和进程服务器。主服务不 import C。
- `internal/httpapi` 只负责 HTTP、SSE 和统一错误映射。
- `cmd/omniruntime` 只负责 flag、进程启动和优雅停止。
- `cmd/omniruntime-worker` 是独立真实 Go+cgo worker，仅在 `sherpa_onnx && cgo` 标签下调用官方 C API。
- `cmd/omniruntime-fixture-worker` 是独立 fixture worker，只接受 `implementation=fixture-only`。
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
- Load 只有真实 worker `/v1/load` 成功且 health 的协议、manifest capability、ONNX、implementation 和实例 ID 匹配才 ready。TTS 还必须核对 load 采样率和 speaker 映射。Unload 幂等，必须确认进程 Wait。
- 主服务是唯一推理等待队列，使用 QueueTimeout 并计算 queue_ms。worker `max_concurrency=1`、`queue_capacity=0`。
- 调用方取消或 inference timeout 后可以返回错误，但执行槽、reservation 和 artifact 必须等后台 worker RPC 收敛后释放。迟到结果不能发布。
- Unload 不在 active native decode 时销毁 recognizer。kill 加 Wait 是最终释放边界；load 失败、取消、delete 和 Close 都必须确认 reap。
- ready/loading/unloading 时禁止 download。delete 在同一任务内先安全停止并 reap worker，再删除文件。
- API 失败时显示真实错误和重试入口。未实现功能不能做成可点击按钮。
- 输入 artifact 只使用内部 UUID 请求目录。worker 解码前验证请求归属、普通文件、大小和 SHA-256。启动清理保留未知目录。
- TTS 输出由 worker 原子发布，主服务在 HTTP 200 前验证 UUID 归属、普通文件、25 MiB 大小上限、SHA-256 和流式 PCM16 WAV，并核对实际采样率与 load 一致。成功结果用租约转交 HTTP，Close 幂等清理；超时或取消在后台等待 RPC 收敛后删除迟到输出。unload 不删除仍在发送的已交付输出。
- 转写 multipart 拒绝重复、未知和未实现字段。language 必须与 load 配置一致，per-request runtime_options 只接受缺省、null 或空对象。
- speech JSON 拒绝重复、未知和尾随键值。input 非空白、无 NUL 且最多 4096 code point；voice 只接受 manifest voices；response_format 只支持 wav；speed 缺省 1，范围 0.25 到 4，显式 null 无效。
- fixture 页面必须明示实现为 fixture-only，不存储音频或文本。
- 默认测试使用临时目录和小文件本地上游，不访问公网。

## 开发命令

在 macOS arm64 上启动完整本地服务。

```sh
scripts/run-local.sh
```

脚本可从任意当前目录调用。它准备 `third_party/sherpa-onnx/`，构建 `bin/omniruntime-worker` 和 `bin/omniruntime`，构建 standalone Web，并以前台方式运行 Go 和 Web。`OMNIRUNTIME_GO_PORT` 和 `OMNIRUNTIME_WEB_PORT` 分别设置 Go 和 Web 端口。启动只准备真实推理能力，不自动下载或加载模型。

按 Ctrl-C 停止，或在另一个终端运行。

```sh
scripts/stop-local.sh
```

停止脚本必须保持幂等。只允许根据 `data/local/web.pid` 和 `data/local/go.pid` 停止命令身份匹配的仓库内进程，先停 Web，再等待 Go 优雅关闭并回收 worker。禁止按全局进程名终止服务。

在仓库根目录运行默认验收。

```sh
scripts/verify.sh
```

脚本可从任意当前目录调用。它检查 Go 和 Web 构建，启动本地上游、真实 Go、独立 ASR/TTS fixture worker 与 standalone 服务，验收下载、续传、取消、加载、两次同实例 ASR/TTS 推理、真实 WAV、speech 参数错误、输出清理、卸载、删除、重启恢复、REST 和 SSE。失败时保留日志和 partial 文件。

手动运行 Go 检查。

```sh
gofmt -w cmd internal
go test ./...
go test -race ./...
go vet ./...
go build ./cmd/omniruntime
go build ./cmd/omniruntime-fixture-worker
go build ./cmd/omniruntime-worker
```

仅启动模型管理服务。未传 `-worker-binary` 时 load 返回 `worker_unavailable`。真实 ASR/TTS 需要先准备 `bin/omniruntime-worker`，并传入 `-worker-binary bin/omniruntime-worker`。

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

真实 SenseVoice ASR 和 Kokoro TTS 是独立验收。默认验收不会运行它们。sherpa-onnx 使用官方 v2.0.3 完整 shared 包，no-tts 包虽导出符号但 native TTS 为不可用 stub。

```sh
scripts/verify-real-download.sh
scripts/fetch-sherpa-onnx.sh
scripts/build-onnx-worker.sh
scripts/verify-real-onnx-asr.sh
scripts/verify-real-onnx-tts.sh
```

## 交付要求

交付说明列出实际运行的命令和结果。未运行的检查明确写为未运行。不要声称已经实测真实模型下载或推理，除非对应真实验收已经运行并通过。
