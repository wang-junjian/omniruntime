# 阶段 4：Kokoro TTS

## 目标

在保留阶段 0 至 3 全部行为的前提下，接入真实 Kokoro int8 ONNX，提供非流式 `POST /v1/audio/speech`、独立 TTS Playground 和可重复验收。

不实现流式 TTS、音频转码、音色克隆、LLM、多实例池、WebSocket 或自动重放。不修改 `docs/design.md`。

## 模型契约

- 上游：`csukuangfj/kokoro-int8-multi-lang-v1_0`
- ID：`kokoro-int8-multi-lang-v1_0-onnx`
- revision：`57adb37fc0e8d4bd430cfc1b8f8c2294945b9af2`
- implementation：`sherpa-onnx`
- runtime：`onnx`
- layout：`sherpa-onnx-package`
- languages：`zh`、`en`
- license：`Apache-2.0`
- voice：`default` 映射 speaker 0
- defaults：`num_threads=4`、`provider=cpu`
- 五文件：114202993 字节的 `model.int8.onnx`、28200960 字节的 `voices.bin`、687 字节的 `tokens.txt`、5956885 字节的 `lexicon-us-en.txt`、2365182 字节的 `lexicon-zh.txt`。精确 SHA-256 固定在 manifest 中。
- 总计 150726707 字节，`disk_mb=144`。未实测 RAM，不声明 `ram_mb`。

TTS manifest 必须声明至少一个 voice。voice ID 和 speaker ID 各自唯一，speaker ID 非负。ASR 省略 voices。

## 公共 API

`POST /v1/audio/speech` 只接受 UTF-8 `application/json`，body 最大 64 KiB。专用解析器拒绝未知字段、重复键和尾随 JSON。

- `model`、`input`、`voice` 必填。
- input 保留原文，不能全为空白、包含 NUL 或超过 4096 个 Unicode code point。
- voice 必须来自 manifest，当前只有 `default`。
- `response_format` 缺省为 `wav`，其他值返回 `capability_unsupported`。
- `speed` 缺省为 1.0，只接受 0.25 至 4 的有限数值。显式 null、零和范围外数值返回 `invalid_request`。
- `runtime_options` 只接受缺省、null 或空对象。

成功只返回 `audio/wav`，并携带 Content-Length、Cache-Control no-store、请求 ID、实例 ID、queue/inference/total/output-audio ms、implementation 和 SHA-256 响应头。主服务使用 `io.CopyN` 按已验证 Content-Length 发送，不把整个 WAV 读入内存。

## worker 与输出

复用 `/v1/infer`，不增加 TTS 专用 RPC。提取唯一 `runInference`，ASR 和 TTS 共用 reservation、有界队列、执行槽、取消、超时和后台 RPC 收敛。

- ASR 输入继续位于 `artifact-dir/<request>/input.wav`。
- TTS 输入使用 `InferenceInput.text`，standard options 携带 voice 和 `*float64` speed。
- TTS 输出位于 `runtime-dir/output/<instance>/<request>/output.wav`。
- health 声明进程支持的 ASR/TTS；load result 只声明当前 manifest capability，并返回实际 sample rate 和 speaker 数。
- 真实与 fixture worker 共用 Go PCM16 WAV writer。
- worker 流式写临时文件，计算 SHA-256，Sync、Close 后原子重命名。
- 主服务在 200 前验证 UUID 归属、固定路径、普通文件、25 MiB 上限、SHA-256 和流式单声道 PCM16 WAV。实际 WAV 采样率必须与 load result 一致。
- `Synthesize` 使用一次性 accept/abandon 交接输出。验证失败必清理，成功返回幂等 Close 租约。
- 调用方取消或超时后返回错误，后台等待 worker RPC 收敛，再删除迟到输出并释放执行槽。成功路径不启动删除等待者。
- unload 不批量删除实例输出目录，已交付且仍在发送的租约保持有效。请求删除后只清理仍为空的实例目录。
- 主服务启动时清理陈旧 UUID 输出实例目录，保留未知项。worker 初始化不得全局清理其他实例的活跃输出。

## 真实与 fixture 实现

真实 worker 使用 sherpa-onnx v2.0.3 官方完整 shared 包。no-tts 包虽然导出 TTS 符号，但 `SherpaOnnxCreateOfflineTts` 是返回 `TTS is not enabled` 的 stub，不能用于真实 TTS。fetch/build 脚本检查完整包摘要和必要 TTS 符号；符号检查只是链接检查，不替代真实验收。

Kokoro load 重新校验五文件，设置英文和中文 lexicon，调用 `SherpaOnnxCreateOfflineTts`。native sample rate 必须为正并覆盖 manifest speaker 映射。生成调用 `SherpaOnnxOfflineTtsGenerateWithConfig`，使用 voice 对应 sid、请求 speed 和 silence scale 0.2，不使用 progress callback。生成采样率必须与 load 一致。取消不保证中断 native 生成，kill 加 Wait 是最终资源边界。

新增 `tiny-tts-fixture-onnx`。fixture 生成确定性 24 kHz mono PCM16 测试信号，voice 和 speed 影响输出，不保存文本或音频副本。保留 delay、ignore cancel 和 crash 开关，并提供损坏 WAV、错误摘要和采样率开关验证主服务边界。

## Web

TTS 使用独立 `SpeechPlayground` 组件，不与 ASR 共用表单状态。组件提供已加载模型、manifest voices、文本、speed、合成按钮、原生 audio controls 和实测指标。选择与结果都明示 fixture-only。

新请求、卸载和 unmount 中止 in-flight 请求并 revoke 不再使用的 Object URL。await 完成后必须确认组件仍挂载且请求仍活动，才能创建 URL 或更新状态。管理页允许已下载的 ONNX ASR 和 TTS 加载。Web 不新增依赖，只访问同源 API。

## 验收

1. manifest、worker DTO 和 capability load 测试。
2. WAV writer/inspector、输出路径、摘要、启动清理、空实例目录和幂等租约测试。交错测试覆盖 `Stage` 检查实例目录后，旧请求清理删除空实例目录的竞态。
3. 共享 runInference 保持全部 ASR 测试，并覆盖 TTS 超时、迟到输出、损坏输出、成功租约跨 unload。
4. speech 严格 JSON、能力隔离、两次同实例、真实 WAV、指标头、响应提前 EOF 和输出清理。
5. 真实 cgo 构建和完整包 TTS 符号检查。
6. 默认 `scripts/verify.sh` 保留 ASR 下载、续传、取消、SSE、删除和重启步骤，新增 TTS fixture 与 standalone 同源 WAV。
7. `go test -count=1 ./...`、`go test -race ./...`、`go vet ./...`、Web lint/build。
8. `scripts/verify-real-onnx-tts.sh` 支持 `OMNIRUNTIME_REAL_MODEL_DIR` 预置目录和默认真实下载。两条路径都由 Go 和 worker 重新校验五文件。脚本验证两次同实例非零 PCM16 WAV、实际采样率、SHA、指标、PID Wait 和输入输出清理。
9. 共享 worker 改完后运行真实 SenseVoice ASR 回归。

实际命令和结果写入 `docs/acceptance/004-kokoro-tts.md`。耗时只作为当次功能观察，不作为性能基准。未运行或失败的检查必须明确记录。
