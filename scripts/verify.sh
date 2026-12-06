#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
GO_PORT="${OMNIRUNTIME_VERIFY_GO_PORT:-18080}"
WEB_PORT="${OMNIRUNTIME_VERIFY_WEB_PORT:-13000}"
UPSTREAM_PORT="${OMNIRUNTIME_VERIFY_UPSTREAM_PORT:-18081}"
GO_URL="http://127.0.0.1:${GO_PORT}"
UPSTREAM_URL="http://127.0.0.1:${UPSTREAM_PORT}"

if [[ "$GO_PORT" == "$WEB_PORT" || "$GO_PORT" == "$UPSTREAM_PORT" || "$WEB_PORT" == "$UPSTREAM_PORT" ]]; then
  printf 'Go、Web 和本地上游验收端口必须不同。\n' >&2
  exit 2
fi

WORK_DIR="$(mktemp -d "${TMPDIR:-/tmp}/omniruntime-model-management.XXXXXX")"
LOG_DIR="$WORK_DIR/logs"
GO_LOG="$LOG_DIR/go.log"
WEB_LOG="$LOG_DIR/web.log"
UPSTREAM_LOG="$LOG_DIR/upstream.log"
GO_BIN="$WORK_DIR/omniruntime"
FIXTURE_WORKER_BIN="$WORK_DIR/omniruntime-fixture-worker"
FIXTURE_LLAMA_BIN="$WORK_DIR/omniruntime-fixture-llama-server"
MODEL_DIR="$WORK_DIR/models"
TASK_DIR="$WORK_DIR/tasks"
ARTIFACT_DIR="$WORK_DIR/artifacts"
RUNTIME_DIR="$WORK_DIR/runtime"
MANIFEST_DIR="$WORK_DIR/manifests"
UPSTREAM_PID=""
FLOW_PID=""
SUCCEEDED=0
mkdir -p "$LOG_DIR" "$MODEL_DIR" "$TASK_DIR" "$ARTIFACT_DIR" "$RUNTIME_DIR" "$MANIFEST_DIR"
: >"$GO_LOG"
: >"$WEB_LOG"
: >"$UPSTREAM_LOG"
cp "$ROOT_DIR/models/manifests/sensevoice-small-onnx.json" "$MANIFEST_DIR/"
cp "$ROOT_DIR/models/manifests/kokoro-int8-multi-lang-v1_0-onnx.json" "$MANIFEST_DIR/"
cp "$ROOT_DIR/models/manifests/qwen3.5-0.8b-q4_0-gguf.json" "$MANIFEST_DIR/"
cp "$ROOT_DIR/models/manifests/minicpm-v-4.7-1b-q4_k_m-gguf.json" "$MANIFEST_DIR/"
cp "$ROOT_DIR/models/manifests/voxcpm2-8bit-mlx.json" "$MANIFEST_DIR/"
node "$ROOT_DIR/scripts/upstream-fixture.mjs" --write-manifest "$MANIFEST_DIR"

cleanup() {
  local status=$?
  trap - EXIT
  if [[ -n "$FLOW_PID" ]]; then
    kill "$FLOW_PID" 2>/dev/null || true
  fi
  if [[ -n "$UPSTREAM_PID" ]]; then
    kill "$UPSTREAM_PID" 2>/dev/null || true
  fi
  if [[ -n "$FLOW_PID" ]]; then
    wait "$FLOW_PID" 2>/dev/null || true
  fi
  if [[ -n "$UPSTREAM_PID" ]]; then
    wait "$UPSTREAM_PID" 2>/dev/null || true
  fi
  if [[ "$status" -eq 0 && "$SUCCEEDED" -eq 1 ]]; then
    rm -rf "$WORK_DIR"
  else
    printf '\n验收失败。日志保留在 %s\n' "$LOG_DIR" >&2
    printf 'Go: %s\nWeb: %s\n上游: %s\npartial: %s\n' "$GO_LOG" "$WEB_LOG" "$UPSTREAM_LOG" "$MODEL_DIR/.partial" >&2
  fi
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

cd "$ROOT_DIR"
printf '[1/8] 检查 gofmt\n'
unformatted="$(gofmt -l cmd internal)"
if [[ -n "$unformatted" ]]; then
  printf '以下 Go 文件需要 gofmt:\n%s\n' "$unformatted" >&2
  exit 1
fi

printf '[2/8] 运行 Go 和 Python worker 测试\n'
go test ./...
python3 -m py_compile workers/mlx-python/worker.py workers/mlx-python/voxcpm2.py
python3 -m unittest discover -s workers/mlx-python -p '*_test.py' -v

printf '[3/8] 运行 go vet ./...\n'
go vet ./...

printf '[4/8] 构建临时 Go、fixture worker 与 fixture llama-server 二进制\n'
go build -o "$GO_BIN" ./cmd/omniruntime
go build -o "$FIXTURE_WORKER_BIN" ./cmd/omniruntime-fixture-worker
go build -o "$FIXTURE_LLAMA_BIN" ./cmd/omniruntime-fixture-llama-server

printf '[5/8] 运行 pnpm lint\n'
pnpm --dir "$ROOT_DIR/web" lint

printf '[6/8] 用 Ruby 标准库检查 OpenAPI YAML 与本地引用\n'
ruby -EUTF-8:UTF-8 - "$ROOT_DIR/docs/api/openapi.yaml" <<'RUBY'
# encoding: UTF-8
require "yaml"
root = YAML.load_file(ARGV[0])
missing = []
walk = nil
walk = lambda do |value|
  case value
  when Hash
    if value["$ref"].is_a?(String) && value["$ref"].start_with?("#/")
      target = value["$ref"][2..].split("/").reduce(root) { |object, key| object.is_a?(Hash) ? object[key] : nil }
      missing << value["$ref"] if target.nil?
    end
    value.each_value { |child| walk.call(child) }
  when Array
    value.each { |child| walk.call(child) }
  end
end
walk.call(root)
abort("missing refs: #{missing.uniq.join(", ")}") unless missing.empty?
puts "OpenAPI YAML 与 #{root.fetch("paths").size} 个路径的本地引用有效"
RUBY

printf '[7/8] 使用固定 Go 地址构建 standalone\n'
OMNIRUNTIME_API_URL="$GO_URL" pnpm --dir "$ROOT_DIR/web" build
(
  cd "$ROOT_DIR/web"
  cp -R .next/static .next/standalone/.next/
)

printf '[8/8] 启动本地上游、真实 Go 和 standalone 进行集成验收\n'
node "$ROOT_DIR/scripts/upstream-fixture.mjs" --listen "127.0.0.1:$UPSTREAM_PORT" >"$UPSTREAM_LOG" 2>&1 &
UPSTREAM_PID=$!
node "$ROOT_DIR/scripts/verify-flow.mjs" \
  --go-bin "$GO_BIN" \
  --fixture-worker-bin "$FIXTURE_WORKER_BIN" \
  --fixture-llama-bin "$FIXTURE_LLAMA_BIN" \
  --mlx-python "$(command -v python3)" \
  --mlx-worker-script "$ROOT_DIR/workers/mlx-python/worker.py" \
  --manifest-dir "$MANIFEST_DIR" \
  --model-dir "$MODEL_DIR" \
  --task-dir "$TASK_DIR" \
  --artifact-dir "$ARTIFACT_DIR" \
  --runtime-dir "$RUNTIME_DIR" \
  --go-log "$GO_LOG" \
  --web-log "$WEB_LOG" \
  --go-port "$GO_PORT" \
  --web-port "$WEB_PORT" \
  --upstream-url "$UPSTREAM_URL" \
  --web-server "$ROOT_DIR/web/.next/standalone/server.js" &
FLOW_PID=$!
wait "$FLOW_PID"
FLOW_PID=""

printf '阶段 0/1/2/3/4/5/6/7 默认验收全部通过。Go=%s Web=http://127.0.0.1:%s Upstream=%s\n' "$GO_URL" "$WEB_PORT" "$UPSTREAM_URL"
printf '全程使用本地小文件、ONNX/MLX fixture worker 和 fixture llama-server，没有访问公网或下载真实大模型；真实 ASR/TTS/LLM 由独立脚本验收。\n'
SUCCEEDED=1
