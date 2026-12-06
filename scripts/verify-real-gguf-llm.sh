#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
GO_PORT="${OMNIRUNTIME_REAL_LLM_GO_PORT:-18092}"
GO_URL="http://127.0.0.1:${GO_PORT}"
LLAMA_BIN="${OMNIRUNTIME_REAL_LLAMA_SERVER:-$ROOT_DIR/third_party/llama.cpp/llama-server}"
PRESEED_MODEL_DIR="${OMNIRUNTIME_REAL_MODEL_DIR:-}"
TIMEOUT="${OMNIRUNTIME_REAL_DOWNLOAD_TIMEOUT:-1800}"
MODEL_ID="qwen2.5-0.5b-instruct-q4_k_m-gguf"
MODEL_FILE="qwen2.5-0.5b-instruct-q4_k_m.gguf"
GO_PID=""

if [[ ! -x "$LLAMA_BIN" ]]; then
  printf '真实 llama-server 不可执行: %s\n请先运行 scripts/fetch-llama-cpp.sh\n' "$LLAMA_BIN" >&2
  exit 2
fi
if [[ -n "$PRESEED_MODEL_DIR" && ! -f "$PRESEED_MODEL_DIR/$MODEL_ID/$MODEL_FILE" ]]; then
  printf '预置模型目录缺少 %s: %s\n' "$MODEL_FILE" "$PRESEED_MODEL_DIR" >&2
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

WORK_DIR="$(mktemp -d "${TMPDIR:-/tmp}/omniruntime-real-llm.XXXXXX")"
GO_BIN="$WORK_DIR/omniruntime"
MODEL_DIR="${PRESEED_MODEL_DIR:-$WORK_DIR/models}"
TASK_DIR="$WORK_DIR/tasks"
ARTIFACT_DIR="$WORK_DIR/artifacts"
RUNTIME_DIR="$WORK_DIR/runtime"
LOG_DIR="$WORK_DIR/logs"
GO_LOG="$LOG_DIR/go.log"
mkdir -p "$MODEL_DIR" "$TASK_DIR" "$ARTIFACT_DIR" "$RUNTIME_DIR" "$LOG_DIR"

cleanup() {
  local status=$?
  trap - EXIT
  if [[ -n "$GO_PID" ]]; then
    kill "$GO_PID" 2>/dev/null || true
    wait "$GO_PID" 2>/dev/null || true
  fi
  if [[ "$status" -ne 0 ]]; then
    printf '\n真实 Qwen GGUF 验收失败。日志保留在 %s\n' "$LOG_DIR" >&2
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
printf 'llama.cpp: b13007 / 8f50b1db9a53059029f35bb6ae0084c01cee7b0b\n'
printf '模型 revision: 9217f5db79a29953eb74d5343926648285ec7e67\n'

printf '[2/7] 启动 Go 服务\n'
"$GO_BIN" \
  -listen "127.0.0.1:${GO_PORT}" \
  -manifest-dir "$ROOT_DIR/models/manifests" \
  -model-dir "$MODEL_DIR" \
  -task-dir "$TASK_DIR" \
  -artifact-dir "$ARTIFACT_DIR" \
  -runtime-dir "$RUNTIME_DIR" \
  -llama-binary "$LLAMA_BIN" \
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
  printf '[3/7] 复用预置目录，由 Go 重新校验 GGUF\n'
else
  printf '[3/7] 下载真实 Qwen GGUF\n'
  TASK_ID="$(curl -fsS -X POST "$GO_URL/api/models/download" -H 'Content-Type: application/json' --data "{\"model_id\":\"$MODEL_ID\"}" | json_field id)"
  wait_task "$TASK_ID" "$TIMEOUT" 1
fi
curl -fsS "$GO_URL/api/models/$MODEL_ID" >"$WORK_DIR/model.json"
node - "$WORK_DIR/model.json" <<'JS'
const fs = require("node:fs");
const model = JSON.parse(fs.readFileSync(process.argv[2], "utf8"));
if (model.status !== "downloaded" || model.files.length !== 1 || !model.files[0].present || !model.files[0].verified || model.files[0].size_bytes !== 491400032) {
  throw new Error(`GGUF 未通过固定大小和 SHA-256 校验: ${JSON.stringify(model.files)}`);
}
console.log(`GGUF verified: ${model.files[0].size_bytes} bytes`);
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

printf '[5/7] 执行真实流式、首增量取消、私有 slots 观察和同实例复用\n'
node --input-type=module - "$GO_URL" "$MODEL_ID" "$INSTANCE_ID" "$RECORD_FILE" <<'JS'
import assert from "node:assert/strict";
import fs from "node:fs";
import http from "node:http";
const [baseURL, modelID, expectedInstance, recordFile] = process.argv.slice(2);
const record = JSON.parse(fs.readFileSync(recordFile, "utf8"));
const socketPath = `${record.socket_dir}/s.sock`;
const delay = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

async function openChat() {
  const controller = new AbortController();
  const response = await fetch(`${baseURL}/v1/chat/completions`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({
      model: modelID,
      messages: [{ role: "user", content: "Write a detailed explanation of local streaming inference." }],
      stream: true,
      max_tokens: 256,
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

async function collect(stream) {
  const chunks = [];
  let text = "";
  for (;;) {
    const data = await next(stream);
    if (data === "[DONE]") break;
    const chunk = JSON.parse(data);
    assert.equal(chunk.model, modelID);
    assert.equal(chunk.object, "chat.completion.chunk");
    assert.equal(chunk.system_fingerprint, undefined);
    assert.equal(chunk.timings, undefined);
    assert.equal(chunk.usage, undefined);
    chunks.push(chunk);
    text += chunk.choices[0].delta.content ?? "";
  }
  assert.deepEqual(chunks[0].choices[0].delta, { role: "assistant", content: "" });
  assert.ok(text.trim().length > 0, "真实 Qwen 没有生成文本");
  assert.ok(["stop", "length"].includes(chunks.at(-1).choices[0].finish_reason));
  console.log(`真实流式: ${chunks.length} chunks, ${[...text].length} code points`);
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

printf '[7/7] 真实 Qwen GGUF 验收完成\n'
printf '实例 %s 完成正常流、取消后 slots idle 和第二次同实例流；PID %s 已回收。\n' "$INSTANCE_ID" "$LLAMA_PID"
