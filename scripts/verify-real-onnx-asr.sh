#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
GO_PORT="${OMNIRUNTIME_REAL_GO_PORT:-18090}"
GO_URL="http://127.0.0.1:${GO_PORT}"
WORKER_BIN="${OMNIRUNTIME_REAL_WORKER:-$ROOT_DIR/bin/omniruntime-worker}"
WAV_FILE="${OMNIRUNTIME_REAL_WAV:-}"
EXPECTED_TEXT="${OMNIRUNTIME_REAL_EXPECTED_TEXT:-}"
PRESEED_MODEL_DIR="${OMNIRUNTIME_REAL_MODEL_DIR:-}"
TIMEOUT="${OMNIRUNTIME_REAL_DOWNLOAD_TIMEOUT:-1800}"

if [[ -z "$WAV_FILE" || -z "$EXPECTED_TEXT" ]]; then
  printf '必须显式提供真实 WAV 和参考文本。\n' >&2
  printf 'OMNIRUNTIME_REAL_WAV=/path/to/audio.wav OMNIRUNTIME_REAL_EXPECTED_TEXT="参考文本" %s\n' "$0" >&2
  exit 2
fi
if [[ ! -f "$WAV_FILE" ]]; then
  printf 'WAV 文件不存在: %s\n' "$WAV_FILE" >&2
  exit 2
fi
if [[ ! -x "$WORKER_BIN" ]]; then
  printf '真实 worker 不可执行: %s\n请先运行 scripts/build-onnx-worker.sh\n' "$WORKER_BIN" >&2
  exit 2
fi
if [[ -n "$PRESEED_MODEL_DIR" ]] && { [[ ! -f "$PRESEED_MODEL_DIR/sensevoice-small-onnx/model.int8.onnx" ]] || [[ ! -f "$PRESEED_MODEL_DIR/sensevoice-small-onnx/tokens.txt" ]]; }; then
  printf '预置模型目录缺少 SenseVoice 声明文件: %s\n' "$PRESEED_MODEL_DIR" >&2
  exit 2
fi

json_field() {
  node -e '
    let input = "";
    process.stdin.on("data", (chunk) => input += chunk);
    process.stdin.on("end", () => {
      let value = JSON.parse(input);
      for (const key of process.argv[1].split(".")) value = value?.[key];
      if (value === undefined || value === null) process.exit(1);
      console.log(value);
    });
  ' "$1"
}

WORK_DIR="$(mktemp -d "${TMPDIR:-/tmp}/omniruntime-real-asr.XXXXXX")"
GO_BIN="$WORK_DIR/omniruntime"
MODEL_DIR="${PRESEED_MODEL_DIR:-$WORK_DIR/models}"
TASK_DIR="$WORK_DIR/tasks"
ARTIFACT_DIR="$WORK_DIR/artifacts"
RUNTIME_DIR="$WORK_DIR/runtime"
LOG_DIR="$WORK_DIR/logs"
mkdir -p "$MODEL_DIR" "$TASK_DIR" "$ARTIFACT_DIR" "$RUNTIME_DIR" "$LOG_DIR"
GO_LOG="$LOG_DIR/go.log"

cleanup() {
  local status=$?
  trap - EXIT
  if [[ -n "${GO_PID:-}" ]]; then
    kill "$GO_PID" 2>/dev/null || true
    wait "$GO_PID" 2>/dev/null || true
  fi
  if [[ "$status" -ne 0 ]]; then
    printf '\n真实验收失败。日志保留在 %s\n' "$LOG_DIR" >&2
  else
    rm -rf "$WORK_DIR"
  fi
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

wait_task() {
  local task_id=$1
  local attempts=$2
  local interval=$3
  local payload status
  for ((attempt = 0; attempt < attempts; attempt += 1)); do
    payload="$(curl -fsS "$GO_URL/api/tasks/$task_id")"
    status="$(printf '%s' "$payload" | json_field status)"
    if [[ "$status" == "succeeded" ]]; then
      return 0
    fi
    if [[ "$status" == "failed" || "$status" == "cancelled" ]]; then
      printf '任务 %s 终止: %s\n' "$task_id" "$payload" >&2
      return 1
    fi
    sleep "$interval"
  done
  printf '等待任务 %s 超时，最后响应: %s\n' "$task_id" "${payload:-无}" >&2
  return 1
}

cd "$ROOT_DIR"
printf '[1/6] 构建 Go 主服务\n'
go build -o "$GO_BIN" ./cmd/omniruntime

printf '[2/6] 记录环境与音频事实\n'
read -r AUDIO_SHA _ < <(shasum -a 256 "$WAV_FILE")
AUDIO_BYTES="$(stat -f%z "$WAV_FILE" 2>/dev/null || stat -c%s "$WAV_FILE")"
printf '音频: %s\nSHA-256: %s\n字节: %s\n' "$WAV_FILE" "$AUDIO_SHA" "$AUDIO_BYTES"
printf '硬件: %s\n' "$(uname -m)"
printf '系统: %s\n' "$(sw_vers -productVersion 2>/dev/null || uname -sr)"
printf 'worker: %s\nsherpa-onnx: v2.0.3\n' "$WORKER_BIN"
printf '模型 revision: 2365baeacb507f821a0c8120fcee3d484dba7a07\n'

printf '[3/6] 启动 Go 服务\n'
"$GO_BIN" \
  -listen "127.0.0.1:${GO_PORT}" \
  -manifest-dir "$ROOT_DIR/models/manifests" \
  -model-dir "$MODEL_DIR" \
  -task-dir "$TASK_DIR" \
  -artifact-dir "$ARTIFACT_DIR" \
  -runtime-dir "$RUNTIME_DIR" \
  -worker-binary "$WORKER_BIN" \
  >"$GO_LOG" 2>&1 &
GO_PID=$!
READY=0
for _ in $(seq 1 100); do
  if curl -fsS "$GO_URL/readyz" >/dev/null 2>&1; then
    READY=1
    break
  fi
  sleep 0.1
done
if [[ "$READY" -ne 1 ]]; then
  printf 'Go 服务未在 10 秒内就绪\n' >&2
  exit 1
fi

if [[ -n "$PRESEED_MODEL_DIR" ]]; then
  printf '[4/6] 复用预置模型目录，由 Go 和真实 worker 重新校验文件\n'
else
  printf '[4/6] 下载真实模型\n'
  TASK_ID="$(curl -fsS -X POST "$GO_URL/api/models/download" -H 'Content-Type: application/json' --data '{"model_id":"sensevoice-small-onnx"}' | json_field id)"
  printf '下载任务: %s\n' "$TASK_ID"
  wait_task "$TASK_ID" "$TIMEOUT" 1
fi

printf '[5/6] 加载并执行两次同实例转写\n'
LOAD_TASK="$(curl -fsS -X POST "$GO_URL/api/models/sensevoice-small-onnx/load" -H 'Content-Type: application/json' --data '{"runtime_options":{"language_hint":"auto"}}' | json_field id)"
wait_task "$LOAD_TASK" 600 0.2
WORKER_PID="$(pgrep -P "$GO_PID" || true)"
if [[ ! "$WORKER_PID" =~ ^[0-9]+$ ]]; then
  printf '无法确定唯一真实 worker PID: %q\n' "$WORKER_PID" >&2
  exit 1
fi
printf 'worker PID: %s\n' "$WORKER_PID"

INSTANCE_ID=""
for attempt in 1 2; do
  printf '第 %s 次转写\n' "$attempt"
  RESPONSE="$WORK_DIR/response-$attempt.json"
  curl -fsS -X POST "$GO_URL/v1/audio/transcriptions" \
    -F "model=sensevoice-small-onnx" \
    -F "file=@$WAV_FILE" \
    -F "response_format=verbose_json" \
    -o "$RESPONSE"
  node - "$RESPONSE" "$EXPECTED_TEXT" "$INSTANCE_ID" <<'JS'
const fs = require("node:fs");
const [filename, expected, previousInstance] = process.argv.slice(2);
const data = JSON.parse(fs.readFileSync(filename, "utf8"));
const metrics = data.runtime_metrics;
console.log(`文本: ${data.text}`);
console.log(`指标: ${JSON.stringify(metrics)}`);
if (!data.text.includes(expected)) {
  throw new Error(`识别文本不包含参考片段 ${JSON.stringify(expected)}`);
}
if (!metrics || metrics.implementation !== "sherpa-onnx") {
  throw new Error("implementation 不是 sherpa-onnx");
}
for (const field of ["input_audio_ms", "queue_ms", "inference_ms", "total_ms"]) {
  if (!Number.isInteger(metrics[field]) || metrics[field] < 0) {
    throw new Error(`${field} 不是非负整数`);
  }
}
if (metrics.input_audio_ms <= 0) throw new Error("input_audio_ms 必须大于零");
if (previousInstance && metrics.model_instance_id !== previousInstance) {
  throw new Error("两次推理没有复用同一 model_instance_id");
}
JS
  CURRENT_INSTANCE="$(json_field runtime_metrics.model_instance_id < "$RESPONSE")"
  if [[ -n "$INSTANCE_ID" && "$CURRENT_INSTANCE" != "$INSTANCE_ID" ]]; then
    printf '两次实例 ID 不同\n' >&2
    exit 1
  fi
  INSTANCE_ID="$CURRENT_INSTANCE"
done

printf '[6/6] 卸载并验证进程、runtime 和 artifact 终态\n'
UNLOAD_TASK="$(curl -fsS -X POST "$GO_URL/api/models/sensevoice-small-onnx/unload" -H 'Content-Type: application/json' --data '{}' | json_field id)"
wait_task "$UNLOAD_TASK" 300 0.2
if kill -0 "$WORKER_PID" 2>/dev/null; then
  printf '卸载后 worker PID %s 仍存活\n' "$WORKER_PID" >&2
  exit 1
fi
RUNTIME_STATUS="$(curl -fsS "$GO_URL/api/models/sensevoice-small-onnx" | json_field runtime.status)"
if [[ "$RUNTIME_STATUS" != "stopped" ]]; then
  printf '卸载后 runtime 状态为 %s\n' "$RUNTIME_STATUS" >&2
  exit 1
fi
if [[ -n "$(find "$ARTIFACT_DIR" -mindepth 1 -maxdepth 1 -print -quit)" ]]; then
  printf '卸载后 artifact 请求目录仍非空\n' >&2
  exit 1
fi
printf '真实 SenseVoice ASR 验收完成。实例 %s，worker PID %s 已退出。\n' "$INSTANCE_ID" "$WORKER_PID"
