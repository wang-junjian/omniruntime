# OmniRuntime · 需求与设计文档

> 状态：讨论定稿（2026-11-30）
> 用途：作为 OmniRuntime 后续设计细化、任务拆分和编码实现的共同依据。
> 本文档汇总项目定位、范围、架构、接口、模型规范、Web UI、开发交接方式与决策记录。

---

## 1. 项目背景与定位

OmniRuntime 是一个**独立的 AI 模型运行时服务**，目标是把不同推理引擎和不同开源模型统一成一套稳定、可扩展、便于集成的 AI 能力接口，为未来 AI 应用提供基础设施。

本阶段交付的是 AI 基础设施，而不是某个具体应用：

- 统一提供 ASR、TTS、LLM、VAD、说话人分离、标点恢复、语音增强等能力。
- 支持 **MLX / GGUF / ONNX** 三种推理引擎，**由模型文件及其实现决定使用哪个引擎**。
- 提供 OpenAI 兼容的数据面接口，使现有 OpenAI 生态客户端可以方便接入。
- 提供模型搜索、下载、加载、卸载、删除和状态管理能力。
- 提供 Next.js Web UI 和 Playground，用于管理模型、调试能力和实测性能。
- 服务独立部署；Web UI 和未来 AI 应用都只是它的客户端。

### 1.1 项目原点

最初的应用想法是：在 B 站 / YouTube 上看英文视频时，直接听到中文，即实时语音同传。进一步讨论后，将语音识别、翻译、语音合成等能力抽象为统一运行时，避免每增加一个场景就重新搭建一套模型基础设施。

### 1.2 未来应用场景（不在本阶段实现）

| 场景 | 可能使用的能力组合 |
|---|---|
| 看视频 / 直播同传 | 流式 ASR + 标点 + LLM 翻译 + TTS + 混音 |
| 录音转写 / 会议纪要 | VAD + ASR + 说话人分离 + LLM 摘要 |
| 学英语 / 听小说 | ASR + 翻译 + TTS，支持精听、逐句复读、双语朗读 |
| 播客 / 课程中文化 | 离线 ASR + 高质量翻译 + 音色克隆 TTS |
| 视频本地化 / 配音出海 | ASR + 翻译 + 音色克隆 + 说话人分离 |
| 会议双向同传 | 完整语音链路 + 虚拟声卡 |

这些场景可共享如下应用层管道：

```text
音频输入 → VAD/断句 → ASR → 标点恢复 → LLM 翻译/理解 → TTS → 输出
```

OmniRuntime 负责提供各环节可组合的模型能力原语；具体场景的断句、稳定前缀、混音、播放、字幕和业务流程由未来应用实现。

---

## 2. 范围与非目标

### 2.1 本阶段范围

1. Go 主服务与独立部署能力。
2. manifest 驱动的模型注册与能力描述。
3. Hugging Face / ModelScope 模型获取与本地下载管理。
4. 模型下载、加载、卸载、删除及状态查询。
5. worker 生命周期管理和语言无关的 worker 协议。
6. OpenAI 兼容推理接口及 `runtime_options` 扩展机制。
7. SSE 任务事件与进度推送。
8. Next.js 模型管理 UI 与 Playground。
9. 真实模型验收、性能记录和错误诊断。

### 2.2 明确非目标

- 不实现视频同传、录音转写产品、学英语、听小说等具体应用。
- 不在运行侧引入 PyTorch 或 CUDA 工具链。
- 不承担模型格式转换职责；模型转换由外部工具完成。
- 当前不接入云端模型 provider。
- 当前不做多用户、租户、复杂权限和配额体系。
- MVP 不兼容 OpenAI Realtime 协议。
- 不在第一阶段同时完成全部引擎和全部能力；按垂直切片逐步交付。

---

## 3. 核心设计原则

1. **模型优先**：先确定需要的能力和优秀开源模型，再确定该模型可用的推理引擎与实现。
2. **引擎无侧重、可插拔**：MLX / GGUF / ONNX 都是必须支持的引擎；运行时对调用方透明。
3. **现成模型优先**：运行时只消费已有可部署模型，不负责格式转换。
4. **部署简单**：避免 PyTorch、CUDA 和复杂构建环境；优先单二进制、独立 worker 和权重文件。
5. **接口标准化**：OpenAI 原生字段严格兼容，扩展字段集中管理。
6. **控制面与推理解耦**：Go 负责控制面、网关和编排；模型推理由独立 worker 执行。
7. **worker 协议语言无关**：Python、Swift、C++、Rust 或官方二进制都可成为 worker 实现。
8. **实测驱动选型**：同一能力允许多模型、多引擎并存，以 Playground 的质量和延迟数据决定用途。
9. **默认本机单用户**：优先监听 `127.0.0.1`；Mac 优先，同时保留跨平台能力。

---

## 4. 总体架构与技术栈

### 4.1 技术栈

| 层 | 技术 | 职责 |
|---|---|---|
| Web UI | Next.js + TypeScript | 模型管理、任务状态、Playground、日志与事件展示 |
| 主服务 | Go，单二进制 | 控制面、OpenAI 兼容网关、下载、任务状态机、worker 编排 |
| ONNX worker | sherpa-onnx；Go 绑定或独立 C++ worker | ASR、TTS、VAD、分离、增强等语音能力 |
| GGUF worker | llama-server 子进程，Go 直接管理 | GGUF LLM 推理 |
| MLX worker | Swift / C++ / Python sidecar，按模型实现选择 | MLX 模型推理 |

Next.js 与 Go 服务分离部署。Go 服务不依赖 Next.js 才能运行，其他客户端可以绕过 UI 直接调用。

### 4.2 逻辑结构

```text
┌────────────────────────────────────────────────────┐
│             OmniRuntime Go 主服务                   │
│                                                    │
│ 控制面 REST                  数据面 OpenAI 兼容接口 │
│ /api/models/search           /v1/audio/transcriptions │
│ /api/models/download         /v1/audio/speech       │
│ /api/models/{id}/load        /v1/chat/completions   │
│ /api/models/{id}/unload      /v1/audio/stream（扩展）│
│ /api/models/{id}                                  │
│ /api/events（SSE）                                 │
└───────────────────────┬────────────────────────────┘
                        │ 语言无关 worker 协议
          ┌─────────────┼─────────────┐
          │             │             │
     ONNX worker    GGUF worker    MLX worker
     sherpa-onnx    llama-server   Swift/C++/Python
```

### 4.3 worker 隔离

- 模型加载、推理和卸载由 worker 执行，主服务不直接承担模型推理风险。
- worker 崩溃不应导致主服务和其他模型实例不可用。
- 卸载模型必须能可靠释放资源；进程型 worker 可通过退出进程完成彻底释放。
- 不同 worker 的依赖环境独立，避免 Python 包、原生库和模型依赖互相污染。
- 主服务负责健康检查、端口/实例分配、超时、取消和异常退出记录。

### 4.4 为什么主服务选择 Go

OmniRuntime 主服务的主要工作是模型仓库管理、下载、进程编排、API 网关、流式转发和 SSE/WebSocket 推送，而不是模型计算本身。

- 相比 Node：更适合作为长期运行的独立系统服务，单二进制部署更简单，流式转发和进程编排更直接。
- 相比 C++：控制面开发效率和内存安全更高，避免把复杂的跨平台构建引入所有业务代码。
- 相比 Rust：Rust 是合理替代项，但当前目标是更快完成可靠 MVP，Go 的默认投入产出比更高。
- Go 不进入硬实时音频处理路径；音频与模型计算由 worker 负责。
- cgo 不扩散到整个项目：GGUF 使用 llama-server 子进程；ONNX 若 Go 绑定构建复杂，可改为独立 C++ worker。

---

## 5. MLX 实现要求：不绑定 Python

MLX Core 本身提供 Python、C++、Swift 和 C 接口，因此 **MLX 不等于必须使用 Python**。

需要区分：

| 层 | 说明 |
|---|---|
| MLX Core | 数组计算、Metal GPU、统一内存，可不使用 Python |
| 模型推理实现 | 模型结构、权重加载、Tokenizer、生成循环、音频前后处理，取决于对应语言的现成生态 |

### 5.1 实现选择

- **Python sidecar**：直接复用 mlx-lm、mlx-whisper、mlx-audio 等现成实现，覆盖广、接入快。
- **Swift worker**：无 Python、适合 Mac 原生部署；MLX LLM 可优先评估 `mlx-swift-lm` 等现有实现。
- **C++ / C worker**：技术可行，但若缺少现成模型实现，移植成本最高，不作为默认路线。
- 某个 MLX 语音模型若只有 Python 实现，应在“薄 Python sidecar”“自行移植”“暂不接入该模型”之间按价值决定。

### 5.2 工程约束

- Python sidecar 如被采用，只能包含模型加载和推理转发，不包含业务逻辑。
- Python 推理的重型计算仍由 MLX C++/Metal 核心执行；重点优化 IPC、流式输出和音频数据复制。
- 大音频不得通过 JSON base64 在主服务与 worker 之间反复复制。
- manifest 需要分别声明 `runtime: mlx` 和 `implementation: python|swift|cpp`，不得把二者混为一谈。

---

## 6. 功能需求

### 6.1 模型注册与 manifest

- 每个模型由一份 manifest 描述，新增模型原则上不修改主服务代码。
- manifest 声明能力、引擎、实现、模型包布局、来源、文件、默认参数、资源需求、能力标签和扩展参数 schema。
- 服务启动时加载 manifest，并提供校验错误。
- 模型 ID 全局唯一，API 中的 `model` 字段映射到 manifest ID。

### 6.2 模型来源与下载

- 支持 Hugging Face 和 ModelScope。
- Go 直接调用平台 HTTP API 获取仓库信息和下载文件，不依赖 Python SDK。
- 支持文件清单、下载进度、断点续传、失败重试和取消。
- 下载前后检查磁盘空间；模型文件进入正式目录前使用临时目录。
- 下载完成后按 manifest 校验文件完整性；校验通过才进入“已下载”状态。
- 模型删除只删除明确归属于该模型的文件，避免误删共享文件。

### 6.3 模型生命周期

```text
未下载 → 下载中 → 已下载 → 加载中 → 运行中 → 停止中 → 已停止
   │        │         │         │         │
   │        └─ 失败   │         └─ 失败   └─ 异常退出（保留诊断信息）
   │                  │
   └──────────────────└──────────→ 删除文件（独立操作）
```

要求：

- “卸载”释放内存/进程资源，不删除文件。
- “删除”清理磁盘文件，不等于运行时卸载；已加载模型删除前必须先安全卸载。
- `download/load/unload/delete` 均为异步任务，返回任务 ID。
- 页面可通过 SSE 获取进度，也必须能通过 REST 重新查询真实状态。
- 服务重启后恢复模型与 worker 的真实状态，不能只恢复数据库中的标志位。

### 6.4 资源管理

- 记录模型磁盘占用和可获取的内存/资源信息。
- 支持最大驻留模型数、空闲自动卸载 TTL 和 LRU 淘汰；MVP 可先实现配置与手动卸载。
- 明确单实例并发限制、请求队列和过载错误。
- 资源不足时返回明确错误，不得无限排队或假装加载成功。

### 6.5 Playground

- 按能力选择模型并发起真实推理。
- 根据 manifest 自动生成扩展参数表单。
- ASR：上传音频、查看文本和耗时。
- TTS：输入文本、合成并播放音频。
- LLM：发送消息、查看流式输出。
- 保存实测记录：模型、参数、耗时、输入规模、结果或错误。
- 未接入真实 worker 时必须明确显示 mock 状态，不得伪装为真实推理。

---

## 7. API 规范

### 7.1 OpenAI 兼容与扩展原则

- 原生字段、请求格式和响应结构严格兼容 OpenAI。
- 扩展字段统一位于 `runtime_options`，避免污染标准字段。
- 每个模型支持的扩展键由 `runtime_options_schema` 声明。
- 主服务按 schema 校验；不支持的参数返回可理解错误。
- 标准客户端忽略扩展字段后仍应可以使用基础能力。

### 7.2 数据面端点

| 端点 | 用途 | 说明 |
|---|---|---|
| `POST /v1/audio/transcriptions` | ASR | 支持文件上传；扩展 VAD、分离、语言提示、流式输出 |
| `POST /v1/audio/speech` | TTS | 标准 `voice/response_format/speed`；扩展克隆、风格、流式输出 |
| `POST /v1/chat/completions` | LLM | 支持 OpenAI 流式输出；扩展领域提示、术语表等 |
| `POST /v1/audio/stream` | 自定义流式语音管道 | WebSocket，后置实现；不复用为普通 REST 的替代品 |

实时流式没有完全对应的 OpenAI REST 标准，因此自定义 WebSocket 端点独立定义；OpenAI Realtime 协议兼容不在 MVP 范围。

### 7.3 请求示例

```jsonc
// POST /v1/audio/transcriptions（multipart 中的 JSON 字段示意）
{
  "model": "sensevoice-small-onnx",
  "response_format": "verbose_json",
  "timestamp_granularities": ["word"],
  "runtime_options": {
    "language_hint": "en",
    "vad": { "enabled": true, "max_segment_s": 15 },
    "diarization": false,
    "stream": true
  }
}
```

```jsonc
// POST /v1/audio/speech
{
  "model": "kokoro-onnx",
  "input": "要合成的文本",
  "voice": "default",
  "response_format": "wav",
  "speed": 1.0,
  "runtime_options": {
    "stream": true
  }
}
```

MLX 音色克隆模型可在其 manifest 声明后支持：

```jsonc
{
  "model": "voxcpm2-mlx",
  "input": "要合成的文本",
  "voice": "default",
  "response_format": "wav",
  "runtime_options": {
    "voice_clone": { "ref_audio_file_id": "file_xxx" },
    "instruct": "用新闻播报的语气",
    "stream": true
  }
}
```

### 7.4 控制面端点

| 端点 | 用途 |
|---|---|
| `GET /api/models` | 模型、状态、能力、引擎和资源信息 |
| `GET /api/models/{id}` | 单个模型详情与 manifest |
| `GET /api/models/search` | 搜索 HF / ModelScope，可在核心闭环之后实现 |
| `POST /api/models/download` | 创建下载任务 |
| `POST /api/models/{id}/load` | 创建加载任务 |
| `POST /api/models/{id}/unload` | 创建卸载任务 |
| `DELETE /api/models/{id}` | 创建删除任务 |
| `GET /api/tasks` / `GET /api/tasks/{id}` | 查询任务状态、进度和错误 |
| `GET /api/events` | SSE 推送任务、worker 和系统事件 |
| `GET /healthz` / `GET /readyz` | 健康与就绪检查 |

### 7.5 错误要求

- 统一错误结构：错误码、可读消息、模型 ID、任务 ID、worker 诊断引用。
- 区分参数错误、模型未下载、模型未加载、资源不足、worker 崩溃、推理失败、取消和超时。
- 不向前端暴露本机敏感路径或完整环境信息；详细诊断保存在受控日志中。

---

## 8. 模型 manifest 规范（草案）

```jsonc
{
  "id": "sensevoice-small-onnx",
  "name": "SenseVoice Small (ONNX)",
  "capability": "asr",
  "runtime": "onnx",
  "implementation": "sherpa-onnx",
  "layout": "sherpa-onnx-package",
  "source": {
    "huggingface": "csukuangfj/sherpa-onnx-sense-voice-zh-en-ja-ko-yue-2024-07-17",
    "modelscope": "<对应仓库，接入前核实>"
  },
  "files": ["model.int8.onnx", "tokens.txt"],
  "capabilities": {
    "streaming": false,
    "languages": ["zh", "en", "ja", "ko", "yue"],
    "voice_clone": false
  },
  "defaults": {
    "num_threads": 4,
    "provider": "cpu"
  },
  "runtime_options_schema": {
    "language_hint": {
      "type": "string",
      "enum": ["zh", "en", "ja", "ko", "yue", "auto"]
    },
    "vad": { "type": "object" },
    "diarization": { "type": "boolean" },
    "stream": { "type": "boolean" }
  },
  "resources": {
    "disk_mb": 468,
    "ram_mb": 1024
  },
  "license": "以模型仓库为准，接入前核实"
}
```

对于 MLX 模型，额外明确实现：

```jsonc
{
  "runtime": "mlx",
  "implementation": "swift"
}
```

### 8.1 关键约束

- `layout` 必填：sherpa-onnx 官方包、GGUF 单文件、HF/ModelScope 通用目录等布局不同。
- `runtime` 与 `implementation` 分离：同一 MLX 模型可能有 Python、Swift 或 C++ 实现。
- `capabilities.streaming` 表示模型/worker 的真实能力，不把应用层 VAD 切段包装成模型原生流式。
- 文件大小、内存需求、许可证和仓库地址在接入前核实，不把估算值写成事实。

---

## 9. worker 协议要求

worker 协议必须在编码前单独形成 `docs/worker-protocol.md`，并保持语言无关。

至少定义：

1. `health`：worker 存活与就绪状态。
2. `load`：模型实例 ID、manifest、模型路径和资源参数。
3. `unload`：释放指定模型实例。
4. `infer`：按能力区分的非流式推理请求与响应。
5. `stream`：增量输出、完成、错误和取消。
6. `cancel`：取消排队或执行中的请求。
7. 实例并发、队列、超时和背压。
8. worker 崩溃、重启和主服务恢复策略。
9. 统一错误码和诊断信息。
10. 音频与大对象传输方式。

约束：

- 控制消息可以使用 JSON；音频与大型二进制数据使用文件、二进制帧或共享缓冲区，不使用 JSON base64 作为默认传输。
- 协议不依赖 Go 类型或 Python 对象，保证 Swift/C++/Rust 可实现。
- llama-server 这类已有 HTTP 服务的 worker 可由适配层接入，不要求修改上游。
- 协议版本化，后续扩展保持向后兼容。

---

## 10. Next.js Web UI 需求与约定

### 10.1 技术组合

- Next.js App Router + TypeScript 严格模式。
- Tailwind CSS + shadcn/ui。
- TanStack Query 管理服务端状态、刷新和缓存。
- React Hook Form + Zod 处理 Playground 动态表单。
- 本地状态优先使用组件状态；确有跨页面需求再引入 Zustand，不默认引入 Redux。
- 使用 pnpm；Next.js 采用实施时的当前稳定版。
- 本机部署支持 standalone 输出，不依赖 Vercel 或云服务。

### 10.2 页面

1. **模型广场**：manifest 列表、按仓库添加、平台搜索、下载。平台搜索可后置。
2. **我的模型**：状态、加载/卸载/删除、资源占用和错误诊断，为第一优先级。
3. **Playground**：ASR → TTS → LLM 分阶段开放，支持真实性能记录。
4. **任务与日志**：异步任务、下载进度、worker 事件和错误；MVP 不实现复杂终端。

### 10.3 前后端交互约定

- Next.js 只负责 UI，不复制模型状态机和 worker 业务逻辑。
- 开发环境可用 rewrites 代理普通 HTTP API；生产环境保留可配置 API 地址。
- 大音频直接上传 Go 服务，不经 Next.js Route Handler 中转。
- SSE/WebSocket 不使用 Server Actions 封装。
- 推送断开时通过 REST 重新获取真实状态，不能只靠事件流维持页面。
- 服务端组件用于布局与静态内容；高交互区域按需使用客户端组件，不无差别添加 `"use client"`。

---

## 11. 非功能需求

### 11.1 部署与依赖

- Go 主服务可单二进制运行。
- 默认仅监听 `127.0.0.1`；修改监听地址需要显式配置。
- 模型目录、临时目录、日志目录和端口均可配置。
- ONNX / GGUF 路径不依赖 Python。
- MLX Python sidecar 如启用，使用独立环境，不污染系统 Python。

### 11.2 可观测性

- 请求 ID、任务 ID、模型 ID、worker 实例 ID 全链路关联。
- 记录模型加载耗时、首个结果延迟、总耗时、输入规模和错误。
- 提供结构化日志和任务历史；不在日志中默认保存用户音频或敏感文本。

### 11.3 测试与验收

- 单元测试：manifest 校验、状态机、路由、参数校验、错误映射。
- 集成测试：worker 启停、崩溃恢复、取消、SSE 重连。
- CI 使用小 fixture/mock worker，不依赖每次下载大模型。
- 真实模型验收单独执行，必须记录实际模型、版本、硬件和结果。
- 任何 mock 能力必须在 UI、API 和交付说明中明确标识。

---

## 12. 首批候选模型（均需实测与许可证核验）

| 能力 | 候选模型 | 引擎 / 实现 | 备注 |
|---|---|---|---|
| VAD / 断句 | Silero VAD；Ten VAD 备选 | ONNX / sherpa-onnx | 支持实时处理 |
| 流式 ASR | Zipformer 双语 / 流式 Paraformer | ONNX / sherpa-onnx | 实时识别候选 |
| 离线高质量 ASR | SenseVoice；Whisper large-v3 系 | ONNX；MLX / GGUF 备选 | 非流式模型由应用层 VAD 切段 |
| 标点恢复 | CT-Transformer | ONNX / sherpa-onnx | 提升文本可读性与下游翻译质量 |
| LLM | Qwen 系 GGUF 量化 | GGUF / llama.cpp | MLX Swift 可另行对比 |
| TTS 首发 | Kokoro | ONNX / sherpa-onnx | 轻量、固定音色 |
| TTS 增强 | VoxCPM2、F5-TTS 等 | MLX；实现逐模型确认 | 音色克隆与表现力 |
| 说话人分离 / 识别 | pyannote 分段 + 3D-Speaker / WeSpeaker | ONNX / sherpa-onnx | 多人转写基础 |
| 语音增强 / 分离 | GTCRN、DPDFNet、人声/伴奏分轨 | ONNX / sherpa-onnx | 音频预处理 |

sherpa-onnx 可作为语音能力底座，覆盖 ASR、TTS、VAD、说话人相关、标点、增强和分离等能力。非流式 ASR 和句级 TTS 的应用层流式策略不属于 OmniRuntime。

---

## 13. 分阶段交付与验收

### 阶段 0：开发交接与契约

交付：

- `CLAUDE.md`：开发规则、目录边界、命令和禁止事项。
- `docs/worker-protocol.md`：语言无关协议。
- API 契约：OpenAPI 或等价 schema。
- 第一批真实 manifest。
- `tasks/001-foundation.md`：第一阶段任务与验收。

### 阶段 1：基础骨架

- Go 主服务、Next.js UI、统一目录和启动命令。
- manifest 加载、健康检查、模型列表。
- UI 能读取并展示真实 manifest 与模型状态。

### 阶段 2：模型管理

- 下载、状态机、异步任务、SSE 进度、卸载与删除。
- 断线重连后能恢复真实任务状态。
- 此阶段可不做推理，但不得把模拟状态称为真实下载或加载。

### 阶段 3：第一个真实推理闭环

- 接入一个 ONNX ASR 模型。
- 从下载、加载到 `POST /v1/audio/transcriptions` 全流程可用。
- Playground 上传音频能得到真实识别结果和耗时。

### 阶段 4：TTS

- 接入 Kokoro，提供 `POST /v1/audio/speech`。
- Playground 可合成并播放音频。

### 阶段 5：GGUF LLM

- Go 管理 llama-server。
- `/v1/chat/completions` 支持真实流式输出。

### 阶段 6：MLX

- 优先评估 MLX Swift LLM worker。
- 对只有 Python 实现的 MLX 语音模型，再决定是否使用薄 Python sidecar。
- 验证同一 worker 协议可由不同语言实现。

### 阶段 7：自定义流式管道

- 基础模型能力稳定后再实现 WebSocket 流式接口。
- 验证流式输出、取消、背压和异常恢复。

每个阶段都必须：运行构建与测试、提供实际验收命令、记录真实结果、列出未完成项，不扩大任务范围。

---

## 14. 使用 Claude Code 等编码工具的开发交接方式

`design.md` 是必要的设计上下文，但不建议只凭本文档一句“开始开发”就一次性生成完整系统。

推荐交接结构：

```text
omniruntime/
├─ CLAUDE.md
├─ docs/
│  ├─ design.md
│  ├─ worker-protocol.md
│  └─ api/
├─ models/
│  └─ manifests/
└─ tasks/
   ├─ 001-foundation.md
   ├─ 002-model-management.md
   ├─ 003-onnx-asr.md
   └─ ...
```

给编码工具的任务要求：

1. 先阅读 `CLAUDE.md`、本文档、worker 协议和当前任务文件。
2. 只完成当前任务，不实现后续阶段和未来应用。
3. 开始前先给目录结构与实现计划；文档冲突或缺失时先列出，不自行猜测。
4. 完成后运行构建和测试，给出真实结果与验收步骤。
5. 不得把 mock 推理、模拟下载或静态页面描述为真实完成的能力。

---

## 15. 决策记录（ADR 摘要）

| # | 决策 | 理由 / 状态 |
|---|---|---|
| 1 | 本阶段定位为 AI 基础设施，不实现具体场景 | 为同传、转写、学习等未来应用提供统一接口 |
| 2 | MLX / GGUF / ONNX 都支持，由模型文件及实现决定引擎 | 单一引擎无法覆盖目标开源模型生态 |
| 3 | 运行侧排除 PyTorch / CUDA | 安装、构建和部署成本不可接受 |
| 4 | 服务不承担模型转换职责 | 转换由外部工具负责 |
| 5 | 当前不接入云端 provider | 保留未来可能，不进入当前范围 |
| 6 | 语音底座采用 sherpa-onnx，GGUF LLM 使用 llama.cpp | 语音覆盖广、部署简单；MLX 按需增强 |
| 7 | OpenAI 兼容 REST + `runtime_options` 扩展 | 融入现有生态，同时允许模型特性扩展 |
| 8 | 自定义流式管道使用 WebSocket，Realtime 协议后置 | 避免 MVP 承担不必要的协议复杂度 |
| 9 | worker 隔离，协议语言无关 | 崩溃隔离、依赖解耦、避免语言绑定 |
| 10 | manifest 驱动，区分 runtime、implementation 和 layout | 新增模型不改代码，准确描述模型实现和文件结构 |
| 11 | 主服务 Go，Web UI Next.js | 控制面/网关与部署效率优先；UI 独立进化 |
| 12 | MLX 不绑定 Python；LLM 优先评估 Swift worker | MLX Core 有 C++/Swift/C 接口；按模型实现选择 |
| 13 | MLX 仅有 Python 实现时可采用薄 sidecar | 复用现成模型生态，业务仍保持 Go |
| 14 | 下载由 Go 直接调用 HF/ModelScope HTTP API | 不引入 Python SDK，支持断点续传 |
| 15 | Mac 优先、预留跨平台；本机单用户优先 | 默认基线，可按实际需求调整 |
| 16 | Playground 实测驱动模型选型 | 同能力多模型、多引擎并存，以数据决策 |
| 17 | 分阶段垂直交付，不一次性生成完整系统 | 每个阶段都有真实可验收结果，降低接口漂移和假完成风险 |
