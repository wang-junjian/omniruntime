# 任务 003：第一个真实推理闭环

## 目标

实现 `docs/design.md` 阶段 3。为已下载的 `sensevoice-small-onnx` 提供真实常驻加载、同步 WAV 转写、卸载、安全删除和 Playground。主服务通过独立 Go+cgo worker 调用 sherpa-onnx C API，不直接链接原生库。

## 范围

- `download/load/unload/delete` 四类异步控制任务。
- 每模型实例一个受监督 worker 进程，通过本机 HTTP/1.1 JSON 通信。
- `POST /v1/audio/transcriptions` 非流式转写。
- `json`、`text`、`verbose_json` 响应。
- 主服务拥有有界推理等待队列，默认 `max_concurrency=1`、`queue_capacity=8`。
- 输入 artifact 流式写入、SHA-256、原子发布和 RPC 收敛后的最终清理。
- 真实 worker 与 fixture 共用严格 RIFF PCM16 WAV 解码和 artifact 完整性校验。
- 独立 fixture worker 验证编排；真实 worker 仅在 `sherpa_onnx && cgo` 标签下编译。
- Web 模型页加载/卸载、任务页四种任务、Playground 上传和真实指标。

## 非目标

- TTS、LLM、模型搜索、WebSocket 流、VAD、diarization、音频转码。
- 多实例池、自动重载、自动重放推理。
- 默认验收访问公网或运行真实 SenseVoice。

## 验收

1. `scripts/verify.sh` 保留全部阶段 2 回归。
2. 默认集成验收构建 fixture worker，完成 download/load/两次同实例 infer/unload/delete，并检查真实 implementation、指标、非法 WAV、artifact 清理和 standalone Playground。
3. `internal/runtime` 行为测试覆盖 queue full、queue timeout、inference timeout 后清理时机、worker crash、load failure/cancellation reap 和 active inference 的 unload 清理。
4. `internal/artifact`、`internal/worker`、`internal/httpapi` 和 `internal/wav` 覆盖 UUID 路径、摘要、协议关联、严格 multipart 和 WAV chunk 边界。
5. `scripts/build-onnx-worker.sh` 必须完成真实 cgo 编译，并通过 `otool` 检查绝对 LC_RPATH。
6. 真实模型验收由 `scripts/verify-real-onnx-asr.sh` 独立执行，记录模型 revision、sherpa v2.0.3、硬件、音频 SHA、两次同实例结果与耗时，并断言 unload PID 退出、runtime stopped 和 artifact 清理。
7. 只有真实模型脚本通过才能声明 SenseVoice 已实测。默认验收不运行真实模型。

2026-12-01 已运行默认离线验收、真实 cgo 构建、真实模型脚本和 Chrome Playground 验收。真实 REST、同实例复用、卸载和浏览器上传通过。公网下载组合尝试因上游连接失败未通过，随后使用同 revision 的预置模型完成真实 ASR 脚本。实际命令、结果和限制见 [阶段 3 验收记录](../docs/acceptance/003-onnx-asr.md)。
