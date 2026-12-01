# 阶段 2 模型管理验收记录

日期：2026-12-01

## 验收环境

| 项目 | 实际值 |
| --- | --- |
| 系统 | macOS 26.5.2，arm64 |
| 处理器 | Apple M2 Max |
| 内存 | 68,719,476,736 字节 |
| Go | 1.27.4 |
| Node.js | 24.16.0 |
| pnpm | 10.33.2 |
| Next.js | 16.4.6 |

## 默认离线验收

运行命令：

```sh
scripts/verify.sh
go test -race ./...
go vet ./...
GOOS=windows GOARCH=amd64 go build -o /tmp/omniruntime-stage2-review.exe ./cmd/omniruntime
```

全部命令退出码为 0。默认验收覆盖以下真实行为。

- gofmt、Go 测试、Go vet、Go 构建、Web lint 和 Next.js 生产构建。
- 本地 HTTP 异常断流后的重试和 Range 续传。
- Hugging Face 与 ModelScope 的 URL 生成和下载路径。
- 文件大小与 SHA-256 校验、原子发布、取消后保留 partial 和后续续传。
- 任务持久化、重启后的 `service_restarted`、模型文件恢复和任务查询。
- Go SSE、standalone 同源 REST 与 SSE 转发。
- 删除声明文件并保留未知文件。
- 404、405 和 `Allow` 头。

默认验收只使用本地小文件。ModelScope 只完成本机 URL 和传输验证，未进行 ModelScope 公网验收。

OpenAPI 使用 Ruby 标准库完成 YAML 解析。16 个路径的本地 `$ref` 均有效。外部 Redocly lint 未运行。

## 真实 Hugging Face 验收

运行命令：

```sh
OMNIRUNTIME_REAL_DOWNLOAD_TIMEOUT=540 scripts/verify-real-download.sh
```

命令退出码为 0。实际模型与文件如下。

| 项目 | 实际值 |
| --- | --- |
| 模型 ID | `sensevoice-small-onnx` |
| 上游 | Hugging Face |
| 仓库 | `csukuangfj/sherpa-onnx-sense-voice-zh-en-ja-ko-yue-2024-07-17` |
| revision | `2365baeacb507f821a0c8120fcee3d484dba7a07` |
| `model.int8.onnx` | 239,233,841 字节 |
| `tokens.txt` | 315,894 字节 |
| 总字节数 | 239,549,735 |

脚本实际创建并完成下载任务，最终任务输出为：

```text
download succeeded 100.0% 239549735/239549735
真实 SenseVoice 下载和两个文件的 SHA-256 校验通过。
```

模型详情返回 `downloaded`。两个声明文件均为 `present=true`、`verified=true`，实际大小与 manifest 一致。

脚本随后创建并完成删除任务，输出为：

```text
delete succeeded 100.0% 0/0
真实删除任务和声明文件清理通过。
真实公网下载与删除验收全部通过。
```

声明文件和该模型的 partial 目录均已清理。验收进程和临时目录已清理。本次只验收下载、完整性校验和删除，没有执行模型加载或推理，也不提供下载速度结论。

## 验收边界

模型加载、卸载、模型搜索、worker、推理、Playground 和 WebSocket 数据面仍未实现。相关 OpenAPI 操作保持 `planned`。
