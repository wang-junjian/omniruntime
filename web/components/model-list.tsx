"use client";

import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";

import { ModelCard } from "@/components/model-card";
import { ModelEditor } from "@/components/model-editor";
import { ModelImport } from "@/components/model-import";
import { Button } from "@/components/ui/button";
import { fetchModels, importModel, updateModel, type Manifest, type ModelView } from "@/lib/models";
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
  const [editor, setEditor] = useState<Manifest>();
  const [importing, setImporting] = useState(false);
  const [notice, setNotice] = useState<string>();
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
  const saveMutation = useMutation({
    mutationFn: ({ id, manifest }: { id: string; manifest: Manifest }) => updateModel(id, manifest),
    onSuccess: (model) => {
      setEditor(undefined);
      setNotice(`已保存 ${model.manifest.name} 的配置。`);
      void queryClient.invalidateQueries({ queryKey: ["models"] });
    },
  });
  const importMutation = useMutation({
    mutationFn: importModel,
    onSuccess: (model) => {
      setImporting(false);
      setNotice(`已识别并添加 ${model.manifest.name}，文件尚未下载。`);
      void queryClient.invalidateQueries({ queryKey: ["models"] });
    },
  });
  const operationPending =
    downloadMutation.isPending || deleteMutation.isPending || loadMutation.isPending || unloadMutation.isPending || cancelMutation.isPending;
  const operationError = downloadMutation.error ?? deleteMutation.error ?? loadMutation.error ?? unloadMutation.error ?? cancelMutation.error;
  const tasks = tasksQuery.data?.tasks ?? [];

  return (
    <section aria-label="模型清单" aria-busy={modelsQuery.isFetching} className="px-5 py-6 sm:px-8 lg:px-10">
      <div className="mb-5 flex min-h-9 flex-wrap items-center justify-between gap-4">
        <p className="text-sm text-muted" aria-live="polite">
          {modelsQuery.data ? `${modelsQuery.data.models.length} 个已注册模型` : "正在读取模型注册表"}
        </p>
        <div className="flex flex-wrap gap-2">
          <Button variant="outline" size="sm" onClick={() => void modelsQuery.refetch()} disabled={modelsQuery.isFetching}>
            {modelsQuery.isFetching ? "正在获取" : "重新校验文件"}
          </Button>
          <Button size="sm" onClick={() => { setNotice(undefined); setImporting(true); }}>
            添加模型
          </Button>
        </div>
      </div>

      {modelsQuery.isPending ? <div role="status" className="border-y border-line bg-panel px-5 py-12 text-sm text-muted">正在读取模型清单和本地文件状态。</div> : null}

      {modelsQuery.isError ? (
        <div role="alert" className="border-y border-error/30 bg-panel px-5 py-6">
          <h2 className="text-sm font-semibold text-error">无法读取模型清单</h2>
          <p className="mt-2 text-sm leading-6 text-muted">{errorMessage(modelsQuery.error)}</p>
          <Button variant="outline" size="sm" className="mt-4" onClick={() => void modelsQuery.refetch()}>重试请求</Button>
        </div>
      ) : null}

      {tasksQuery.isError ? (
        <div role="alert" className="mb-4 border-y border-error/30 bg-panel px-5 py-4 text-sm text-error">
          任务状态同步失败：{errorMessage(tasksQuery.error)}
          <Button variant="ghost" size="sm" className="ml-2" onClick={() => void tasksQuery.refetch()}>重试</Button>
        </div>
      ) : null}

      {operationError ? <div role="alert" className="mb-4 border-y border-error/30 bg-panel px-5 py-4 text-sm text-error">操作失败：{errorMessage(operationError)}</div> : null}
      {notice ? <div role="status" className="mb-4 border-y border-steel/30 bg-steel-soft px-5 py-4 text-sm text-ink">{notice}</div> : null}

      {modelsQuery.data && !modelsQuery.isError && modelsQuery.data.models.length === 0 ? (
        <div className="border border-line bg-panel px-5 py-12">
          <h2 className="text-sm font-semibold text-ink">尚未注册模型</h2>
          <p className="mt-2 text-sm leading-6 text-muted">点击“添加模型”，粘贴 Hugging Face 或 ModelScope 仓库地址即可自动识别。</p>
        </div>
      ) : null}

      {modelsQuery.data && !modelsQuery.isError && modelsQuery.data.models.length > 0 ? (
        <ul className="grid gap-5">
          {modelsQuery.data.models.map((model: ModelView) => {
            const modelTasks = tasks.filter((task) => task.model_id === model.manifest.id);
            return (
              <ModelCard
                key={model.manifest.id}
                model={model}
                activeTask={modelTasks.find((task) => task.status === "queued" || task.status === "running")}
                latestTask={modelTasks[0]}
                operationPending={operationPending}
                onEdit={() => { setNotice(undefined); setEditor(model.manifest); }}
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

      {importing ? (
        <ModelImport
          pending={importMutation.isPending}
          error={importMutation.error}
          onClose={() => { if (!importMutation.isPending) setImporting(false); }}
          onSubmit={(url) => importMutation.mutate(url)}
        />
      ) : null}

      {editor ? (
        <ModelEditor
          key={editor.id}
          model={editor}
          pending={saveMutation.isPending}
          error={saveMutation.error}
          onClose={() => { if (!saveMutation.isPending) setEditor(undefined); }}
          onSubmit={(manifest) => saveMutation.mutate({ id: editor.id, manifest })}
        />
      ) : null}
    </section>
  );
}

function errorMessage(error: unknown): string {
  return error instanceof Error ? error.message : "请求失败。";
}
