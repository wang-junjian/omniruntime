#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
GO_PORT="${OMNIRUNTIME_REAL_GO_PORT:-18090}"
TIMEOUT_SECONDS="${OMNIRUNTIME_REAL_DOWNLOAD_TIMEOUT:-1800}"
GO_URL="http://127.0.0.1:${GO_PORT}"
if ! [[ "$TIMEOUT_SECONDS" =~ ^[1-9][0-9]*$ ]]; then
  printf 'OMNIRUNTIME_REAL_DOWNLOAD_TIMEOUT 必须是正整数秒。\n' >&2
  exit 2
fi

WORK_DIR="$(mktemp -d "${TMPDIR:-/tmp}/omniruntime-real-download.XXXXXX")"
LOG_DIR="$WORK_DIR/logs"
GO_LOG="$LOG_DIR/go.log"
MODEL_DIR="$WORK_DIR/models"
TASK_DIR="$WORK_DIR/tasks"
MANIFEST_DIR="$WORK_DIR/manifests"
GO_BIN="$WORK_DIR/omniruntime"
GO_PID=""
SUCCEEDED=0
mkdir -p "$LOG_DIR" "$MODEL_DIR" "$TASK_DIR" "$MANIFEST_DIR"
cp "$ROOT_DIR/models/manifests/sensevoice-small-onnx.json" "$MANIFEST_DIR/"

cleanup() {
  local status=$?
  trap - EXIT
  if [[ -n "$GO_PID" ]]; then
    kill "$GO_PID" 2>/dev/null || true
    wait "$GO_PID" 2>/dev/null || true
  fi
  if [[ "$status" -eq 0 && "$SUCCEEDED" -eq 1 ]]; then
    rm -rf "$WORK_DIR"
  else
    printf '\n真实下载验收失败。Go 日志: %s\npartial 保留路径: %s\n' "$GO_LOG" "$MODEL_DIR/.partial" >&2
  fi
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

printf '构建真实服务；本脚本将从公网 Hugging Face 下载 SenseVoice 的两个声明文件。\n'
go -C "$ROOT_DIR" build -o "$GO_BIN" ./cmd/omniruntime
"$GO_BIN" \
  -listen "127.0.0.1:$GO_PORT" \
  -manifest-dir "$MANIFEST_DIR" \
  -model-dir "$MODEL_DIR" \
  -task-dir "$TASK_DIR" >"$GO_LOG" 2>&1 &
GO_PID=$!

node - "$GO_URL" "$MODEL_DIR" "$TIMEOUT_SECONDS" <<'NODE'
const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");

const baseURL = process.argv[2];
const modelDir = process.argv[3];
const timeoutSeconds = Number(process.argv[4]);
const delay = (milliseconds) => new Promise((resolve) => setTimeout(resolve, milliseconds));

async function request(route, method = "GET", body) {
  const response = await fetch(`${baseURL}${route}`, {
    method,
    body: body ? JSON.stringify(body) : undefined,
    headers: body ? { "Content-Type": "application/json" } : undefined,
  });
  const payload = await response.json().catch(() => null);
  return { response, payload };
}

async function waitForServer() {
  for (let attempt = 0; attempt < 100; attempt += 1) {
    const { response } = await request("/readyz").catch(() => ({ response: null }));
    if (response?.ok) return;
    await delay(100);
  }
  throw new Error("真实 Go 服务未在 10 秒内就绪");
}

async function waitForTask(id) {
  const deadline = Date.now() + timeoutSeconds * 1000;
  while (Date.now() < deadline) {
    const { response, payload } = await request(`/api/tasks/${id}`);
    assert.equal(response.status, 200);
    console.log(`${payload.kind} ${payload.status} ${(payload.progress * 100).toFixed(1)}% ${payload.bytes_done}/${payload.bytes_total}`);
    if (payload.status === "succeeded") return payload;
    if (payload.status === "failed" || payload.status === "cancelled") {
      throw new Error(`任务 ${id} 未成功: ${JSON.stringify(payload.error)}`);
    }
    await delay(2000);
  }
  throw new Error(`等待任务 ${id} 超过 ${timeoutSeconds} 秒`);
}

async function main() {
  await waitForServer();
  const created = await request("/api/models/download", "POST", { model_id: "sensevoice-small-onnx", provider: "huggingface" });
  assert.equal(created.response.status, 202, JSON.stringify(created.payload));
  await waitForTask(created.payload.id);
  const detail = await request("/api/models/sensevoice-small-onnx");
  assert.equal(detail.response.status, 200);
  assert.equal(detail.payload.status, "downloaded");
  assert.equal(detail.payload.files.length, 2);
  for (const file of detail.payload.files) {
    assert.equal(file.present, true);
    assert.equal(file.verified, true);
    assert.equal(file.size_bytes, detail.payload.manifest.file_integrity[file.path].size_bytes);
  }
  console.log("真实 SenseVoice 下载和两个文件的 SHA-256 校验通过。");

  const deleted = await request("/api/models/sensevoice-small-onnx", "DELETE");
  assert.equal(deleted.response.status, 202, JSON.stringify(deleted.payload));
  await waitForTask(deleted.payload.id);
  for (const declared of detail.payload.manifest.files) {
    assert.equal(fs.existsSync(path.join(modelDir, "sensevoice-small-onnx", declared)), false, declared);
  }
  assert.equal(fs.existsSync(path.join(modelDir, ".partial", "sensevoice-small-onnx")), false);
  console.log("真实删除任务和声明文件清理通过。");
}

main().catch((error) => {
  console.error(error);
  process.exitCode = 1;
});
NODE

printf '真实公网下载与删除验收全部通过。\n'
SUCCEEDED=1
