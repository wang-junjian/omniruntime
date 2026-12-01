# 任务 002：阶段 2 模型管理

## 范围

本任务在阶段 0 和阶段 1 上交付以下能力。

- Hugging Face 和 ModelScope 的固定 revision 文件下载。
- 真实 HTTP Range 断点续传、200 重置、416 处理、有限自动重试和取消。
- 下载前后磁盘空间检查、流式 SHA-256 校验和原子发布。
- 下载与删除的异步任务、有界队列、取消和 JSON 持久化。
- 任务 REST、SSE 进度、模型删除和重启真实状态恢复。
- “我的模型”操作、独立任务页面和 standalone 同源转发。
- 离线小文件集成验收，以及独立的真实 SenseVoice 公网验收脚本。

Go 只使用标准库。Web 使用现有 Next.js 和 TanStack Query 依赖。

## 架构与状态机

1. `model.Registry` 拥有 manifest 和正式文件观察。没有第二份可变模型数据库。
2. `task.Manager` 拥有任务状态机、每模型活动任务索引、有界队列、取消函数和 SSE 订阅者。
3. `control.Service` 组合 Registry 与 Manager。HTTP 只做输入校验和传输映射。
4. 每个模型同时只允许一个 download 或 delete 任务。冲突返回 409，队列满返回 429 `queue_full`。
5. 任务状态为 queued、running、succeeded、failed、cancelled。任务类型只有 download 和 delete。
6. 活动下载对应 `downloading`，活动删除对应 `deleting`。
7. 没有活动任务时，全部声明文件 verified 对应 `downloaded`。最近一次 download 失败对应 `download_failed`。其他情况为 `not_downloaded`。
8. 取消不是 `download_failed`。删除失败后重新读取当前文件。服务不增加 loaded 或 running 模型状态。
9. 加载、卸载、搜索、worker 和推理端点保持 planned。

## 下载与文件规则

- 请求体为 `{"model_id":"...","provider":"可选"}`。provider 只允许 huggingface 和 modelscope。
- 缺省 provider 选择唯一可用源。两个源都存在时选择 huggingface。
- Hugging Face 路径为 `<base>/<repo>/resolve/<revision>/<path>`。
- ModelScope 路径为 `<base>/models/<repo>/resolve/<revision>/<path>`。
- 路径段严格转义，仓库和文件路径不能改变 URL 主机。
- 下载写入 `model-dir/.partial/<id>/<path>`。正式路径仍是 `model-dir/<id>/<path>`。
- 已验证的正式文件跳过下载。其他正式文件只有在新文件校验通过后才被原子替换。
- Range 续传按当前 partial 大小计算进度。重试和 200 重置不能重复计数。
- 网络错误、408、429 和 5xx 最多自动重试三次。退避有界并尊重 context。
- checksum mismatch 和其他 4xx 不自动重试。校验失败的 partial 会删除。
- 取消停止 HTTP 和文件写入，保留可续传 partial，不设置全局总下载超时。
- 连接和响应头有超时。Mac 和 Linux 使用 `syscall.Statfs`，其他平台由独立构建文件处理。
- 删除不调用正式模型根目录的 RemoveAll。未知文件会保留。

## 持久化与恢复

- 每个任务保存为 `task-dir/<uuid>.json`，临时文件通过原子重命名发布。
- UUID 由 `crypto/rand` 生成。时间使用 UTC RFC3339Nano。
- 每次状态更新先持久化，再发布 SSE。
- 列表按创建时间倒序。进度记录 bytes_done、bytes_total、progress 和统一 error。
- 普通进度写入按时间节流。终态必须持久化最终字节数和进度。
- 启动时读取真实任务文件。遗留 queued/running 任务变为 failed，错误码为 service_restarted。
- 启动后活动索引为空。模型状态由活动任务和真实文件重新计算。
- partial 文件保留，新下载任务可以继续使用。
- SSE 支持 task.updated 和 system.notice。连接建立发送 REST 同步通知，并发送 heartbeat。
- 不支持 Last-Event-ID 或事件回放。慢订阅者使用有界 channel，溢出时断开。
- 客户端在 onopen、onerror 和 system.notice 后通过 REST 同步。

## 验收命令

运行默认离线验收。

```sh
scripts/verify.sh
```

脚本可从任意当前目录调用。它执行以下检查。

1. `gofmt` 无差异。
2. `go test ./...`。
3. `go vet ./...`。
4. 临时目录中的 `go build`。
5. `pnpm lint` 和 `pnpm build`。
6. Ruby 标准库解析 OpenAPI YAML 并检查本地引用。
7. 本地上游提供两个带真实摘要的小文件、Range、首次异常断流和可控慢速。
8. 真实 Go 完成下载、SSE、任务查询、取消后续传、重启恢复和删除。
9. standalone 提供模型页、任务页、同源 API 和 SSE 转发。
10. 404、405 和 Allow 头正确，未知文件在删除后保留。

默认端口为 Go 18080、Web 13000、上游 18081。可设置以下环境变量。

```sh
OMNIRUNTIME_VERIFY_GO_PORT=28080 \
OMNIRUNTIME_VERIFY_WEB_PORT=23000 \
OMNIRUNTIME_VERIFY_UPSTREAM_PORT=28081 \
scripts/verify.sh
```

`OMNIRUNTIME_VERIFY_TASK_TIMEOUT_MS` 控制小文件任务等待时间。成功时清理进程和临时目录。失败时保留日志与 partial 路径。

单独运行真实 SenseVoice 公网验收。

```sh
scripts/verify-real-download.sh
```

该脚本使用真实 SenseVoice manifest 和公网 Hugging Face。它创建下载任务，等待终态，断言两个文件 verified 和模型 downloaded，再创建删除任务并检查文件清理。

`OMNIRUNTIME_REAL_GO_PORT` 修改端口，默认 18090。`OMNIRUNTIME_REAL_DOWNLOAD_TIMEOUT` 修改每个任务的等待秒数，默认 1800。成功时清理进程和临时文件。失败时保留日志与 partial 路径。默认验收不运行该脚本。

补充 Go 检查。

```sh
go test -race ./...
GOOS=windows GOARCH=amd64 go build ./cmd/omniruntime
```

## 行为测试边界

- 任务测试覆盖持久化、排队、取消、队列满、模型冲突、重启恢复和慢订阅者断开。
- 下载测试覆盖两种 provider、Range、200、416、异常 EOF、有限重试、checksum 拒绝、超限写入和取消。
- 控制测试覆盖模型状态、provider 缺省选择、删除幂等和未知文件保留。
- HTTP 测试覆盖真实下载删除闭环、任务查询、过滤、取消、错误映射、404、405 和 SSE。
- 默认集成测试只访问本地上游。fixture 结果不能描述成真实公网验收。

## 排除项

本任务不实现 worker、真实模型加载、卸载、模型搜索、推理、Playground、WebSocket 数据面或性能结论。

本任务不要求在默认验收中下载真实大模型。只有 `verify-real-download.sh` 的成功输出可以证明真实 SenseVoice 下载和删除。

2026-12-01 已运行默认离线验收和真实 Hugging Face 验收，全部通过。实际环境、命令和结果见 [阶段 2 验收记录](../docs/acceptance/002-model-management.md)。
