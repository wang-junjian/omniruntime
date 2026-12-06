"use client";

import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { formatBytes } from "@/lib/format";
import { fetchModels, type ModelStatus, type ModelView, type RuntimeStatus } from "@/lib/models";
import { upsertTask } from "@/lib/task-cache";
import {
  cancelTask,
  createDownload,
  deleteModel,
  fetchTasks,
  loadModel,
  unloadModel,
  type Provider,
  type TaskView,
} from "@/lib/tasks";

export function ModelList() {
  const queryClient = useQueryClient();
  const modelsQuery = useQuery({ queryKey: ["models"], queryFn: fetchModels });
  const tasksQuery = useQuery({ queryKey: ["tasks"], queryFn: fetchTasks });
  const recordTask = (task: TaskView) => {
    upsertTask(queryClient, task);
    void queryClient.invalidateQueries({ queryKey: ["models"] });
  };
  const downloadMutation = useMutation({
    mutationFn: ({ modelID, provider }: { modelID: string; provider?: Provider }) => createDownload(modelID, provider),
    onSuccess: recordTask,
  });
  const deleteMutation = useMutation({ mutationFn: deleteModel, onSuccess: recordTask });
  const loadMutation = useMutation({ mutationFn: (modelID: string) => loadModel(modelID), onSuccess: recordTask });
  const unloadMutation = useMutation({ mutationFn: unloadModel, onSuccess: recordTask });
  const cancelMutation = useMutation({ mutationFn: cancelTask, onSuccess: recordTask });
  const operationPending =
    downloadMutation.isPending ||
    deleteMutation.isPending ||
    loadMutation.isPending ||
    unloadMutation.isPending ||
    cancelMutation.isPending;
  const operationError =
    downloadMutation.error ?? deleteMutation.error ?? loadMutation.error ?? unloadMutation.error ?? cancelMutation.error;
  const tasks = tasksQuery.data?.tasks ?? [];

  return (
    <section aria-label="模型清单" aria-busy={modelsQuery.isFetching} className="px-5 py-6 sm:px-8 lg:px-10">
      <div className="mb-5 flex min-h-9 items-center justify-between gap-4">
        <p className="text-sm text-muted" aria-live="polite">
          {modelsQuery.data ? `${modelsQuery.data.models.length} 个已注册模型` : "正在读取模型注册表"}
        </p>
        <Button variant="outline" size="sm" onClick={() => void modelsQuery.refetch()} disabled={modelsQuery.isFetching}>
          {modelsQuery.isFetching ? "正在获取" : "重新校验文件"}
        </Button>
      </div>

      {modelsQuery.isPending ? (
        <div role="status" className="border-y border-line bg-panel px-5 py-12 text-sm text-muted">
          正在读取模型清单和本地文件状态。
        </div>
      ) : null}

      {modelsQuery.isError ? (
        <div role="alert" className="border-y border-error/30 bg-panel px-5 py-6">
          <h2 className="text-sm font-semibold text-error">无法读取模型清单</h2>
          <p className="mt-2 text-sm leading-6 text-muted">{errorMessage(modelsQuery.error)}</p>
          <Button variant="outline" size="sm" className="mt-4" onClick={() => void modelsQuery.refetch()}>
            重试请求
          </Button>
        </div>
      ) : null}

      {tasksQuery.isError ? (
        <div role="alert" className="mb-4 border-y border-error/30 bg-panel px-5 py-4 text-sm text-error">
          任务状态同步失败：{errorMessage(tasksQuery.error)}
          <Button variant="ghost" size="sm" className="ml-2" onClick={() => void tasksQuery.refetch()}>重试</Button>
        </div>
      ) : null}

      {operationError ? (
        <div role="alert" className="mb-4 border-y border-error/30 bg-panel px-5 py-4 text-sm text-error">
          操作失败：{errorMessage(operationError)}
        </div>
      ) : null}

      {modelsQuery.data && !modelsQuery.isError && modelsQuery.data.models.length === 0 ? (
        <div className="border-y border-line bg-panel px-5 py-12">
          <h2 className="text-sm font-semibold text-ink">尚未注册模型</h2>
          <p className="mt-2 text-sm leading-6 text-muted">请检查 Go 服务的 manifest 配置，然后重新获取。</p>
        </div>
      ) : null}

      {modelsQuery.data && !modelsQuery.isError && modelsQuery.data.models.length > 0 ? (
        <ul className="border-y border-line bg-panel">
          {modelsQuery.data.models.map((model) => {
            const modelTasks = tasks.filter((task) => task.model_id === model.manifest.id);
            return (
              <ModelRow
                key={model.manifest.id}
                model={model}
                activeTask={modelTasks.find((task) => task.status === "queued" || task.status === "running")}
                latestTask={modelTasks[0]}
                operationPending={operationPending}
                onDownload={(provider) => downloadMutation.mutate({ modelID: model.manifest.id, provider })}
                onDelete={() => deleteMutation.mutate(model.manifest.id)}
                onLoad={() => loadMutation.mutate(model.manifest.id)}
                onUnload={() => unloadMutation.mutate(model.manifest.id)}
                onCancel={(taskID) => cancelMutation.mutate(taskID)}
              />
            );
          })}
        </ul>
      ) : null}
    </section>
  );
}

interface ModelRowProps {
  model: ModelView;
  activeTask?: TaskView;
  latestTask?: TaskView;
  operationPending: boolean;
  onDownload: (provider?: Provider) => void;
  onDelete: () => void;
  onLoad: () => void;
  onUnload: () => void;
  onCancel: (taskID: string) => void;
}

function ModelRow({ model, activeTask, latestTask, operationPending, onDownload, onDelete, onLoad, onUnload, onCancel }: ModelRowProps) {
  const [provider, setProvider] = useState<"auto" | Provider>("auto");
  const actualBytes = model.files.reduce((total, file) => total + (file.present ? file.size_bytes : 0), 0);
  const expectedBytes = Object.values(model.manifest.file_integrity).reduce((total, file) => total + file.size_bytes, 0);
  const active = activeTask !== undefined || model.status === "downloading" || model.status === "deleting";
  const latestFailure = latestTask?.status === "failed" ? latestTask.error : undefined;
  const runtimeReady = model.runtime.status === "ready";
  const runtimeLoading = model.runtime.status === "loading";
  const runtimeUnloading = model.runtime.status === "unloading";
  const supportedRuntime =
    ((model.manifest.capability === "asr" || model.manifest.capability === "tts") && model.manifest.runtime === "onnx") ||
    (model.manifest.capability === "llm" && model.manifest.runtime === "gguf" && model.manifest.layout === "gguf-single-file") ||
    (model.manifest.capability === "tts" && model.manifest.runtime === "mlx" && model.manifest.layout === "mlx-voxcpm2");
  const canLoad =
    supportedRuntime &&
    model.status === "downloaded" &&
    (model.runtime.status === "stopped" || model.runtime.status === "failed") &&
    !active;
  const canUnload = runtimeReady && !active;
  const runtimeLabel = runtimeStatusLabel(model.runtime.status);

  return (
    <li className="border-t border-line first:border-t-0">
      <div className="px-5 py-5 sm:px-6">
        <div className="flex flex-wrap items-start justify-between gap-3">
          <div className="min-w-0">
            <h2 className="text-base font-semibold break-words text-ink">{model.manifest.name}</h2>
            <code className="mt-1 block font-mono text-xs break-all text-muted">{model.manifest.id}</code>
          </div>
          <div className="flex flex-wrap items-center gap-2">
            <Badge variant={model.status === "downloaded" ? "default" : "outline"}>{statusLabel(model.status)}</Badge>
            <Badge variant={runtimeReady ? "default" : "outline"}>{runtimeLabel}</Badge>
            {model.manifest.capability === "llm" && model.manifest.capabilities.streaming ? (
              <Badge variant="outline">stream:true 聊天</Badge>
            ) : null}
          </div>
        </div>

        <dl className="mt-5 grid grid-cols-2 gap-x-5 gap-y-4 md:grid-cols-4">
          <ModelFact label="能力" value={model.manifest.capability} />
          <ModelFact label="Runtime" value={model.manifest.runtime} />
          <ModelFact label="实现" value={model.manifest.implementation} />
          <div className="col-span-2 md:col-span-1">
            <dt className="text-xs text-muted">声明文件字节</dt>
            <dd className="mt-1 text-sm text-ink">
              实际 {formatBytes(actualBytes)} <span className="text-muted">/</span> 总计 {formatBytes(expectedBytes)}
            </dd>
          </div>
        </dl>

        {model.runtime.model_instance_id ? (
          <dl className="mt-4 grid grid-cols-2 gap-x-5 gap-y-4 md:grid-cols-4">
            <ModelFact label="实例 ID" value={model.runtime.model_instance_id} mono />
            <ModelFact label="后端版本" value={model.runtime.worker_version ?? "未知"} mono />
            {model.runtime.load_ms !== undefined ? <ModelFact label="加载耗时" value={`${model.runtime.load_ms} ms`} /> : null}
          </dl>
        ) : null}

        {model.runtime.error ? (
          <div role="alert" className="mt-4 border-l-2 border-error bg-canvas px-3 py-3 text-xs text-error">
            {model.runtime.error.code}：{model.runtime.error.message}
          </div>
        ) : null}

        <div className="mt-5 flex flex-wrap items-center gap-2 border-t border-line pt-4">
          <label className="sr-only" htmlFor={`provider-${model.manifest.id}`}>下载源</label>
          <select
            id={`provider-${model.manifest.id}`}
            aria-label={`${model.manifest.name} 下载源`}
            value={provider}
            onChange={(event) => setProvider(event.target.value as "auto" | Provider)}
            disabled={active || operationPending || runtimeReady || runtimeLoading || runtimeUnloading}
            className="h-8 border border-line bg-panel px-2 text-xs text-ink disabled:opacity-50"
          >
            <option value="auto">自动选择下载源</option>
            {model.manifest.source.huggingface ? <option value="huggingface">Hugging Face</option> : null}
            {model.manifest.source.modelscope ? <option value="modelscope">ModelScope</option> : null}
          </select>
          <Button
            size="sm"
            disabled={active || operationPending || runtimeReady || runtimeLoading || runtimeUnloading}
            onClick={() => onDownload(provider === "auto" ? undefined : provider)}
          >
            下载
          </Button>
          {canLoad ? (
            <Button size="sm" variant="outline" disabled={operationPending} onClick={onLoad}>
              加载
            </Button>
          ) : null}
          {canUnload ? (
            <Button size="sm" variant="outline" disabled={operationPending} onClick={onUnload}>
              卸载
            </Button>
          ) : null}
          <Button
            size="sm"
            variant="outline"
            disabled={active || operationPending}
            onClick={() => {
              if (window.confirm(`确定删除 ${model.manifest.name} 吗？已加载模型会先安全卸载。声明文件和下载临时文件会删除，未知文件保留。`)) {
                onDelete();
              }
            }}
          >
            删除文件
          </Button>
          {activeTask ? (
            <Button size="sm" variant="ghost" disabled={operationPending} onClick={() => onCancel(activeTask.id)}>
              取消任务
            </Button>
          ) : null}
        </div>

        {activeTask ? (
          <div className="mt-4 text-xs text-muted" aria-live="polite">
            <div className="flex flex-wrap justify-between gap-2">
              <span>{taskKindLabel(activeTask.kind)} · {taskStatusLabel(activeTask.status)}</span>
              <code className="font-mono break-all">{activeTask.id}</code>
            </div>
            {activeTask.kind === "download" ? (
              <>
                <progress className="mt-2 h-2 w-full accent-steel" max={1} value={activeTask.progress} />
                <p className="mt-1">
                  {Math.floor(activeTask.progress * 100)}% · {formatBytes(activeTask.bytes_done)} / {formatBytes(activeTask.bytes_total)}
                </p>
              </>
            ) : null}
          </div>
        ) : null}

        {latestFailure ? (
          <div role="alert" className="mt-4 border-l-2 border-error bg-canvas px-3 py-3 text-xs text-error">
            {latestFailure.code}：{latestFailure.message}
          </div>
        ) : null}

        <details className="group mt-5 border-t border-line pt-3">
          <summary className="w-fit cursor-pointer list-none text-sm font-medium text-steel">
            <span className="group-open:hidden">展开 manifest 和文件检查</span>
            <span className="hidden group-open:inline">收起 manifest 和文件检查</span>
          </summary>
          <div className="pt-4">
            <h3 className="text-xs font-semibold text-ink">文件检查</h3>
            <ul className="mt-2 border-y border-line">
              {model.files.map((file) => (
                <li
                  key={file.path}
                  className="grid gap-1 border-t border-line px-3 py-3 text-xs first:border-t-0 sm:grid-cols-[minmax(0,1fr)_5rem_7rem] sm:items-center"
                >
                  <code className="font-mono break-all text-ink">{file.path}</code>
                  <span className={file.present ? (file.verified ? "text-steel" : "text-error") : "text-muted"}>
                    {file.present ? (file.verified ? "校验通过" : "校验失败") : "文件缺失"}
                  </span>
                  <span className="text-muted sm:text-right">{formatBytes(file.size_bytes)}</span>
                </li>
              ))}
            </ul>
            <h3 className="mt-5 text-xs font-semibold text-ink">真实 manifest</h3>
            <pre className="mt-2 max-h-96 overflow-auto border border-line bg-canvas p-4 font-mono text-xs leading-5 break-words whitespace-pre-wrap text-ink">
              {JSON.stringify(model.manifest, null, 2)}
            </pre>
          </div>
        </details>
      </div>
    </li>
  );
}

function ModelFact({ label, value, mono = false }: { label: string; value: string; mono?: boolean }) {
  return (
    <div>
      <dt className="text-xs text-muted">{label}</dt>
      <dd className={`mt-1 text-sm break-words text-ink ${mono ? "font-mono" : ""}`}>{value}</dd>
    </div>
  );
}

function statusLabel(status: ModelStatus): string {
  const labels: Record<ModelStatus, string> = {
    not_downloaded: "未下载",
    downloading: "下载中",
    downloaded: "已下载",
    deleting: "删除中",
    download_failed: "下载失败",
  };
  return labels[status];
}

function runtimeStatusLabel(status: RuntimeStatus): string {
  const labels: Record<RuntimeStatus, string> = {
    stopped: "已停止",
    loading: "加载中",
    ready: "已加载",
    unloading: "卸载中",
    failed: "运行失败",
  };
  return labels[status];
}

function taskKindLabel(kind: TaskView["kind"]): string {
  const labels: Record<TaskView["kind"], string> = {
    download: "下载任务",
    delete: "删除任务",
    load: "加载任务",
    unload: "卸载任务",
  };
  return labels[kind];
}

function taskStatusLabel(status: TaskView["status"]): string {
  const labels: Record<TaskView["status"], string> = {
    queued: "排队中",
    running: "执行中",
    succeeded: "已完成",
    failed: "失败",
    cancelled: "已取消",
  };
  return labels[status];
}

function errorMessage(error: unknown): string {
  return error instanceof Error ? error.message : "请求失败。";
}
