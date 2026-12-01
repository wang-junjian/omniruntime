# OmniRuntime 开发规则

## 当前范围

当前交付包含阶段 0 契约、阶段 1 基础骨架和阶段 2 模型管理。实现真实 HTTP 下载、断点续传、有限重试、取消、持久化任务、SSE、删除、重启恢复和管理页面。

不要实现 worker、真实模型加载、卸载、推理、模型搜索或 Playground。加载与卸载保持 planned，不返回假成功。

`docs/design.md` 定义产品方向。`tasks/002-model-management.md` 定义当前验收范围。不要修改 `docs/design.md` 来扩大当前范围。

## 数据与架构

- Go 是模型状态的唯一所有者。
- `internal/manifest` 严格校验外部 JSON。业务代码只接收已验证类型。
- `internal/model` 拥有不可变注册表和正式文件观察。每次查询都重新计算大小和 SHA-256。
- `internal/task` 拥有任务状态机、每模型活动任务索引、有界队列、取消、持久化和订阅。
- `internal/control` 组合注册表与任务管理器，执行下载和删除。
- `internal/download` 负责上游 URL、真实 HTTP、partial 文件和校验后原子发布。
- `internal/httpapi` 只负责 HTTP、SSE 和统一错误映射。
- `cmd/omniruntime` 只负责 flag、进程启动和优雅停止。
- Go 只使用标准库。Web 不新增依赖，只读取同源 API。

## 真实性规则

- 禁止用 mock 下载、静态模型数据或模拟推理冒充真实能力。
- 正式文件只有大小和 SHA-256 均匹配时才是 `verified`。
- 活动下载或删除优先决定模型状态。没有活动任务时，文件全部通过校验才是 `downloaded`。
- 最近一次下载失败且文件未全部通过校验时，状态为 `download_failed`。取消不算失败。
- 下载先写入 `model-dir/.partial/<id>/`。只有校验通过才原子重命名到正式路径。
- 取消和进程中断保留可续传 partial。校验失败的 partial 必须删除，不能复用。
- 重启时把遗留 queued/running 任务标为 `service_restarted` 失败，不自动重放。
- 删除只处理 manifest 声明的文件、该模型 partial 目录和空目录。保留未知文件。
- API 失败时显示真实错误和重试入口。未实现功能不能做成可点击按钮。
- 默认测试使用临时目录和小文件本地上游，不访问公网。

## 开发命令

在仓库根目录运行默认验收。

```sh
scripts/verify.sh
```

脚本可从任意当前目录调用。它检查 Go 和 Web 构建，启动本地上游、真实 Go 与 standalone 服务，验收下载、续传、取消、删除、重启恢复、REST 和 SSE。失败时保留日志和 partial 文件。

手动运行 Go 检查。

```sh
gofmt -w cmd internal
go test ./...
go vet ./...
go build ./cmd/omniruntime
```

启动 Go 服务。

```sh
go run ./cmd/omniruntime \
  -listen 127.0.0.1:8080 \
  -manifest-dir models/manifests \
  -model-dir data/models \
  -task-dir data/tasks
```

在 `web/` 运行 Web 检查。

```sh
pnpm install
pnpm lint
OMNIRUNTIME_API_URL=http://127.0.0.1:8080 pnpm build
```

standalone rewrites 在构建时固化 Go 地址。Go 地址变化后需要重新构建。

真实 SenseVoice 公网下载是独立验收。默认验收不会运行它。

```sh
scripts/verify-real-download.sh
```

## 交付要求

交付说明列出实际运行的命令和结果。未运行的检查明确写为未运行。不要声称已经实测真实模型下载或推理，除非对应真实验收已经运行并通过。
