import { isRecord, requestJSON } from "@/lib/api";

export type Provider = "huggingface" | "modelscope";
export type TaskKind = "download" | "delete" | "load" | "unload";
export type TaskStatus = "queued" | "running" | "succeeded" | "failed" | "cancelled";

export interface TaskError {
  code: string;
  message: string;
  model_id?: string;
}

export interface TaskView {
  id: string;
  kind: TaskKind;
  status: TaskStatus;
  model_id: string;
  progress: number;
  bytes_done: number;
  bytes_total: number;
  error?: TaskError;
  created_at: string;
  updated_at: string;
}

export interface TaskListResponse {
  tasks: TaskView[];
}

function isTaskError(value: unknown): value is TaskError {
  return (
    isRecord(value) &&
    typeof value.code === "string" &&
    value.code.length > 0 &&
    typeof value.message === "string" &&
    value.message.length > 0 &&
    (value.model_id === undefined || typeof value.model_id === "string")
  );
}

export function isTaskView(value: unknown): value is TaskView {
  return (
    isRecord(value) &&
    typeof value.id === "string" &&
    value.id.length > 0 &&
    (value.kind === "download" || value.kind === "delete" || value.kind === "load" || value.kind === "unload") &&
    (value.status === "queued" ||
      value.status === "running" ||
      value.status === "succeeded" ||
      value.status === "failed" ||
      value.status === "cancelled") &&
    typeof value.model_id === "string" &&
    value.model_id.length > 0 &&
    typeof value.progress === "number" &&
    Number.isFinite(value.progress) &&
    value.progress >= 0 &&
    value.progress <= 1 &&
    typeof value.bytes_done === "number" &&
    Number.isSafeInteger(value.bytes_done) &&
    value.bytes_done >= 0 &&
    typeof value.bytes_total === "number" &&
    Number.isSafeInteger(value.bytes_total) &&
    value.bytes_total >= 0 &&
    value.bytes_done <= value.bytes_total &&
    (value.error === undefined || isTaskError(value.error)) &&
    typeof value.created_at === "string" &&
    Number.isFinite(Date.parse(value.created_at)) &&
    typeof value.updated_at === "string" &&
    Number.isFinite(Date.parse(value.updated_at))
  );
}

export function parseTaskView(value: unknown): TaskView {
  if (!isTaskView(value)) {
    throw new Error("服务返回了无法识别的任务数据。");
  }
  return value;
}

function parseTaskList(value: unknown): TaskListResponse {
  if (!isRecord(value) || !Array.isArray(value.tasks) || !value.tasks.every(isTaskView)) {
    throw new Error("服务返回了无法识别的任务列表。");
  }
  return { tasks: value.tasks };
}

export async function fetchTasks(): Promise<TaskListResponse> {
  return parseTaskList(await requestJSON("/api/tasks"));
}

export async function createDownload(modelID: string, provider?: Provider): Promise<TaskView> {
  return parseTaskView(
    await requestJSON("/api/models/download", {
      method: "POST",
      body: JSON.stringify(provider ? { model_id: modelID, provider } : { model_id: modelID }),
    }),
  );
}

export async function deleteModel(modelID: string): Promise<TaskView> {
  return parseTaskView(await requestJSON(`/api/models/${encodeURIComponent(modelID)}`, { method: "DELETE" }));
}

export async function loadModel(modelID: string, runtimeOptions?: Record<string, unknown>): Promise<TaskView> {
  return parseTaskView(
    await requestJSON(`/api/models/${encodeURIComponent(modelID)}/load`, {
      method: "POST",
      body: JSON.stringify(runtimeOptions ? { runtime_options: runtimeOptions } : {}),
    }),
  );
}

export async function unloadModel(modelID: string): Promise<TaskView> {
  return parseTaskView(await requestJSON(`/api/models/${encodeURIComponent(modelID)}/unload`, { method: "POST", body: "{}" }));
}

export async function cancelTask(taskID: string): Promise<TaskView> {
  return parseTaskView(await requestJSON(`/api/tasks/${encodeURIComponent(taskID)}/cancel`, { method: "POST" }));
}
