"use client";

import { useState } from "react";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { formatBytes } from "@/lib/format";
import type { Manifest, ModelStatus, ModelView, RuntimeStatus } from "@/lib/models";
import type { Provider, TaskView } from "@/lib/tasks";

interface ModelCardProps {
  model: ModelView;
  activeTask?: TaskView;
  latestTask?: TaskView;
  operationPending: boolean;
  onEdit: () => void;
  onDownload: (provider?: Provider) => void;
  onDelete: () => void;
  onLoad: () => void;
  onUnload: () => void;
  onCancel: (taskID: string) => void;
}

export function ModelCard({ model, activeTask, latestTask, operationPending, onEdit, onDownload, onDelete, onLoad, onUnload, onCancel }: ModelCardProps) {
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
    (model.manifest.capability === "llm" && model.manifest.runtime === "gguf" && ["gguf-single-file", "gguf-multimodal"].includes(model.manifest.layout)) ||
    (model.manifest.capability === "asr" && model.manifest.runtime === "gguf" && model.manifest.layout === "gguf-asr-mmproj") ||
    (model.manifest.capability === "tts" && model.manifest.runtime === "mlx" && model.manifest.layout === "mlx-voxcpm2");
  const canLoad = supportedRuntime && model.status === "downloaded" && (model.runtime.status === "stopped" || model.runtime.status === "failed") && !active;
  const canUnload = runtimeReady && !active;

  return (
    <li className="min-w-0 border border-line bg-panel shadow-[0_1px_2px_rgba(24,35,45,0.04)]">
      <div className="px-5 py-5 sm:px-6">
        <div className="flex flex-col gap-4 sm:flex-row sm:items-start">
          <div className="min-w-0 flex-1">
            <h2 className="text-lg font-semibold break-words text-ink">{model.manifest.name}</h2>
            <code className="mt-1.5 block font-mono text-xs break-all text-muted">{model.manifest.id}</code>
          </div>
          <div className="flex w-full shrink-0 flex-wrap items-center justify-end gap-2 sm:ml-auto sm:w-auto" aria-label="模型标签与状态">
            <Badge variant="outline">{capabilityLabel(model.manifest)}</Badge>
            {model.manifest.capabilities.input_modalities?.includes("image") ? <Badge variant="outline">图像 + 文本</Badge> : null}
            <Badge variant={model.status === "downloaded" ? "default" : "outline"}>{statusLabel(model.status)}</Badge>
            <Badge variant={runtimeReady ? "default" : "outline"}>{runtimeStatusLabel(model.runtime.status)}</Badge>
          </div>
        </div>

        <dl className="mt-5 grid grid-cols-2 gap-x-5 gap-y-4 border-t border-line pt-4 md:grid-cols-4">
          <ModelFact label="Runtime" value={`${model.manifest.runtime} · ${model.manifest.implementation}`} />
          <ModelFact label="文件布局" value={model.manifest.layout} mono />
          <ModelFact label="本地文件" value={`${formatBytes(actualBytes)} / ${formatBytes(expectedBytes)}`} />
          <ModelFact label="下载来源" value={model.manifest.source.huggingface ? "Hugging Face" : "ModelScope"} />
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

        <ModelAPI manifest={model.manifest} />

        <div className="mt-5 flex flex-wrap items-center gap-2 border-t border-line pt-4">
          <Button
            size="sm"
            variant="outline"
            aria-label={`编辑 ${model.manifest.name} 配置`}
            disabled={active || operationPending || runtimeReady || runtimeLoading || runtimeUnloading}
            title={active ? "任务完成后才能编辑" : runtimeReady || runtimeLoading || runtimeUnloading ? "请先卸载模型" : "编辑模型配置"}
            onClick={onEdit}
          >
            编辑配置
          </Button>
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
          <Button size="sm" disabled={active || operationPending || runtimeReady || runtimeLoading || runtimeUnloading} onClick={() => onDownload(provider === "auto" ? undefined : provider)}>
            下载
          </Button>
          {canLoad ? <Button size="sm" variant="outline" disabled={operationPending} onClick={onLoad}>加载</Button> : null}
          {canUnload ? <Button size="sm" variant="outline" disabled={operationPending} onClick={onUnload}>卸载</Button> : null}
          <Button
            size="sm"
            variant="outline"
            disabled={active || operationPending}
            onClick={() => {
              if (window.confirm(`确定删除 ${model.manifest.name} 吗？已加载模型会先安全卸载。声明文件和下载临时文件会删除，未知文件保留。`)) onDelete();
            }}
          >
            删除文件
          </Button>
          {activeTask ? <Button size="sm" variant="ghost" disabled={operationPending} onClick={() => onCancel(activeTask.id)}>取消任务</Button> : null}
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
                <p className="mt-1">{Math.floor(activeTask.progress * 100)}% · {formatBytes(activeTask.bytes_done)} / {formatBytes(activeTask.bytes_total)}</p>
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
            <span className="group-open:hidden">展开文件校验与 manifest</span>
            <span className="hidden group-open:inline">收起文件校验与 manifest</span>
          </summary>
          <div className="pt-4">
            <h3 className="text-xs font-semibold text-ink">文件检查</h3>
            <ul className="mt-2 border-y border-line">
              {model.files.map((file) => (
                <li key={file.path} className="grid gap-1 border-t border-line px-3 py-3 text-xs first:border-t-0 sm:grid-cols-[minmax(0,1fr)_5rem_7rem] sm:items-center">
                  <code className="font-mono break-all text-ink">{file.path}</code>
                  <span className={file.present ? (file.verified ? "text-steel" : "text-error") : "text-muted"}>{file.present ? (file.verified ? "校验通过" : "校验失败") : "文件缺失"}</span>
                  <span className="text-muted sm:text-right">{formatBytes(file.size_bytes)}</span>
                </li>
              ))}
            </ul>
            <h3 className="mt-5 text-xs font-semibold text-ink">真实 manifest</h3>
            <pre className="mt-2 max-h-96 overflow-auto border border-line bg-canvas p-4 font-mono text-xs leading-5 break-words whitespace-pre-wrap text-ink">{JSON.stringify(model.manifest, null, 2)}</pre>
          </div>
        </details>
      </div>
    </li>
  );
}

function ModelAPI({ manifest }: { manifest: Manifest }) {
  const origin = "http://127.0.0.1:8080";
  const [copyState, setCopyState] = useState<"idle" | "copied" | "failed">("idle");
  const api = apiForModel(manifest, origin);

  return (
    <section className="mt-5 min-w-0 border border-line bg-canvas" aria-labelledby={`api-${manifest.id}`}>
      <div className="flex flex-wrap items-center justify-between gap-3 border-b border-line px-4 py-3">
        <div className="min-w-0">
          <h3 id={`api-${manifest.id}`} className="text-sm font-semibold text-ink">调用 API</h3>
          {api ? (
            <p className="mt-1 font-mono text-xs break-all text-muted"><span className="font-semibold text-steel">POST</span> {api.path}</p>
          ) : (
            <p className="mt-1 text-xs text-muted">该能力暂未提供公开推理接口。</p>
          )}
        </div>
        {api ? (
          <Button
            type="button"
            size="sm"
            variant="outline"
            onClick={async () => {
              try {
                await copyText(api.command);
                setCopyState("copied");
              } catch {
                setCopyState("failed");
              }
            }}
          >
            {copyState === "copied" ? "已复制" : copyState === "failed" ? "复制失败" : "复制调用示例"}
          </Button>
        ) : null}
      </div>
      {api ? (
        <>
          <pre className="max-w-full overflow-x-auto px-4 py-4 font-mono text-xs leading-5 whitespace-pre text-ink">{api.command}</pre>
          {manifest.capabilities.input_modalities?.includes("image") ? <p className="border-t border-line px-4 py-2 text-xs leading-5 text-muted">图像请求使用 PNG/JPEG base64 data URL，请将示例中的 BASE64_IMAGE 替换为实际编码。</p> : null}
        </>
      ) : null}
    </section>
  );
}

async function copyText(value: string): Promise<void> {
  if (navigator.clipboard?.writeText) {
    try {
      await navigator.clipboard.writeText(value);
      return;
    } catch {
      // Some embedded browsers deny clipboard permission; use the local selection fallback.
    }
  }
  const textarea = document.createElement("textarea");
  textarea.value = value;
  textarea.setAttribute("readonly", "");
  textarea.style.position = "fixed";
  textarea.style.opacity = "0";
  document.body.appendChild(textarea);
  textarea.focus();
  textarea.select();
  const copied = document.execCommand("copy");
  textarea.remove();
  if (!copied) throw new Error("copy failed");
}

function apiForModel(manifest: Manifest, origin: string): { path: string; command: string } | undefined {
  if (manifest.capability === "llm") {
    const multimodal = manifest.capabilities.input_modalities?.includes("image");
    const content = multimodal
      ? [{ type: "text", text: "请描述这张图片" }, { type: "image_url", image_url: { url: "data:image/jpeg;base64,BASE64_IMAGE" } }]
      : "你好，请介绍一下自己";
    const payload = JSON.stringify({ model: manifest.id, messages: [{ role: "user", content }], stream: true });
    return {
      path: "/v1/chat/completions",
      command: `curl ${origin}/v1/chat/completions \\\n  -H 'Content-Type: application/json' \\\n  -d '${payload}'`,
    };
  }
  if (manifest.capability === "asr") {
    return {
      path: "/v1/audio/transcriptions",
      command: `curl ${origin}/v1/audio/transcriptions \\\n  -F 'model=${manifest.id}' \\\n  -F 'file=@audio.wav'`,
    };
  }
  if (manifest.capability === "tts") {
    const payload = JSON.stringify({ model: manifest.id, input: "你好，这是 OmniRuntime 的语音合成示例。", voice: manifest.capabilities.voices?.[0]?.id ?? "default" });
    return {
      path: "/v1/audio/speech",
      command: `curl ${origin}/v1/audio/speech \\\n  -H 'Content-Type: application/json' \\\n  -d '${payload}' \\\n  --output speech.wav`,
    };
  }
  return undefined;
}

function ModelFact({ label, value, mono = false }: { label: string; value: string; mono?: boolean }) {
  return <div><dt className="text-xs text-muted">{label}</dt><dd className={`mt-1 text-sm break-words text-ink ${mono ? "font-mono" : ""}`}>{value}</dd></div>;
}

function capabilityLabel(manifest: Manifest): string {
  const labels: Record<Manifest["capability"], string> = {
    llm: "文本生成", asr: "语音识别", tts: "语音合成", vad: "语音活动检测", diarization: "说话人分离",
    punctuation: "标点恢复", enhancement: "语音增强", separation: "音源分离",
  };
  return labels[manifest.capability];
}

function statusLabel(status: ModelStatus): string {
  const labels: Record<ModelStatus, string> = { not_downloaded: "未下载", downloading: "下载中", downloaded: "已下载", deleting: "删除中", download_failed: "下载失败" };
  return labels[status];
}

function runtimeStatusLabel(status: RuntimeStatus): string {
  const labels: Record<RuntimeStatus, string> = { stopped: "已停止", loading: "加载中", ready: "已加载", unloading: "卸载中", failed: "运行失败" };
  return labels[status];
}

function taskKindLabel(kind: TaskView["kind"]): string {
  const labels: Record<TaskView["kind"], string> = { download: "下载任务", delete: "删除任务", load: "加载任务", unload: "卸载任务" };
  return labels[kind];
}

function taskStatusLabel(status: TaskView["status"]): string {
  const labels: Record<TaskView["status"], string> = { queued: "排队中", running: "执行中", succeeded: "已完成", failed: "失败", cancelled: "已取消" };
  return labels[status];
}
