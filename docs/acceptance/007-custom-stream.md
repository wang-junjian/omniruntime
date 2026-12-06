# 阶段 7 自定义流式管道验收记录

日期：2026-12-06

## 范围与实现边界

本阶段公开 `GET /v1/audio/stream`，使用 WebSocket 子协议 `omniruntime.v1` 和 JSON `protocol_version=1.0`。当前只复用主服务直接监督的真实 GGUF llama-server 流，提供 LLM 文本增量、Credit 背压、取消、deadlines、异常断连和执行槽恢复。

一个连接只处理一个请求。服务端发送 `accepted`、零个或多个 `text_delta`，最后发送一个 `completed` 或 `error`；sequence 从 1 开始连续递增。初始和未偿 Credit 上限均为 16 MiB，文本帧上限为 1 MiB，Credit 按 UTF-8 字节扣除。额度不足持续 10 秒返回 `backpressure_timeout`，底层写 deadline 同样为 10 秒。

网络边界集中处理 Upgrade、严格 JSON、掩码、分片、控制帧和大小限制；`internal/httpapi` 的单连接会话状态机拥有应用帧顺序和 Credit；`internal/runtime.ChatStream` 与原执行租约继续唯一拥有上游读取和 llama-server 槽位收敛。取消、断连、背压超时和写失败不绕过该所有权。

本阶段不实现流式 ASR/TTS、音频二进制输入、OpenAI Realtime、Chat Playground、多实例池、自动重放或 worker v1 `/v1/stream`，也没有把非流式 ASR/TTS 包装成模型原生流式能力。`docs/design.md` 未修改。

## TDD 与行为覆盖

实现前先运行公开握手行为测试：WebSocket Upgrade 返回 `404 Not Found`，普通 GET 返回 `route_not_found`。实现后同一批测试通过。

最终复核另补“首个增量前排队 Credit 超过未偿上限”测试。修复前服务端错误地先发送 sequence 2 的 `text_delta`，而不是以 4002 关闭；修复后在处理该上游增量前统一入账已排队控制帧，测试通过。测试客户端的 Ping/Pong 写帧辅助也改为返回真实错误，不再构造空 `testing.T`。

Go 测试和默认集成实际覆盖：

- 真实 fixture 文本增量、连续 sequence、Credit 不足暂停与恢复、10 秒背压超时。
- 提前 Credit 的入账与超限、初始 Credit 超限、协议版本和首帧顺序错误。
- 客户端 inference deadline、取消、异常断连、上游失败和取消后的执行槽复用。
- RFC 6455 掩码、分片、Ping/Pong、扩展长度、未掩码输入和消息大小上限。
- 默认脚本使用 Node 原生 WebSocket 直接连接真实 Go，验收完整文本、Credit 恢复、取消后的 `queue_full` 和同实例恢复。

## 默认离线验收

在仓库根目录实际运行：

```sh
PATH=/opt/homebrew/bin:$PATH go test -count=1 ./...
PATH=/opt/homebrew/bin:$PATH go test -race -count=1 ./...
PATH=/opt/homebrew/bin:$PATH go vet ./...
PATH=/opt/homebrew/bin:$PATH go build ./cmd/omniruntime ./cmd/omniruntime-fixture-worker ./cmd/omniruntime-fixture-llama-server ./cmd/omniruntime-worker
PATH=/opt/homebrew/bin:$PATH scripts/verify.sh
bash -n scripts/verify.sh scripts/verify-real-gguf-llm.sh
node --check scripts/verify-flow.mjs
git diff --check
```

结果：以上命令退出码均为 0。

`scripts/verify.sh` 同时完成 Go 格式、测试、vet 和构建，Web lint 与 standalone build，OpenAPI 16 个路径的本地引用检查，以及阶段 0 至 7 的默认回归。默认验收只使用本地小文件、fixture worker 和 fixture llama-server，不下载或加载真实模型。

## 真实 Qwen GGUF LLM 验收

复用已有本地模型，没有重新下载权重。实际运行：

```sh
PATH=/opt/homebrew/bin:$PATH \
OMNIRUNTIME_REAL_MODEL_DIR="$PWD/data/real-models" \
scripts/verify-real-gguf-llm.sh
```

结果：退出码 0。

- GGUF 文件为 491,400,032 字节，固定 manifest SHA-256 校验通过。
- llama.cpp 为 b13007，commit `8f50b1db9a53059029f35bb6ae0084c01cee7b0b`。
- 实例为 `3bb0bbd2-c088-455a-a68c-1a3fe236eb70`，llama-server PID 为 73170。
- SSE 正常流、首增量后取消、私有 `/slots` 恢复 idle 和第二次同实例流全部通过。
- 两次真实 WebSocket 完整流在 `accepted` 后均为 143 个应用帧、802 个 Unicode code point。初始 Credit 为 0，`accepted` 后提供 1 MiB Credit；连续 sequence、UTF-8 `byte_length`、完成帧和 1000 关闭均通过。
- WebSocket 首增量后发送 `cancel`，收到 `cancelled` 错误终态；唯一 llama-server 槽恢复 `is_processing=false`，随后同实例第二次完整流成功。
- 卸载后 PID 73170 已退出，进程记录和 socket 目录已删除，runtime 为 `stopped`。

上述帧数、文本长度和耗时指标只是本次功能观察，不是性能基准。预置模型模式没有验收公网模型下载分支。

## 未覆盖与非目标

- fixture 与真实 Qwen 均已实际运行；真实结果仅覆盖本机 llama.cpp GGUF LLM 文本流。
- 未测试浏览器 WebSocket 代理，也没有实现 Chat Playground。
- 未实现或验收流式 ASR、流式 TTS、音频二进制输入、OpenAI Realtime 和 worker v1 `/v1/stream`。
- 未实现断线自动重放；一个 WebSocket 连接不会迁移或恢复已有推理请求。
- 未评测长上下文、高并发、跨平台、峰值内存或模型生成质量。
