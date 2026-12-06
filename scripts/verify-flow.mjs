import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { once } from "node:events";
import { createHash, randomUUID } from "node:crypto";
import { createWriteStream } from "node:fs";
import { mkdir, readFile, readdir, stat, writeFile } from "node:fs/promises";
import path from "node:path";

function parseArgs(args) {
  const parsed = {};
  for (let index = 0; index < args.length; index += 2) {
    const name = args[index];
    const value = args[index + 1];
    assert.ok(name?.startsWith("--") && value !== undefined, "参数必须写成 --name value");
    parsed[name.slice(2)] = value;
  }
  return parsed;
}

const options = parseArgs(process.argv.slice(2));
for (const name of [
  "go-bin", "fixture-worker-bin", "fixture-llama-bin", "mlx-python", "mlx-worker-script",
  "manifest-dir", "model-dir", "task-dir", "artifact-dir", "runtime-dir", "go-log", "web-log",
  "go-port", "web-port", "upstream-url", "web-server",
]) {
  if (!options[name]) {
    throw new Error(`缺少 --${name}`);
  }
}
const goURL = `http://127.0.0.1:${options["go-port"]}`;
const webURL = `http://127.0.0.1:${options["web-port"]}`;
const upstreamURL = options["upstream-url"];
const taskTimeout = Number(process.env.OMNIRUNTIME_VERIFY_TASK_TIMEOUT_MS ?? 30_000);
const delay = (milliseconds) => new Promise((resolve) => setTimeout(resolve, milliseconds));
let goProcess;
let webProcess;

async function startGo() {
  const log = createWriteStream(options["go-log"], { flags: "a" });
  goProcess = spawn(
    options["go-bin"],
    [
      "-listen", `127.0.0.1:${options["go-port"]}`,
      "-manifest-dir", options["manifest-dir"],
      "-model-dir", options["model-dir"],
      "-task-dir", options["task-dir"],
      "-artifact-dir", options["artifact-dir"],
      "-runtime-dir", options["runtime-dir"],
      "-fixture-worker-binary", options["fixture-worker-bin"],
      "-fixture-llama-binary", options["fixture-llama-bin"],
      "-mlx-python", options["mlx-python"],
      "-mlx-worker-script", options["mlx-worker-script"],
      "-queue-capacity", "0",
      "-huggingface-base-url", upstreamURL,
      "-modelscope-base-url", upstreamURL,
    ],
    {
      env: {
        ...process.env,
        OMNIRUNTIME_FIXTURE_LLAMA_CHUNK_DELAY_MS: "60",
        OMNIRUNTIME_FIXTURE_LLAMA_IGNORE_DISCONNECT: "1",
      },
      stdio: ["ignore", "pipe", "pipe"],
    },
  );
  goProcess.stdout.pipe(log);
  goProcess.stderr.pipe(log);
  goProcess.on("exit", () => log.end());
  await waitForServer(`${goURL}/readyz`);
}

async function stopGo(signal = "SIGTERM") {
  if (!goProcess) return;
  const child = goProcess;
  goProcess = undefined;
  if (child.exitCode !== null || child.signalCode !== null) return;
  const exited = once(child, "exit");
  child.kill(signal);
  await Promise.race([
    exited,
    delay(5000).then(() => {
      if (child.exitCode === null && child.signalCode === null) child.kill("SIGKILL");
    }),
  ]);
  if (child.exitCode === null && child.signalCode === null) {
    await once(child, "exit");
  }
}

async function startWeb() {
  const log = createWriteStream(options["web-log"], { flags: "a" });
  webProcess = spawn(process.execPath, [options["web-server"]], {
    env: {
      ...process.env,
      HOSTNAME: "127.0.0.1",
      PORT: options["web-port"],
      OMNIRUNTIME_API_URL: goURL,
    },
    stdio: ["ignore", "pipe", "pipe"],
  });
  webProcess.stdout.pipe(log);
  webProcess.stderr.pipe(log);
  webProcess.on("exit", () => log.end());
  await waitForServer(`${webURL}/`);
}

async function stopWeb() {
  if (!webProcess) return;
  const child = webProcess;
  webProcess = undefined;
  if (child.exitCode !== null || child.signalCode !== null) return;
  const exited = once(child, "exit");
  child.kill("SIGTERM");
  await Promise.race([
    exited,
    delay(5000).then(() => {
      if (child.exitCode === null && child.signalCode === null) child.kill("SIGKILL");
    }),
  ]);
  if (child.exitCode === null && child.signalCode === null) {
    await once(child, "exit");
  }
}

async function waitForServer(url) {
  for (let attempt = 0; attempt < 100; attempt += 1) {
    try {
      const response = await fetch(url, { signal: AbortSignal.timeout(500) });
      if (response.ok) {
        await response.body?.cancel();
        return;
      }
    } catch {
    }
    await delay(100);
  }
  throw new Error(`服务未在 10 秒内就绪: ${url}`);
}

async function jsonRequest(baseURL, route, { method = "GET", body, expected = 200 } = {}) {
  const response = await fetch(`${baseURL}${route}`, {
    method,
    body: body === undefined ? undefined : JSON.stringify(body),
    headers: body === undefined ? undefined : { "Content-Type": "application/json" },
    signal: AbortSignal.timeout(5000),
  });
  const payload = await response.json().catch(() => null);
  if (expected !== undefined) {
    assert.equal(response.status, expected, `${method} ${route}: ${JSON.stringify(payload)}`);
  }
  return { response, payload };
}

async function createDownload(baseURL = goURL, provider) {
  const body = { model_id: "tiny-fixture-onnx" };
  if (provider) body.provider = provider;
  return (await jsonRequest(baseURL, "/api/models/download", { method: "POST", body, expected: 202 })).payload;
}

async function createDelete(baseURL = goURL) {
  return (await jsonRequest(baseURL, "/api/models/tiny-fixture-onnx", { method: "DELETE", expected: 202 })).payload;
}

async function createLoad(baseURL = goURL) {
  return (await jsonRequest(baseURL, "/api/models/tiny-fixture-onnx/load", { method: "POST", body: {}, expected: 202 })).payload;
}

async function createUnload(baseURL = goURL) {
  return (await jsonRequest(baseURL, "/api/models/tiny-fixture-onnx/unload", { method: "POST", body: {}, expected: 202 })).payload;
}

async function createTTSDownload(baseURL = goURL) {
  return (await jsonRequest(baseURL, "/api/models/download", { method: "POST", body: { model_id: "tiny-tts-fixture-onnx" }, expected: 202 })).payload;
}

async function createTTSLoad(baseURL = goURL) {
  return (await jsonRequest(baseURL, "/api/models/tiny-tts-fixture-onnx/load", { method: "POST", body: {}, expected: 202 })).payload;
}

async function createTTSUnload(baseURL = goURL) {
  return (await jsonRequest(baseURL, "/api/models/tiny-tts-fixture-onnx/unload", { method: "POST", body: {}, expected: 202 })).payload;
}

async function getTTSModel(baseURL = goURL) {
  return (await jsonRequest(baseURL, "/api/models/tiny-tts-fixture-onnx")).payload;
}

async function createMLXDownload(baseURL = goURL) {
  return (await jsonRequest(baseURL, "/api/models/download", { method: "POST", body: { model_id: "tiny-tts-fixture-mlx" }, expected: 202 })).payload;
}

async function createMLXLoad(baseURL = goURL) {
  return (await jsonRequest(baseURL, "/api/models/tiny-tts-fixture-mlx/load", { method: "POST", body: {}, expected: 202 })).payload;
}

async function createMLXUnload(baseURL = goURL) {
  return (await jsonRequest(baseURL, "/api/models/tiny-tts-fixture-mlx/unload", { method: "POST", body: {}, expected: 202 })).payload;
}

async function getMLXModel(baseURL = goURL) {
  return (await jsonRequest(baseURL, "/api/models/tiny-tts-fixture-mlx")).payload;
}

async function createLLMDownload(baseURL = goURL) {
  return (await jsonRequest(baseURL, "/api/models/download", { method: "POST", body: { model_id: "tiny-llm-fixture-gguf" }, expected: 202 })).payload;
}

async function createLLMLoad(baseURL = goURL) {
  return (await jsonRequest(baseURL, "/api/models/tiny-llm-fixture-gguf/load", { method: "POST", body: {}, expected: 202 })).payload;
}

async function createLLMUnload(baseURL = goURL) {
  return (await jsonRequest(baseURL, "/api/models/tiny-llm-fixture-gguf/unload", { method: "POST", body: {}, expected: 202 })).payload;
}

async function getLLMModel(baseURL = goURL) {
  return (await jsonRequest(baseURL, "/api/models/tiny-llm-fixture-gguf")).payload;
}

async function waitTask(id, expected = "succeeded", baseURL = goURL) {
  const deadline = Date.now() + taskTimeout;
  let task;
  while (Date.now() < deadline) {
    task = (await jsonRequest(baseURL, `/api/tasks/${id}`)).payload;
    if (task.status === expected) return task;
    if (["failed", "cancelled", "succeeded"].includes(task.status) && task.status !== expected) {
      throw new Error(`任务 ${id} 状态为 ${task.status}: ${JSON.stringify(task.error)}`);
    }
    await delay(20);
  }
  throw new Error(`等待任务 ${id} 的 ${expected} 超时；最后状态 ${JSON.stringify(task)}`);
}

async function waitTaskBytes(id) {
  const deadline = Date.now() + taskTimeout;
  let task;
  while (Date.now() < deadline) {
    task = (await jsonRequest(goURL, `/api/tasks/${id}`)).payload;
    if (task.status === "running" && task.bytes_done > 0) return task;
    if (["failed", "cancelled", "succeeded"].includes(task.status)) break;
    await delay(20);
  }
  throw new Error(`任务未进入可取消的运行状态: ${JSON.stringify(task)}`);
}

async function getModel(baseURL = goURL) {
  return (await jsonRequest(baseURL, "/api/models/tiny-fixture-onnx")).payload;
}

function assertDownloaded(view) {
  assert.equal(view.status, "downloaded");
  assert.equal(view.files.length, 2);
  for (const file of view.files) {
    assert.equal(file.present, true);
    assert.equal(file.verified, true);
    assert.ok(file.size_bytes > 0);
  }
}

function assertRuntime(view, status) {
  assert.equal(view.runtime.status, status, `runtime 状态应为 ${status}: ${JSON.stringify(view.runtime)}`);
}

async function controlUpstream(settings) {
  await jsonRequest(upstreamURL, "/_fixture/control", { method: "POST", body: settings });
}

async function upstreamState() {
  return (await jsonRequest(upstreamURL, "/_fixture/state")).payload;
}

class SSEClient {
  constructor(baseURL) {
    this.baseURL = baseURL;
    this.buffer = "";
  }

  async open() {
    this.response = await fetch(`${this.baseURL}/api/events`);
    assert.equal(this.response.status, 200);
    assert.match(this.response.headers.get("content-type") ?? "", /^text\/event-stream/);
    this.reader = this.response.body.getReader();
    this.decoder = new TextDecoder();
    const notice = await this.next();
    assert.equal(notice.event, "system.notice");
    assert.equal(JSON.parse(notice.data).resync, true);
    return this;
  }

  async next() {
    const deadline = Date.now() + 5000;
    while (Date.now() < deadline) {
      const boundary = this.buffer.search(/\r?\n\r?\n/);
      if (boundary >= 0) {
        const separator = this.buffer.slice(boundary).match(/^\r?\n\r?\n/)[0];
        const raw = this.buffer.slice(0, boundary);
        this.buffer = this.buffer.slice(boundary + separator.length);
        if (raw.startsWith(":")) continue;
        const event = { event: "message", data: "" };
        for (const line of raw.split(/\r?\n/)) {
          if (line.startsWith("event: ")) event.event = line.slice(7);
          if (line.startsWith("data: ")) event.data += line.slice(6);
        }
        return event;
      }
      const remaining = Math.max(1, deadline - Date.now());
      const result = await Promise.race([
        this.reader.read(),
        delay(remaining).then(() => ({ timeout: true })),
      ]);
      if (result.timeout) throw new Error("等待 SSE 事件超时");
      if (result.done) throw new Error("SSE 在预期事件前关闭");
      this.buffer += this.decoder.decode(result.value, { stream: true });
    }
    throw new Error("等待 SSE 事件超时");
  }

  async untilTerminal(taskID) {
    for (let count = 0; count < 200; count += 1) {
      const event = await this.next();
      if (event.event !== "task.updated") continue;
      const task = JSON.parse(event.data);
      assert.equal(task.model_id, "tiny-fixture-onnx");
      if (task.id === taskID && ["succeeded", "failed", "cancelled"].includes(task.status)) return task;
    }
    throw new Error(`未收到任务 ${taskID} 的终态 SSE`);
  }

  async close() {
    await this.reader?.cancel();
  }
}

class ChatStreamClient {
  constructor(baseURL, raw) {
    this.baseURL = baseURL;
    this.raw = raw ?? JSON.stringify({ model: "tiny-llm-fixture-gguf", messages: [{ role: "user", content: "hello" }], stream: true, max_tokens: 32 });
    this.buffer = "";
  }

  async open() {
    this.response = await fetch(`${this.baseURL}/v1/chat/completions`, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: this.raw,
      signal: AbortSignal.timeout(10000),
    });
    if (this.response.status !== 200) {
      const payload = await this.response.json().catch(() => null);
      const error = new Error(`chat status ${this.response.status}: ${JSON.stringify(payload)}`);
      error.status = this.response.status;
      error.payload = payload;
      throw error;
    }
    assert.match(this.response.headers.get("content-type") ?? "", /^text\/event-stream; charset=utf-8/);
    this.reader = this.response.body.getReader();
    this.decoder = new TextDecoder();
    return this;
  }

  async next() {
    const deadline = Date.now() + 5000;
    while (Date.now() < deadline) {
      const boundary = this.buffer.search(/\r?\n\r?\n/);
      if (boundary >= 0) {
        const separator = this.buffer.slice(boundary).match(/^\r?\n\r?\n/)[0];
        const raw = this.buffer.slice(0, boundary);
        this.buffer = this.buffer.slice(boundary + separator.length);
        let data = "";
        for (const line of raw.split(/\r?\n/)) {
          if (line.startsWith("data: ")) data += line.slice(6);
        }
        if (data) return data;
        continue;
      }
      const remaining = Math.max(1, deadline - Date.now());
      const result = await Promise.race([
        this.reader.read(),
        delay(remaining).then(() => ({ timeout: true })),
      ]);
      if (result.timeout) throw new Error("等待 chat SSE 事件超时");
      if (result.done) throw new Error("chat SSE 在 [DONE] 前关闭");
      this.buffer += this.decoder.decode(result.value, { stream: true });
    }
    throw new Error("等待 chat SSE 事件超时");
  }

  async collect() {
    const chunks = [];
    for (;;) {
      const data = await this.next();
      if (data === "[DONE]") return chunks;
      chunks.push(JSON.parse(data));
    }
  }

  async close() {
    await this.reader?.cancel();
  }
}

class AudioStreamClient {
  constructor(baseURL, initialCredit = 1048576) {
    this.url = `${baseURL.replace(/^http/, "ws")}/v1/audio/stream`;
    this.initialCredit = initialCredit;
    this.requestID = randomUUID();
    this.queue = [];
    this.waiters = [];
  }

  async open() {
    this.socket = new WebSocket(this.url, "omniruntime.v1");
    this.socket.addEventListener("message", (event) => this.push(JSON.parse(event.data)));
    this.socket.addEventListener("close", (event) => {
      this.closed = { type: "$close", code: event.code, reason: event.reason };
      this.push(this.closed);
    });
    await new Promise((resolve, reject) => {
      const timer = setTimeout(() => reject(new Error("WebSocket Upgrade 超时")), 5000);
      this.socket.addEventListener("open", () => {
        clearTimeout(timer);
        resolve();
      }, { once: true });
      this.socket.addEventListener("error", () => {
        clearTimeout(timer);
        reject(new Error("WebSocket 连接失败"));
      }, { once: true });
    });
    return this;
  }

  push(frame) {
    const waiter = this.waiters.shift();
    if (waiter) {
      clearTimeout(waiter.timer);
      waiter.resolve(frame);
    } else {
      this.queue.push(frame);
    }
  }

  next(timeout = 5000) {
    if (this.queue.length > 0) return Promise.resolve(this.queue.shift());
    return new Promise((resolve, reject) => {
      const waiter = { resolve, reject };
      waiter.timer = setTimeout(() => {
        this.waiters.splice(this.waiters.indexOf(waiter), 1);
        reject(new Error("等待 WebSocket 帧超时"));
      }, timeout);
      this.waiters.push(waiter);
    });
  }

  send(value) {
    this.socket.send(JSON.stringify(value));
  }

  start() {
    this.send({
      type: "start", protocol_version: "1.0", request_id: this.requestID, idempotency_key: this.requestID,
      model: "tiny-llm-fixture-gguf", capability: "llm",
      input: { messages: [{ role: "user", content: "hello" }] },
      standard_options: { max_tokens: 32 }, runtime_options: {},
      deadlines: { queue_timeout_ms: 5000, inference_timeout_ms: 60000 },
      initial_credit_bytes: this.initialCredit,
    });
  }

  credit(instanceID, additionalBytes) {
    this.send({ type: "credit", protocol_version: "1.0", request_id: this.requestID, model_instance_id: instanceID, additional_bytes: additionalBytes });
  }

  cancel(instanceID) {
    this.send({ type: "cancel", protocol_version: "1.0", request_id: this.requestID, model_instance_id: instanceID });
  }

  close() {
    if (this.socket.readyState === WebSocket.OPEN) this.socket.close();
  }
}

function assertAudioFrame(frame, type, requestID, instanceID, sequence) {
  assert.equal(frame.type, type);
  assert.equal(frame.protocol_version, "1.0");
  assert.equal(frame.request_id, requestID);
  assert.equal(frame.model_instance_id, instanceID);
  assert.equal(frame.sequence, sequence);
}

async function verifyAudioStreamCredit(baseURL, instanceID) {
  const stream = await new AudioStreamClient(baseURL, 8).open();
  stream.start();
  const accepted = await stream.next();
  assertAudioFrame(accepted, "accepted", stream.requestID, instanceID, 1);
  const first = await stream.next();
  assertAudioFrame(first, "text_delta", stream.requestID, instanceID, 2);
  assert.equal(first.text, "FIXTURE ");
  assert.equal(first.byte_length, 8);
  await assert.rejects(stream.next(150), /超时/);
  stream.credit(instanceID, 6);
  const second = await stream.next();
  assertAudioFrame(second, "text_delta", stream.requestID, instanceID, 3);
  assert.equal(second.text, "流式");
  stream.credit(instanceID, 6);
  const third = await stream.next();
  assertAudioFrame(third, "text_delta", stream.requestID, instanceID, 4);
  assert.equal(third.text, "响应");
  const completed = await stream.next();
  assertAudioFrame(completed, "completed", stream.requestID, instanceID, 5);
  assert.equal(completed.output.finish_reason, "stop");
  assert.deepEqual(completed.output.artifacts, []);
  assert.ok(completed.metrics.queue_ms >= 0);
  assert.ok(completed.metrics.inference_ms >= 0);
  assert.ok(completed.metrics.time_to_first_output_ms >= 0);
  const closed = await stream.next();
  assert.equal(closed.type, "$close");
  assert.equal(closed.code, 1000);
}

async function openAcceptedAudioStream(baseURL, instanceID) {
  const stream = await new AudioStreamClient(baseURL).open();
  stream.start();
  const accepted = await stream.next();
  if (accepted.type === "error") {
    stream.close();
    const error = new Error(accepted.error.code);
    error.code = accepted.error.code;
    throw error;
  }
  assertAudioFrame(accepted, "accepted", stream.requestID, instanceID, 1);
  return stream;
}

async function verifyAudioStreamCancelAndRecovery(baseURL, instanceID) {
  const stream = await openAcceptedAudioStream(baseURL, instanceID);
  assert.equal((await stream.next()).type, "text_delta");
  stream.cancel(instanceID);
  const terminal = await stream.next();
  assert.equal(terminal.type, "error");
  assert.equal(terminal.error.code, "cancelled");
  await assert.rejects(openAcceptedAudioStream(baseURL, instanceID), (error) => error.code === "queue_full");
  let reused;
  for (let attempt = 0; attempt < 100; attempt += 1) {
    try {
      reused = await openAcceptedAudioStream(baseURL, instanceID);
      break;
    } catch (error) {
      assert.equal(error.code, "queue_full");
      await delay(20);
    }
  }
  assert.ok(reused, "WebSocket 取消后未恢复同实例执行槽");
  const texts = [];
  for (;;) {
    const frame = await reused.next();
    if (frame.type === "completed") break;
    assert.equal(frame.type, "text_delta");
    texts.push(frame.text);
  }
  assert.deepEqual(texts, ["FIXTURE ", "流式", "响应"]);
}

async function chatCompletion(baseURL) {
  const stream = await new ChatStreamClient(baseURL).open();
  const chunks = await stream.collect();
  await stream.close();
  return { response: stream.response, chunks };
}

function assertPublicChatChunks(chunks, instanceID, response) {
  assert.equal(chunks.length, 5);
  const requestID = response.headers.get("x-omniruntime-request-id");
  assert.match(requestID ?? "", /^[0-9a-f-]{36}$/);
  assert.equal(response.headers.get("x-omniruntime-instance-id"), instanceID);
  assert.equal(response.headers.get("x-omniruntime-implementation"), "fixture-only");
  assert.ok(Number(response.headers.get("x-omniruntime-queue-ms")) >= 0);
  assert.equal(response.headers.get("cache-control"), "no-cache");
  assert.equal(response.headers.get("x-accel-buffering"), "no");
  assert.equal(chunks[0].id, `chatcmpl-${requestID}`);
  assert.equal(chunks[0].object, "chat.completion.chunk");
  assert.equal(chunks[0].model, "tiny-llm-fixture-gguf");
  assert.deepEqual(chunks[0].choices[0].delta, { role: "assistant", content: "" });
  assert.deepEqual(chunks.slice(1, 4).map((chunk) => chunk.choices[0].delta.content), ["FIXTURE ", "流式", "响应"]);
  assert.equal(chunks[4].choices[0].finish_reason, "stop");
  for (const chunk of chunks) {
    assert.equal(chunk.id, chunks[0].id);
    assert.equal(chunk.created, chunks[0].created);
    assert.equal(chunk.system_fingerprint, undefined);
    assert.equal(chunk.timings, undefined);
    assert.equal(chunk.usage, undefined);
  }
}

async function exists(filename) {
  try {
    await stat(filename);
    return true;
  } catch (error) {
    if (error.code === "ENOENT") return false;
    throw error;
  }
}

function makeWAV(sampleRate = 16000, channels = 1, bits = 16, seconds = 1) {
  const samples = sampleRate * seconds * channels;
  const dataSize = samples * (bits / 8);
  const buffer = Buffer.alloc(44 + dataSize);
  buffer.write("RIFF", 0);
  buffer.writeUInt32LE(36 + dataSize, 4);
  buffer.write("WAVE", 8);
  buffer.write("fmt ", 12);
  buffer.writeUInt32LE(16, 16);
  buffer.writeUInt16LE(1, 20);
  buffer.writeUInt16LE(channels, 22);
  buffer.writeUInt32LE(sampleRate, 24);
  buffer.writeUInt32LE(sampleRate * channels * (bits / 8), 28);
  buffer.writeUInt16LE(channels * (bits / 8), 32);
  buffer.writeUInt16LE(bits, 34);
  buffer.write("data", 36);
  buffer.writeUInt32LE(dataSize, 40);
  for (let index = 0; index < samples; index += 1) {
    const value = Math.sin(index / 20) * 10000;
    buffer.writeInt16LE(Math.round(value), 44 + index * 2);
  }
  return buffer;
}

async function transcribe(baseURL, wavBuffer, { expected = 200, responseFormat = "verbose_json" } = {}) {
  const form = new FormData();
  form.append("model", "tiny-fixture-onnx");
  form.append("file", new Blob([wavBuffer], { type: "audio/wav" }), "input.wav");
  form.append("response_format", responseFormat);
  const response = await fetch(`${baseURL}/v1/audio/transcriptions`, {
    method: "POST",
    body: form,
    signal: AbortSignal.timeout(10000),
  });
  const contentType = response.headers.get("content-type") ?? "";
  const payload = contentType.includes("text/plain")
    ? { text: await response.text() }
    : await response.json().catch(() => null);
  assert.equal(response.status, expected, `transcribe: ${JSON.stringify(payload)}`);
  return { response, payload };
}

async function speech(baseURL, { raw, body, expected = 200, model = "tiny-tts-fixture-onnx", sampleRate = 24000 } = {}) {
  const response = await fetch(`${baseURL}/v1/audio/speech`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: raw ?? JSON.stringify(body ?? { model, input: "你好，OmniRuntime。", voice: "default", speed: 1 }),
    signal: AbortSignal.timeout(10000),
  });
  if (expected !== 200) {
    const payload = await response.json().catch(() => null);
    assert.equal(response.status, expected, `speech: ${JSON.stringify(payload)}`);
    return { response, payload };
  }
  const audio = Buffer.from(await response.arrayBuffer());
  assert.equal(response.status, 200, `speech status ${response.status}: ${audio.toString("utf8")}`);
  assert.equal(response.headers.get("content-type"), "audio/wav");
  assert.equal(response.headers.get("cache-control"), "no-store");
  assert.ok(audio.length > 46);
  assert.equal(audio.toString("ascii", 0, 4), "RIFF");
  assert.equal(audio.readUInt32LE(4) + 8, audio.length);
  assert.equal(audio.readUInt16LE(20), 1);
  assert.equal(audio.readUInt16LE(22), 1);
  assert.equal(audio.readUInt32LE(24), sampleRate);
  assert.equal(audio.readUInt16LE(34), 16);
  assert.ok(audio.readUInt32LE(40) > 0);
  assert.equal(Number(response.headers.get("content-length")), audio.length);
  const digest = createHash("sha256").update(audio).digest("hex");
  assert.equal(response.headers.get("x-omniruntime-sha256"), digest);
  for (const field of ["queue-ms", "inference-ms", "total-ms", "output-audio-ms"]) {
    const value = Number(response.headers.get(`x-omniruntime-${field}`));
    assert.ok(Number.isInteger(value) && value >= 0, `${field} 必须是非负整数`);
  }
  assert.ok(Number(response.headers.get("x-omniruntime-output-audio-ms")) > 0);
  return { response, audio };
}

async function main() {
  await waitForServer(`${upstreamURL}/_fixture/state`);
  await startGo();
  const initialModels = (await jsonRequest(goURL, "/api/models")).payload.models;
  assert.deepEqual(initialModels.map((model) => model.manifest.id).sort(), ["kokoro-int8-multi-lang-v1_0-onnx", "minicpm-v-4.7-1b-q4_k_m-gguf", "qwen3.5-0.8b-q4_0-gguf", "sensevoice-small-onnx", "tiny-fixture-onnx", "tiny-llm-fixture-gguf", "tiny-tts-fixture-mlx", "tiny-tts-fixture-onnx", "voxcpm2-8bit-mlx"]);
  const senseVoice = initialModels.find((model) => model.manifest.id === "sensevoice-small-onnx");
  assert.equal(senseVoice.status, "not_downloaded");
  assert.equal(senseVoice.manifest.source.revision, "2365baeacb507f821a0c8120fcee3d484dba7a07");
  assert.equal((await getModel()).status, "not_downloaded");
  assertRuntime(await getModel(), "stopped");

  const events = await new SSEClient(goURL).open();
  const first = await createDownload();
  const firstTerminal = await events.untilTerminal(first.id);
  assert.equal(firstTerminal.status, "succeeded");
  assert.equal(firstTerminal.bytes_done, firstTerminal.bytes_total);
  await waitTask(first.id);
  assertDownloaded(await getModel());
  await events.close();
  const fixtureState = await upstreamState();
  assert.equal(fixtureState.disconnects, 1);
  assert.ok(fixtureState.rangeRequests >= 1, "异常 EOF 后必须使用 Range 续传");
  console.log("通过: 真实 HTTP 下载、异常断流重试、Range 续传、校验发布和 Go SSE。");

  let task = await createDelete();
  await waitTask(task.id);
  assert.equal((await getModel()).status, "not_downloaded");

  await controlUpstream({ chunkDelayMs: 30, disconnectNext: false });
  task = await createDownload(goURL, "modelscope");
  await waitTaskBytes(task.id);
  const cancelResponse = await jsonRequest(goURL, `/api/tasks/${task.id}/cancel`, { method: "POST" });
  assert.ok(["running", "cancelled"].includes(cancelResponse.payload.status));
  await waitTask(task.id, "cancelled");
  const repeatedCancel = await jsonRequest(goURL, `/api/tasks/${task.id}/cancel`, { method: "POST" });
  assert.equal(repeatedCancel.payload.status, "cancelled");
  const partialPath = path.join(options["model-dir"], ".partial", "tiny-fixture-onnx", "alpha.bin");
  assert.ok(await exists(partialPath), "取消后必须保留可续传 partial");
  assert.equal((await getModel()).status, "not_downloaded");
  await controlUpstream({ chunkDelayMs: 0 });
  task = await createDownload(goURL, "modelscope");
  await waitTask(task.id);
  assertDownloaded(await getModel());
  assert.ok((await upstreamState()).byPath["/models/fixture/tiny-model/resolve/0123456789abcdef0123456789abcdef01234567/alpha.bin"] >= 1);
  console.log("通过: ModelScope 地址、运行取消、幂等重复取消、partial 保留和后续续传。");

  task = await createDelete();
  await waitTask(task.id);
  await controlUpstream({ chunkDelayMs: 50 });
  task = await createDownload();
  await waitTaskBytes(task.id);
  const interruptedID = task.id;
  await stopGo("SIGKILL");
  await startGo();
  const recovered = (await jsonRequest(goURL, `/api/tasks/${interruptedID}`)).payload;
  assert.equal(recovered.status, "failed");
  assert.equal(recovered.error.code, "service_restarted");
  assert.equal((await getModel()).status, "download_failed");
  await controlUpstream({ chunkDelayMs: 0 });
  task = await createDownload();
  await waitTask(task.id);
  assertDownloaded(await getModel());
  await stopGo();
  await startGo();
  assertDownloaded(await getModel());
  assert.equal((await jsonRequest(goURL, `/api/tasks/${task.id}`)).payload.status, "succeeded");
  console.log("通过: 中断任务重启失败标记、活动索引清空、真实文件恢复和持久化任务查询。");

  const missing = await jsonRequest(goURL, "/api/models/missing", { expected: 404 });
  assert.equal(missing.payload.error.code, "model_not_found");
  const method = await jsonRequest(goURL, "/api/models/tiny-fixture-onnx", { method: "PATCH", expected: 405 });
  assert.equal(method.response.headers.get("allow"), "GET, PUT, DELETE");
  assert.equal((await jsonRequest(goURL, "/api/tasks", { method: "POST", expected: 405 })).payload.error.code, "method_not_allowed");

  task = await createLoad();
  await waitTask(task.id);
  const loadedView = await getModel();
  assertDownloaded(loadedView);
  assertRuntime(loadedView, "ready");
  assert.ok(loadedView.runtime.model_instance_id, "加载后必须包含实例 ID");
  assert.equal(loadedView.runtime.worker_version, "fixture-1.0");
  const instanceID = loadedView.runtime.model_instance_id;
  const loadedEdit = await jsonRequest(goURL, "/api/models/tiny-fixture-onnx", { method: "PUT", body: loadedView.manifest, expected: 409 });
  assert.equal(loadedEdit.payload.error.code, "model_loaded");
  console.log("通过: fixture worker 加载、RuntimeView ready 和已加载模型配置保护。");

  const wav = makeWAV();
  const firstInfer = await transcribe(goURL, wav);
  assert.ok(firstInfer.payload.text.includes("FIXTURE"), "fixture 文本必须包含 FIXTURE");
  assert.equal(firstInfer.payload.runtime_metrics.model_instance_id, instanceID);
  assert.equal(firstInfer.payload.runtime_metrics.implementation, "fixture-only");
  assert.ok(firstInfer.payload.runtime_metrics.input_audio_ms > 0);
  assert.ok(firstInfer.payload.runtime_metrics.queue_ms >= 0);
  assert.ok(firstInfer.payload.runtime_metrics.inference_ms >= 0);
  assert.ok(firstInfer.payload.runtime_metrics.total_ms >= 0);
  const secondInfer = await transcribe(goURL, wav);
  assert.equal(secondInfer.payload.runtime_metrics.model_instance_id, instanceID, "两次推理必须复用同一实例");
  console.log("通过: 两次同实例同步转写和 runtime_metrics。");

  const textInfer = await transcribe(goURL, wav, { responseFormat: "text" });
  assert.ok(textInfer.payload.text.includes("FIXTURE"));
  console.log("通过: text response_format。");

  const badWAV = makeWAV(8000, 1, 16);
  const badAudio = await transcribe(goURL, badWAV, { expected: 422 });
  assert.equal(badAudio.payload.error.code, "unsupported_audio_format");
  console.log("通过: 非法 WAV 返回 unsupported_audio_format。");

  task = await createUnload();
  await waitTask(task.id);
  assertRuntime(await getModel(), "stopped");
  console.log("通过: 卸载后 runtime stopped。");

  const artifactEntries = await readDirSafe(options["artifact-dir"]);
  assert.equal(artifactEntries.length, 0, "请求结束后 artifact 必须清理");

  task = await createDelete();
  await waitTask(task.id);
  assert.equal((await getModel()).status, "not_downloaded");
  assertRuntime(await getModel(), "stopped");
  console.log("通过: 删除已卸载模型。");

  task = await createDownload();
  await waitTask(task.id);
  task = await createLoad();
  await waitTask(task.id);
  assertRuntime(await getModel(), "ready");
  task = await createDelete();
  await waitTask(task.id);
  assert.equal((await getModel()).status, "not_downloaded");
  assertRuntime(await getModel(), "stopped");
  console.log("通过: 已加载模型 delete 先停止 worker 再删除文件。");

  task = await createTTSDownload();
  await waitTask(task.id);
  task = await createTTSLoad();
  await waitTask(task.id);
  const ttsLoaded = await getTTSModel();
  assertRuntime(ttsLoaded, "ready");
  assert.deepEqual(ttsLoaded.manifest.capabilities.voices, [{ id: "default", speaker_id: 0 }]);
  const ttsInstance = ttsLoaded.runtime.model_instance_id;
  const firstSpeech = await speech(goURL);
  assert.equal(firstSpeech.response.headers.get("x-omniruntime-instance-id"), ttsInstance);
  assert.equal(firstSpeech.response.headers.get("x-omniruntime-implementation"), "fixture-only");
  const secondSpeech = await speech(goURL);
  assert.equal(secondSpeech.response.headers.get("x-omniruntime-instance-id"), ttsInstance, "两次 speech 必须复用同一实例");
  assert.deepEqual(firstSpeech.audio, secondSpeech.audio, "相同 fixture 输入必须产生确定性 WAV");
  console.log("通过: TTS fixture 下载、加载、两次同实例 24 kHz PCM16 WAV、响应摘要和指标。");

  for (const test of [
    { name: "重复 model", raw: `{"model":"tiny-tts-fixture-onnx","model":"tiny-tts-fixture-onnx","input":"hello","voice":"default"}`, status: 400, code: "invalid_request" },
    { name: "未知字段", body: { model: "tiny-tts-fixture-onnx", input: "hello", voice: "default", stream: true }, status: 400, code: "invalid_request" },
    { name: "null speed", body: { model: "tiny-tts-fixture-onnx", input: "hello", voice: "default", speed: null }, status: 400, code: "invalid_request" },
    { name: "速度超限", body: { model: "tiny-tts-fixture-onnx", input: "hello", voice: "default", speed: 4.1 }, status: 400, code: "invalid_request" },
    { name: "格式未实现", body: { model: "tiny-tts-fixture-onnx", input: "hello", voice: "default", response_format: "mp3" }, status: 422, code: "capability_unsupported" },
    { name: "未知 voice", body: { model: "tiny-tts-fixture-onnx", input: "hello", voice: "other" }, status: 422, code: "capability_unsupported" },
    { name: "非空 runtime options", body: { model: "tiny-tts-fixture-onnx", input: "hello", voice: "default", runtime_options: { speed: 2 } }, status: 422, code: "capability_unsupported" },
    { name: "NUL 文本", body: { model: "tiny-tts-fixture-onnx", input: "a\u0000b", voice: "default" }, status: 400, code: "invalid_request" },
  ]) {
    const invalid = await speech(goURL, { raw: test.raw, body: test.body, expected: test.status });
    assert.equal(invalid.payload.error.code, test.code, test.name);
  }
  console.log("通过: speech 严格 JSON、speed、voice、response_format 和 runtime_options 错误。");
  assert.equal((await readdir(path.join(options["runtime-dir"], "output"))).length, 0, "speech 成功后输出请求和空实例目录必须清理");
  task = await createTTSUnload();
  await waitTask(task.id);
  assertRuntime(await getTTSModel(), "stopped");
  assert.equal((await readdir(path.join(options["runtime-dir"], "output"))).length, 0);
  console.log("通过: TTS 卸载和输出清理。");

  task = await createMLXDownload();
  await waitTask(task.id);
  const mlxDownloaded = await getMLXModel();
  assert.equal(mlxDownloaded.status, "downloaded");
  assert.ok(mlxDownloaded.files.every((file) => file.present && file.verified));
  task = await createMLXLoad();
  await waitTask(task.id);
  const mlxLoaded = await getMLXModel();
  assertRuntime(mlxLoaded, "ready");
  assert.equal(mlxLoaded.runtime.worker_version, "fixture-mlx-1.0");
  const mlxInstance = mlxLoaded.runtime.model_instance_id;
  const firstMLXSpeech = await speech(goURL, { model: "tiny-tts-fixture-mlx", sampleRate: 48000 });
  assert.equal(firstMLXSpeech.response.headers.get("x-omniruntime-instance-id"), mlxInstance);
  assert.equal(firstMLXSpeech.response.headers.get("x-omniruntime-implementation"), "fixture-only");
  const secondMLXSpeech = await speech(goURL, { model: "tiny-tts-fixture-mlx", sampleRate: 48000 });
  assert.equal(secondMLXSpeech.response.headers.get("x-omniruntime-instance-id"), mlxInstance);
  assert.deepEqual(firstMLXSpeech.audio, secondMLXSpeech.audio);
  task = await createMLXUnload();
  await waitTask(task.id);
  assertRuntime(await getMLXModel(), "stopped");
  assert.equal((await readdir(path.join(options["runtime-dir"], "output"))).length, 0);
  console.log("通过: MLX Python fixture 下载、加载、两次同实例 48 kHz WAV、卸载和清理。");

  task = await createLLMDownload();
  await waitTask(task.id);
  const llmDownloaded = await getLLMModel();
  assert.equal(llmDownloaded.status, "downloaded");
  assert.equal(llmDownloaded.files.length, 1);
  assert.equal(llmDownloaded.files[0].verified, true);
  task = await createLLMLoad();
  await waitTask(task.id);
  const llmLoaded = await getLLMModel();
  assertRuntime(llmLoaded, "ready");
  assert.match(llmLoaded.runtime.worker_version, /fixture-only/);
  const llmInstance = llmLoaded.runtime.model_instance_id;
  const firstChat = await chatCompletion(goURL);
  assertPublicChatChunks(firstChat.chunks, llmInstance, firstChat.response);
  const secondChat = await chatCompletion(goURL);
  assertPublicChatChunks(secondChat.chunks, llmInstance, secondChat.response);
  console.log("通过: tiny GGUF 下载、独立 fixture llama-server 加载、两次同实例公开 SSE 和首空 content 帧。");

  await verifyAudioStreamCredit(goURL, llmInstance);
  await verifyAudioStreamCancelAndRecovery(goURL, llmInstance);
  console.log("通过: omniruntime.v1 WebSocket、Credit 背压恢复、取消收敛和同实例槽复用。");

  for (const test of [
    { name: "缺省 stream", raw: `{"model":"tiny-llm-fixture-gguf","messages":[{"role":"user","content":"hello"}]}`, status: 422, code: "capability_unsupported" },
    { name: "false stream", raw: `{"model":"tiny-llm-fixture-gguf","messages":[{"role":"user","content":"hello"}],"stream":false}`, status: 422, code: "capability_unsupported" },
    { name: "重复键", raw: `{"model":"tiny-llm-fixture-gguf","model":"tiny-llm-fixture-gguf","messages":[{"role":"user","content":"hello"}],"stream":true}`, status: 400, code: "invalid_request" },
    { name: "未知字段", raw: `{"model":"tiny-llm-fixture-gguf","messages":[{"role":"user","content":"hello"}],"stream":true,"unknown":1}`, status: 400, code: "invalid_request" },
    { name: "工具未实现", raw: `{"model":"tiny-llm-fixture-gguf","messages":[{"role":"user","content":"hello"}],"stream":true,"tools":[]}`, status: 422, code: "capability_unsupported" },
    { name: "null 参数", raw: `{"model":"tiny-llm-fixture-gguf","messages":[{"role":"user","content":"hello"}],"stream":true,"temperature":null}`, status: 400, code: "invalid_request" },
  ]) {
    const response = await fetch(`${goURL}/v1/chat/completions`, {
      method: "POST", headers: { "Content-Type": "application/json" }, body: test.raw,
    });
    const payload = await response.json();
    assert.equal(response.status, test.status, `${test.name}: ${JSON.stringify(payload)}`);
    assert.equal(payload.error.code, test.code, test.name);
  }
  console.log("通过: chat 严格 JSON、stream:true 和未实现字段错误。");

  const cancelledChat = await new ChatStreamClient(goURL).open();
  const firstCancelledChunk = JSON.parse(await cancelledChat.next());
  assert.deepEqual(firstCancelledChunk.choices[0].delta, { role: "assistant", content: "" });
  await cancelledChat.close();
  let blockedStatus = 0;
  try {
    await new ChatStreamClient(goURL).open();
  } catch (error) {
    blockedStatus = error.status;
  }
  assert.equal(blockedStatus, 429, "fixture handler 退出前不得释放 LLM 执行槽");
  let reusedChat;
  for (let attempt = 0; attempt < 100; attempt += 1) {
    try {
      reusedChat = await new ChatStreamClient(goURL).open();
      break;
    } catch (error) {
      assert.equal(error.status, 429);
      await delay(20);
    }
  }
  assert.ok(reusedChat, "取消后的同实例请求未恢复");
  const reusedChunks = await reusedChat.collect();
  await reusedChat.close();
  assertPublicChatChunks(reusedChunks, llmInstance, reusedChat.response);
  console.log("通过: 首增量后断连、/slots 收敛前 queue_full 和同实例槽复用。");

  task = await createLLMUnload();
  await waitTask(task.id);
  assertRuntime(await getLLMModel(), "stopped");
  task = await jsonRequest(goURL, "/api/models/tiny-llm-fixture-gguf", { method: "DELETE", expected: 202 }).then((result) => result.payload);
  await waitTask(task.id);
  assert.equal((await getLLMModel()).status, "not_downloaded");
  console.log("通过: GGUF LLM 卸载、进程回收和删除。");

  await startWeb();
  for (const [route, text] of [["/", "我的模型"], ["/", "添加模型"], ["/", "调用 API"], ["/tasks", "任务"], ["/playground", "Playground"], ["/playground", "语音合成"]]) {
    const response = await fetch(`${webURL}${route}`);
    assert.equal(response.status, 200);
    assert.match(await response.text(), new RegExp(text));
  }
  const customManifest = structuredClone(initialModels.find((model) => model.manifest.id === "tiny-fixture-onnx").manifest);
  customManifest.id = "custom-fixture-onnx";
  customManifest.name = "Custom fixture";
  const customCreated = await jsonRequest(webURL, "/api/models", { method: "POST", body: customManifest, expected: 201 });
  assert.equal(customCreated.payload.manifest.id, customManifest.id);
  await jsonRequest(webURL, "/api/models", { method: "POST", body: customManifest, expected: 409 });
  customManifest.name = "Custom fixture updated";
  customManifest.defaults = { provider: "cpu", custom_setting: 7 };
  const customUpdated = await jsonRequest(webURL, `/api/models/${customManifest.id}`, { method: "PUT", body: customManifest });
  assert.equal(customUpdated.payload.manifest.name, customManifest.name);
  const persistedCustom = JSON.parse(await readFile(path.join(options["manifest-dir"], `${customManifest.id}.json`), "utf8"));
  assert.equal(persistedCustom.name, customManifest.name);
  assert.equal(persistedCustom.defaults.custom_setting, 7);
  console.log("通过: standalone 同源创建/更新模型配置、重复 ID 拒绝和 manifest 原子落盘。");
  const imported = await jsonRequest(webURL, "/api/models/import", {
    method: "POST", body: { url: `${upstreamURL}/fixture/imported` }, expected: 201,
  });
  assert.equal(imported.payload.manifest.id, "imported-q4_k_m-gguf");
  assert.equal(imported.payload.manifest.files[0], "imported-Q4_K_M.gguf");
  assert.equal(imported.payload.manifest.source.revision, "0123456789abcdef0123456789abcdef01234567");
  const persistedImport = JSON.parse(await readFile(path.join(options["manifest-dir"], "imported-q4_k_m-gguf.json"), "utf8"));
  assert.equal(persistedImport.file_integrity["imported-Q4_K_M.gguf"].sha256.length, 64);
  const importedONNX = await jsonRequest(webURL, "/api/models/import", {
    method: "POST", body: { url: `${upstreamURL}/fixture/sense-voice-onnx` }, expected: 201,
  });
  assert.equal(importedONNX.payload.manifest.id, "sense-voice-onnx");
  assert.equal(importedONNX.payload.manifest.runtime, "onnx");
  assert.equal(importedONNX.payload.manifest.capability, "asr");
  assert.deepEqual(importedONNX.payload.manifest.files, ["model.int8.onnx", "tokens.txt"]);
  assert.equal(
    importedONNX.payload.manifest.file_integrity["tokens.txt"].sha256,
    createHash("sha256").update("tiny sense voice tokens\n").digest("hex"),
  );
  const importedMLX = await jsonRequest(webURL, "/api/models/import", {
    method: "POST", body: { url: `${upstreamURL}/fixture/imported-voxcpm2-8bit` }, expected: 201,
  });
  assert.equal(importedMLX.payload.manifest.id, "imported-voxcpm2-8bit-mlx");
  assert.equal(importedMLX.payload.manifest.runtime, "mlx");
  assert.equal(importedMLX.payload.manifest.capability, "tts");
  assert.equal(importedMLX.payload.manifest.files.length, 5);
  assert.equal(
    importedMLX.payload.manifest.file_integrity["config.json"].sha256,
    createHash("sha256").update('{"model_type":"voxcpm2"}\n').digest("hex"),
  );
  const unsupportedImport = await jsonRequest(webURL, "/api/models/import", {
    method: "POST", body: { url: "https://example.com/org/model" }, expected: 422,
  });
  assert.equal(unsupportedImport.payload.error.code, "capability_unsupported");
  console.log("通过: standalone GGUF/ONNX/MLX 地址识别、量化与布局选择、辅助文件 SHA-256 计算和不支持信息反馈。");
  assert.equal((await getModel(webURL)).status, "not_downloaded");
  const webEvents = await new SSEClient(webURL).open();
  task = await createDownload(webURL);
  assert.equal((await webEvents.untilTerminal(task.id)).status, "succeeded");
  await webEvents.close();
  task = await createLoad(webURL);
  await waitTask(task.id, "succeeded", webURL);
  const webLoaded = await getModel(webURL);
  assertRuntime(webLoaded, "ready");
  const webInfer = await transcribe(webURL, wav);
  assert.ok(webInfer.payload.text.includes("FIXTURE"));
  assert.equal(webInfer.payload.runtime_metrics.model_instance_id, webLoaded.runtime.model_instance_id);
  console.log("通过: standalone Playground、同源 /v1 multipart 和 fixture 转写。");
  task = await createUnload(webURL);
  await waitTask(task.id, "succeeded", webURL);
  const unknownPath = path.join(options["model-dir"], "tiny-fixture-onnx", "unknown.bin");
  await mkdir(path.dirname(unknownPath), { recursive: true });
  await writeFile(unknownPath, "preserve unknown content");
  task = await createDelete(webURL);
  await waitTask(task.id, "succeeded", webURL);
  assert.equal(await readFile(unknownPath, "utf8"), "preserve unknown content");
  assert.equal(await exists(path.join(options["model-dir"], ".partial", "tiny-fixture-onnx")), false);
  for (const declared of ["alpha.bin", "nested/beta.txt"]) {
    assert.equal(await exists(path.join(options["model-dir"], "tiny-fixture-onnx", declared)), false);
  }
  assert.equal((await getModel(webURL)).status, "not_downloaded");
  console.log("通过: standalone 模型页/任务页、同源 REST、SSE 和保留未知文件的删除。");

  task = await createTTSLoad(webURL);
  await waitTask(task.id, "succeeded", webURL);
  const webTTSLoaded = await getTTSModel(webURL);
  assertRuntime(webTTSLoaded, "ready");
  const webSpeech = await speech(webURL);
  assert.equal(webSpeech.response.headers.get("x-omniruntime-instance-id"), webTTSLoaded.runtime.model_instance_id);
  assert.equal(webSpeech.response.headers.get("x-omniruntime-implementation"), "fixture-only");
  task = await createTTSUnload(webURL);
  await waitTask(task.id, "succeeded", webURL);
  assert.equal((await readdir(path.join(options["runtime-dir"], "output"))).length, 0);
  task = await jsonRequest(webURL, "/api/models/tiny-tts-fixture-onnx", { method: "DELETE", expected: 202 }).then((result) => result.payload);
  await waitTask(task.id, "succeeded", webURL);
  assert.equal((await getTTSModel(webURL)).status, "not_downloaded");
  console.log("通过: standalone 独立 TTS Playground、同源 JSON/WAV、卸载和删除。");

  task = await createMLXLoad(webURL);
  await waitTask(task.id, "succeeded", webURL);
  const webMLXLoaded = await getMLXModel(webURL);
  assertRuntime(webMLXLoaded, "ready");
  const webMLXSpeech = await speech(webURL, { model: "tiny-tts-fixture-mlx", sampleRate: 48000 });
  assert.equal(webMLXSpeech.response.headers.get("x-omniruntime-instance-id"), webMLXLoaded.runtime.model_instance_id);
  assert.equal(webMLXSpeech.response.headers.get("x-omniruntime-implementation"), "fixture-only");
  task = await createMLXUnload(webURL);
  await waitTask(task.id, "succeeded", webURL);
  task = await jsonRequest(webURL, "/api/models/tiny-tts-fixture-mlx", { method: "DELETE", expected: 202 }).then((result) => result.payload);
  await waitTask(task.id, "succeeded", webURL);
  assert.equal((await getMLXModel(webURL)).status, "not_downloaded");
  console.log("通过: standalone 同源 MLX Python 加载、48 kHz WAV、卸载和删除。");

  task = await createLLMDownload(webURL);
  await waitTask(task.id, "succeeded", webURL);
  task = await createLLMLoad(webURL);
  await waitTask(task.id, "succeeded", webURL);
  const webLLMLoaded = await getLLMModel(webURL);
  assertRuntime(webLLMLoaded, "ready");
  const webChat = await chatCompletion(webURL);
  assertPublicChatChunks(webChat.chunks, webLLMLoaded.runtime.model_instance_id, webChat.response);
  task = await createLLMUnload(webURL);
  await waitTask(task.id, "succeeded", webURL);
  task = await jsonRequest(webURL, "/api/models/tiny-llm-fixture-gguf", { method: "DELETE", expected: 202 }).then((result) => result.payload);
  await waitTask(task.id, "succeeded", webURL);
  assert.equal((await getLLMModel(webURL)).status, "not_downloaded");
  console.log("通过: standalone 模型页、同源 GGUF 下载/加载、stream:true SSE、卸载和删除。");
}

async function readDirSafe(dir) {
  try {
    const { readdir } = await import("node:fs/promises");
    return await readdir(dir);
  } catch {
    return [];
  }
}

try {
  await main();
  console.log("阶段 2/3/4/5/6/7 真实本地集成验收全部通过。未运行真实 ASR、TTS 或 LLM。");
} finally {
  await stopWeb();
  await stopGo("SIGKILL");
}
