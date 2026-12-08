"use client";

import { useQuery } from "@tanstack/react-query";
import Link from "next/link";
import { useState } from "react";

import { Button } from "@/components/ui/button";
import { fetchModels } from "@/lib/models";
import { transcribeAudio, type TranscriptionResult } from "@/lib/transcriptions";

export function Playground() {
  const modelsQuery = useQuery({ queryKey: ["models"], queryFn: fetchModels });
  const [selectedModel, setSelectedModel] = useState("");
  const [file, setFile] = useState<File | null>(null);
  const [result, setResult] = useState<TranscriptionResult | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [submitting, setSubmitting] = useState(false);

  const readyModels = (modelsQuery.data?.models ?? []).filter(
    (model) => model.manifest.capability === "asr" && model.runtime.status === "ready",
  );
  const selected = readyModels.find((model) => model.manifest.id === selectedModel);
  const isFixture = selected?.manifest.implementation === "fixture-only";

  const handleSubmit = async () => {
    if (!selected || !file) return;
    setSubmitting(true);
    setError(null);
    setResult(null);
    try {
      const data = await transcribeAudio(selected.manifest.id, file);
      setResult(data);
    } catch (err) {
      setError(err instanceof Error ? err.message : "转写请求失败。");
    } finally {
      setSubmitting(false);
    }
  };

  return (
    <section aria-label="ASR Playground" className="px-5 py-6 sm:px-8 lg:px-10">
      {modelsQuery.isPending ? (
        <div role="status" className="border-y border-line bg-panel px-5 py-12 text-sm text-muted">正在读取模型状态。</div>
      ) : null}

      {modelsQuery.isError ? (
        <div role="alert" className="border-y border-error/30 bg-panel px-5 py-6 text-sm text-error">
          无法读取模型：{modelsQuery.error instanceof Error ? modelsQuery.error.message : "请求失败"}
        </div>
      ) : null}

      {modelsQuery.data && readyModels.length === 0 ? (
        <div className="border-y border-line bg-panel px-5 py-12">
          <h2 className="text-sm font-semibold text-ink">没有已加载的 ASR 模型</h2>
          <p className="mt-2 text-sm leading-6 text-muted">
            请先到 <Link href="/" className="text-steel underline">我的模型</Link> 下载并加载一个 ONNX 或 GGUF ASR 模型。
          </p>
        </div>
      ) : null}

      {readyModels.length > 0 ? (
        <div className="border-y border-line bg-panel p-5 sm:p-6">
          <div className="grid gap-4 sm:grid-cols-2">
            <label className="block">
              <span className="text-xs text-muted">模型</span>
              <select
                className="mt-1 h-9 w-full border border-line bg-panel px-2 text-sm text-ink"
                value={selectedModel}
                onChange={(event) => setSelectedModel(event.target.value)}
              >
                <option value="">选择已加载模型</option>
                {readyModels.map((model) => (
                  <option key={model.manifest.id} value={model.manifest.id}>
                    {model.manifest.name}
                  </option>
                ))}
              </select>
            </label>
          </div>

          <label className="mt-4 block">
            <span className="text-xs text-muted">WAV 文件</span>
            <input
              type="file"
              accept=".wav,audio/wav"
              className="mt-1 block w-full text-sm text-ink file:mr-3 file:border file:border-line file:bg-panel file:px-3 file:py-1.5 file:text-sm file:text-ink"
              onChange={(event) => setFile(event.target.files?.[0] ?? null)}
            />
          </label>
          <p className="mt-2 text-xs text-muted">首版只支持 16 kHz、单声道、16-bit PCM WAV，最大 25 MiB。</p>

          {isFixture ? (
            <div className="mt-4 border-l-2 border-steel bg-canvas px-3 py-2 text-xs text-muted">
              当前选择的是 fixture-only 实现，返回文本仅用于验证编排，不代表真实识别质量。
            </div>
          ) : null}

          <div className="mt-5">
            <Button size="sm" disabled={!selected || !file || submitting} onClick={handleSubmit}>
              {submitting ? "识别中…" : "开始识别"}
            </Button>
          </div>

          {error ? (
            <div role="alert" className="mt-4 border-l-2 border-error bg-canvas px-3 py-3 text-sm text-error">
              {error}
            </div>
          ) : null}

          {result ? (
            <div className="mt-5 border-t border-line pt-4">
              <h3 className="text-sm font-semibold text-ink">识别结果</h3>
              {result.runtime_metrics.implementation === "fixture-only" ? (
                <p className="mt-1 text-xs text-muted">fixture 结果，仅用于编排验证。</p>
              ) : null}
              <pre className="mt-3 max-h-64 overflow-auto border border-line bg-canvas p-4 font-mono text-sm leading-6 break-words whitespace-pre-wrap text-ink">
                {result.text}
              </pre>
              <dl className="mt-4 grid grid-cols-2 gap-4 text-xs sm:grid-cols-3 lg:grid-cols-6">
                <Metric label="音频时长" value={`${((result.runtime_metrics.input_audio_ms ?? 0) / 1000).toFixed(2)} s`} />
                <Metric label="排队" value={`${result.runtime_metrics.queue_ms} ms`} />
                <Metric label="推理" value={`${result.runtime_metrics.inference_ms} ms`} />
                <Metric label="总耗时" value={`${result.runtime_metrics.total_ms} ms`} />
                <Metric label="实现" value={result.runtime_metrics.implementation} />
                <Metric label="实例" value={result.runtime_metrics.model_instance_id.slice(0, 8)} mono />
              </dl>
              <p className="mt-3 text-xs text-muted">请求 ID：{result.runtime_metrics.request_id}</p>
            </div>
          ) : null}
        </div>
      ) : null}
    </section>
  );
}

function Metric({ label, value, mono = false }: { label: string; value: string; mono?: boolean }) {
  return (
    <div>
      <dt className="text-muted">{label}</dt>
      <dd className={`mt-1 break-words text-ink ${mono ? "font-mono" : ""}`}>{value}</dd>
    </div>
  );
}
