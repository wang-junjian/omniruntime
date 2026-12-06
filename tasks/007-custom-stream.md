# 阶段 7：自定义流式管道

## 目标与边界

在 `GET /v1/audio/stream` 提供 `omniruntime.v1` WebSocket 接口。复用主服务直接监督的真实 llama-server 流，验证增量输出、Credit 背压、取消、超时、异常断连和执行槽恢复。

本阶段只公开 GGUF LLM 文本流。非流式 ASR/TTS 不得包装成模型原生流式能力。不实现音频二进制输入、流式 ASR、流式 TTS、OpenAI Realtime、Chat Playground、多实例池、自动重放或 worker v1 `/v1/stream`。不修改 `docs/design.md`。

## 公开契约

- WebSocket 子协议为 `omniruntime.v1`，JSON `protocol_version` 为 `1.0`。一个连接只处理一个请求。
- 客户端先发送 `start`，声明 request UUID、幂等键、manifest model、`capability:"llm"`、文本 messages、标准聊天参数、空 runtime_options、deadlines 和初始 Credit。
- 服务端发送 `accepted`、零个或多个 `text_delta`，最后发送一个 `completed` 或 `error`。应用帧 sequence 从 1 开始连续递增。
- `start` 使用 manifest model，不接收客户端指定的实例 ID。服务端在 `accepted` 中返回真实实例 ID，后续控制帧必须匹配请求和实例。
- 初始 Credit 和未偿 Credit 上限均为 16 MiB。文本帧上限为 1 MiB。每个文本增量按 UTF-8 字节数扣除 Credit。
- Credit 不足时暂停拉取上游，不丢弃或无限缓存增量。持续 10 秒额度不足返回 `backpressure_timeout`。底层写 deadline 同样为 10 秒。
- 客户端 deadlines 为正整数且不超过 600000 ms。服务端采用客户端值与自身配置中的较短值。
- `cancel` 和断连只请求取消。原 llama-server 读取 goroutine 仍需关闭响应体并确认 `/slots` 空闲后释放执行槽。
- `completed.output.finish_reason` 保留 stop 或 length，指标包含 queue、inference 和首个输出耗时。错误终态不发送 `completed`。
- 帧结构、顺序或关联 ID 错误使用 4001，版本错误使用 4000，帧或 Credit 超限使用 4002，start 超时使用 4003。推理终态后以 1000 关闭。

完整帧形状见 `docs/worker-protocol.md` 第 15 节和 `docs/api/openapi.yaml`。

## 实现边界

- `internal/websocket` 只实现 RFC 6455 握手、掩码、分片、控制帧、大小上限和写 deadline，不拥有推理状态。
- `internal/httpapi` 严格解析公开 DTO，拥有单连接会话状态机和 Credit，不复制 llama-server 进程或执行槽所有权。
- `internal/runtime` 继续拥有唯一上游读取 goroutine 和 `executionLease`。公开 WebSocket 不绕过 `ChatStream`。
- Go 和默认验收均不新增第三方依赖。

## 验收

1. 先运行失败的公开握手和 Credit 行为测试，再实现功能。
2. 覆盖真实 fixture 增量、Credit 不足暂停与恢复、背压超时、取消、断连、上游异常和槽复用。
3. 覆盖客户端 deadlines、子协议错误、控制帧顺序、Credit 上限、掩码、分片、Ping/Pong 和扩展长度。
4. 默认集成脚本直接连接真实 Go，验收完整文本、连续序号、取消后的 queue_full 和同实例恢复。
5. 完整运行 Go、race、vet、build、Web 和默认验收。真实模型 WebSocket 验收使用已有本地 Qwen，不重复下载模型。

实际命令和结果写入 `docs/acceptance/007-custom-stream.md`。fixture 通过不代表真实模型已经通过 WebSocket 验收。
