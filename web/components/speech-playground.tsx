"use client";

import { useQuery } from "@tanstack/react-query";
import Link from "next/link";
import { useEffect, useRef, useState } from "react";

import { Button } from "@/components/ui/button";
import { fetchModels } from "@/lib/models";
import { synthesizeSpeech, type SpeechMetrics } from "@/lib/speech";

interface SpeechView {
  url: string;
  metrics: SpeechMetrics;
}

export function SpeechPlayground() {
  const modelsQuery = useQuery({ queryKey: ["models"], queryFn: fetchModels });
  const [selectedModel, setSelectedModel] = useState("");
  const [voice, setVoice] = useState("");
  const [input, setInput] = useState("你好，OmniRuntime。");
  const [speed, setSpeed] = useState("1");
  const [result, setResult] = useState<SpeechView | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [submitting, setSubmitting] = useState(false);
  const resultRef = useRef<SpeechView | null>(null);
  const activeRef = useRef<AbortController | null>(null);
  const mountedRef = useRef(true);

  const readyModels = (modelsQuery.data?.models ?? []).filter(
    (model) => model.manifest.capability === "tts" && model.runtime.status === "ready",
  );
  const selected = readyModels.find((model) => model.manifest.id === selectedModel);
  const isFixture = selected?.manifest.implementation === "fixture-only";
  const voices = selected?.manifest.capabilities.voices ?? [];
  const numericSpeed = Number(speed);
  const validSpeed = Number.isFinite(numericSpeed) && numericSpeed >= 0.25 && numericSpeed <= 4;
  const inputLength = [...input].length;

  const clearResult = () => {
    if (resultRef.current) URL.revokeObjectURL(resultRef.current.url);
    resultRef.current = null;
    setResult(null);
  };

  useEffect(() => {
    if (selectedModel && !selected) {
      activeRef.current?.abort();
      activeRef.current = null;
      if (resultRef.current) URL.revokeObjectURL(resultRef.current.url);
      resultRef.current = null;
      queueMicrotask(() => {
        if (mountedRef.current) {
          setResult(null);
          setSubmitting(false);
        }
      });
    }
  }, [selected, selectedModel]);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      activeRef.current?.abort();
      if (resultRef.current) URL.revokeObjectURL(resultRef.current.url);
    };
  }, []);

  const handleSubmit = async () => {
    if (!selected || !voice || !input.trim() || inputLength > 4096 || !validSpeed) return;
    activeRef.current?.abort();
    const controller = new AbortController();
    activeRef.current = controller;
    if (resultRef.current) URL.revokeObjectURL(resultRef.current.url);
    resultRef.current = null;
    setResult(null);
    setSubmitting(true);
    setError(null);
    try {
      const data = await synthesizeSpeech(selected.manifest.id, input, voice, numericSpeed, controller.signal);
      if (!mountedRef.current || activeRef.current !== controller || controller.signal.aborted) return;
      const next = { url: URL.createObjectURL(data.blob), metrics: data.metrics };
      resultRef.current = next;
      setResult(next);
    } catch (err) {
      if (mountedRef.current && activeRef.current === controller && !controller.signal.aborted) {
        setError(err instanceof Error ? err.message : "合成请求失败。");
      }
    } finally {
      if (mountedRef.current && activeRef.current === controller) {
        activeRef.current = null;
        setSubmitting(false);
      }
    }
  };

  return (
    <section aria-label="TTS Playground" className="px-5 py-6 sm:px-8 lg:px-10">
      <div className="mb-4">
        <h2 className="text-base font-semibold text-ink">语音合成</h2>
        <p className="mt-1 text-sm text-muted">向已加载 TTS 实例发送文本，生成非流式单声道 PCM16 WAV。</p>
      </div>
      {modelsQuery.data && readyModels.length === 0 ? (
        <div className="border-y border-line bg-panel px-5 py-10">
          <h3 className="text-sm font-semibold text-ink">没有已加载的 TTS 模型</h3>
          <p className="mt-2 text-sm leading-6 text-muted">
            请先到 <Link href="/" className="text-steel underline">我的模型</Link> 下载并加载 Kokoro 或 TTS fixture。
          </p>
        </div>
      ) : null}

      {readyModels.length > 0 ? (
        <div className="border-y border-line bg-panel p-5 sm:p-6">
          <div className="grid gap-4 sm:grid-cols-2">
            <label className="block">
              <span className="text-xs text-muted">TTS 模型</span>
              <select
                aria-label="TTS 模型"
                className="mt-1 h-9 w-full border border-line bg-panel px-2 text-sm text-ink"
                value={selectedModel}
                onChange={(event) => {
                  const next = readyModels.find((model) => model.manifest.id === event.target.value);
                  activeRef.current?.abort();
                  activeRef.current = null;
                  setSubmitting(false);
                  clearResult();
                  setError(null);
                  setSelectedModel(event.target.value);
                  setVoice(next?.manifest.capabilities.voices?.[0]?.id ?? "");
                }}
              >
                <option value="">选择已加载模型</option>
                {readyModels.map((model) => (
                  <option key={model.manifest.id} value={model.manifest.id}>{model.manifest.name}</option>
                ))}
              </select>
            </label>
            <label className="block">
              <span className="text-xs text-muted">音色</span>
              <select
                aria-label="TTS 音色"
                className="mt-1 h-9 w-full border border-line bg-panel px-2 text-sm text-ink"
                value={voice}
                onChange={(event) => setVoice(event.target.value)}
                disabled={!selected}
              >
                {voices.length === 0 ? <option value="">选择模型后读取 manifest voices</option> : null}
                {voices.map((item) => <option key={item.id} value={item.id}>{item.id}</option>)}
              </select>
            </label>
          </div>

          <label className="mt-4 block">
            <span className="text-xs text-muted">合成文本</span>
            <textarea
              className="mt-1 min-h-28 w-full border border-line bg-panel p-3 text-sm leading-6 text-ink"
              value={input}
              onChange={(event) => setInput(event.target.value)}
            />
          </label>
          <p className="mt-1 text-xs text-muted">{inputLength} / 4096 code point；保留原始文本，不进行音频转码。</p>

          <label className="mt-4 block max-w-48">
            <span className="text-xs text-muted">速度（0.25–4）</span>
            <input
              aria-label="TTS 速度"
              type="number"
              min="0.25"
              max="4"
              step="0.05"
              className="mt-1 h-9 w-full border border-line bg-panel px-2 text-sm text-ink"
              value={speed}
              onChange={(event) => setSpeed(event.target.value)}
            />
          </label>

          {isFixture ? (
            <div className="mt-4 border-l-2 border-steel bg-canvas px-3 py-2 text-xs text-muted">
              当前选择的是 fixture-only 实现，生成信号仅用于验证编排，不代表真实合成质量。fixture 不保存文本或音频副本。
            </div>
          ) : null}

          <div className="mt-5">
            <Button size="sm" disabled={!selected || !voice || !input.trim() || inputLength > 4096 || !validSpeed || submitting} onClick={handleSubmit}>
              {submitting ? "合成中…" : "开始合成"}
            </Button>
          </div>

          {error ? <div role="alert" className="mt-4 border-l-2 border-error bg-canvas px-3 py-3 text-sm text-error">{error}</div> : null}

          {result && selected && result.metrics.instanceID === selected.runtime.model_instance_id ? (
            <div className="mt-5 border-t border-line pt-4">
              <h3 className="text-sm font-semibold text-ink">合成结果</h3>
              {result.metrics.implementation === "fixture-only" ? <p className="mt-1 text-xs text-muted">fixture-only 测试信号，不是真实 Kokoro 输出。</p> : null}
              <audio aria-label="合成 WAV" className="mt-3 w-full" controls preload="metadata" src={result.url} />
              <dl className="mt-4 grid grid-cols-2 gap-4 text-xs sm:grid-cols-3 lg:grid-cols-6">
                <SpeechMetric label="音频时长" value={`${(result.metrics.outputAudioMS / 1000).toFixed(2)} s`} />
                <SpeechMetric label="排队" value={`${result.metrics.queueMS} ms`} />
                <SpeechMetric label="推理" value={`${result.metrics.inferenceMS} ms`} />
                <SpeechMetric label="总耗时" value={`${result.metrics.totalMS} ms`} />
                <SpeechMetric label="实现" value={result.metrics.implementation} />
                <SpeechMetric label="实例" value={result.metrics.instanceID.slice(0, 8)} mono />
              </dl>
              <p className="mt-3 text-xs break-all text-muted">请求 ID：{result.metrics.requestID}</p>
              <p className="mt-1 font-mono text-xs break-all text-muted">SHA-256：{result.metrics.sha256}</p>
            </div>
          ) : null}
        </div>
      ) : null}
    </section>
  );
}

function SpeechMetric({ label, value, mono = false }: { label: string; value: string; mono?: boolean }) {
  return (
    <div>
      <dt className="text-muted">{label}</dt>
      <dd className={`mt-1 break-words text-ink ${mono ? "font-mono" : ""}`}>{value}</dd>
    </div>
  );
}
