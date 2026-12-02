#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
GO_PORT="${OMNIRUNTIME_REAL_TTS_GO_PORT:-18091}"
GO_URL="http://127.0.0.1:${GO_PORT}"
WORKER_BIN="${OMNIRUNTIME_REAL_WORKER:-$ROOT_DIR/bin/omniruntime-worker}"
PRESEED_MODEL_DIR="${OMNIRUNTIME_REAL_MODEL_DIR:-}"
TIMEOUT="${OMNIRUNTIME_REAL_DOWNLOAD_TIMEOUT:-1800}"
MODEL_ID="kokoro-int8-multi-lang-v1_0-onnx"
TEXT="${OMNIRUNTIME_REAL_TTS_TEXT:-Hello from OmniRuntime. 你好，世界。}"
DECLARED_FILES=(model.int8.onnx voices.bin tokens.txt lexicon-us-en.txt lexicon-zh.txt)

if [[ ! -x "$WORKER_BIN" ]]; then
  printf '真实 worker 不可执行: %s\n请先运行 scripts/build-onnx-worker.sh\n' "$WORKER_BIN" >&2
  exit 2
fi
if [[ -n "$PRESEED_MODEL_DIR" ]]; then
  for file in "${DECLARED_FILES[@]}"; do
    if [[ ! -f "$PRESEED_MODEL_DIR/$MODEL_ID/$file" ]]; then
      printf '预置模型目录缺少 %s: %s\n' "$file" "$PRESEED_MODEL_DIR" >&2
      exit 2
    fi
  done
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

WORK_DIR="$(mktemp -d "${TMPDIR:-/tmp}/omniruntime-real-tts.XXXXXX")"
GO_BIN="$WORK_DIR/omniruntime"
MODEL_DIR="${PRESEED_MODEL_DIR:-$WORK_DIR/models}"
TASK_DIR="$WORK_DIR/tasks"
ARTIFACT_DIR="$WORK_DIR/artifacts"
RUNTIME_DIR="$WORK_DIR/runtime"
LOG_DIR="$WORK_DIR/logs"
mkdir -p "$MODEL_DIR" "$TASK_DIR" "$ARTIFACT_DIR" "$RUNTIME_DIR" "$LOG_DIR"
GO_LOG="$LOG_DIR/go.log"
REQUEST_JSON="$WORK_DIR/request.json"
node -e 'process.stdout.write(JSON.stringify({model:process.argv[1],input:process.argv[2],voice:"default",response_format:"wav",speed:1}))' "$MODEL_ID" "$TEXT" >"$REQUEST_JSON"

cleanup() {
  local status=$?
  trap - EXIT
  if [[ -n "${GO_PID:-}" ]]; then
    kill "$GO_PID" 2>/dev/null || true
    wait "$GO_PID" 2>/dev/null || true
  fi
  if [[ "$status" -ne 0 ]]; then
    printf '\n真实 Kokoro 验收失败。日志与 WAV 保留在 %s\n' "$WORK_DIR" >&2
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
printf '[1/7] 构建 Go 主服务\n'
go build -o "$GO_BIN" ./cmd/omniruntime

printf '[2/7] 记录环境与固定模型事实\n'
printf '硬件: %s\n系统: %s\nworker: %s\nsherpa-onnx: v2.0.3\n' "$(uname -m)" "$(sw_vers -productVersion 2>/dev/null || uname -sr)" "$WORKER_BIN"
printf '模型 revision: 57adb37fc0e8d4bd430cfc1b8f8c2294945b9af2\n输入 code point: '
node -e 'console.log([...process.argv[1]].length)' "$TEXT"

printf '[3/7] 启动 Go 服务\n'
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
  printf '[4/7] 复用预置目录，由 Go 重新校验五个文件\n'
else
  printf '[4/7] 下载真实 Kokoro 五文件\n'
  TASK_ID="$(curl -fsS -X POST "$GO_URL/api/models/download" -H 'Content-Type: application/json' --data "{\"model_id\":\"$MODEL_ID\"}" | json_field id)"
  printf '下载任务: %s\n' "$TASK_ID"
  wait_task "$TASK_ID" "$TIMEOUT" 1
fi
curl -fsS "$GO_URL/api/models/$MODEL_ID" >"$WORK_DIR/model.json"
node - "$WORK_DIR/model.json" <<'JS'
const fs = require("node:fs");
const model = JSON.parse(fs.readFileSync(process.argv[2], "utf8"));
if (model.status !== "downloaded" || model.files.length !== 5 || model.files.some((file) => !file.present || !file.verified)) {
  throw new Error(`五个模型文件未全部 verified: ${JSON.stringify(model.files)}`);
}
console.log(`五文件 verified，总字节 ${model.files.reduce((sum, file) => sum + file.size_bytes, 0)}`);
JS

printf '[5/7] 加载真实 Kokoro worker\n'
LOAD_TASK="$(curl -fsS -X POST "$GO_URL/api/models/$MODEL_ID/load" -H 'Content-Type: application/json' --data '{}' | json_field id)"
wait_task "$LOAD_TASK" 600 0.2
WORKER_PID="$(pgrep -P "$GO_PID" || true)"
if [[ ! "$WORKER_PID" =~ ^[0-9]+$ ]]; then
  printf '无法确定唯一真实 worker PID: %q\n' "$WORKER_PID" >&2
  exit 1
fi
INSTANCE_ID="$(curl -fsS "$GO_URL/api/models/$MODEL_ID" | json_field runtime.model_instance_id)"
printf 'worker PID: %s\n实例: %s\n' "$WORKER_PID" "$INSTANCE_ID"

printf '[6/7] 执行两次同实例真实 TTS 并检查 WAV\n'
for attempt in 1 2; do
  WAV_OUT="$WORK_DIR/speech-$attempt.wav"
  HEADERS="$WORK_DIR/speech-$attempt.headers"
  curl -fsS -X POST "$GO_URL/v1/audio/speech" \
    -H 'Content-Type: application/json' \
    --data-binary "@$REQUEST_JSON" \
    -D "$HEADERS" -o "$WAV_OUT"
  node - "$WAV_OUT" "$HEADERS" "$INSTANCE_ID" <<'JS'
const fs = require("node:fs");
const crypto = require("node:crypto");
const [filename, headerFile, expectedInstance] = process.argv.slice(2);
const audio = fs.readFileSync(filename);
const lines = fs.readFileSync(headerFile, "utf8").split(/\r?\n/);
const headers = {};
for (const line of lines) {
  const separator = line.indexOf(":");
  if (separator > 0) headers[line.slice(0, separator).toLowerCase()] = line.slice(separator + 1).trim();
}
if (audio.length < 46 || audio.toString("ascii", 0, 4) !== "RIFF" || audio.toString("ascii", 8, 12) !== "WAVE") {
  throw new Error("结果不是 RIFF/WAVE");
}
if (audio.readUInt32LE(4) + 8 !== audio.length || audio.toString("ascii", 12, 16) !== "fmt " || audio.toString("ascii", 36, 40) !== "data") {
  throw new Error("WAV chunk 或 RIFF 长度无效");
}
if (audio.readUInt16LE(20) !== 1 || audio.readUInt16LE(22) !== 1 || audio.readUInt16LE(34) !== 16) {
  throw new Error("WAV 不是单声道 PCM16");
}
const sampleRate = audio.readUInt32LE(24);
const dataBytes = audio.readUInt32LE(40);
if (sampleRate <= 0 || dataBytes <= 0 || dataBytes % 2 !== 0 || dataBytes + 44 !== audio.length) {
  throw new Error(`实际 WAV 无效: rate=${sampleRate} data=${dataBytes} bytes=${audio.length}`);
}
let nonZeroSamples = 0;
for (let offset = 44; offset < audio.length; offset += 2) {
  if (audio.readInt16LE(offset) !== 0) nonZeroSamples += 1;
}
if (nonZeroSamples === 0) throw new Error("真实 TTS 返回了全零 PCM16 静音");
const sha256 = crypto.createHash("sha256").update(audio).digest("hex");
if (headers["content-type"] !== "audio/wav" || Number(headers["content-length"]) !== audio.length) {
  throw new Error("Content-Type 或 Content-Length 不匹配");
}
if (headers["x-omniruntime-instance-id"] !== expectedInstance || headers["x-omniruntime-implementation"] !== "sherpa-onnx") {
  throw new Error("实例或 implementation 不匹配");
}
if (headers["x-omniruntime-sha256"] !== sha256) throw new Error("响应 SHA-256 头不匹配");
for (const field of ["queue-ms", "inference-ms", "total-ms", "output-audio-ms"]) {
  const value = Number(headers[`x-omniruntime-${field}`]);
  if (!Number.isInteger(value) || value < 0) throw new Error(`${field} 不是非负整数`);
}
const expectedAudioMS = Math.floor((dataBytes / 2) * 1000 / sampleRate);
if (Number(headers["x-omniruntime-output-audio-ms"]) !== expectedAudioMS || expectedAudioMS <= 0) {
  throw new Error("output_audio_ms 与实际 WAV 不一致");
}
console.log(`真实 WAV: rate=${sampleRate} Hz, samples=${dataBytes / 2}, audio_ms=${expectedAudioMS}, bytes=${audio.length}`);
console.log(`SHA-256: ${sha256}`);
console.log(`指标: queue=${headers["x-omniruntime-queue-ms"]} ms inference=${headers["x-omniruntime-inference-ms"]} ms total=${headers["x-omniruntime-total-ms"]} ms`);
JS
done

printf '[7/7] 卸载并验证 PID Wait、runtime 和 artifact 清理\n'
UNLOAD_TASK="$(curl -fsS -X POST "$GO_URL/api/models/$MODEL_ID/unload" -H 'Content-Type: application/json' --data '{}' | json_field id)"
wait_task "$UNLOAD_TASK" 300 0.2
if kill -0 "$WORKER_PID" 2>/dev/null; then
  printf '卸载后 worker PID %s 仍存活\n' "$WORKER_PID" >&2
  exit 1
fi
RUNTIME_STATUS="$(curl -fsS "$GO_URL/api/models/$MODEL_ID" | json_field runtime.status)"
if [[ "$RUNTIME_STATUS" != "stopped" ]]; then
  printf '卸载后 runtime 状态为 %s\n' "$RUNTIME_STATUS" >&2
  exit 1
fi
if [[ -n "$(find "$ARTIFACT_DIR" -mindepth 1 -maxdepth 1 -print -quit)" || -n "$(find "$RUNTIME_DIR/output" -mindepth 1 -print -quit)" ]]; then
  printf '卸载后输入或输出 artifact 仍非空\n' >&2
  exit 1
fi
printf '真实 Kokoro TTS 验收完成。实例 %s，worker PID %s 已退出；实际采样率见上述 WAV 校验。\n' "$INSTANCE_ID" "$WORKER_PID"
