import { isRecord } from "@/lib/api";

export interface SpeechMetrics {
  requestID: string;
  instanceID: string;
  queueMS: number;
  inferenceMS: number;
  totalMS: number;
  outputAudioMS: number;
  implementation: string;
  sha256: string;
}

export interface SpeechResult {
  blob: Blob;
  metrics: SpeechMetrics;
}

function metric(headers: Headers, name: string): number {
  const raw = headers.get(`X-OmniRuntime-${name}`);
  const value = Number(raw);
  if (raw === null || !Number.isInteger(value) || value < 0) {
    throw new Error(`服务返回了无效的 ${name} 指标。`);
  }
  return value;
}

export async function synthesizeSpeech(model: string, input: string, voice: string, speed: number, signal?: AbortSignal): Promise<SpeechResult> {
  const response = await fetch("/v1/audio/speech", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ model, input, voice, response_format: "wav", speed }),
    cache: "no-store",
    signal,
  });
  if (!response.ok) {
    const payload: unknown = await response.json().catch(() => null);
    const message =
      isRecord(payload) && isRecord(payload.error) && typeof payload.error.message === "string"
        ? payload.error.message
        : `合成失败，HTTP ${response.status}。`;
    throw new Error(message);
  }
  if (response.headers.get("Content-Type") !== "audio/wav") {
    throw new Error("服务没有返回 audio/wav。");
  }
  const requestID = response.headers.get("X-OmniRuntime-Request-Id");
  const instanceID = response.headers.get("X-OmniRuntime-Instance-Id");
  const implementation = response.headers.get("X-OmniRuntime-Implementation");
  const sha256 = response.headers.get("X-OmniRuntime-Sha256");
  if (!requestID || !instanceID || !implementation || !sha256) {
    throw new Error("服务返回的 speech 指标头不完整。");
  }
  const blob = await response.blob();
  if (blob.size !== Number(response.headers.get("Content-Length"))) {
    throw new Error("WAV 响应长度不完整。");
  }
  return {
    blob,
    metrics: {
      requestID,
      instanceID,
      implementation,
      sha256,
      queueMS: metric(response.headers, "Queue-Ms"),
      inferenceMS: metric(response.headers, "Inference-Ms"),
      totalMS: metric(response.headers, "Total-Ms"),
      outputAudioMS: metric(response.headers, "Output-Audio-Ms"),
    },
  };
}
