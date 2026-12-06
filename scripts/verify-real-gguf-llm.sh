#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
GO_PORT="${OMNIRUNTIME_REAL_LLM_GO_PORT:-18092}"
GO_URL="http://127.0.0.1:${GO_PORT}"
LLAMA_BIN="${OMNIRUNTIME_REAL_LLAMA_SERVER:-$ROOT_DIR/third_party/llama.cpp/llama-server}"
PRESEED_MODEL_DIR="${OMNIRUNTIME_REAL_MODEL_DIR:-}"
TIMEOUT="${OMNIRUNTIME_REAL_DOWNLOAD_TIMEOUT:-1800}"
MODEL_ID="${OMNIRUNTIME_REAL_LLM_MODEL_ID:-qwen3.5-0.8b-q4_0-gguf}"
MANIFEST="$ROOT_DIR/models/manifests/$MODEL_ID.json"
GO_PID=""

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

if [[ ! -x "$LLAMA_BIN" ]]; then
  printf '真实 llama-server 不可执行: %s\n请先运行 scripts/fetch-llama-cpp.sh\n' "$LLAMA_BIN" >&2
  exit 2
fi
if [[ ! -f "$MANIFEST" ]]; then
  printf '模型 manifest 不存在: %s\n' "$MANIFEST" >&2
  exit 2
fi
MODEL_FILE="$(json_field files.0 <"$MANIFEST")"
MODEL_REVISION="$(json_field source.revision <"$MANIFEST")"
if [[ -n "$PRESEED_MODEL_DIR" ]]; then
  while IFS= read -r declared_file; do
    if [[ ! -f "$PRESEED_MODEL_DIR/$MODEL_ID/$declared_file" ]]; then
      printf '预置模型目录缺少 %s: %s\n' "$declared_file" "$PRESEED_MODEL_DIR/$MODEL_ID" >&2
      exit 2
    fi
  done < <(node -e 'const m = require(process.argv[1]); for (const file of m.files) console.log(file)' "$MANIFEST")
fi

WORK_DIR="$(mktemp -d "${TMPDIR:-/tmp}/omniruntime-real-llm.XXXXXX")"
GO_BIN="$WORK_DIR/omniruntime"
MODEL_DIR="${PRESEED_MODEL_DIR:-$WORK_DIR/models}"
TASK_DIR="$WORK_DIR/tasks"
ARTIFACT_DIR="$WORK_DIR/artifacts"
RUNTIME_DIR="$WORK_DIR/runtime"
LOG_DIR="$WORK_DIR/logs"
GO_LOG="$LOG_DIR/go.log"
TEST_IMAGE="$WORK_DIR/red-64.png"
mkdir -p "$MODEL_DIR" "$TASK_DIR" "$ARTIFACT_DIR" "$RUNTIME_DIR" "$LOG_DIR"

cleanup() {
  local status=$?
  trap - EXIT
  if [[ -n "$GO_PID" ]]; then
    kill "$GO_PID" 2>/dev/null || true
    wait "$GO_PID" 2>/dev/null || true
  fi
  if [[ "$status" -ne 0 ]]; then
    printf '\n真实 %s GGUF 验收失败。日志保留在 %s\n' "$MODEL_ID" "$LOG_DIR" >&2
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
printf '[1/7] 构建 Go 主服务并记录固定版本事实\n'
go build -o "$GO_BIN" ./cmd/omniruntime
env -i PATH=/usr/bin:/bin DYLD_LIBRARY_PATH="$(dirname -- "$LLAMA_BIN")" "$LLAMA_BIN" --version
printf '模型: %s\n模型 revision: %s\n主 GGUF: %s\n' "$MODEL_ID" "$MODEL_REVISION" "$MODEL_FILE"

printf '[2/7] 启动 Go 服务\n'
"$GO_BIN" \
  -listen "127.0.0.1:${GO_PORT}" \
  -manifest-dir "$ROOT_DIR/models/manifests" \
  -model-dir "$MODEL_DIR" \
  -task-dir "$TASK_DIR" \
  -artifact-dir "$ARTIFACT_DIR" \
  -runtime-dir "$RUNTIME_DIR" \
  -llama-binary "$LLAMA_BIN" \
  -inference-timeout 10m \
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
  printf 'Go 服务未在 10 秒内就绪。日志: %s\n' "$GO_LOG" >&2
  exit 1
fi

if [[ -n "$PRESEED_MODEL_DIR" ]]; then
  printf '[3/7] 复用预置目录，由 Go 重新校验全部 GGUF 文件\n'
else
  printf '[3/7] 下载真实 %s GGUF\n' "$MODEL_ID"
  TASK_ID="$(curl -fsS -X POST "$GO_URL/api/models/download" -H 'Content-Type: application/json' --data "{\"model_id\":\"$MODEL_ID\"}" | json_field id)"
  wait_task "$TASK_ID" "$TIMEOUT" 1
fi
curl -fsS "$GO_URL/api/models/$MODEL_ID" >"$WORK_DIR/model.json"
node - "$WORK_DIR/model.json" "$MANIFEST" <<'JS'
const assert = require("node:assert/strict");
const fs = require("node:fs");
const model = JSON.parse(fs.readFileSync(process.argv[2], "utf8"));
const manifest = JSON.parse(fs.readFileSync(process.argv[3], "utf8"));
assert.equal(model.status, "downloaded");
assert.equal(model.manifest.id, manifest.id);
assert.equal(model.manifest.source.revision, manifest.source.revision);
assert.equal(model.files.length, manifest.files.length);
for (let index = 0; index < manifest.files.length; index += 1) {
  const path = manifest.files[index];
  const file = model.files[index];
  assert.equal(file.path, path);
  assert.equal(file.present, true, `${path} 不存在`);
  assert.equal(file.verified, true, `${path} SHA-256 未通过`);
  assert.equal(file.size_bytes, manifest.file_integrity[path].size_bytes);
  console.log(`GGUF verified: ${path} (${file.size_bytes} bytes)`);
}
JS

printf '[4/7] 加载真实 llama-server 并核对进程记录\n'
LOAD_TASK="$(curl -fsS -X POST "$GO_URL/api/models/$MODEL_ID/load" -H 'Content-Type: application/json' --data '{}' | json_field id)"
wait_task "$LOAD_TASK" 1200 0.2
curl -fsS "$GO_URL/api/models/$MODEL_ID" >"$WORK_DIR/loaded.json"
INSTANCE_ID="$(json_field runtime.model_instance_id <"$WORK_DIR/loaded.json")"
RECORD_FILE="$RUNTIME_DIR/process/$INSTANCE_ID.json"
LLAMA_PID="$(json_field pid <"$RECORD_FILE")"
SOCKET_DIR="$(json_field socket_dir <"$RECORD_FILE")"
printf '实例: %s\nllama-server PID: %s\n' "$INSTANCE_ID" "$LLAMA_PID"
kill -0 "$LLAMA_PID"

printf '[5/7] 验收真实文本和图像 SSE、WebSocket、取消、slots 及同实例复用\n'
node --input-type=module - "$GO_URL" "$MODEL_ID" "$INSTANCE_ID" "$RECORD_FILE" "$TEST_IMAGE" <<'JS'
import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import fs from "node:fs";
import http from "node:http";
import zlib from "node:zlib";
const [baseURL, modelID, expectedInstance, recordFile, imageFile] = process.argv.slice(2);
const record = JSON.parse(fs.readFileSync(recordFile, "utf8"));
const socketPath = `${record.socket_dir}/s.sock`;
const delay = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

function pngChunk(type, data) {
  const name = Buffer.from(type, "ascii");
  const body = Buffer.concat([name, data]);
  let crc = 0xffffffff;
  for (const byte of body) {
    crc ^= byte;
    for (let bit = 0; bit < 8; bit += 1) crc = (crc >>> 1) ^ ((crc & 1) ? 0xedb88320 : 0);
  }
  const result = Buffer.alloc(12 + data.length);
  result.writeUInt32BE(data.length, 0);
  body.copy(result, 4);
  result.writeUInt32BE((crc ^ 0xffffffff) >>> 0, 8 + data.length);
  return result;
}
const header = Buffer.alloc(13);
header.writeUInt32BE(64, 0);
header.writeUInt32BE(64, 4);
header[8] = 8;
header[9] = 2;
const pixels = Buffer.alloc(64 * (1 + 64 * 3));
for (let y = 0; y < 64; y += 1) {
  for (let x = 0; x < 64; x += 1) {
    const offset = y * (1 + 64 * 3) + 1 + x * 3;
    pixels[offset] = 255;
  }
}
fs.writeFileSync(imageFile, Buffer.concat([
  Buffer.from([137, 80, 78, 71, 13, 10, 26, 10]),
  pngChunk("IHDR", header),
  pngChunk("IDAT", zlib.deflateSync(pixels)),
  pngChunk("IEND", Buffer.alloc(0)),
]));
const imageURL = `data:image/png;base64,${fs.readFileSync(imageFile).toString("base64")}`;
const textMessages = () => [{ role: "user", content: "Write a detailed explanation of local streaming inference." }];
const imageMessages = () => [{ role: "user", content: [
  { type: "image_url", image_url: { url: imageURL } },
  { type: "text", text: "Describe this image briefly and identify its dominant color." },
] }];

async function openChat(messages = textMessages(), maxTokens = 256) {
  const controller = new AbortController();
  const response = await fetch(`${baseURL}/v1/chat/completions`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({
      model: modelID,
      messages,
      stream: true,
      max_tokens: maxTokens,
      temperature: 0,
    }),
    signal: controller.signal,
  });
  if (response.status !== 200) {
    const payload = await response.json().catch(() => null);
    const error = new Error(`chat status ${response.status}: ${JSON.stringify(payload)}`);
    error.status = response.status;
    throw error;
  }
  assert.equal(response.headers.get("x-omniruntime-instance-id"), expectedInstance);
  assert.equal(response.headers.get("x-omniruntime-implementation"), "llama.cpp");
  return { response, controller, reader: response.body.getReader(), decoder: new TextDecoder(), buffer: "" };
}

async function next(stream) {
  for (;;) {
    const boundary = stream.buffer.search(/\r?\n\r?\n/);
    if (boundary >= 0) {
      const separator = stream.buffer.slice(boundary).match(/^\r?\n\r?\n/)[0];
      const raw = stream.buffer.slice(0, boundary);
      stream.buffer = stream.buffer.slice(boundary + separator.length);
      const data = raw.split(/\r?\n/).filter((line) => line.startsWith("data: ")).map((line) => line.slice(6)).join("\n");
      if (data) return data;
    }
    const { value, done } = await stream.reader.read();
    if (done) throw new Error("真实 chat SSE 在 [DONE] 前结束");
    stream.buffer += stream.decoder.decode(value, { stream: true });
  }
}

async function collect(stream, label = "真实文本 SSE") {
  const chunks = [];
  let text = "";
  for (;;) {
    const data = await next(stream);
    if (data === "[DONE]") break;
    const chunk = JSON.parse(data);
    if (chunk.error) throw new Error(`${label} 返回错误: ${data}`);
    assert.equal(chunk.model, modelID);
    assert.equal(chunk.object, "chat.completion.chunk");
    assert.equal(chunk.system_fingerprint, undefined);
    assert.equal(chunk.timings, undefined);
    assert.equal(chunk.usage, undefined);
    chunks.push(chunk);
    text += chunk.choices[0].delta.content ?? "";
  }
  assert.deepEqual(chunks[0].choices[0].delta, { role: "assistant", content: "" });
  assert.ok(text.trim().length > 0, `${label} 没有生成文本`);
  assert.ok(["stop", "length"].includes(chunks.at(-1).choices[0].finish_reason));
  console.log(`${label}: ${chunks.length} chunks, ${[...text].length} code points`);
}

function pushAudioFrame(stream, frame) {
  const waiter = stream.waiters.shift();
  if (waiter) {
    clearTimeout(waiter.timer);
    waiter.resolve(frame);
  } else {
    stream.queue.push(frame);
  }
}

function nextAudioFrame(stream, timeout = 600000) {
  if (stream.queue.length > 0) return Promise.resolve(stream.queue.shift());
  return new Promise((resolve, reject) => {
    const waiter = { resolve, reject };
    waiter.timer = setTimeout(() => {
      stream.waiters.splice(stream.waiters.indexOf(waiter), 1);
      reject(new Error("等待真实 WebSocket 帧超时"));
    }, timeout);
    stream.waiters.push(waiter);
  });
}

async function openAudio(messages = textMessages(), maxTokens = 256) {
  const stream = { requestID: randomUUID(), queue: [], waiters: [] };
  stream.socket = new WebSocket(`${baseURL.replace(/^http/, "ws")}/v1/audio/stream`, "omniruntime.v1");
  stream.socket.addEventListener("message", (event) => pushAudioFrame(stream, JSON.parse(event.data)));
  stream.socket.addEventListener("close", (event) => pushAudioFrame(stream, { type: "$close", code: event.code }));
  await new Promise((resolve, reject) => {
    const timer = setTimeout(() => reject(new Error("真实 WebSocket Upgrade 超时")), 10000);
    stream.socket.addEventListener("open", () => { clearTimeout(timer); resolve(); }, { once: true });
    stream.socket.addEventListener("error", () => { clearTimeout(timer); reject(new Error("真实 WebSocket 连接失败")); }, { once: true });
  });
  stream.socket.send(JSON.stringify({
    type: "start", protocol_version: "1.0", request_id: stream.requestID, idempotency_key: stream.requestID,
    model: modelID, capability: "llm",
    input: { messages },
    standard_options: { max_tokens: maxTokens, temperature: 0 }, runtime_options: {},
    deadlines: { queue_timeout_ms: 5000, inference_timeout_ms: 600000 }, initial_credit_bytes: 0,
  }));
  const accepted = await nextAudioFrame(stream);
  if (accepted.type === "error") {
    const error = new Error(accepted.error.code);
    error.code = accepted.error.code;
    throw error;
  }
  assert.equal(accepted.type, "accepted");
  assert.equal(accepted.model_instance_id, expectedInstance);
  assert.equal(accepted.sequence, 1);
  stream.socket.send(JSON.stringify({
    type: "credit", protocol_version: "1.0", request_id: stream.requestID,
    model_instance_id: expectedInstance, additional_bytes: 1048576,
  }));
  return stream;
}

async function collectAudio(stream, label = "真实文本 WebSocket") {
  let text = "";
  let sequence = 1;
  let frames = 0;
  for (;;) {
    const frame = await nextAudioFrame(stream);
    frames += 1;
    sequence += 1;
    assert.equal(frame.request_id, stream.requestID);
    assert.equal(frame.model_instance_id, expectedInstance);
    assert.equal(frame.sequence, sequence);
    if (frame.type === "completed") {
      assert.ok(["stop", "length"].includes(frame.output.finish_reason));
      break;
    }
    assert.equal(frame.type, "text_delta");
    assert.equal(frame.byte_length, Buffer.byteLength(frame.text, "utf8"));
    text += frame.text;
  }
  assert.ok(text.trim().length > 0, `${label} 没有生成文本`);
  const closed = await nextAudioFrame(stream);
  assert.equal(closed.type, "$close");
  assert.equal(closed.code, 1000);
  console.log(`${label}: ${frames} frames, ${[...text].length} code points`);
}

function querySlots() {
  return new Promise((resolve, reject) => {
    const request = http.get({ socketPath, path: "/slots", timeout: 1000 }, (response) => {
      let body = "";
      response.setEncoding("utf8");
      response.on("data", (chunk) => {
        body += chunk;
        if (body.length > 1024 * 1024) request.destroy(new Error("slots response too large"));
      });
      response.on("end", () => {
        if (response.statusCode !== 200) return reject(new Error(`slots status ${response.statusCode}`));
        try { resolve(JSON.parse(body)); } catch (error) { reject(error); }
      });
    });
    request.on("timeout", () => request.destroy(new Error("slots timeout")));
    request.on("error", reject);
  });
}

const first = await openChat();
await collect(first);
await first.reader.cancel();
const withImage = await openChat(imageMessages(), 128);
await collect(withImage, "真实图像+文本 SSE");
await withImage.reader.cancel();
const cancelled = await openChat();
JSON.parse(await next(cancelled));
const processingSlots = await querySlots();
assert.equal(processingSlots.length, 1);
assert.equal(processingSlots[0].is_processing, true, "首增量后真实 slot 应仍在处理");
cancelled.controller.abort();
await cancelled.reader.cancel().catch(() => {});
let idle = false;
for (let attempt = 0; attempt < 1500; attempt += 1) {
  try {
    const slots = await querySlots();
    assert.equal(slots.length, 1);
    if (slots[0].is_processing === false) {
      idle = true;
      break;
    }
  } catch {
  }
  await delay(20);
}
assert.ok(idle, "取消后私有 /slots 未恢复 is_processing=false");
console.log("真实取消: 已观察唯一 slot 从 processing 回到 idle");
let second;
for (let attempt = 0; attempt < 1500; attempt += 1) {
  try {
    second = await openChat();
    break;
  } catch (error) {
    assert.equal(error.status, 429);
    await delay(20);
  }
}
assert.ok(second, "取消后同实例执行槽未恢复");
await collect(second);
await second.reader.cancel();

const audio = await openAudio();
await collectAudio(audio);
const cancelledAudio = await openAudio();
const firstAudioDelta = await nextAudioFrame(cancelledAudio);
assert.equal(firstAudioDelta.type, "text_delta");
cancelledAudio.socket.send(JSON.stringify({
  type: "cancel", protocol_version: "1.0", request_id: cancelledAudio.requestID, model_instance_id: expectedInstance,
}));
const audioTerminal = await nextAudioFrame(cancelledAudio);
assert.equal(audioTerminal.type, "error");
assert.equal(audioTerminal.error.code, "cancelled");
idle = false;
for (let attempt = 0; attempt < 1500; attempt += 1) {
  try {
    const slots = await querySlots();
    if (slots.length === 1 && slots[0].is_processing === false) {
      idle = true;
      break;
    }
  } catch {
  }
  await delay(20);
}
assert.ok(idle, "WebSocket 取消后私有 /slots 未恢复 idle");
let secondAudio;
for (let attempt = 0; attempt < 1500; attempt += 1) {
  try {
    secondAudio = await openAudio(imageMessages(), 128);
    break;
  } catch (error) {
    assert.equal(error.code, "queue_full");
    await delay(20);
  }
}
assert.ok(secondAudio, "WebSocket 取消后同实例执行槽未恢复");
await collectAudio(secondAudio, "真实图像+文本 WebSocket");
JS

printf '[6/7] 卸载并确认 llama-server Wait 和记录清理\n'
UNLOAD_TASK="$(curl -fsS -X POST "$GO_URL/api/models/$MODEL_ID/unload" -H 'Content-Type: application/json' --data '{}' | json_field id)"
wait_task "$UNLOAD_TASK" 300 0.2
if kill -0 "$LLAMA_PID" 2>/dev/null; then
  printf '卸载后 llama-server PID %s 仍存活\n' "$LLAMA_PID" >&2
  exit 1
fi
if [[ -e "$RECORD_FILE" || -e "$SOCKET_DIR" ]]; then
  printf '卸载后进程记录或 socket 目录仍存在\n' >&2
  exit 1
fi
RUNTIME_STATUS="$(curl -fsS "$GO_URL/api/models/$MODEL_ID" | json_field runtime.status)"
if [[ "$RUNTIME_STATUS" != "stopped" ]]; then
  printf '卸载后 runtime 状态为 %s\n' "$RUNTIME_STATUS" >&2
  exit 1
fi

printf '[7/7] 真实 %s GGUF 验收完成\n' "$MODEL_ID"
printf '实例 %s 完成文本与图像 SSE、文本与图像 WebSocket、取消后 slots idle 和第二次同实例流；PID %s 已回收。\n' "$INSTANCE_ID" "$LLAMA_PID"
