# 阶段 3 验收记录

日期：2026-12-01

## 验收环境

| 项目 | 实际值 |
| --- | --- |
| 系统 | macOS 26.5.2，arm64 |
| 处理器 | Apple M2 Max，12 个逻辑 CPU |
| 内存 | 68,719,476,736 字节 |
| Go | 1.27.4 |
| Node.js | 24.16.0 |
| pnpm | 10.33.2 |
| Chrome | 158.0.8127.37 |
| sherpa-onnx | v2.0.3，osx-arm64 shared-no-tts |
| 模型 revision | `2365baeacb507f821a0c8120fcee3d484dba7a07` |

## 默认离线验收

以下命令由主会话重新运行并通过。

```sh
go test -race ./...
go vet ./...
scripts/verify.sh
```

`scripts/verify.sh` 包含 gofmt、`go test ./...`、Go vet、Go 与 fixture worker 构建、Web lint、standalone 构建和 OpenAPI 本地引用检查。

Go 行为测试覆盖以下边界。

- queue full、queue timeout 和 inference timeout 后的执行槽与 artifact 清理时机。
- worker crash、load 失败与取消后的进程回收。
- 调用方已取消的 unload 仍确认进程退出和活动推理清理。
- UUID artifact 目录、普通文件、大小、SHA-256 和未知目录保留。
- worker 协议关联、响应大小、单执行槽、取消和 draining。
- multipart 重复、未知、未实现和超限字段，以及 per-request runtime_options。
- RIFF chunk、PCM、采样率、声道、位宽、blockAlign、截断 data 和空样本。

默认集成验收覆盖以下闭环。

- 阶段 2 下载、续传、取消、持久化、SSE、重启恢复和删除回归。
- fixture 常驻加载、两次同实例同步转写、fixture-only implementation 和真实耗时。
- text response_format、非法 WAV、卸载后 runtime stopped 和 artifact 清理。
- 已加载模型 delete 先停止 worker 再删除文件。
- standalone Playground、同源 `/v1` multipart、REST、SSE 和未知文件保留。

默认验收只使用本地小文件和 fixture worker，没有访问公网或运行真实 ASR。

## 原生依赖与真实 worker 构建

以下命令实际运行并通过。

```sh
scripts/fetch-sherpa-onnx.sh /tmp/omniruntime-stage3-fetch-verified
scripts/build-onnx-worker.sh \
  /tmp/omniruntime-stage3-fetch-verified \
  /tmp/omniruntime-stage3-ui-worker
otool -L /tmp/omniruntime-stage3-ui-worker/omniruntime-worker
otool -l /tmp/omniruntime-stage3-ui-worker/omniruntime-worker
```

完整包 SHA-256 为 `611aee84500fbc8a1295c05c15afeefa74380602ddc1a212e8a703cfe76981fd`。动态库引用为 `@rpath/libsherpa-onnx-c-api.dylib`。LC_RPATH 为 `/private/tmp/omniruntime-stage3-fetch-verified/lib`，该目录存在。

链接器报告重复 rpath 并忽略重复项。构建和动态库路径检查通过。

## 真实公网下载尝试

首次执行真实 ASR 脚本时，脚本从 Hugging Face 下载模型。下载任务 `8f22b2bc-60e7-465c-8f52-f76e495e0f22` 在 10 分钟后失败。

- 已下载 187,463,670 字节，总字节数 239,549,735。
- 进度为 78.3%。
- 错误码为 `upstream_error`，错误消息为“上游连接失败”。
- 该次执行没有进入模型加载或推理。
- 日志保留在 `/var/folders/gm/qdt4nkv91g3g3vb5kjtfqk2h0000gn/T/omniruntime-real-asr.I6XxJl/logs`。

本次没有完成“同一进程内公网下载后立即推理”的组合验收。真实 Hugging Face 下载和删除已在阶段 2 单独通过，见 [阶段 2 验收记录](002-model-management.md)。

## 真实 ONNX ASR 脚本验收

真实 ASR 脚本支持通过 `OMNIRUNTIME_REAL_MODEL_DIR` 复用已下载模型。以下命令实际运行并通过。

```sh
OMNIRUNTIME_REAL_MODEL_DIR=/tmp/omniruntime-stage3-ui/models \
OMNIRUNTIME_REAL_WORKER=/tmp/omniruntime-stage3-ui-worker/omniruntime-worker \
OMNIRUNTIME_REAL_WAV=/tmp/omniruntime-stage3-audio/zh/zh.wav \
OMNIRUNTIME_REAL_EXPECTED_TEXT='开饭时间早上9点至下午5点。' \
scripts/verify-real-onnx-asr.sh
```

预置目录来自同一固定 revision。Go Registry 和真实 worker 在加载时重新校验两个声明文件的大小和 SHA-256。此模式跳过公网下载，不跳过文件校验。

音频事实如下。

| 项目 | 实际值 |
| --- | --- |
| 文件 | 模型仓库 `test_wavs/zh.wav` |
| SHA-256 | `b77f1794fe374a0ba1ee1dc458bfaf9349496cbbfc32780c50ba3c5a7ad8e373` |
| 字节数 | 178,988 |
| 格式 | 16 kHz、单声道、16-bit PCM WAV |
| 时长 | 5.592 秒 |

两次转写都返回完整参考文本“开饭时间早上9点至下午5点。”。

| 次序 | 实例 ID | 排队 | 原生推理 | 主服务总耗时 |
| --- | --- | ---: | ---: | ---: |
| 1 | `d656b3f9-b679-47e1-80bd-940c1efff9be` | 0 ms | 79 ms | 86 ms |
| 2 | `d656b3f9-b679-47e1-80bd-940c1efff9be` | 0 ms | 77 ms | 85 ms |

两次响应的 `implementation` 均为 `sherpa-onnx`，`input_audio_ms` 均为 5592。卸载任务成功，worker PID 50610 已退出，runtime 为 `stopped`，artifact 目录为空。

## 真实 Playground 验收

主会话另启动真实 Go 和 standalone 服务，通过 Chrome CDP 完成浏览器操作。实际操作包括选择 SenseVoice、上传 `zh.wav`、点击“开始识别”和读取页面结果。

浏览器页面显示以下结果。

- 文本为“开饭时间早上9点至下午5点。”。
- 音频时长为 5.59 秒。
- 原生推理耗时为 80 ms，主服务总耗时为 87 ms。
- implementation 为 `sherpa-onnx`。
- 实例前缀为 `d7436a5c`，与同一服务的两次真实 REST 转写实例一致。
- 浏览器控制台错误数为 0。

![真实 Playground 识别结果](003-playground.png)

卸载后，该服务的 worker PID 45260 已退出，runtime 为 `stopped`，artifact 目录为空。Go、Web 和 Chrome 验收进程随后停止。

## 验收边界

上述耗时是本次功能验收的观察值，不是性能基准或模型选型结论。只实测了一个中文 WAV，没有测试其他语言、音频质量或长音频。

真实运行仅覆盖 macOS arm64。Linux、Windows 和其他音频格式未进行真实验收。TTS、LLM、WebSocket 流、VAD、diarization 和音频转码仍未实现。
