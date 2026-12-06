# 端侧模型选型清单（2026-12）

配套文档：[`model-selection-2026-12.html`](model-selection-2026-12.html)（单文件，零外部依赖，浏览器直接打开）。

本目录只做两件事：**说清该选谁**，以及**把选中的模型变成能落盘的 manifest**。

## 文件

| 文件 | 用途 |
|---|---|
| `model-selection-2026-12.html` | 主交付：11 章选型报告，含版本闸门、四类能力清单、分档与落地顺序 |
| `fill_integrity.py` | 用 ModelScope 公共 API 填充 `file_integrity`（size + SHA-256），零依赖 |
| `drafts/*.draft.json` | 待填充的 manifest 草案 |
| `drafts/*.json` | 已填充真实元数据的 manifest，可直接使用 |

## 已生成的 manifest

`drafts/qwen3.5-9b-instruct-q4-k-m-gguf.json`

- 来源 ModelScope `unsloth/Qwen3.5-9B-GGUF`，revision `ae90f0d1c1be2b9250b0ef68265615f6fe3c777b`
- 单个文件 `Qwen3.5-9B-Q4_K_M.gguf`，5,680,522,464 字节，SHA-256 `03b74727…52b7e8`
- 用项目二进制实测：`loaded 1 models; listening on http://127.0.0.1:19099`

**但先别急着用。** 这份 manifest 能通过结构校验、能被服务加载为模型条目，不等于 llama.cpp b13007 能推理它——Qwen3.5 的 Gated DeltaNet 架构需要 2026-05 之后的 build。见报告 §03。

### 落地步骤

```sh
# 1. 升级 llama.cpp 到 2026-11 之后的 build（含 GDN 重放修复）
scripts/fetch-llama-cpp.sh          # 需同步更新其中固定的 commit / 归档哈希

# 2. 放入正式 manifest 目录
cp docs/model-selection/drafts/qwen3.5-9b-instruct-q4-k-m-gguf.json models/manifests/

# 3. 启动后先下载再加载，观察 task 状态
scripts/run-local.sh
```

## 为新模型生成 manifest

```sh
# 1. 写草案：files 里只列要声明的文件，file_integrity 留空
# 2. 填充真实 size / SHA-256 与固定 revision
python3 docs/model-selection/fill_integrity.py \
  docs/model-selection/drafts/<name>.draft.json \
  --repo <owner>/<repo> \
  --out docs/model-selection/drafts/<name>.json
```

脚本行为：

- 只依赖 Python 标准库，走 `modelscope.cn` 公开 API；
- `files` 中任一文件找不到或缺 SHA-256 就**退出码 1，不输出半成品**；
- 自动把 `source.modelscope` 与 `source.revision` 写成真实仓库和最后一次提交的 commit。

若目标模型只在 Hugging Face 上（例如 Kokoro v1.1 的 `csukuangfj/kokoro-multi-lang-v1_1`），需先把 API 基址换成可访问的镜像，或手工从 HF 文件页取 `size` 与 LFS `oid`。本次核实时 HF 直连与 hf-mirror 均不可达。

## 两个容易误解的点

1. **manifest 校验是结构校验，不是真实性校验。** `sha256` 只要求 64 位小写十六进制；写错的 SHA-256 不会阻止服务启动，但会让下载/加载阶段的文件校验失败。`fill_integrity.py` 的价值就是把这个问题提前到生成时暴露。
2. **能加载 ≠ 能推理。** manifest 被接受只说明模型条目合法；真正能否推理取决于 llama.cpp / sherpa-onnx / MLX 是否支持该架构。这也是报告把「运行时版本闸门」单独列一章的原因。

## 未完成项

- Kokoro v1.1 的 manifest 未生成：包内文件名需先确认，且当前网络拿不到该仓库。
- 未在本机对任何候选模型跑性能基准；报告中的性能数字均为外部测量或厂商自述，已逐条标注来源。
- 视觉与多模态 manifest 未生成：加载器尚不支持 mmproj。
