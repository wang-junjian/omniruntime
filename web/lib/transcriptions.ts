import { isRecord } from "@/lib/api";

export interface TranscriptionMetrics {
  request_id: string;
  model_instance_id: string;
  input_audio_ms: number;
  queue_ms: number;
  inference_ms: number;
  total_ms: number;
  implementation: string;
}

export interface TranscriptionResult {
  text: string;
  language?: string;
  duration?: number;
  runtime_metrics: TranscriptionMetrics;
}

function isTranscriptionResult(value: unknown): value is TranscriptionResult {
  return (
    isRecord(value) &&
    typeof value.text === "string" &&
    (value.language === undefined || typeof value.language === "string") &&
    (value.duration === undefined || typeof value.duration === "number") &&
    isRecord(value.runtime_metrics) &&
    typeof value.runtime_metrics.request_id === "string" &&
    typeof value.runtime_metrics.model_instance_id === "string" &&
    typeof value.runtime_metrics.input_audio_ms === "number" &&
    typeof value.runtime_metrics.queue_ms === "number" &&
    typeof value.runtime_metrics.inference_ms === "number" &&
    typeof value.runtime_metrics.total_ms === "number" &&
    typeof value.runtime_metrics.implementation === "string"
  );
}

export async function transcribeAudio(modelID: string, file: File): Promise<TranscriptionResult> {
  const form = new FormData();
  form.append("model", modelID);
  form.append("file", file);
  form.append("response_format", "verbose_json");
  const response = await fetch("/v1/audio/transcriptions", {
    method: "POST",
    body: form,
    cache: "no-store",
  });
  const payload: unknown = await response.json().catch(() => null);
  if (!response.ok) {
    const message =
      isRecord(payload) && isRecord(payload.error) && typeof payload.error.message === "string"
        ? payload.error.message
        : `转写失败，HTTP ${response.status}。`;
    throw new Error(message);
  }
  if (!isTranscriptionResult(payload)) {
    throw new Error("服务返回了无法识别的转写结果。");
  }
  return payload;
}
