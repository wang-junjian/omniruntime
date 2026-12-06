import { createHash } from "node:crypto";
import { mkdir, writeFile } from "node:fs/promises";
import http from "node:http";
import path from "node:path";

const revision = "0123456789abcdef0123456789abcdef01234567";
const files = new Map([
  ["alpha.bin", Buffer.alloc(64 * 1024).map((_, index) => index % 251)],
  ["nested/beta.txt", Buffer.from("OmniRuntime small local upstream fixture\n", "utf8")],
  ["tiny.gguf", Buffer.from("OmniRuntime tiny local GGUF transport fixture\n", "utf8")],
  ["model.int8.onnx", Buffer.from("OmniRuntime tiny local ONNX metadata fixture\n", "utf8")],
  ["tokens.txt", Buffer.from("tiny sense voice tokens\n", "utf8")],
  ["model.safetensors", Buffer.from("OmniRuntime tiny local MLX metadata fixture\n", "utf8")],
  ["config.json", Buffer.from('{"model_type":"voxcpm2"}\n', "utf8")],
  ["special_tokens_map.json", Buffer.from("{}\n", "utf8")],
  ["tokenizer.json", Buffer.from('{"version":"1.0"}\n', "utf8")],
  ["tokenizer_config.json", Buffer.from("{}\n", "utf8")],
]);

const args = process.argv.slice(2);
if (args[0] === "--write-manifest") {
  const directory = args[1];
  if (!directory) {
    throw new Error("--write-manifest 需要目录参数");
  }
  await mkdir(directory, { recursive: true });
  const manifest = {
    id: "tiny-fixture-onnx",
    name: "Tiny Local HTTP Fixture",
    capability: "asr",
    runtime: "onnx",
    implementation: "fixture-only",
    layout: "generic",
    source: {
      huggingface: "fixture/tiny-model",
      modelscope: "fixture/tiny-model",
      revision,
    },
    files: ["alpha.bin", "nested/beta.txt"],
    file_integrity: Object.fromEntries(
      ["alpha.bin", "nested/beta.txt"].map((name) => [
        name,
        { size_bytes: files.get(name).length, sha256: createHash("sha256").update(files.get(name)).digest("hex") },
      ]),
    ),
    capabilities: { streaming: false, languages: ["zh"], voice_clone: false },
    defaults: {},
    runtime_options_schema: {},
    resources: { disk_mb: 1 },
    license: "Fixture content generated locally for transport verification",
  };
  await writeFile(path.join(directory, "tiny-fixture-onnx.json"), `${JSON.stringify(manifest, null, 2)}\n`, { mode: 0o600 });
  const ttsManifest = {
    ...manifest,
    id: "tiny-tts-fixture-onnx",
    name: "Tiny Local TTS Fixture",
    capability: "tts",
    capabilities: {
      streaming: false,
      languages: ["zh", "en"],
      voice_clone: false,
      voices: [{ id: "default", speaker_id: 0 }],
    },
  };
  await writeFile(path.join(directory, "tiny-tts-fixture-onnx.json"), `${JSON.stringify(ttsManifest, null, 2)}\n`, { mode: 0o600 });
  const llmContent = files.get("tiny.gguf");
  const llmManifest = {
    ...manifest,
    id: "tiny-llm-fixture-gguf",
    name: "Tiny Local GGUF LLM Fixture",
    capability: "llm",
    runtime: "gguf",
    layout: "gguf-single-file",
    files: ["tiny.gguf"],
    file_integrity: {
      "tiny.gguf": { size_bytes: llmContent.length, sha256: createHash("sha256").update(llmContent).digest("hex") },
    },
    capabilities: { streaming: true, languages: ["zh", "en"], voice_clone: false },
    defaults: { num_threads: 1, context_size: 128, provider: "cpu" },
  };
  await writeFile(path.join(directory, "tiny-llm-fixture-gguf.json"), `${JSON.stringify(llmManifest, null, 2)}\n`, { mode: 0o600 });
  const mlxManifest = {
    ...ttsManifest,
    id: "tiny-tts-fixture-mlx",
    name: "Tiny Local MLX TTS Fixture",
    runtime: "mlx",
    layout: "mlx-voxcpm2",
    defaults: { num_threads: 1, provider: "metal" },
  };
  await writeFile(path.join(directory, "tiny-tts-fixture-mlx.json"), `${JSON.stringify(mlxManifest, null, 2)}\n`, { mode: 0o600 });
  console.log("已写入带真实大小和 SHA-256 的小文件 ASR/TTS/LLM/MLX fixture manifest。");
  process.exit(0);
}

const listen = args[0] === "--listen" ? args[1] : "127.0.0.1:18081";
if (!listen) {
  throw new Error("--listen 需要地址参数");
}
const separator = listen.lastIndexOf(":");
const hostname = listen.slice(0, separator);
const port = Number(listen.slice(separator + 1));
if (!hostname || !Number.isInteger(port) || port < 0 || port > 65535) {
  throw new Error(`无效监听地址: ${listen}`);
}

let chunkDelayMs = 0;
let disconnectNext = true;
let requests = 0;
let rangeRequests = 0;
let disconnects = 0;
const byPath = new Map();
const delay = (milliseconds) => new Promise((resolve) => setTimeout(resolve, milliseconds));

async function readJSON(request) {
  let text = "";
  for await (const chunk of request) {
    text += chunk;
    if (text.length > 16 * 1024) {
      throw new Error("控制请求过大");
    }
  }
  return JSON.parse(text || "{}");
}

function upstreamPath(urlPath) {
  for (const repository of ["tiny-model", "imported", "sense-voice-onnx", "imported-voxcpm2-8bit"]) {
    for (const prefix of [`/fixture/${repository}/resolve/`, `/models/fixture/${repository}/resolve/`]) {
      if (urlPath.startsWith(`${prefix}${revision}/`)) {
        return urlPath.slice(`${prefix}${revision}/`.length);
      }
    }
  }
  return null;
}

const server = http.createServer(async (request, response) => {
  const urlPath = request.url?.split("?", 1)[0] ?? "/";
  if (urlPath === "/_fixture/state" && request.method === "GET") {
    response.setHeader("Content-Type", "application/json");
    response.end(JSON.stringify({ requests, rangeRequests, disconnects, chunkDelayMs, byPath: Object.fromEntries(byPath) }));
    return;
  }
  if (urlPath === "/_fixture/control" && request.method === "POST") {
    try {
      const control = await readJSON(request);
      if (control.chunkDelayMs !== undefined) {
        if (!Number.isInteger(control.chunkDelayMs) || control.chunkDelayMs < 0 || control.chunkDelayMs > 5000) {
          throw new Error("chunkDelayMs 必须是 0 到 5000 的整数");
        }
        chunkDelayMs = control.chunkDelayMs;
      }
      if (typeof control.disconnectNext === "boolean") {
        disconnectNext = control.disconnectNext;
      }
      response.setHeader("Content-Type", "application/json");
      response.end(JSON.stringify({ chunkDelayMs, disconnectNext }));
    } catch (error) {
      response.statusCode = 400;
      response.end(JSON.stringify({ error: error instanceof Error ? error.message : "控制请求无效" }));
    }
    return;
  }

  if (urlPath === "/api/models/fixture/imported" && request.method === "GET") {
    const content = files.get("tiny.gguf");
    response.setHeader("Content-Type", "application/json");
    response.end(JSON.stringify({
      id: "fixture/imported",
      sha: revision,
      cardData: { license: "mit" },
      siblings: [{
        rfilename: "imported-Q4_K_M.gguf",
        size: content.length,
        lfs: { size: content.length, sha256: createHash("sha256").update(content).digest("hex") },
      }],
    }));
    return;
  }

  if (urlPath === "/api/models/fixture/sense-voice-onnx" && request.method === "GET") {
    const weight = files.get("model.int8.onnx");
    const tokens = files.get("tokens.txt");
    response.setHeader("Content-Type", "application/json");
    response.end(JSON.stringify({
      id: "fixture/sense-voice-onnx", sha: revision, cardData: { license: "mit" },
      siblings: [
        { rfilename: "model.int8.onnx", size: weight.length, lfs: { size: weight.length, sha256: createHash("sha256").update(weight).digest("hex") } },
        { rfilename: "tokens.txt", size: tokens.length },
      ],
    }));
    return;
  }

  if (urlPath === "/api/models/fixture/imported-voxcpm2-8bit" && request.method === "GET") {
    const weight = files.get("model.safetensors");
    const siblings = [
      { rfilename: "model.safetensors", size: weight.length, lfs: { size: weight.length, sha256: createHash("sha256").update(weight).digest("hex") } },
    ];
    for (const name of ["config.json", "special_tokens_map.json", "tokenizer.json", "tokenizer_config.json"]) {
      siblings.push({ rfilename: name, size: files.get(name).length });
    }
    response.setHeader("Content-Type", "application/json");
    response.end(JSON.stringify({
      id: "fixture/imported-voxcpm2-8bit", sha: revision, pipeline_tag: "text-to-speech",
      tags: ["mlx", "voxcpm2"], cardData: { license: "apache-2.0" }, siblings,
    }));
    return;
  }

  const declaredPath = upstreamPath(urlPath);
  const content = declaredPath === null ? undefined : files.get(declaredPath);
  if (!content || request.method !== "GET") {
    response.statusCode = 404;
    response.end("fixture not found");
    return;
  }
  requests += 1;
  byPath.set(urlPath, (byPath.get(urlPath) ?? 0) + 1);
  const range = /^bytes=(\d+)-$/.exec(request.headers.range ?? "");
  let offset = 0;
  if (range) {
    rangeRequests += 1;
    offset = Number(range[1]);
    if (offset >= content.length) {
      response.statusCode = 416;
      response.setHeader("Content-Range", `bytes */${content.length}`);
      response.end();
      return;
    }
    response.statusCode = 206;
    response.setHeader("Content-Range", `bytes ${offset}-${content.length - 1}/${content.length}`);
  }

  if (disconnectNext && declaredPath === "alpha.bin" && !range && urlPath.startsWith("/fixture/")) {
    disconnectNext = false;
    disconnects += 1;
    response.setHeader("Content-Length", String(content.length));
    response.write(content.subarray(0, 1024));
    setTimeout(() => response.socket?.destroy(), 10);
    return;
  }

  response.setHeader("Content-Length", String(content.length - offset));
  for (let start = offset; start < content.length; start += 1024) {
    if (request.aborted || response.destroyed || response.socket?.destroyed) {
      return;
    }
    response.write(content.subarray(start, Math.min(start + 1024, content.length)));
    if (chunkDelayMs > 0) {
      await delay(chunkDelayMs);
    }
  }
  response.end();
});

server.listen(port, hostname, () => {
  console.log(`FIXTURE_READY=http://${hostname}:${server.address().port}`);
});

function shutdown() {
  server.close(() => process.exit(0));
  setTimeout(() => process.exit(1), 3000).unref();
}
process.on("SIGINT", shutdown);
process.on("SIGTERM", shutdown);
