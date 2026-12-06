# 阶段 5 GGUF LLM 验收记录

日期：2026-12-06

## 范围

默认验收使用本地小文件和独立 fixture llama-server。真实 Qwen、SenseVoice 和 Kokoro 使用固定 revision 的本地预置模型。Go 在每次加载前重新校验声明文件的大小和 SHA-256。预置模型模式不执行公网模型下载分支。

## 默认验收

以下命令在当前 macOS arm64 工作区实际运行并通过。

| 检查 | 结果 |
| --- | --- |
| `go test -count=1 ./...` | 全部 Go 包通过 |
| `go test -race -count=1 ./...` | 全部 Go 包通过，包括 LLM 生命周期、取消和槽复用测试 |
| `go vet ./...` | 通过 |
| 四个 `cmd/omniruntime*` Go 构建 | 通过 |
| `git diff --check` | 通过 |
| Web `pnpm lint` | 通过 |
| Web `OMNIRUNTIME_API_URL=http://127.0.0.1:18080 pnpm build` | 通过，由 `scripts/verify.sh` 执行 |
| `scripts/verify.sh` | 阶段 0 至 5 默认验收通过 |

默认集成验收覆盖 tiny GGUF 下载、加载、两次同实例 SSE、严格参数错误、首增量后取消、私有 `/slots` 收敛、槽复用、卸载、删除和 standalone 同源流式转发。阶段 0 至 4 的下载、续传、取消、重启恢复、ASR、TTS、REST 和 SSE 回归同时通过。

### 验收脚本修正

首次运行 `scripts/verify.sh` 时，当前 shell 未设置 UTF-8 locale。Ruby 按 US-ASCII 解析包含中文的内联脚本和 OpenAPI 文件，验收在 OpenAPI 检查处停止。脚本现显式使用 UTF-8 外部编码，并为内联 Ruby 源码声明 UTF-8。随后完整重跑通过。

首次运行真实 Qwen 脚本时，Node.js 25 拒绝同时包含 CommonJS `require` 和 top-level await 的内联脚本。脚本现使用 `--input-type=module` 和 ES module import。随后完整重跑通过。两处修正都没有放宽验收断言。

## 真实 Qwen GGUF LLM

实际运行：

```sh
OMNIRUNTIME_REAL_MODEL_DIR="$PWD/data/real-models" \
scripts/verify-real-gguf-llm.sh
```

结果：退出码 0。

- GGUF 为 491400032 字节，SHA-256 为 `74a4da8c9fdbcd15bd1f6d01d621410d31c6fc00986f5eb687824e7b93d7a9db`。
- llama-server 报告 build 13007、commit `8f50b1db9`，与固定 b13007 版本一致。
- 实例为 `a31fa1c5-743d-4ecd-854b-ba80fae7013e`，llama-server PID 为 52189。
- 第一次正常流返回 142 个公开 chunk、789 个 Unicode code point。第二次正常流返回 144 个公开 chunk、802 个 Unicode code point。
- 两次正常流复用同一实例。公开首 chunk 为 assistant role 和空 content，未转发上游扩展元数据。
- 另一次请求在首增量后取消。私有 `/slots` 从 `is_processing=true` 回到 `false`，随后同实例请求成功。
- 卸载后 PID 52189 已退出，进程记录和 socket 目录已删除，runtime 为 `stopped`。

## 真实 Kokoro TTS 回归

实际运行：

```sh
OMNIRUNTIME_REAL_MODEL_DIR="$PWD/data/models" \
scripts/verify-real-onnx-tts.sh
```

结果：退出码 0。实例为 `258479b9-1833-4039-a026-1bcefdc2823e`，worker PID 为 53135。

| 次序 | 采样率 | PCM16 samples | 音频时长 | WAV 字节 | 原生推理 |
| --- | ---: | ---: | ---: | ---: | ---: |
| 1 | 24000 Hz | 58144 | 2422 ms | 116332 | 1928 ms |
| 2 | 24000 Hz | 57953 | 2414 ms | 115950 | 1902 ms |

两次请求复用同一实例，WAV 结构、非零采样、Content-Length 和 SHA-256 均通过脚本校验。卸载后 PID 53135 已退出，runtime 为 `stopped`，artifact 清理完成。

## 真实 SenseVoice ASR 回归

测试音频来自 manifest 固定的模型 revision。其 SHA-256 为 `b77f1794fe374a0ba1ee1dc458bfaf9349496cbbfc32780c50ba3c5a7ad8e373`，字节数为 178988。

实际运行：

```sh
OMNIRUNTIME_REAL_MODEL_DIR="$PWD/data/models" \
OMNIRUNTIME_REAL_WAV="$PWD/data/real-models/_fixtures/zh.wav" \
OMNIRUNTIME_REAL_EXPECTED_TEXT='开饭时间早上9点至下午5点。' \
scripts/verify-real-onnx-asr.sh
```

结果：退出码 0。实例为 `e93879e6-d962-456f-a1d3-86458ea7ef01`，worker PID 为 53738。两次转写均返回 `开饭时间早上9点至下午5点。`，`input_audio_ms` 均为 5592。原生推理分别为 78 ms 和 73 ms。卸载后 PID 53738 已退出，runtime 为 `stopped`，artifact 清理完成。

## 验收边界

上述毫秒数只是本次功能观察，不是性能基准。真实模型质量、内存、长上下文和并发性能未评测。本轮复用已校验的本地模型，没有声称完成真实公网模型下载分支验收。
