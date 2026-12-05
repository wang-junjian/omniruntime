#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd -P)"
STATE_DIR="$ROOT_DIR/data/local"
STOP_REQUEST_FILE="$STATE_DIR/stopping"
GRACEFUL_TIMEOUT=30
ESCALATION_TIMEOUT=10

expected_command() {
  local service="$1"
  case "$service" in
    web)
      printf '%s\n' "$ROOT_DIR/web/.next/standalone/server.js"
      ;;
    go)
      printf '%s\n' "$ROOT_DIR/bin/omniruntime"
      ;;
    *)
      return 1
      ;;
  esac
}

read_pid() {
  local service="$1" pid_file pid
  pid_file="$STATE_DIR/$service.pid"
  if [[ ! -e "$pid_file" ]]; then
    return 1
  fi
  if [[ ! -f "$pid_file" ]]; then
    printf '%s PID 路径不是普通文件: %s\n' "$service" "$pid_file" >&2
    return 2
  fi
  pid="$(< "$pid_file")"
  if [[ ! "$pid" =~ ^[0-9]+$ ]] || [[ "$pid" -le 1 ]]; then
    printf '忽略无效的 %s PID 文件: %s\n' "$service" "$pid_file" >&2
    rm -f -- "$pid_file"
    return 1
  fi
  printf '%s\n' "$pid"
}

command_matches() {
  local service="$1" pid="$2" command expected cwd
  expected="$(expected_command "$service")"
  command="$(ps -p "$pid" -o command= 2>/dev/null)" || return 1
  case "$service" in
    go)
      [[ "$command" == "$expected "* ]]
      ;;
    web)
      if [[ "$command" == "node $expected" || "$command" == "node $expected "* || "$command" == "$expected" || "$command" == "$expected "* ]]; then
        return 0
      fi
      [[ "$command" == "next-server ("* ]] || return 1
      cwd="$(lsof -a -p "$pid" -d cwd -Fn 2>/dev/null)" || return 1
      [[ "$cwd" == *$'\n'n"$ROOT_DIR/web/.next/standalone" || "$cwd" == n"$ROOT_DIR/web/.next/standalone" ]]
      ;;
    *)
      return 1
      ;;
  esac
}

process_alive() {
  local pid="$1" state
  kill -0 "$pid" 2>/dev/null || return 1
  state="$(ps -p "$pid" -o stat= 2>/dev/null)" || return 1
  state="${state//[[:space:]]/}"
  [[ "$state" != Z* ]]
}

live_pid() {
  local service="$1" pid
  pid="$(read_pid "$service")" || return $?
  if process_alive "$pid" && command_matches "$service" "$pid"; then
    printf '%s\n' "$pid"
    return 0
  fi
  rm -f -- "$STATE_DIR/$service.pid"
  return 1
}

wait_for_exit() {
  local pid="$1" timeout="$2" elapsed=0
  while process_alive "$pid"; do
    if [[ "$elapsed" -ge "$timeout" ]]; then
      return 1
    fi
    sleep 1
    elapsed=$((elapsed + 1))
  done
}

direct_children() {
  pgrep -P "$1" 2>/dev/null || true
}

escalate() {
  local service="$1" pid="$2" child status=0
  local children
  children="$(direct_children "$pid")"
  printf '%s 在 %s 秒内未退出，升级终止记录的 PID %s 及其直接子进程。\n' "$service" "$GRACEFUL_TIMEOUT" "$pid" >&2
  for child in $children; do
    if [[ "$child" =~ ^[0-9]+$ ]] && process_alive "$child"; then
      kill -TERM "$child" 2>/dev/null || true
    fi
  done
  if process_alive "$pid" && command_matches "$service" "$pid"; then
    kill -KILL "$pid" 2>/dev/null || true
  fi
  if ! wait_for_exit "$pid" "$ESCALATION_TIMEOUT"; then
    printf '%s PID %s 在强制终止后仍未退出。请检查日志: %s/%s.log\n' "$service" "$pid" "$STATE_DIR" "$service" >&2
    status=1
  fi
  for child in $children; do
    if [[ "$child" =~ ^[0-9]+$ ]] && process_alive "$child"; then
      kill -KILL "$child" 2>/dev/null || true
    fi
  done
  for child in $children; do
    if [[ "$child" =~ ^[0-9]+$ ]] && ! wait_for_exit "$child" "$ESCALATION_TIMEOUT"; then
      printf '%s 的直接子进程 PID %s 在强制终止后仍未退出。\n' "$service" "$child" >&2
      status=1
    fi
  done
  return "$status"
}

stop_service() {
  local service="$1" pid status
  if pid="$(live_pid "$service")"; then
    :
  else
    status=$?
    if [[ "$status" -eq 1 ]]; then
      return 0
    fi
    return "$status"
  fi
  printf '停止 %s (PID %s)\n' "$service" "$pid"
  if ! kill -TERM "$pid" 2>/dev/null; then
    if process_alive "$pid" && command_matches "$service" "$pid"; then
      printf '无法向 %s PID %s 发送 SIGTERM。\n' "$service" "$pid" >&2
      return 1
    fi
  fi
  if ! wait_for_exit "$pid" "$GRACEFUL_TIMEOUT"; then
    escalate "$service" "$pid" || return 1
  fi
  rm -f -- "$STATE_DIR/$service.pid"
}

main() {
  local status=0
  if [[ -d "$STATE_DIR" ]]; then
    : > "$STOP_REQUEST_FILE"
    trap 'rm -f -- "$STOP_REQUEST_FILE"' EXIT
  fi
  stop_service web || status=$?
  stop_service go || status=$?
  if [[ "$status" -eq 0 ]]; then
    printf 'OmniRuntime 本地服务已停止。\n'
  fi
  return "$status"
}

if [[ "${BASH_SOURCE[0]}" == "$0" ]]; then
  main "$@"
fi
