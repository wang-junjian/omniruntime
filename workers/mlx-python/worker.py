#!/usr/bin/env python3
from __future__ import annotations

import argparse
import hashlib
import json
import math
import os
import re
import signal
import socket
import sys
import threading
import time
import traceback
import wave
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path, PurePosixPath

PROTOCOL_VERSION = "1.0"
MAX_JSON_BYTES = 4 * 1024 * 1024
MAX_WAV_BYTES = 25 * 1024 * 1024
SAMPLE_RATE = 48000
WORKER_VERSION = "mlx-audio-0.6.4"
UUID_PATTERN = re.compile(r"^[0-9a-f]{8}-[0-9a-f]{4}-[1-5][0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$")


class WorkerError(Exception):
    def __init__(self, code: str, message: str, status: int = 422):
        super().__init__(message)
        self.code = code
        self.message = message
        self.status = status


class Cancelled(Exception):
    pass


def require(condition: bool, code: str, message: str, status: int = 400) -> None:
    if not condition:
        raise WorkerError(code, message, status)


def valid_uuid(value: object) -> bool:
    return isinstance(value, str) and UUID_PATTERN.fullmatch(value) is not None


def strict_object(pairs):
    result = {}
    for key, value in pairs:
        if key in result:
            raise ValueError(f"duplicate key: {key}")
        result[key] = value
    return result


def decode_json(data: bytes):
    try:
        text = data.decode("utf-8")
        value = json.loads(text, object_pairs_hook=strict_object)
    except (UnicodeDecodeError, ValueError) as exc:
        raise WorkerError("invalid_request", "请求 JSON 无效或包含重复键") from exc
    require(isinstance(value, dict), "invalid_request", "请求必须是 JSON 对象")
    return value


def require_keys(value: dict, allowed: set[str], required: set[str] = set()) -> None:
    require(set(value) <= allowed, "invalid_request", "请求包含未知字段")
    require(required <= set(value), "invalid_request", "请求缺少必填字段")


def require_envelope(request: dict, instance_id: str) -> None:
    required = {"protocol_version", "request_id", "model_instance_id", "idempotency_key"}
    require(required <= set(request), "invalid_request", "请求缺少通用 envelope 字段")
    require(request["protocol_version"] == PROTOCOL_VERSION, "unsupported_protocol_version", "协议版本不匹配")
    require(valid_uuid(request["request_id"]), "invalid_request", "request_id 必须是 UUID")
    require(request["idempotency_key"] == request["request_id"], "invalid_request", "幂等键必须与 request_id 一致")
    require(request["model_instance_id"] == instance_id, "invalid_request", "实例 ID 不匹配")


def runtime_options_empty(value: object) -> bool:
    return value is None or isinstance(value, dict) and not value


def file_sha256(path: Path) -> str:
    digest = hashlib.sha256()
    with path.open("rb") as handle:
        while chunk := handle.read(1024 * 1024):
            digest.update(chunk)
    return digest.hexdigest()


def safe_model_file(root: Path, model_id: str, name: str) -> Path:
    pure = PurePosixPath(name)
    require(
        name and not pure.is_absolute() and str(pure) == name and "." not in pure.parts and ".." not in pure.parts and "\\" not in name,
        "unauthorized_path",
        "模型文件路径无效",
    )
    model_dir = root / model_id
    require(model_dir.is_dir() and not model_dir.is_symlink(), "artifact_missing", "模型目录不存在或不是普通目录", 422)
    candidate = model_dir.joinpath(*pure.parts)
    require(candidate.is_file() and not candidate.is_symlink(), "artifact_missing", "模型文件不存在或不是普通文件", 422)
    resolved_root = root.resolve()
    resolved = candidate.resolve()
    require(resolved.is_relative_to(resolved_root / model_id), "unauthorized_path", "模型文件越过授权目录")
    return candidate


def verify_model(root: Path, manifest: dict, artifact: dict) -> tuple[Path, list[str]]:
    require_keys(artifact, {"root", "path", "mime_type", "size_bytes", "sha256"}, {"root", "path", "mime_type", "size_bytes"})
    require(artifact["root"] == "model" and artifact["path"] == manifest.get("id"), "unauthorized_path", "模型 artifact 路径不匹配")
    require(artifact["mime_type"] == "application/x-directory", "invalid_request", "模型 artifact 类型不匹配")
    files = manifest.get("files")
    integrity = manifest.get("file_integrity")
    require(isinstance(files, list) and files and isinstance(integrity, dict), "invalid_request", "manifest 文件声明无效")
    expected_size = 0
    for name in files:
        require(isinstance(name, str), "invalid_request", "模型文件名无效")
        facts = integrity.get(name)
        require(isinstance(facts, dict) and set(facts) == {"size_bytes", "sha256"}, "invalid_request", "模型完整性声明无效")
        size = facts["size_bytes"]
        require(type(size) is int and size > 0, "invalid_request", "模型文件大小声明无效")
        expected_size += size
        path = safe_model_file(root, manifest["id"], name)
        actual_size = path.stat().st_size
        require(actual_size == size, "artifact_checksum_mismatch", f"模型文件大小不匹配: {name}", 422)
        require(file_sha256(path) == facts["sha256"], "artifact_checksum_mismatch", f"模型文件 SHA-256 不匹配: {name}", 422)
    require(artifact["size_bytes"] == expected_size, "invalid_request", "模型 artifact 总大小不匹配")
    return root / manifest["id"], files


class OutputWriter:
    def __init__(self, output_root: Path, instance_id: str, request_id: str, sample_rate: int):
        self.directory = output_root / instance_id / request_id
        self.target = self.directory / "output.wav"
        self.temporary = self.directory / "output.wav.tmp"
        self.sample_rate = sample_rate
        self.sample_count = 0
        self.directory.mkdir(mode=0o700, parents=True, exist_ok=False)
        self.handle = None

    def __enter__(self):
        self.handle = wave.open(str(self.temporary), "wb")
        self.handle.setnchannels(1)
        self.handle.setsampwidth(2)
        self.handle.setframerate(self.sample_rate)
        return self

    def __exit__(self, exc_type, _exc, _traceback):
        if exc_type is not None:
            self.abort()
        return False

    def write(self, pcm: bytes) -> None:
        require(len(pcm) % 2 == 0, "inference_failed", "PCM16 字节数无效", 422)
        self.sample_count += len(pcm) // 2
        projected = 44 + self.sample_count * 2
        require(projected <= MAX_WAV_BYTES, "artifact_too_large", "输出 WAV 超过 25 MiB", 413)
        self.handle.writeframesraw(pcm)

    def commit(self) -> dict:
        self.handle.close()
        self.handle = None
        with self.temporary.open("rb") as handle:
            os.fsync(handle.fileno())
        self.temporary.replace(self.target)
        size = self.target.stat().st_size
        return {
            "root": "output",
            "path": f"{self.directory.parent.name}/{self.directory.name}/output.wav",
            "mime_type": "audio/wav",
            "size_bytes": size,
            "sha256": file_sha256(self.target),
        }

    def abort(self) -> None:
        if self.handle is not None:
            self.handle.close()
            self.handle = None
        try:
            self.temporary.unlink()
        except FileNotFoundError:
            pass
        try:
            self.directory.rmdir()
        except OSError:
            pass


class MLXEngine:
    def __init__(self, model_root: Path, runtime_root: Path, fixture: bool):
        self.model_root = model_root.resolve()
        self.output_root = runtime_root.resolve() / "output"
        self.output_root.mkdir(mode=0o700, parents=True, exist_ok=True)
        self.fixture = fixture
        self.model = None
        self.sample_rate = SAMPLE_RATE
        self.cancel_event = threading.Event()
        self.stream_generate = None
        self.load_model_lite = None

    @property
    def implementation(self) -> str:
        return "fixture-only" if self.fixture else "python"

    @property
    def version(self) -> str:
        return "fixture-mlx-1.0" if self.fixture else WORKER_VERSION

    def load(self, request: dict) -> dict:
        manifest = request["manifest"]
        require(manifest.get("runtime") == "mlx", "capability_unsupported", "worker 只支持 MLX", 422)
        require(manifest.get("implementation") == self.implementation, "capability_unsupported", "worker implementation 不匹配", 422)
        require(manifest.get("layout") == "mlx-voxcpm2", "capability_unsupported", "worker 只支持 mlx-voxcpm2 layout", 422)
        require(manifest.get("capability") == "tts" and manifest.get("capabilities", {}).get("streaming") is False, "capability_unsupported", "worker 只支持非流式 TTS", 422)
        require(request["resources"].get("max_concurrency") == 1 and request["resources"].get("queue_capacity") == 0, "invalid_request", "worker 并发配置必须为 1/0")
        require(request["resources"].get("provider") == "metal", "capability_unsupported", "MLX 只支持 Metal provider", 422)
        require(runtime_options_empty(request.get("runtime_options")) or request.get("runtime_options") == {"language_hint": ""}, "capability_unsupported", "MLX TTS 不支持加载扩展参数", 422)
        model_dir, _ = verify_model(self.model_root, manifest, request["model"])
        delay = fixture_duration("OMNIRUNTIME_FIXTURE_MLX_LOAD_DELAY_MS") if self.fixture else 0
        if delay:
            time.sleep(delay)
        if self.fixture and os.environ.get("OMNIRUNTIME_FIXTURE_MLX_LOAD_ERROR") == "1":
            raise WorkerError("inference_failed", "fixture MLX 加载按测试配置失败", 422)
        if not self.fixture:
            import mlx.core as mx
            from voxcpm2 import load_model_lite, stream_generate

            mx.set_cache_limit(2 * 1024**3)
            self.load_model_lite = load_model_lite
            self.stream_generate = stream_generate
            self.model, info = self.load_model_lite(model_dir)
            self.sample_rate = info["sample_rate"]
            require(self.sample_rate == SAMPLE_RATE, "inference_failed", "VoxCPM2 采样率不是 48000 Hz", 422)
        return {
            "model_instance_id": request["model_instance_id"],
            "capabilities": ["tts"],
            "worker_version": self.version,
            "max_concurrency": 1,
            "queue_capacity": 0,
            "runtime_options": {"language_hint": ""},
            "sample_rate": self.sample_rate,
            "num_speakers": 1,
        }

    def infer(self, request: dict) -> dict:
        started = time.perf_counter()
        require(request.get("capability") == "tts", "capability_unsupported", "请求 capability 必须为 tts", 422)
        require_keys(request.get("input", {}), {"text", "artifacts"}, {"text"})
        require(not request["input"].get("artifacts"), "capability_unsupported", "当前不支持参考音频或音色克隆", 422)
        text = request["input"].get("text")
        require(isinstance(text, str) and text.strip() and "\x00" not in text and len(text) <= 4096, "invalid_request", "TTS 文本无效")
        options = request.get("standard_options")
        require(isinstance(options, dict), "invalid_request", "standard_options 必须是对象")
        require_keys(options, {"response_format", "voice", "speed"}, {"response_format", "voice", "speed"})
        require(options["response_format"] == "wav" and options["voice"] == "default", "capability_unsupported", "只支持 default voice 和 WAV", 422)
        speed = options["speed"]
        require(type(speed) in (int, float) and math.isfinite(speed) and 0.25 <= speed <= 4, "invalid_request", "speed 无效")
        require(speed == 1, "capability_unsupported", "VoxCPM2 当前只支持 speed=1", 422)
        require(runtime_options_empty(request.get("runtime_options")), "capability_unsupported", "MLX TTS 不支持每请求扩展参数", 422)
        if self.fixture and os.environ.get("OMNIRUNTIME_FIXTURE_MLX_CRASH_INFER") == "1":
            os._exit(2)
        with OutputWriter(self.output_root, request["model_instance_id"], request["request_id"], self.sample_rate) as output:
            try:
                if self.fixture:
                    self._fixture_synthesize(text, output)
                else:
                    self._synthesize(text, output)
            except BaseException:
                output.abort()
                raise
            finally:
                if not self.fixture:
                    import mlx.core as mx

                    mx.clear_cache()
            artifact = output.commit()
        return {
            "output": {
                "text": "",
                "artifacts": [artifact],
                "usage": {"input_audio_ms": 0, "output_audio_ms": output.sample_count * 1000 // self.sample_rate},
            },
            "metrics": {"queue_ms": 0, "inference_ms": int((time.perf_counter() - started) * 1000)},
        }

    def _check_cancel(self) -> None:
        if self.cancel_event.is_set():
            raise Cancelled()

    def _synthesize(self, text: str, output: OutputWriter) -> None:
        import numpy as np

        for audio in self.stream_generate(
            self.model,
            text,
            cfg_value=2.0,
            inference_timesteps=10,
            seed=42,
            chunk_patches=16,
            context_frames=16,
            cancel_check=self._check_cancel,
        ):
            pcm = np.clip(np.asarray(audio, dtype=np.float32).reshape(-1), -1.0, 1.0)
            output.write((pcm * 32767.0).astype("<i2").tobytes())
        require(output.sample_count > 0, "inference_failed", "模型没有生成音频", 422)

    def _fixture_synthesize(self, text: str, output: OutputWriter) -> None:
        from array import array

        delay = fixture_duration("OMNIRUNTIME_FIXTURE_MLX_DELAY_MS")
        if delay:
            if os.environ.get("OMNIRUNTIME_FIXTURE_MLX_IGNORE_CANCEL") == "1":
                time.sleep(delay)
            else:
                deadline = time.monotonic() + delay
                while time.monotonic() < deadline:
                    self._check_cancel()
                    time.sleep(min(0.01, deadline - time.monotonic()))
        self._check_cancel()
        digest = hashlib.sha256(text.encode("utf-8")).digest()
        frequency = 330 + digest[0]
        samples = array("h", (
            int(0.2 * math.sin(2 * math.pi * frequency * index / self.sample_rate) * 32767)
            for index in range(self.sample_rate // 5)
        ))
        if sys.byteorder != "little":
            samples.byteswap()
        output.write(samples.tobytes())

    def cancel(self) -> None:
        self.cancel_event.set()

    def close(self) -> None:
        self.cancel()
        if not self.fixture and self.model is not None:
            import mlx.core as mx

            self.model = None
            mx.clear_cache()


def fixture_duration(name: str) -> float:
    try:
        return max(0, int(os.environ.get(name, "0"))) / 1000
    except ValueError:
        return 0


class WorkerState:
    def __init__(self, instance_id: str, engine: MLXEngine):
        self.instance_id = instance_id
        self.engine = engine
        self.lock = threading.Lock()
        self.loaded = False
        self.draining = False
        self.active = {}
        self.server = None

    def shutdown(self) -> None:
        with self.lock:
            self.draining = True
            for event in self.active.values():
                event.set()
            self.engine.cancel()
            server = self.server
        if server is not None:
            threading.Thread(target=server.shutdown, daemon=True).start()


class InheritedHTTPServer(ThreadingHTTPServer):
    daemon_threads = False
    block_on_close = True

    def __init__(self, fd: int, handler, state: WorkerState):
        super().__init__(("127.0.0.1", 0), handler, bind_and_activate=False)
        self.socket.close()
        self.socket = socket.socket(fileno=fd)
        self.server_address = self.socket.getsockname()
        self.state = state


class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"
    server_version = "OmniRuntime-MLX-Worker/1.0"

    @property
    def state(self) -> WorkerState:
        return self.server.state

    def log_message(self, fmt, *args):
        return

    def do_GET(self):
        if self.path == "/v1/health":
            self._health()
        else:
            self._error({}, "invalid_request", "路径不存在", 404)

    def do_POST(self):
        try:
            request = self._request()
            require_envelope(request, self.state.instance_id)
            if self.path == "/v1/load":
                self._load(request)
            elif self.path == "/v1/infer":
                self._infer(request)
            elif self.path == "/v1/cancel":
                self._cancel(request)
            elif self.path == "/v1/unload":
                self._unload(request)
            else:
                self._error(request, "invalid_request", "路径不存在", 404)
        except WorkerError as exc:
            self._error(locals().get("request", {}), exc.code, exc.message, exc.status)
        except Cancelled:
            self._error(locals().get("request", {}), "cancelled", "推理已取消", 409)
        except (BrokenPipeError, ConnectionResetError):
            return
        except Exception:
            traceback.print_exc(file=sys.stderr)
            self._error(locals().get("request", {}), "internal_error", "worker 内部错误", 500)

    def _request(self) -> dict:
        length = self.headers.get("Content-Length")
        require(length is not None and length.isdigit(), "invalid_request", "Content-Length 无效")
        size = int(length)
        require(0 < size <= MAX_JSON_BYTES, "invalid_request", "请求体为空或超过 4 MiB")
        return decode_json(self.rfile.read(size))

    def _health(self):
        with self.state.lock:
            active = len(self.state.active)
            draining = self.state.draining
        health = {
            "protocol_version": PROTOCOL_VERSION,
            "status": "draining" if draining else "ready",
            "capabilities": ["tts"],
            "runtimes": ["mlx"],
            "implementations": [self.state.engine.implementation],
            "worker_version": self.state.engine.version,
            "active_requests": active,
            "queue_depth": 0,
            "max_concurrency": 1,
            "queue_capacity": 0,
            "limits": {
                "max_text_frame_bytes": 1048576,
                "max_binary_frame_bytes": 4194304,
                "max_artifact_bytes": MAX_WAV_BYTES,
                "max_initial_credit_bytes": 16777216,
            },
        }
        self._response({"protocol_version": PROTOCOL_VERSION, "result": health})

    def _load(self, request: dict):
        require_keys(request, {"protocol_version", "request_id", "model_instance_id", "idempotency_key", "manifest", "model", "resources", "runtime_options"}, {"manifest", "model", "resources"})
        with self.state.lock:
            require(not self.state.draining, "worker_not_ready", "worker 正在 draining", 503)
            require(not self.state.loaded, "instance_conflict", "模型已加载", 409)
        result = self.state.engine.load(request)
        with self.state.lock:
            self.state.loaded = True
        self._success(request, result)

    def _infer(self, request: dict):
        require_keys(request, {"protocol_version", "request_id", "model_instance_id", "idempotency_key", "capability", "input", "standard_options", "runtime_options", "deadlines"}, {"capability", "input", "standard_options"})
        event = threading.Event()
        with self.state.lock:
            require(self.state.loaded and not self.state.draining, "model_not_loaded", "模型尚未加载", 409)
            require(not self.state.active, "queue_full", "worker 执行槽已满", 429)
            self.state.active[request["request_id"]] = event
        previous = self.state.engine.cancel_event
        self.state.engine.cancel_event = event
        try:
            result = self.state.engine.infer(request)
            self._success(request, result)
        finally:
            with self.state.lock:
                self.state.active.pop(request["request_id"], None)
            self.state.engine.cancel_event = previous

    def _cancel(self, request: dict):
        require_keys(request, {"protocol_version", "request_id", "model_instance_id", "idempotency_key", "target_request_id"}, {"target_request_id"})
        target = request["target_request_id"]
        require(valid_uuid(target), "invalid_request", "target_request_id 必须是 UUID")
        with self.state.lock:
            event = self.state.active.get(target)
            if event is not None:
                event.set()
        self._success(request, {"state": "cancelled" if event is not None else "not_found"})

    def _unload(self, request: dict):
        require_keys(request, {"protocol_version", "request_id", "model_instance_id", "idempotency_key", "wait_for_requests"}, {"wait_for_requests"})
        require(request["wait_for_requests"] is False, "capability_unsupported", "当前只支持 wait_for_requests=false", 422)
        with self.state.lock:
            require(not self.state.draining, "worker_not_ready", "worker 已在卸载", 503)
            self.state.draining = True
            self.state.loaded = False
            cancelled = sorted(self.state.active)
            for event in self.state.active.values():
                event.set()
        self.state.engine.cancel()
        self._success(request, {"cancelled_request_ids": cancelled})
        self.state.shutdown()

    def _success(self, request: dict, result: dict):
        self._response({
            "protocol_version": PROTOCOL_VERSION,
            "request_id": request["request_id"],
            "model_instance_id": request["model_instance_id"],
            "result": result,
        })

    def _error(self, request: dict, code: str, message: str, status: int):
        self._response({
            "protocol_version": PROTOCOL_VERSION,
            "request_id": request.get("request_id", ""),
            "model_instance_id": request.get("model_instance_id", ""),
            "error": {"code": code, "message": message, "retryable": status >= 500 or status == 429},
        }, status)

    def _response(self, payload: dict, status: int = 200):
        body = json.dumps(payload, ensure_ascii=False, separators=(",", ":")).encode("utf-8")
        self.send_response(status)
        self.send_header("Content-Type", "application/json; charset=utf-8")
        self.send_header("Content-Length", str(len(body)))
        self.send_header("Connection", "close")
        self.end_headers()
        self.wfile.write(body)
        self.close_connection = True


def parse_args() -> argparse.Namespace:
    parser = argparse.ArgumentParser()
    parser.add_argument("--instance-id", required=True)
    parser.add_argument("--model-root", required=True)
    parser.add_argument("--input-root", required=True)
    parser.add_argument("--runtime-root", required=True)
    parser.add_argument("--fixture-only", action="store_true")
    args = parser.parse_args()
    if not valid_uuid(args.instance_id):
        parser.error("instance-id 必须是 UUID")
    return args


def main() -> int:
    args = parse_args()
    state = WorkerState(args.instance_id, MLXEngine(Path(args.model_root), Path(args.runtime_root), args.fixture_only))
    server = InheritedHTTPServer(3, Handler, state)
    state.server = server

    def stop(_signum=None, _frame=None):
        state.shutdown()

    signal.signal(signal.SIGTERM, stop)
    signal.signal(signal.SIGINT, stop)

    def watch_stdin():
        sys.stdin.buffer.read()
        stop()

    threading.Thread(target=watch_stdin, daemon=True).start()
    try:
        server.serve_forever(poll_interval=0.1)
    finally:
        server.server_close()
        state.engine.close()
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
