# 阶段 4 Kokoro TTS 验收记录

日期：2026-12-02

环境：macOS 26.5.2，arm64。sherpa-onnx v2.0.3 官方完整 `osx-arm64-shared` 包。真实 worker 构建到 `/tmp/omniruntime-stage4-worker/omniruntime-worker`。

## 默认离线验收

实际运行：

```sh
gofmt -w cmd internal
go test -count=1 ./...
go test -race -count=1 ./...
go vet ./...
scripts/build-onnx-worker.sh \
  /tmp/omniruntime-sherpa-full-extract.k2Pbss/sherpa-onnx-v2.0.3-osx-arm64-shared \
  /tmp/omniruntime-stage4-worker
scripts/verify.sh
```

结果：

- 非缓存 `go test -count=1 ./...` 全部通过。
- 非缓存 `go test -race -count=1 ./...` 全部通过，包括 ASR/TTS 生命周期、迟到输出、输出租约和响应提前 EOF 测试。
- `go vet ./...` 通过。
- 真实 `sherpa_onnx && cgo` worker 构建通过，完整包必要 TTS 符号检查通过。链接器仅报告重复 rpath 警告。
- `scripts/verify.sh` 最终重跑通过。它完成 gofmt、Go test/vet、Go 与 fixture 构建、Web lint、OpenAPI 16 个路径及本地引用检查、standalone Web 构建和真实本地集成。
- 保留的 ASR 下载断流重试、Range 续传、取消、重启恢复、SSE、两次同实例转写、卸载和删除全部通过。
- 新增 TTS fixture 下载/加载、两次同实例 24 kHz PCM16 WAV、响应 SHA/指标、严格参数错误、输出清理和 standalone 同源 JSON/WAV 全部通过。
- 一次默认脚本重跑遇到另一 Next.js 构建进程持有构建锁，失败于构建启动前。该进程退出后，不修改代码重跑同一命令通过。

默认验收只使用本地小文件和 fixture，不访问公网，不冒充真实模型质量。

## 真实 Kokoro TTS

预置模型根：`/tmp/omniruntime-stage4-int8-models.b6EZlg`。输入为 `Hello from OmniRuntime. 你好，世界。`，30 个 Unicode code point。

实际运行：

```sh
OMNIRUNTIME_REAL_MODEL_DIR=/tmp/omniruntime-stage4-int8-models.b6EZlg \
OMNIRUNTIME_REAL_WORKER=/tmp/omniruntime-stage4-worker/omniruntime-worker \
scripts/verify-real-onnx-tts.sh
```

结果：退出码 0。

- Go 重新确认五个文件全部 `verified`，总计 150726707 字节。
- 实例 `aaa0c2f4-8b93-4756-8f78-5b909bec2344`，真实 worker PID 26842。
- 第一次输出为 24000 Hz 单声道 PCM16，58087 samples，2420 ms，116218 字节，SHA-256 `98cdd483d988181d9f06269c706d03f13d3b72bed826e2f5613acee0ad29a660`。
- 第二次复用同一实例，24000 Hz 单声道 PCM16，58089 samples，2420 ms，116222 字节，SHA-256 `b0a0b2404678bcd9c8e7e3a764f581f6b79a0d3b92c439335f644531f967b453`。
- 两次 WAV 都有非零 PCM16 sample，响应 Content-Length、SHA-256、实例、实现和指标均通过校验。
- 第一次功能观察为 queue 0 ms、inference 1929 ms、total 1929 ms；第二次为 queue 0 ms、inference 1925 ms、total 1926 ms。
- 卸载后 worker PID 26842 已退出，runtime 为 stopped，输入和输出 artifact 目录为空。

### 首次 no-tts 包失败与修正

首次使用原 `osx-arm64-shared-no-tts` 包时，五文件校验已通过，但 load 任务以 `inference_failed` 终止。worker 诊断为：

```text
c-api.cc:SherpaOnnxCreateOfflineTts:2038 TTS is not enabled. Please rebuild sherpa-onnx
```

这证明 no-tts 包的导出符号是不可用 stub。随后 fetch 脚本改为同版本官方完整 shared 包，固定 SHA-256 `14afb4ed15dc4f376c69be5a795039824e47f5ffcfc2488556f796ecaf420d07`，重建 worker 后得到上述真实通过结果。符号检查保留为链接检查，不替代真实推理验收。

## 真实 SenseVoice ASR 回归

实际运行：

```sh
OMNIRUNTIME_REAL_MODEL_DIR=/tmp/omniruntime-stage3-ui/models \
OMNIRUNTIME_REAL_WAV=/tmp/omniruntime-stage3-audio/zh/zh.wav \
OMNIRUNTIME_REAL_EXPECTED_TEXT='开饭时间早上9点至下午5点。' \
OMNIRUNTIME_REAL_WORKER=/tmp/omniruntime-stage4-worker/omniruntime-worker \
scripts/verify-real-onnx-asr.sh
```

结果：退出码 0。音频 SHA-256 为 `b77f1794fe374a0ba1ee1dc458bfaf9349496cbbfc32780c50ba3c5a7ad8e373`，178988 字节。

- 实例 `15437ee1-71f4-4659-bd60-3f3ee4771297`，worker PID 28598。
- 两次文本均为 `开饭时间早上9点至下午5点。`，input_audio_ms 均为 5592，implementation 均为 `sherpa-onnx`。
- 第一次功能观察为 inference 84 ms、total 91 ms；第二次为 inference 76 ms、total 83 ms。
- 卸载后 PID 28598 已退出，runtime stopped，输入 artifact 清理完成。

## 真实 Playground

主会话通过 Tabbit Chromium 和 standalone Web 完成真实浏览器验收。Go 地址为 `127.0.0.1:18280`，Web 地址为 `127.0.0.1:13200`。

- 在模型管理页点击 Kokoro 的“加载”，确认实例 `f33f511a-e857-4cc4-b3c6-596f2edb4774` 和 worker 版本 2.0.3。
- 在 Playground 输入 `你好，OmniRuntime。This is a real Kokoro browser test.`，选择 `default` 和 speed 1，点击“开始合成”。
- 页面显示 3.18 秒音频、queue 0 ms、inference 2089 ms、total 2090 ms 和 `sherpa-onnx`。请求 ID 为 `7fb24d24-1e1e-4148-bff2-e6dedac763ba`，WAV SHA-256 为 `74291483ec59b4291a495ff237a8689218142a3825a5fddeef8b6b0d34b43209`。
- 浏览器报告音频实际时长 3.179208 秒。调用 `HTMLAudioElement.play()` 后，播放进度大于零，播放器正常结束。
- 最终 UI 加载、合成和播放的 HTTP 错误、控制台错误及页面错误均为 0。

浏览器首次验收发现 TanStack Mutation 的上下文被误作 `runtime_options`，Go 返回“不支持的 runtime option: client”。调用方已改为只传模型 ID，随后通过真实页面按钮重新加载并完成上述合成和播放。

![真实 Kokoro Playground](004-playground.png)

## 最终回归确认

输出目录审查另行发现 `Stage` 与旧请求清理之间的实例目录竞态。交错测试在修复前稳定得到 `ENOENT`，修复后通过。`Stage` 只在首次 `ENOENT` 时重新创建并复核实例目录，然后重试一次。

当前最终代码再次通过全量 race、默认集成、真实 TTS 和真实 ASR。最后一轮真实 TTS 实例为 `1795d78b-b61a-442c-9603-21332b2f20d3`，worker PID 32991 已退出；真实 ASR 实例为 `dc4e0d1e-9dfc-45f1-8169-094a38df871c`，worker PID 34061 已退出。两次真实 TTS 仍均为 24000 Hz 非零 PCM16 WAV，清理断言全部通过。

## 限制

- 真实 Kokoro 本次使用已校验预置目录，未执行脚本的真实公网下载分支。该分支仍由同一 Go 下载、五文件校验和 load 路径支持，但本次不声称公网下载已实测。
- 上述毫秒数只是本次功能观察，不是性能基准。未做并发性能、内存或质量评测。
- 已验证 WAV 结构、非零采样、摘要和真实浏览器合成播放，未进行人工听音评价。
- 流式 TTS、转码、音色克隆、多实例池和自动重放仍不在当前范围内。
