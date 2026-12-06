import { isRecord, requestJSON } from "@/lib/api";

export type JsonValue = string | number | boolean | null | JsonValue[] | { [key: string]: JsonValue };

export type ModelStatus = "not_downloaded" | "downloading" | "downloaded" | "deleting" | "download_failed";

export interface FileIntegrity {
  size_bytes: number;
  sha256: string;
}

export interface Manifest {
  id: string;
  name: string;
  capability: "asr" | "tts" | "llm" | "vad" | "diarization" | "punctuation" | "enhancement" | "separation";
  runtime: "onnx" | "gguf" | "mlx";
  implementation: string;
  layout: string;
  source: {
    huggingface?: string;
    modelscope?: string;
    revision: string;
  };
  files: string[];
  file_integrity: Record<string, FileIntegrity>;
  capabilities: {
    streaming: boolean;
    languages: string[];
    voice_clone: boolean;
    input_modalities?: ("text" | "image")[];
    voices?: { id: string; speaker_id: number }[];
  };
  defaults: Record<string, JsonValue>;
  runtime_options_schema: Record<
    string,
    {
      type: "string" | "number" | "integer" | "boolean" | "object" | "array";
      enum?: JsonValue[];
    }
  >;
  resources: {
    disk_mb: number;
    ram_mb?: number;
  };
  license: string;
}

export interface FileView {
  path: string;
  present: boolean;
  verified: boolean;
  size_bytes: number;
}

export interface ModelView {
  manifest: Manifest;
  status: ModelStatus;
  files: FileView[];
  runtime: RuntimeView;
}

export type RuntimeStatus = "stopped" | "loading" | "ready" | "unloading" | "failed";

export interface RuntimeView {
  status: RuntimeStatus;
  model_instance_id?: string;
  worker_version?: string;
  load_ms?: number;
  error?: {
    code: string;
    message: string;
    model_id?: string;
  };
}

export interface ModelListResponse {
  models: ModelView[];
}

function isJsonValue(value: unknown): value is JsonValue {
  if (value === null || typeof value === "string" || typeof value === "boolean") {
    return true;
  }
  if (typeof value === "number") {
    return Number.isFinite(value);
  }
  if (Array.isArray(value)) {
    return value.every(isJsonValue);
  }
  return isRecord(value) && Object.values(value).every(isJsonValue);
}

function isNonEmptyString(value: unknown): value is string {
  return typeof value === "string" && value.trim().length > 0;
}

function isSource(value: unknown): value is Manifest["source"] {
  if (!isRecord(value) || !isNonEmptyString(value.revision)) {
    return false;
  }
  const validProviders =
    (value.huggingface === undefined || typeof value.huggingface === "string") &&
    (value.modelscope === undefined || typeof value.modelscope === "string");
  return validProviders && (isNonEmptyString(value.huggingface) || isNonEmptyString(value.modelscope));
}

function isCapabilities(value: unknown): value is Manifest["capabilities"] {
  if (
    !isRecord(value) ||
    typeof value.streaming !== "boolean" ||
    !Array.isArray(value.languages) ||
    !value.languages.every((language) => typeof language === "string" && language.length > 0) ||
    new Set(value.languages).size !== value.languages.length ||
    typeof value.voice_clone !== "boolean"
  ) {
    return false;
  }
  if (
    value.input_modalities !== undefined &&
    (!Array.isArray(value.input_modalities) ||
      !value.input_modalities.every((modality) => modality === "text" || modality === "image") ||
      new Set(value.input_modalities).size !== value.input_modalities.length)
  ) {
    return false;
  }
  if (value.voices === undefined) return true;
  if (!Array.isArray(value.voices)) return false;
  const voices = value.voices;
  return (
    voices.every(
      (voice) =>
        isRecord(voice) &&
        typeof voice.id === "string" &&
        voice.id.trim().length > 0 &&
        typeof voice.speaker_id === "number" &&
        Number.isSafeInteger(voice.speaker_id) &&
        voice.speaker_id >= 0,
    ) &&
    new Set(voices.map((voice) => isRecord(voice) && voice.id)).size === voices.length &&
    new Set(voices.map((voice) => isRecord(voice) && voice.speaker_id)).size === voices.length
  );
}

function isResources(value: unknown): value is Manifest["resources"] {
  return (
    isRecord(value) &&
    typeof value.disk_mb === "number" &&
    Number.isSafeInteger(value.disk_mb) &&
    value.disk_mb > 0 &&
    (value.ram_mb === undefined ||
      (typeof value.ram_mb === "number" && Number.isSafeInteger(value.ram_mb) && value.ram_mb >= 0))
  );
}

function isRuntimeOptionsSchema(value: unknown): value is Manifest["runtime_options_schema"] {
  return (
    isRecord(value) &&
    Object.values(value).every(
      (schema) =>
        isRecord(schema) &&
        (schema.type === "string" ||
          schema.type === "number" ||
          schema.type === "integer" ||
          schema.type === "boolean" ||
          schema.type === "object" ||
          schema.type === "array") &&
        (schema.enum === undefined || (Array.isArray(schema.enum) && schema.enum.every(isJsonValue))),
    )
  );
}

function isFileView(value: unknown): value is FileView {
  return (
    isRecord(value) &&
    typeof value.path === "string" &&
    typeof value.present === "boolean" &&
    typeof value.verified === "boolean" &&
    typeof value.size_bytes === "number" &&
    Number.isSafeInteger(value.size_bytes) &&
    value.size_bytes >= 0
  );
}

function isManifest(value: unknown): value is Manifest {
  if (!isRecord(value)) {
    return false;
  }
  if (
    typeof value.id !== "string" ||
    !isNonEmptyString(value.name) ||
    (value.capability !== "asr" &&
      value.capability !== "tts" &&
      value.capability !== "llm" &&
      value.capability !== "vad" &&
      value.capability !== "diarization" &&
      value.capability !== "punctuation" &&
      value.capability !== "enhancement" &&
      value.capability !== "separation") ||
    (value.runtime !== "onnx" && value.runtime !== "gguf" && value.runtime !== "mlx") ||
    !isNonEmptyString(value.implementation) ||
    !isNonEmptyString(value.layout) ||
    !isNonEmptyString(value.license) ||
    !isSource(value.source) ||
    !isCapabilities(value.capabilities) ||
    !isResources(value.resources) ||
    !isRecord(value.defaults) ||
    !Object.values(value.defaults).every(isJsonValue) ||
    !isRuntimeOptionsSchema(value.runtime_options_schema)
  ) {
    return false;
  }
  const voices = value.capabilities.voices ?? [];
  if ((value.capability === "tts" && voices.length === 0) || (value.capability !== "tts" && voices.length > 0)) {
    return false;
  }
  if (
    !Array.isArray(value.files) ||
    value.files.length === 0 ||
    !value.files.every((file) => typeof file === "string" && file.length > 0) ||
    new Set(value.files).size !== value.files.length ||
    !isRecord(value.file_integrity)
  ) {
    return false;
  }
  const integrity = value.file_integrity;
  return (
    Object.keys(integrity).length === value.files.length &&
    value.files.every((file) => Object.prototype.hasOwnProperty.call(integrity, file)) &&
    Object.values(integrity).every(
      (entry) =>
        isRecord(entry) &&
        typeof entry.size_bytes === "number" &&
        Number.isSafeInteger(entry.size_bytes) &&
        entry.size_bytes > 0 &&
        typeof entry.sha256 === "string" &&
        /^[0-9a-f]{64}$/.test(entry.sha256),
    )
  );
}

function isRuntimeView(value: unknown): value is RuntimeView {
  return (
    isRecord(value) &&
    (value.status === "stopped" ||
      value.status === "loading" ||
      value.status === "ready" ||
      value.status === "unloading" ||
      value.status === "failed") &&
    (value.model_instance_id === undefined || typeof value.model_instance_id === "string") &&
    (value.worker_version === undefined || typeof value.worker_version === "string") &&
    (value.load_ms === undefined || (typeof value.load_ms === "number" && value.load_ms >= 0)) &&
    (value.error === undefined ||
      (isRecord(value.error) && typeof value.error.code === "string" && typeof value.error.message === "string"))
  );
}

function isModelView(value: unknown): value is ModelView {
  return (
    isRecord(value) &&
    isManifest(value.manifest) &&
    (value.status === "not_downloaded" ||
      value.status === "downloading" ||
      value.status === "downloaded" ||
      value.status === "deleting" ||
      value.status === "download_failed") &&
    Array.isArray(value.files) &&
    value.files.every(isFileView) &&
    isRuntimeView(value.runtime)
  );
}

function isModelListResponse(value: unknown): value is ModelListResponse {
  return isRecord(value) && Array.isArray(value.models) && value.models.every(isModelView);
}

export async function fetchModels(): Promise<ModelListResponse> {
  const payload = await requestJSON("/api/models");
  if (!isModelListResponse(payload)) {
    throw new Error("服务返回了无法识别的模型数据。");
  }
  return payload;
}

export async function createModel(manifest: Manifest): Promise<ModelView> {
  const payload = await requestJSON("/api/models", { method: "POST", body: JSON.stringify(manifest) });
  if (!isModelView(payload)) {
    throw new Error("服务返回了无法识别的模型数据。");
  }
  return payload;
}

export async function importModel(url: string): Promise<ModelView> {
  const payload = await requestJSON("/api/models/import", { method: "POST", body: JSON.stringify({ url }) });
  if (!isModelView(payload)) {
    throw new Error("服务返回了无法识别的模型数据。");
  }
  return payload;
}

export async function updateModel(id: string, manifest: Manifest): Promise<ModelView> {
  const payload = await requestJSON(`/api/models/${encodeURIComponent(id)}`, {
    method: "PUT",
    body: JSON.stringify(manifest),
  });
  if (!isModelView(payload)) {
    throw new Error("服务返回了无法识别的模型数据。");
  }
  return payload;
}
