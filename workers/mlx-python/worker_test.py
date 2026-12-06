import hashlib
import importlib.util
import json
import os
from pathlib import Path
import tempfile
import unittest
import uuid
import wave

MODULE_PATH = Path(__file__).with_name("worker.py")
SPEC = importlib.util.spec_from_file_location("omniruntime_mlx_worker", MODULE_PATH)
worker = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(worker)


class WorkerTest(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory()
        self.root = Path(self.temporary.name)
        self.model_root = self.root / "models"
        self.model_dir = self.model_root / "fixture-mlx"
        self.model_dir.mkdir(parents=True)
        content = b"tiny local MLX fixture\n"
        (self.model_dir / "config.json").write_bytes(content)
        self.manifest = {
            "id": "fixture-mlx",
            "runtime": "mlx",
            "implementation": "fixture-only",
            "layout": "mlx-voxcpm2",
            "capability": "tts",
            "capabilities": {"streaming": False},
            "files": ["config.json"],
            "file_integrity": {
                "config.json": {
                    "size_bytes": len(content),
                    "sha256": hashlib.sha256(content).hexdigest(),
                }
            },
        }
        self.instance_id = str(uuid.uuid4())
        self.engine = worker.MLXEngine(self.model_root, self.root / "runtime", True)

    def tearDown(self):
        self.temporary.cleanup()

    def load_request(self):
        return {
            "model_instance_id": self.instance_id,
            "manifest": self.manifest,
            "model": {
                "root": "model",
                "path": "fixture-mlx",
                "mime_type": "application/x-directory",
                "size_bytes": (self.model_dir / "config.json").stat().st_size,
            },
            "resources": {"provider": "metal", "max_concurrency": 1, "queue_capacity": 0},
            "runtime_options": {"language_hint": ""},
        }

    def infer_request(self):
        request_id = str(uuid.uuid4())
        return {
            "request_id": request_id,
            "model_instance_id": self.instance_id,
            "capability": "tts",
            "input": {"text": "你好，MLX。"},
            "standard_options": {"response_format": "wav", "voice": "default", "speed": 1},
            "runtime_options": {},
        }

    def test_strict_json_rejects_duplicate_keys_and_trailing_values(self):
        with self.assertRaises(worker.WorkerError) as duplicate:
            worker.decode_json(b'{"request_id":"a","request_id":"b"}')
        self.assertEqual(duplicate.exception.code, "invalid_request")
        with self.assertRaises(worker.WorkerError):
            worker.decode_json(b"{} {}")

    def test_load_and_infer_publish_verified_48khz_wav(self):
        loaded = self.engine.load(self.load_request())
        self.assertEqual(loaded["sample_rate"], 48000)
        self.assertEqual(loaded["capabilities"], ["tts"])
        request = self.infer_request()
        result = self.engine.infer(request)
        artifact = result["output"]["artifacts"][0]
        output = self.engine.output_root / artifact["path"]
        self.assertEqual(artifact["sha256"], hashlib.sha256(output.read_bytes()).hexdigest())
        self.assertEqual(result["output"]["usage"]["output_audio_ms"], 200)
        with wave.open(str(output), "rb") as wav:
            self.assertEqual((wav.getframerate(), wav.getnchannels(), wav.getsampwidth()), (48000, 1, 2))
            pcm = wav.readframes(wav.getnframes())
        self.assertTrue(any(pcm))
        self.assertEqual(result["metrics"]["queue_ms"], 0)
        self.assertGreaterEqual(result["metrics"]["inference_ms"], 0)

    def test_model_checksum_mismatch_is_rejected(self):
        (self.model_dir / "config.json").write_bytes(b"changed")
        with self.assertRaises(worker.WorkerError) as caught:
            self.engine.load(self.load_request())
        self.assertEqual(caught.exception.code, "artifact_checksum_mismatch")

    def test_output_abort_removes_temporary_request_directory(self):
        request = self.infer_request()
        self.engine.cancel()
        with self.assertRaises(worker.Cancelled):
            self.engine.infer(request)
        directory = self.engine.output_root / self.instance_id / request["request_id"]
        self.assertFalse(directory.exists())

    def test_output_writer_limit_and_atomic_commit(self):
        request_id = str(uuid.uuid4())
        with worker.OutputWriter(self.engine.output_root, self.instance_id, request_id, 48000) as output:
            output.write(b"\x01\x00" * 4800)
            artifact = output.commit()
        self.assertEqual(artifact["size_bytes"], 9644)
        self.assertFalse(output.temporary.exists())
        self.assertTrue(output.target.is_file())
        with self.assertRaises(worker.WorkerError) as caught:
            with worker.OutputWriter(self.engine.output_root, self.instance_id, str(uuid.uuid4()), 48000) as limited:
                limited.sample_count = worker.MAX_WAV_BYTES // 2
                limited.write(b"\x00\x00")
        self.assertEqual(caught.exception.code, "artifact_too_large")

    def test_envelope_requires_matching_uuid_and_protocol(self):
        request_id = str(uuid.uuid4())
        envelope = {
            "protocol_version": "1.0",
            "request_id": request_id,
            "model_instance_id": self.instance_id,
            "idempotency_key": request_id,
        }
        worker.require_envelope(envelope, self.instance_id)
        envelope["protocol_version"] = "2.0"
        with self.assertRaises(worker.WorkerError) as caught:
            worker.require_envelope(envelope, self.instance_id)
        self.assertEqual(caught.exception.code, "unsupported_protocol_version")
        envelope["protocol_version"] = "1.0"
        envelope["unknown"] = True
        worker.require_envelope(envelope, self.instance_id)
        with self.assertRaises(worker.WorkerError):
            worker.require_keys(envelope, set(envelope) - {"unknown"})


if __name__ == "__main__":
    unittest.main()
