# OmniRuntime worker 协议 v1

状态：阶段 7 已实现本机 HTTP/1.1 JSON 控制接口、ONNX ASR/TTS、VoxCPM2 MLX 非流式 TTS、直接监督的 llama-server 流式聊天与 GGUF ASR 转写，以及公开 GGUF LLM WebSocket 文本流。Python MLX worker 复用同一 worker v1 DTO 与 artifact 生命周期。worker v1 的 `/v1/stream` 仍未实现；第 15 节的公开接口不是 worker 适配层。

## 1. 目的与边界

主服务通过本机 HTTP/1.1 JSON 控制接口和 WebSocket 流接口管理独立 worker。协议只依赖 JSON、HTTP 和 WebSocket 标准。Go、Python、Swift、C++ 和 Rust 均可实现 worker。

主服务负责模型注册、下载、任务、鉴权、请求路由和进程监督。worker 只负责指定模型实例的加载、推理、卸载和取消。worker 不保存业务任务状态。

协议遵循以下约束。

- 默认监听 `127.0.0.1`，不暴露到局域网。
- 控制面使用 HTTP/1.1 和 UTF-8 JSON。
- 一个 WebSocket 连接只处理一个流式推理请求。
- 大二进制通过 artifact 文件或 WebSocket 二进制帧传输。
- JSON base64 不是大二进制的默认传输方式。
- llama-server 由主服务直接监督，不经过 worker v1 或适配 worker。

## 2. 标识与版本

### 2.1 字段

| 字段 | 类型 | 含义 |
| --- | --- | --- |
| `protocol_version` | string | 协议版本。v1 固定为 `"1.0"` |
| `request_id` | string | 一次 load、infer、stream、cancel 或 unload 操作的唯一 ID |
| `model_instance_id` | string | 主服务分配的一次模型加载实例 ID |
| `diagnostic_ref` | string | 受控诊断记录的不透明引用，不是本机路径 |
| `idempotency_key` | string | 控制操作的幂等键。与首次操作的 `request_id` 相同 |

`request_id` 和 `model_instance_id` 使用 128 位 UUID 的标准文本形式。主服务生成这两个值。日志记录使用相同值关联主服务、worker 和下游请求。

每次 load 分配新的 `model_instance_id`。崩溃恢复执行新的 load，不能沿用已经失效的实例 ID。

### 2.2 兼容性

请求和响应必须携带 `protocol_version`。实现按主版本判断兼容性。

- 本阶段 HTTP JSON 接收方拒绝未知对象字段、多个 JSON 值和超过 4 MiB 的响应。
- 缺少必填字段时返回 `invalid_request`。
- 不支持的主版本返回 `unsupported_protocol_version`。
- 新增必填字段需要升级主版本。
- WebSocket 握手使用子协议 `omniruntime.v1`。

## 3. 进程启动与目录授权

主服务为每个 worker 进程分配三个独立根目录。

| 启动配置 | 权限 | 用途 |
| --- | --- | --- |
| `model_root` | 只读 | 已下载模型 |
| `input_root` | 只读 | 主服务拥有的输入 artifact |
| `output_root` | 仅写入约定请求目录 | worker 输出 artifact |

主服务通过启动参数或受保护的环境变量传递绝对根目录。协议消息中的路径始终是相对路径。路径解析后必须位于指定根目录内。

实现必须拒绝以下路径。

- 绝对路径、空路径和 Windows 卷路径。
- `.`、`..`、重复分隔符和反斜杠路径。
- 通过符号链接逃逸根目录的路径。
- 输入和输出 artifact 指向非普通文件。模型 artifact 必须是一个授权模型目录或单个普通文件。
- 不属于当前 `model_instance_id` 或 `request_id` 的输入和输出目录。

协议不替代操作系统隔离。生产实现应使用文件描述符、沙箱或等效机制限制可访问根目录。worker 不能接受任意本机路径。

## 4. 通用数据形状

### 4.1 控制请求

```json
{
  "protocol_version": "1.0",
  "request_id": "3e6be04e-b9b0-4c46-a20f-a914edcf533b",
  "model_instance_id": "30ca01f3-f86f-4d58-9455-4ba1fa7ceaf2",
  "idempotency_key": "3e6be04e-b9b0-4c46-a20f-a914edcf533b"
}
```

`health` 不需要 `model_instance_id`。具体操作在此形状上增加字段。

### 4.2 成功响应

```json
{
  "protocol_version": "1.0",
  "request_id": "3e6be04e-b9b0-4c46-a20f-a914edcf533b",
  "model_instance_id": "30ca01f3-f86f-4d58-9455-4ba1fa7ceaf2",
  "result": {}
}
```

### 4.3 错误响应

```json
{
  "protocol_version": "1.0",
  "request_id": "3e6be04e-b9b0-4c46-a20f-a914edcf533b",
  "model_instance_id": "30ca01f3-f86f-4d58-9455-4ba1fa7ceaf2",
  "error": {
    "code": "worker_not_ready",
    "message": "model instance is not ready",
    "retryable": true,
    "retry_after_ms": 500,
    "diagnostic_ref": "diag_01JFQ7N7N3J1D6W8Y4M8Y4M8Y4"
  }
}
```

`message` 面向调用方，不包含堆栈、环境变量或完整本机路径。详细诊断保存在主服务控制的日志目录中。客户端只能通过 `diagnostic_ref` 查询授权后的诊断记录。可重试错误可携带非负整数 `retry_after_ms`，表示调用方再次请求前需要等待的毫秒数。

## 5. Artifact 文件引用

音频、模型张量和其他大二进制使用以下对象。

```json
{
  "root": "input",
  "path": "3e6be04e-b9b0-4c46-a20f-a914edcf533b/input.wav",
  "mime_type": "audio/wav",
  "size_bytes": 96044,
  "sha256": "b3d7e05a5d4732e9a82f6b2a6c78637f9dfab406a2bfc34a9e17a13962fb8e15"
}
```

| 字段 | 必填 | 规则 |
| --- | --- | --- |
| `root` | 是 | `model`、`input` 或 `output` |
| `path` | 是 | 对应根目录下的安全相对路径 |
| `mime_type` | 是 | IANA MIME 类型 |
| `size_bytes` | 是 | 普通文件的实际字节数 |
| `sha256` | 否 | 小写 SHA-256。声明后必须校验 |

输入 artifact 由主服务创建并归属主服务。worker 只读，不能修改或删除输入。阶段 3 输入必须携带 SHA-256，worker 在 WAV 解码前校验请求 UUID、普通文件、大小和摘要。

worker 将输出写入 `output_root/<model_instance_id>/<request_id>/`。文件先写入同目录的临时文件，关闭并校验后原子重命名。响应只能引用已经重命名的普通文件。主服务消费输出后删除对应请求目录。worker 不清理主服务输入。

单个 artifact 默认上限为 2 GiB。`health` 可公布更低的 `max_artifact_bytes`。超限返回 `artifact_too_large`。

## 6. HTTP 控制接口

成功响应使用 `200`。创建实例仍使用 `200`，因为 load 是实例控制操作，不是公开资源创建。

### 6.1 `GET /v1/health`

health 同时报告进程存活、就绪状态和流接口能力。

```json
{
  "protocol_version": "1.0",
  "status": "ready",
  "capabilities": ["asr", "tts"],
  "runtimes": ["onnx"],
  "implementations": ["sherpa-onnx"],
  "active_requests": 1,
  "queue_depth": 0,
  "max_concurrency": 1,
  "queue_capacity": 0,
  "limits": {
    "max_text_frame_bytes": 1048576,
    "max_binary_frame_bytes": 4194304,
    "max_artifact_bytes": 2147483648,
    "max_initial_credit_bytes": 16777216
  }
}
```

`status` 只有 `starting`、`ready`、`draining` 和 `unavailable`。

- `starting` 尚未接受 load 或 infer。
- `ready` 可接受控制请求。
- `draining` 不再接受新实例，已有请求可完成或取消。
- `unavailable` 不能执行推理。

主服务启动阶段按配置的间隔轮询 health，直到 load 超时或进程退出。单次失败不触发重启。

### 6.2 `POST /v1/load`

```json
{
  "protocol_version": "1.0",
  "request_id": "2f0a0a05-a3fb-4f47-9e2f-e5b186cc2bc6",
  "idempotency_key": "2f0a0a05-a3fb-4f47-9e2f-e5b186cc2bc6",
  "model_instance_id": "30ca01f3-f86f-4d58-9455-4ba1fa7ceaf2",
  "manifest": {},
  "model": {
    "root": "model",
    "path": "sensevoice-small-onnx",
    "mime_type": "application/x-directory",
    "size_bytes": 239549735
  },
  "resources": {
    "num_threads": 4,
    "provider": "cpu",
    "max_concurrency": 1,
    "queue_capacity": 0
  },
  "runtime_options": {"language_hint": "auto"}
}
```

`manifest` 是主服务已经校验的完整 manifest。worker 仍需验证自身支持的 runtime、implementation、layout 和 capability。`model.path` 是该实例的模型目录。目录 artifact 的 `size_bytes` 是全部声明文件的总字节数。

`result` 包含 `model_instance_id`、`capabilities` 和实际并发限制。重复 load 的语义见第 11 节。health 的 `capabilities` 声明进程支持的 ASR/TTS，load result 必须只返回当前 manifest 的 capability。TTS load result 另外返回实际 `sample_rate` 和 `num_speakers`；主服务要求采样率为正，speaker 数覆盖 manifest 中全部 `speaker_id`。当前 Kokoro 为 24000 Hz，VoxCPM2 为 48000 Hz。

MLX TTS 使用 `runtime=mlx`、`layout=mlx-voxcpm2`、真实 `implementation=python` 和 `provider=metal`。Python worker 在加载时重新校验全部声明模型文件，只允许本地模型目录；主服务设置 `PYTHONNOUSERSITE=1` 和 Hugging Face/Transformers offline 环境，worker 不执行模型下载。

### 6.3 `POST /v1/unload`

unload 只增加通用字段和 `wait_for_requests`。

```json
{
  "wait_for_requests": false
}
```

- `wait_for_requests: false` 标记 draining 并请求取消执行中的请求。
- 本阶段主服务发送 false。unload 响应只表示取消已请求，不表示原生 decode 已停止。
- 主服务随后 kill 并 Wait worker。操作系统在进程退出时释放原生资源。
- worker 只有在全部 HTTP 处理器退出后才调用 `Engine.Close`，不会与 active native decode 并发销毁 recognizer。

结果包含已请求取消的 `cancelled_request_ids`。主服务对不存在的实例幂等返回成功。已进入 draining 的 worker 不接受新的控制操作。

### 6.4 `POST /v1/infer`

非流式推理请求增加以下字段。

```json
{
  "capability": "asr",
  "input": {
    "text": null,
    "messages": null,
    "artifacts": [
      {
        "root": "input",
        "path": "3e6be04e-b9b0-4c46-a20f-a914edcf533b/input.wav",
        "mime_type": "audio/wav",
        "size_bytes": 96044
      }
    ]
  },
  "standard_options": {
    "response_format": "verbose_json",
    "language": "zh"
  },
  "runtime_options": {},
  "deadlines": {
    "queue_timeout_ms": 5000,
    "inference_timeout_ms": 60000
  }
}
```

`standard_options` 只包含 OpenAI 或主服务公共 API 已定义的标准字段。模型扩展参数只放入 `runtime_options`。worker 不自行发明公共标准字段。
本阶段 `language` 必须与 load 的 `language_hint` 一致，推理 `runtime_options` 只接受 null 或空对象。主服务计算公开响应的 `queue_ms`，worker 计算 `inference_ms`。

TTS 复用同一个 `POST /v1/infer`，`capability` 为 `tts`，`input.text` 为原始文本，`input.artifacts` 为空。`standard_options` 包含 `response_format: "wav"`、manifest 中的 `voice` 和正数 `speed`。worker DTO 的 `speed` 是可缺省指针，但主服务发出的 TTS 请求总是显式携带 0.25 至 4 的值；worker 必须拒绝缺省、零和范围外数值。VoxCPM2 当前只接受 `default` 和 `speed=1`。不使用流式、voice clone 或 per-request 扩展。

`input` 按 capability 使用对应字段。

| capability | 输入 |
| --- | --- |
| `asr` | `artifacts` 中的音频 |
| `tts` | `text`，克隆引用可选放入 `artifacts` |
| `llm` | `messages` |
| 其他音频能力 | `artifacts` 和能力对应的文本选项 |

非流式结果使用 `result.output`。

```json
{
  "output": {
    "text": "识别文本",
    "segments": [],
    "artifacts": [],
    "usage": {
      "input_audio_ms": 3002,
      "input_tokens": 0,
      "output_tokens": 0
    }
  },
  "metrics": {
    "queue_ms": 4,
    "inference_ms": 820,
    "time_to_first_output_ms": 820
  }
}
```

大二进制结果放入 `artifacts`，不能直接放入 JSON 字符串。小型文本结果使用 JSON 字符串。

TTS 成功结果的 `output.artifacts` 恰好包含一个 WAV 引用，`output.usage.output_audio_ms` 为输出时长。路径固定为 `<model_instance_id>/<request_id>/output.wav`，必须携带 SHA-256。worker 先流式写入同目录临时文件，再 Sync、Close 和原子重命名。主服务在返回 HTTP 200 前验证 UUID 归属、普通文件、大小、SHA-256 和流式单声道 PCM16 WAV，并要求实际采样率与 load result 一致。当前单个输出 WAV 上限为 25 MiB。

### 6.5 `POST /v1/cancel`

cancel 使用通用字段，并增加 `target_request_id`。

```json
{
  "target_request_id": "3e6be04e-b9b0-4c46-a20f-a914edcf533b"
}
```

取消排队请求时从队列删除。取消执行中请求时尽快停止计算。不能中断原生引擎时，worker 丢弃结果并报告取消已请求，最终状态仍为 `cancelled`。

结果包含 `state`，取值为 `cancelled` 或 `not_found`。目标结束后重复取消可返回 `not_found`。本阶段不保存已完成推理的取消状态。

## 7. WebSocket `stream`

### 7.1 建立连接

客户端向 `GET /v1/stream` 发起 WebSocket Upgrade，并提供子协议 `omniruntime.v1`。握手成功后，客户端首先发送 `start` JSON 文本帧。

```json
{
  "type": "start",
  "protocol_version": "1.0",
  "request_id": "3e6be04e-b9b0-4c46-a20f-a914edcf533b",
  "idempotency_key": "3e6be04e-b9b0-4c46-a20f-a914edcf533b",
  "model_instance_id": "30ca01f3-f86f-4d58-9455-4ba1fa7ceaf2",
  "capability": "llm",
  "input": {"messages": [{"role": "user", "content": "你好"}]},
  "standard_options": {},
  "runtime_options": {},
  "deadlines": {"queue_timeout_ms": 5000, "inference_timeout_ms": 60000},
  "initial_credit_bytes": 1048576
}
```

worker 收到 `start` 前不得发送输出。10 秒内没有收到合法 `start` 时关闭连接，使用应用关闭码 `4001`。

### 7.2 帧类型

客户端到 worker 的 JSON 文本帧只有以下类型。

| `type` | 用途 |
| --- | --- |
| `start` | 启动唯一一次流请求 |
| `credit` | 增加接收方可接收的输出字节额度 |
| `cancel` | 取消当前 `request_id` |

worker 到客户端的 JSON 文本帧只有以下类型。

| `type` | 用途 |
| --- | --- |
| `accepted` | 请求已进入队列或开始执行 |
| `text_delta` | 增量 UTF-8 文本 |
| `binary_header` | 描述紧随其后的一个二进制帧 |
| `artifact` | 输出文件引用 |
| `completed` | 成功终态和指标 |
| `error` | 错误或取消终态 |

除 `binary_header` 的配对外，每个输出文本帧都有递增的 `sequence`，从 1 开始。所有帧重复携带 `protocol_version`、`request_id` 和 `model_instance_id`。接收方必须核对三者。

### 7.3 文本输出

```json
{
  "type": "text_delta",
  "protocol_version": "1.0",
  "request_id": "3e6be04e-b9b0-4c46-a20f-a914edcf533b",
  "model_instance_id": "30ca01f3-f86f-4d58-9455-4ba1fa7ceaf2",
  "sequence": 3,
  "text": "增量文本",
  "byte_length": 12
}
```

`byte_length` 是 `text` 的 UTF-8 字节数。`text_delta` 的顺序由 `sequence` 确定。WebSocket 保持发送顺序，接收方发现序号缺口时按协议错误关闭连接。

### 7.4 二进制输出

二进制负载使用 WebSocket 二进制帧，不使用 JSON base64。每个二进制帧前必须有一个 `binary_header` 文本帧。

```json
{
  "type": "binary_header",
  "protocol_version": "1.0",
  "request_id": "3e6be04e-b9b0-4c46-a20f-a914edcf533b",
  "model_instance_id": "30ca01f3-f86f-4d58-9455-4ba1fa7ceaf2",
  "sequence": 4,
  "stream": "audio",
  "mime_type": "audio/pcm",
  "size_bytes": 16384,
  "final": false
}
```

紧随其后的二进制帧必须恰好包含 `size_bytes` 字节。header 和 payload 共享一个 `sequence`。发送方不得在两者之间插入其他帧。一个逻辑流可以包含多个二进制帧，`stream` 和 `mime_type` 在同一逻辑流中保持不变。最后一个分片的 `final` 为 `true`。

默认文本帧上限为 1 MiB，二进制帧上限为 4 MiB。超过上限返回协议错误并关闭连接。接收方不能假设二进制帧边界等于音频采样块边界。

### 7.5 Credit 背压

`start.initial_credit_bytes` 授予初始输出额度。初始值不能超过 health 公布的 `max_initial_credit_bytes`。

worker 发送每个 `text_delta` 或二进制 payload 前扣除对应字节数。`binary_header` 和协议控制文本帧不占额度。额度不足时 worker 暂停输出，不得丢帧或无限缓冲。

接收方处理数据后发送以下帧。

```json
{
  "type": "credit",
  "protocol_version": "1.0",
  "request_id": "3e6be04e-b9b0-4c46-a20f-a914edcf533b",
  "model_instance_id": "30ca01f3-f86f-4d58-9455-4ba1fa7ceaf2",
  "additional_bytes": 524288
}
```

worker 将 `additional_bytes` 加到当前额度。该值是增量，不是绝对水位。连接未偿额度不能超过 `max_initial_credit_bytes`。10 秒没有足够 credit 且仍有待发送数据时，worker 返回 `backpressure_timeout`。

底层 WebSocket 写操作也受 10 秒写超时约束。TCP 背压与 credit 同时生效。

### 7.6 完成与关闭

成功终态使用 `completed`。

```json
{
  "type": "completed",
  "protocol_version": "1.0",
  "request_id": "3e6be04e-b9b0-4c46-a20f-a914edcf533b",
  "model_instance_id": "30ca01f3-f86f-4d58-9455-4ba1fa7ceaf2",
  "sequence": 8,
  "output": {"artifacts": [], "usage": {}},
  "metrics": {"queue_ms": 2, "inference_ms": 630, "time_to_first_output_ms": 45}
}
```

`completed` 或 `error` 是最后一个应用数据帧。worker 随后发送正常 WebSocket 关闭帧。接收方在终态前断线时将请求视为结果未知，可使用相同 `request_id` 查询或重试。

应用关闭码如下。

| 关闭码 | 含义 |
| --- | --- |
| `4000` | 不支持的协议版本 |
| `4001` | 帧结构、顺序或关联 ID 错误 |
| `4002` | 超过帧、额度或缓冲上限 |
| `4003` | start、写入或 credit 超时 |

推理错误先发送 `error`，再以 `1000` 关闭。进程内部崩溃无法发送 `error` 时使用 `1011`，或直接由主服务观察进程退出。

## 8. 并发、队列与超时

每个模型实例有明确的 `max_concurrency` 和 `queue_capacity`。主服务默认值分别为 1 和 8。当前 worker 固定为 1 和 0，只在主服务排队。

- 执行中请求数不得超过 `max_concurrency`。
- 排队请求数不得超过 `queue_capacity`。
- 队列满时立即返回 `queue_full`，HTTP 状态为 `429`。
- `queue_timeout_ms` 从 accepted 起计算，不包含执行时间。
- `inference_timeout_ms` 从开始执行起计算。
- 主服务可设置更短的上游客户端超时，但重试必须沿用原 ID。
- 超时请求进入取消流程，不能在超时响应后继续发布结果。
- 主服务在调用方超时后仍等待 worker RPC 收敛，再释放执行槽、reservation 和输入 artifact。
- unload 和 delete 通过 kill 加 Wait 结束无法取消的原生调用。

推荐默认值为队列 5 秒、推理 60 秒、health 500 毫秒、load 120 秒、unload 30 秒。具体模型可在资源参数中收紧，不能无限延长。

## 9. 崩溃与恢复

主服务监督 worker 进程并记录退出码、信号、时间和 `model_instance_id`。stderr 写入受控诊断文件，API 只暴露 `diagnostic_ref`。

worker 崩溃后执行以下步骤。

1. 主服务将实例标记为不可用，并停止向其分配请求。
2. 主服务将排队和执行中请求标记为 `worker_crashed`。
3. 主服务等待 worker RPC 收敛，再清理该实例的输入 artifact，保留诊断文件。
4. 后续显式 load 在创建任务前重新验证 manifest 和模型文件。
5. 新 load 启动新进程，并使用新的 `model_instance_id`。
6. 新实例 health 就绪前不接受推理。

主服务不自动重放已经可能产生外部副作用的请求。客户端需要显式创建新请求。
主服务自身重启从空 runtime map 开始，不自动加载或重放。旧 worker 通过 stdin EOF 关闭，主服务不会把旧内存状态当成可用实例。

## 10. 背压、清理与资源上限

worker 必须为排队输入、未发送帧和输出文件设置上限。主服务默认只保存当前任务需要的输入 artifact。

- 单请求缓冲上限默认为 16 MiB，不含磁盘 artifact。
- 达到上限后停止读取上游或返回 `queue_full`。
- 输出 artifact 消费后立即清理。
- TTS 成功结果通过一次性 accept/abandon 交接租约。校验失败或放弃会删除请求目录；HTTP handler 在完整发送或写失败后幂等 Close。请求目录删除后只尝试删除仍为空的实例目录。
- 调用方超时或取消后，主服务后台等待 RPC 收敛，再删除迟到输出并释放执行槽。成功路径不启动删除等待者。
- unload 不批量删除实例输出目录。已交付且仍在发送的输出租约跨 unload 保持有效。
- 请求取消、进程退出和主服务重启都触发过期输出清理。
- 临时文件与完成文件位于同一文件系统，以便原子重命名。
- 日志默认不记录输入音频、生成文本和完整 artifact 内容。

## 11. 幂等性

load、infer、stream、cancel 和 unload 都携带 `idempotency_key`。首次请求的键与 `request_id` 相同。

本阶段只实现以下语义。

- 主服务为每次控制操作生成独立 UUID，worker 校验关联 ID。
- 同一 worker 同时只执行一个 infer。第二个请求立即返回 `queue_full`。
- 主服务对已经不存在的模型实例幂等 unload。
- 不保存已完成的 load、infer、cancel 或 unload 结果，不实现请求体哈希缓存。
- worker 重启使用新的 `model_instance_id`。主服务不自动重放推理。

后续结果缓存和幂等冲突协议不属于当前阶段。

## 12. 错误码

| 错误码 | HTTP | 可重试 | 含义 |
| --- | --- | --- | --- |
| `unsupported_protocol_version` | 400 | 否 | 主版本不兼容 |
| `invalid_request` | 400 | 否 | 字段、类型或选项无效 |
| `unauthorized_path` | 400 | 否 | 路径越过授权根目录 |
| `artifact_missing` | 422 | 否 | 输入文件不存在或不是普通文件 |
| `artifact_too_large` | 413 | 否 | 文件或帧超过上限 |
| `artifact_checksum_mismatch` | 422 | 否 | 文件校验失败 |
| `model_not_loaded` | 409 | 是 | 实例不存在或已卸载 |
| `instance_conflict` | 409 | 否 | 实例已用于不同模型或配置 |
| `idempotency_conflict` | 409 | 否 | 幂等键对应不同请求 |
| `capability_unsupported` | 422 | 否 | worker 不支持 capability |
| `worker_not_ready` | 503 | 是 | 实例尚未就绪或正在 draining |
| `queue_full` | 429 | 是 | 有界队列已满 |
| `queue_timeout` | 504 | 是 | 等待执行超时 |
| `inference_timeout` | 504 | 是 | 推理超时并已取消 |
| `backpressure_timeout` | 504 | 是 | 下游未及时提供 credit |
| `cancelled` | 409 | 是 | 请求已取消 |
| `worker_crashed` | 503 | 是 | worker 进程异常退出 |
| `inference_failed` | 422 | 否 | 引擎拒绝输入或推理失败 |
| `internal_error` | 500 | 是 | 未分类内部错误 |

WebSocket 使用相同错误码。`error.error` 对象与 HTTP 错误结构一致。可重试不代表自动重试，调用方必须保留幂等键并遵守 `retry_after_ms`。

## 13. 诊断引用

所有失败响应可包含 `diagnostic_ref`。主服务将以下信息关联到该引用。

- `request_id`、`model_instance_id` 和上游任务 ID。
- worker 可执行文件版本和协议版本。
- 加载耗时、首结果延迟、队列耗时和总耗时。
- 进程退出码、信号和受限 stderr 日志。
- artifact 元数据与校验错误，不包含默认内容采样。

诊断记录访问仅限本机授权用户。API 不返回绝对路径、命令行环境变量或完整堆栈。

## 14. 直接 llama-server 边界

GGUF LLM 和 GGUF ASR 不使用本文件定义的 worker v1 DTO。主服务直接拥有 llama-server 进程、上游 UNIX socket 和推理请求。`internal/llama` 只处理上游 HTTP 和 SSE，不拥有实例状态。

- load 重新校验 manifest 声明的 GGUF 文件，启动一个 llama-server，轮询 `/health`，并要求 `/v1/models` 的唯一 ID 等于实例 UUID。
- 进程使用 `/tmp/omniruntime-<instance-uuid>/s.sock`、`--parallel 1` 和一个私有 `/slots` 端点。不得使用 `--no-slots`。
- `cmd.Start` 成功后原子写入进程记录，再启动 Wait goroutine。记录写失败必须 kill 并同步 Wait。
- 主服务重启严格读取进程记录，通过 `ps` 核对 executable、完整参数和唯一实例 alias。身份匹配才 kill 并等待退出；身份不符不得终止进程。
- `POST /v1/chat/completions` 只支持公开 `stream: true`。主服务把已验证的 runtime 请求转换为独立上游 DTO，不增加内部 NDJSON、内部 SSE 或适配 worker。
- `gguf-multimodal` 声明主 GGUF 与 mmproj 两个文件；加载时两者都重新校验，并向 llama-server 传入 `--mmproj` 和 `--reasoning off`，确保公开流返回正式回答而不是仅含上游 reasoning_content。user content 支持文本 part 与 PNG/JPEG base64 data URL，文本模型拒绝图片。
- `gguf-asr-mmproj` 同样声明主 GGUF 与 mmproj 两个文件。公开 `POST /v1/audio/transcriptions` 把已验证的 16 kHz 单声道 PCM16 WAV 转为上游 multipart 请求。固定 `language_hint` 在公开请求省略 `language` 时作为上游语言，`auto` 不发送上游 `language` 字段。正常响应在返回前确认唯一槽空闲。错误或超时在后台确认槽空闲后释放执行槽、reservation 和输入 artifact。
- 上游 SSE parser 校验实例 alias、单个 index 0 choice、首 assistant role、finish 和 `[DONE]` 顺序。首个 role chunk 允许 `content:null`，其他 content null 无效。
- 主服务固定公开 ID、created 和 model，不转发上游 ID、`system_fingerprint`、timings、usage 或扩展字段。
- 唯一上游读取 goroutine 拥有执行槽和 reservation。正常 `[DONE]` 前，以及取消、超时和写失败后的后台清理，都必须通过私有 `GET /slots` 确认唯一槽 `is_processing=false`。
- `/slots` 的 transient 错误不能提前释放租约。进程 WaitDone 是停止轮询并收敛清理的另一最终边界。
- unload 和 delete 先拒绝新 reservation，再 kill 加 Wait，最后等待实例 Idle。主服务重启从空 runtime map 开始，不自动加载或重放。

llama-server 的 `/health`、`/v1/models`、`/v1/chat/completions`、`/v1/audio/transcriptions` 和 `/slots` 是私有上游协议，不改变 worker v1 的兼容性。

## 15. 公开自定义 WebSocket 文本与图像流

阶段 7 在主服务公开 `GET /v1/audio/stream`。该端点复用第 7 节的版本、Credit、取消和关闭码概念，但不把主服务伪装成 worker。当前支持真实 GGUF LLM 文本流，多模态 GGUF 还接受图像 content part；不接收音频二进制帧，不实现流式 ASR/TTS，也不改变 worker v1 `/v1/stream` 的未实现状态。

### 15.1 建立请求

握手子协议为 `omniruntime.v1`。客户端必须在 10 秒内发送唯一的 `start` 文本帧。

```json
{
  "type": "start",
  "protocol_version": "1.0",
  "request_id": "3e6be04e-b9b0-4c46-a20f-a914edcf533b",
  "idempotency_key": "3e6be04e-b9b0-4c46-a20f-a914edcf533b",
  "model": "qwen3.5-0.8b-q4_0-gguf",
  "capability": "llm",
  "input": {"messages": [{"role": "user", "content": "你好"}]},
  "standard_options": {"max_tokens": 128},
  "runtime_options": {},
  "deadlines": {"queue_timeout_ms": 5000, "inference_timeout_ms": 60000},
  "initial_credit_bytes": 1048576
}
```

与 worker `start` 不同，公开请求使用 manifest `model`，不接收客户端指定的 `model_instance_id`。主服务从真实执行租约取得实例 ID。`standard_options` 只支持 temperature、top_p、max_tokens 和 stop，约束与公开 chat 相同。messages 复用 chat 的文本与图像 content part 校验，图片只接受多模态模型 user 消息中的 PNG/JPEG base64 data URL。runtime_options 只接受缺省、null 或空对象。

两个 deadline 都是 1 至 600000 ms 的整数。主服务采用客户端值和自身配置中的较短值。初始 Credit 为 0 至 16777216 字节。未知字段、重复键、尾随 JSON、显式 null 和非法关联 ID 均被拒绝。

### 15.2 输出顺序

主服务成功取得真实流后发送 `accepted`。

```json
{
  "type": "accepted",
  "protocol_version": "1.0",
  "request_id": "3e6be04e-b9b0-4c46-a20f-a914edcf533b",
  "model_instance_id": "30ca01f3-f86f-4d58-9455-4ba1fa7ceaf2",
  "sequence": 1
}
```

每个非空内容增量发送一个 `text_delta`。初始 assistant role 不生成空文本增量。`byte_length` 是 text 的 UTF-8 字节数。

```json
{
  "type": "text_delta",
  "protocol_version": "1.0",
  "request_id": "3e6be04e-b9b0-4c46-a20f-a914edcf533b",
  "model_instance_id": "30ca01f3-f86f-4d58-9455-4ba1fa7ceaf2",
  "sequence": 2,
  "text": "增量文本",
  "byte_length": 12
}
```

成功终态为 `completed`。finish_reason 只可能是上游已验证的 stop 或 length。当前没有输出 artifact 或 token usage，因此对应字段为空。

```json
{
  "type": "completed",
  "protocol_version": "1.0",
  "request_id": "3e6be04e-b9b0-4c46-a20f-a914edcf533b",
  "model_instance_id": "30ca01f3-f86f-4d58-9455-4ba1fa7ceaf2",
  "sequence": 5,
  "output": {"artifacts": [], "usage": {}, "finish_reason": "stop"},
  "metrics": {"queue_ms": 2, "inference_ms": 630, "time_to_first_output_ms": 45}
}
```

失败或取消发送一个 `error`，不发送 `completed`。error 对象复用统一任务错误结构。若错误发生在 accepted 前，sequence 仍为 1，model_instance_id 是已保留实例或空字符串。所有其他输出帧的 sequence 从 1 开始连续递增。终态后以 1000 关闭。

### 15.3 Credit 与取消

客户端处理增量后发送 Credit。additional_bytes 是正整数，表示增量而不是绝对水位。未偿 Credit 不能超过 16777216 字节。

```json
{
  "type": "credit",
  "protocol_version": "1.0",
  "request_id": "3e6be04e-b9b0-4c46-a20f-a914edcf533b",
  "model_instance_id": "30ca01f3-f86f-4d58-9455-4ba1fa7ceaf2",
  "additional_bytes": 524288
}
```

主服务发送 text_delta 前扣除 byte_length。额度不足时不拆分增量，暂停调用 `ChatStream.Next`。上游读取因此受既有容量为 1 的拉取流限制，不增加无界缓冲。持续 10 秒额度不足返回 `backpressure_timeout`。WebSocket 写 deadline 为 10 秒。

取消帧使用相同的协议版本、请求 ID 和实例 ID，type 为 `cancel`，不增加其他字段。取消、断连、背压超时和写失败只发起 `ChatStream.Close`。唯一 llama 上游读取 goroutine 仍按第 14 节确认 `/slots` 空闲并释放 lease。客户端收到终态不代表可以提前创建绕过队列的新执行槽。

### 15.4 协议关闭

| 关闭码 | 含义 |
| --- | --- |
| `4000` | JSON protocol_version 不受支持 |
| `4001` | 帧结构、二进制输入、顺序或关联 ID 错误 |
| `4002` | 文本帧、初始或未偿 Credit 超过上限 |
| `4003` | 10 秒内未收到合法 start |

RFC 6455 层要求客户端帧掩码，支持分片文本、Ping/Pong 和扩展长度。无效掩码、保留位、UTF-8 或帧长度使用相应的 WebSocket 协议错误，并映射到上述应用关闭码。一个连接不处理第二个 start，不自动重放请求。
