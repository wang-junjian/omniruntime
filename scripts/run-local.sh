#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd -P)"
GO_PORT="${OMNIRUNTIME_GO_PORT:-8080}"
WEB_PORT="${OMNIRUNTIME_WEB_PORT:-3000}"
GO_URL="http://127.0.0.1:$GO_PORT"
WEB_URL="http://127.0.0.1:$WEB_PORT"
STATE_DIR="$ROOT_DIR/data/local"
GO_LOG="$STATE_DIR/go.log"
WEB_LOG="$STATE_DIR/web.log"
GO_PID=""
WEB_PID=""
STARTED=0

source "$ROOT_DIR/scripts/stop-local.sh"

fail() {
  printf 'run-local: %s\n' "$1" >&2
  exit 1
}

require_command() {
  command -v "$1" >/dev/null 2>&1 || fail "缺少命令: $1"
}

validate_port() {
  local name="$1" port="$2"
  [[ "$port" =~ ^[0-9]+$ ]] || fail "$name 必须是数字，当前为 $port"
  [[ "$port" -ge 1 && "$port" -le 65535 ]] || fail "$name 必须在 1 到 65535 之间"
}

preflight() {
  local uname machine port service pid
  uname="$(uname -s)"
  machine="$(uname -m)"
  [[ "$uname" == "Darwin" && "$machine" == "arm64" ]] || fail "真实 ONNX worker 启动仅支持 macOS arm64，当前为 $uname $machine"
  for command in curl go node pnpm nm shasum tar mktemp lsof ps pgrep; do
    require_command "$command"
  done
  validate_port OMNIRUNTIME_GO_PORT "$GO_PORT"
  validate_port OMNIRUNTIME_WEB_PORT "$WEB_PORT"
  [[ "$GO_PORT" != "$WEB_PORT" ]] || fail "Go 和 Web 端口必须不同"
  for port in "$GO_PORT" "$WEB_PORT"; do
    if lsof -nP -iTCP:"$port" -sTCP:LISTEN >/dev/null 2>&1; then
      fail "端口 $port 已被占用。不会终止现有进程，请更换 OMNIRUNTIME_GO_PORT 或 OMNIRUNTIME_WEB_PORT"
    fi
  done
  mkdir -p "$STATE_DIR"
  rm -f -- "$STOP_REQUEST_FILE"
  for service in web go; do
    if [[ -e "$STATE_DIR/$service.pid" && ! -f "$STATE_DIR/$service.pid" ]]; then
      fail "$service PID 路径不是普通文件: $STATE_DIR/$service.pid"
    fi
    if pid="$(live_pid "$service")"; then
      fail "$service 已由 PID $pid 运行。请先执行 scripts/stop-local.sh"
    fi
  done
}

write_pid() {
  local service="$1" pid="$2" tmp_file
  tmp_file="$(mktemp "$STATE_DIR/.$service.pid.XXXXXX")"
  printf '%s\n' "$pid" > "$tmp_file"
  mv -f -- "$tmp_file" "$STATE_DIR/$service.pid"
}

stop_started() {
  local status=$?
  trap - EXIT INT TERM
  if [[ "$STARTED" -eq 1 ]]; then
    printf '\n停止本次启动的本地服务。\n' >&2
    if [[ -n "$GO_PID" && ! -e "$STATE_DIR/go.pid" ]]; then
      write_pid go "$GO_PID" || true
    fi
    if [[ -n "$WEB_PID" && ! -e "$STATE_DIR/web.pid" ]]; then
      write_pid web "$WEB_PID" || true
    fi
    "$ROOT_DIR/scripts/stop-local.sh" || status=$?
    if [[ -n "$WEB_PID" ]]; then
      wait "$WEB_PID" 2>/dev/null || true
    fi
    if [[ -n "$GO_PID" ]]; then
      wait "$GO_PID" 2>/dev/null || true
    fi
  fi
  exit "$status"
}

on_signal() {
  exit 130
}

wait_for_url() {
  local service="$1" url="$2" elapsed=0
  while ! curl --silent --show-error --fail --max-time 2 "$url" >/dev/null 2>&1; do
    if [[ "$service" == "go" && -n "$GO_PID" ]] && ! process_alive "$GO_PID"; then
      printf 'Go 在就绪前退出。日志: %s\n' "$GO_LOG" >&2
      return 1
    fi
    if [[ "$service" == "web" && -n "$WEB_PID" ]] && ! process_alive "$WEB_PID"; then
      printf 'Web 在就绪前退出。日志: %s\n' "$WEB_LOG" >&2
      return 1
    fi
    if [[ "$elapsed" -ge 60 ]]; then
      printf '%s 在 60 秒内未就绪。日志: %s/%s.log\n' "$service" "$STATE_DIR" "$service" >&2
      return 1
    fi
    sleep 1
    elapsed=$((elapsed + 1))
  done
}

build() {
  printf '准备 sherpa-onnx、真实 ONNX worker 和 llama.cpp。\n'
  "$ROOT_DIR/scripts/fetch-sherpa-onnx.sh" "$ROOT_DIR/third_party/sherpa-onnx"
  "$ROOT_DIR/scripts/build-onnx-worker.sh" "$ROOT_DIR/third_party/sherpa-onnx" "$ROOT_DIR/bin"
  "$ROOT_DIR/scripts/fetch-llama-cpp.sh" "$ROOT_DIR/third_party/llama.cpp"
  (
    cd "$ROOT_DIR"
    go build -o "$ROOT_DIR/bin/omniruntime" ./cmd/omniruntime
  )
  printf '安装 Web 依赖并构建 standalone，Go 地址为 %s。\n' "$GO_URL"
  pnpm --dir "$ROOT_DIR/web" install --frozen-lockfile
  OMNIRUNTIME_API_URL="$GO_URL" pnpm --dir "$ROOT_DIR/web" build
  (
    cd "$ROOT_DIR/web"
    cp -R .next/static .next/standalone/.next/
  )
}

start_services() {
  : > "$GO_LOG"
  : > "$WEB_LOG"
  printf '启动 Go，日志: %s\n' "$GO_LOG"
  "$ROOT_DIR/bin/omniruntime" \
    -listen "127.0.0.1:$GO_PORT" \
    -manifest-dir "$ROOT_DIR/models/manifests" \
    -model-dir "$ROOT_DIR/data/models" \
    -task-dir "$ROOT_DIR/data/tasks" \
    -artifact-dir "$ROOT_DIR/data/artifacts" \
    -runtime-dir "$ROOT_DIR/data/runtime" \
    -worker-binary "$ROOT_DIR/bin/omniruntime-worker" \
    -llama-binary "$ROOT_DIR/third_party/llama.cpp/llama-server" \
    -mlx-python "$ROOT_DIR/.venv-mlx/bin/python" \
    -mlx-worker-script "$ROOT_DIR/workers/mlx-python/worker.py" \
    > "$GO_LOG" 2>&1 &
  GO_PID=$!
  STARTED=1
  write_pid go "$GO_PID"
  wait_for_url go "$GO_URL/readyz"

  printf '启动 Web，日志: %s\n' "$WEB_LOG"
  (
    cd "$ROOT_DIR"
    exec env HOSTNAME=127.0.0.1 PORT="$WEB_PORT" node "$ROOT_DIR/web/.next/standalone/server.js"
  ) > "$WEB_LOG" 2>&1 &
  WEB_PID=$!
  write_pid web "$WEB_PID"
  wait_for_url web "$WEB_URL/"
}

monitor_services() {
  printf '\nOmniRuntime 已启动: %s\n' "$WEB_URL"
  printf 'Go API: %s\n' "$GO_URL"
  printf '日志: %s 和 %s\n' "$GO_LOG" "$WEB_LOG"
  printf '启动只准备真实推理能力。请在 UI 中下载并加载模型。按 Ctrl-C 停止两个服务。\n'
  while true; do
    if ! process_alive "$GO_PID"; then
      [[ -e "$STOP_REQUEST_FILE" ]] && return 0
      printf '\nGo 意外退出，停止 Web。日志: %s\n' "$GO_LOG" >&2
      return 1
    fi
    if ! process_alive "$WEB_PID"; then
      [[ -e "$STOP_REQUEST_FILE" ]] && return 0
      printf '\nWeb 意外退出，停止 Go。日志: %s\n' "$WEB_LOG" >&2
      return 1
    fi
    sleep 1
  done
}

main() {
  trap stop_started EXIT
  trap on_signal INT TERM
  preflight
  build
  preflight
  start_services
  monitor_services
}

main "$@"
