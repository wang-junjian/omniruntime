# 阶段 5：GGUF LLM

## 目标

保留阶段 0 至 4 的全部行为。主服务直接监督真实 llama-server，并通过 `POST /v1/chat/completions` 提供真实 `stream: true` SSE。默认验收只使用本地小文件和独立 fixture llama-server，不访问公网。

不实现非流式聊天、Chat Playground、WebSocket、工具调用、多实例池、内部适配 worker 或内部 NDJSON/SSE。不修改 `docs/design.md`。

## 模型契约

真实模型 ID 为 `qwen2.5-0.5b-instruct-q4_k_m-gguf`。manifest 固定 `Qwen/Qwen2.5-0.5B-Instruct-GGUF` revision `9217f5db79a29953eb74d5343926648285ec7e67`，文件为 `qwen2.5-0.5b-instruct-q4_k_m.gguf`，大小 491400032 字节，SHA-256 为 `74a4da8c9fdbcd15bd1f6d01d621410d31c6fc00986f5eb687824e7b93d7a9db`。

实现为 `llama.cpp`，runtime 为 `gguf`，layout 为 `gguf-single-file`。默认线程数 4，上下文 4096，provider 为 CPU，磁盘 469 MiB。未实测 RAM，不声明 `ram_mb`。

`gguf-single-file` 只要求 manifest 声明恰好一个 `.gguf` 文件。通用 parser 不把全部 LLM 永久限制为 GGUF。

## 公开 API

`POST /v1/chat/completions` 只接受 UTF-8 `application/json`，body 最大 1 MiB。专用 parser 拒绝未知字段、重复键、尾随 JSON、无效 UTF-8、NUL 和显式 null。`runtime_options` 允许缺省、null 或空对象。

- `model` 精确匹配 manifest ID。
- `messages` 包含 1 至 64 项。role 为 system、developer、user 或 assistant，content 只接受字符串。至少一项 content 非空白。
- `stream` 必须显式为 true。缺省或 false 返回 `capability_unsupported`。
- `temperature` 为 0 至 2 的有限数值，`top_p` 为 0 至 1 的有限数值。
- `max_tokens` 为不超过 int32 上限的正整数。
- `stop` 为一个非空字符串或最多四个非空字符串。
- 已知但未实现的工具、多模态和其他 OpenAI 字段返回 `capability_unsupported`。

成功响应使用 `text/event-stream; charset=utf-8`，携带请求 ID、实例 ID、queue_ms 和 implementation 头。公开 ID 为 `chatcmpl-<request-uuid>`，created 和 model 由主服务固定。首个 delta role 为 assistant。真实 b13007 首个 role chunk 的 `content:null` 只允许出现在初始 role chunk，公开首 chunk 仍发送 `content:""`。后续 content 必须是字符串或缺省。内容增量按上游顺序发送，成功终态为 finish chunk、唯一 `[DONE]` 和 EOF。finish_reason 只支持 stop 或 length。上游 `system_fingerprint` 字符串和 finish timings 对象可以校验后忽略，不得公开转发。

HTTP 200 前使用统一 JSON error。200 后发送一个只含现有 error 对象的 data 帧，不发送 `[DONE]`。调用方断开后不写错误。每次写出后 Flush，写 deadline 为 10 秒。

## 进程与上游边界

主服务在 load 前用 `worker.ResolveModelFile` 重新验证唯一 GGUF 普通文件、大小和 SHA-256。真实与 fixture 使用相同的 llama-server 参数，fixture 额外要求 `--fixture-only`。真实实现不得回退到 fixture。

llama-server 使用 `/tmp/omniruntime-<instance-uuid>/s.sock`。目录权限为 0700，路径冲突即失败。进程参数固定模型、实例 alias、线程、上下文、一个 slot、CPU 和无 UI。必须保留默认私有 `/slots`，禁止使用 `--no-slots`。进程环境只包含受控 PATH、TMPDIR、动态库路径和必要的 fixture 测试开关。

load 轮询 `/health`，并要求 `/v1/models` 只返回 instance UUID。models 响应有界解析，允许其他只读元数据。真实版本通过有界 `llama-server --version` 获取，fixture 版本必须明确为 fixture-only。进程提前退出、身份不匹配、超时或取消都触发 kill 加 Wait。

进程记录原子写入 `runtime-dir/process/<instance>.json`，包含版本、PID、实例 ID、canonical executable、完整 args 和 socket dir。`cmd.Start` 成功后先写记录，再启动 Wait goroutine。记录写失败立即 kill 并同步 Wait。重启严格核对记录和 `ps` 身份。身份不符不得 kill，启动失败并保留记录。

`internal/llama` 只拥有上游 HTTP/SSE 和 typed Error。`runtime.Instance` 使用私有 `instanceBackend` 判别 worker-v1 或直接 llama。公开 DTO、`runtime.ChatRequest` 和 `llama.ChatRequest` 分离。

上游 SSE 单行和单事件最大 1 MiB，支持任意 Read 分片、CRLF、注释和多个 data 行。parser 校验 object、实例 alias、单个 index 0 choice、首 assistant role、finish 和 DONE 顺序。主服务不转发上游 ID、model、timings、usage 或扩展字段。

## 并发与清理

提取 `executionLease` 统一执行槽和 reservation 所有权。现有 `runInference` 保持 ASR 输入清理、TTS 输出租约和 RPC 收敛顺序，不改 `outputDelivery`。

`runtime.ChatStream` 是容量为 1 的拉取式流。唯一上游读取 goroutine 在响应体关闭并退出后释放 lease。`Close` 幂等取消，不直接释放资源。`Done` 只在读取 goroutine 和 lease 都收敛后关闭。事件与取消同时就绪时再次检查取消，迟到事件不得发布。

LLM 固定 MaxConcurrency 为 1。InferTimeout 从取得执行槽开始，覆盖响应头和完整流。queue_ms 只计算等待执行槽时间。取消、总超时、下游写失败和 Close 只发起取消。正常公开 `[DONE]` 前，以及取消、超时和写失败后的后台清理，必须通过私有 `GET /slots` 确认唯一槽 `is_processing=false`，再释放 lease。transient slots 错误不能让租约提前释放，无法确认时保持租约直到状态恢复或 unload 杀死进程。WaitDone 是停止轮询的另一最终边界。fixture 忽略断连开关必须证明 handler 未退出时槽不释放。Unload 和 Delete 先拒绝新 reservation，再 kill 加 Wait，等待 Idle 后删除实例。主服务重启 map 为空。

## llama.cpp 固定事实

- tag：`b13007`
- commit：`8f50b1db9a53059029f35bb6ae0084c01cee7b0b`
- asset：`llama-b13007-bin-macos-arm64.tar.gz`
- size：17078784 字节
- SHA-256：`0b1f700ab0f40d4f147078c601a772503c4b70c02e93bff38b697917c6bbb60d`
- 归档根目录：`llama-b13007`

fetch 脚本校验摘要并保留全部同目录动态库，安装到 `third_party/llama.cpp/`。真实 GGUF 验收使用独立脚本。

## 验收

1. manifest、公开 chat parser、上游 DTO 和严格 SSE parser 测试。
2. 提取 executionLease 后运行全部 ASR/TTS 测试。
3. 覆盖 llama load 失败、取消、记录写失败、身份不符不误杀、unload、delete、Close 和重启。
4. 覆盖首增量早于完整生成、两次同实例、queue full/timeout、首前后取消、总超时、写失败、崩溃、迟到事件和槽复用。
5. 默认验收增加 tiny LLM 下载、加载、真实分段 SSE、参数错误、取消后复用、卸载、删除和 standalone 同源流式检查。
6. 完整运行 Go/race/vet/build、Web lint/build 和默认验收。
7. 主会话单独运行真实 Qwen 两次同实例流式与取消，再运行真实 SenseVoice 和 Kokoro 回归。

实际命令和结果写入 `docs/acceptance/005-gguf-llm.md`。只有实际通过的检查才能标记通过。fixture 成功不代表真实 LLM 已验收。
