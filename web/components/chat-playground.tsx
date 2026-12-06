/* eslint-disable @next/next/no-img-element */
"use client";

import { useQuery } from "@tanstack/react-query";
import Link from "next/link";
import { useEffect, useRef, useState } from "react";

import { Button } from "@/components/ui/button";
import { streamChat, type ChatMessage } from "@/lib/chat";
import { fetchModels } from "@/lib/models";

const MAX_IMAGE_BYTES = 8 * 1024 * 1024;

export function ChatPlayground() {
  const modelsQuery = useQuery({ queryKey: ["models"], queryFn: fetchModels });
  const [selectedModel, setSelectedModel] = useState("");
  const [input, setInput] = useState("你好，请用一句话介绍自己。");
  const [image, setImage] = useState<File | null>(null);
  const [imageURL, setImageURL] = useState<string | null>(null);
  const [answer, setAnswer] = useState("");
  const [error, setError] = useState<string | null>(null);
  const [submitting, setSubmitting] = useState(false);
  const activeRef = useRef<AbortController | null>(null);
  const mountedRef = useRef(true);
  const imageURLRef = useRef<string | null>(null);

  const readyModels = (modelsQuery.data?.models ?? []).filter(
    (model) => model.manifest.capability === "llm" && model.manifest.runtime === "gguf" && model.runtime.status === "ready",
  );
  const selected = readyModels.find((model) => model.manifest.id === selectedModel);
  const supportsImage = selected?.manifest.capabilities.input_modalities?.includes("image") ?? false;
  const isFixture = selected?.manifest.implementation === "fixture-only";

  const clearImage = () => {
    if (imageURLRef.current) URL.revokeObjectURL(imageURLRef.current);
    imageURLRef.current = null;
    setImage(null);
    setImageURL(null);
  };

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      activeRef.current?.abort();
      if (imageURLRef.current) URL.revokeObjectURL(imageURLRef.current);
    };
  }, []);

  useEffect(() => {
    if (selectedModel && !selected) {
      activeRef.current?.abort();
      activeRef.current = null;
      queueMicrotask(() => {
        if (mountedRef.current) {
          setSubmitting(false);
          setAnswer("");
        }
      });
    }
  }, [selected, selectedModel]);

  const selectImage = (file: File | null) => {
    setError(null);
    clearImage();
    if (!file) return;
    if (file.type !== "image/png" && file.type !== "image/jpeg") {
      setError("请选择 PNG 或 JPEG 图片。");
      return;
    }
    if (file.size < 1 || file.size > MAX_IMAGE_BYTES) {
      setError("图片必须非空且不超过 8 MiB。");
      return;
    }
    const url = URL.createObjectURL(file);
    imageURLRef.current = url;
    setImage(file);
    setImageURL(url);
  };

  const handleSubmit = async () => {
    if (!selected || submitting || (!input.trim() && !image)) return;
    activeRef.current?.abort();
    const controller = new AbortController();
    activeRef.current = controller;
    setSubmitting(true);
    setError(null);
    setAnswer("");
    try {
      let content: ChatMessage["content"] = input;
      if (image) {
        const dataURL = await readImage(image);
        content = [
          { type: "image_url", image_url: { url: dataURL } },
          { type: "text", text: input },
        ];
      }
      await streamChat({
        model: selected.manifest.id,
        messages: [{ role: "user", content }],
        maxTokens: 256,
        signal: controller.signal,
        onDelta: (delta) => {
          if (mountedRef.current && activeRef.current === controller) setAnswer((current) => current + delta);
        },
      });
    } catch (err) {
      if (mountedRef.current && activeRef.current === controller && !controller.signal.aborted) {
        setError(err instanceof Error ? err.message : "聊天请求失败。");
      }
    } finally {
      if (mountedRef.current && activeRef.current === controller) {
        activeRef.current = null;
        setSubmitting(false);
      }
    }
  };

  return (
    <section aria-label="LLM Playground" className="px-5 py-6 sm:px-8 lg:px-10">
      <div className="mb-4">
        <h2 className="text-base font-semibold text-ink">文本与图像对话</h2>
        <p className="mt-1 text-sm text-muted">向已加载 GGUF LLM 发送文本；多模态模型还可以附加一张图片。回答通过 stream:true 实时显示。</p>
      </div>
      {modelsQuery.data && readyModels.length === 0 ? (
        <div className="border-y border-line bg-panel px-5 py-10">
          <h3 className="text-sm font-semibold text-ink">没有已加载的 LLM 模型</h3>
          <p className="mt-2 text-sm leading-6 text-muted">
            请先到 <Link href="/" className="text-steel underline">我的模型</Link> 下载并加载一个 GGUF LLM 模型。
          </p>
        </div>
      ) : null}

      {readyModels.length > 0 ? (
        <div className="border-y border-line bg-panel p-5 sm:p-6">
          <label className="block">
            <span className="text-xs text-muted">LLM 模型</span>
            <select
              aria-label="LLM 模型"
              className="mt-1 h-9 w-full border border-line bg-panel px-2 text-sm text-ink"
              value={selectedModel}
              onChange={(event) => {
                activeRef.current?.abort();
                activeRef.current = null;
                setSubmitting(false);
                setSelectedModel(event.target.value);
                setAnswer("");
                setError(null);
                clearImage();
              }}
            >
              <option value="">选择已加载模型</option>
              {readyModels.map((model) => (
                <option key={model.manifest.id} value={model.manifest.id}>{model.manifest.name}</option>
              ))}
            </select>
          </label>

          <label className="mt-4 block">
            <span className="text-xs text-muted">消息</span>
            <textarea
              aria-label="聊天消息"
              className="mt-1 min-h-28 w-full border border-line bg-panel p-3 text-sm leading-6 text-ink"
              value={input}
              onChange={(event) => setInput(event.target.value)}
              placeholder={supportsImage ? "输入问题，也可以附加一张图片" : "输入文本消息"}
            />
          </label>

          {selected && supportsImage ? (
            <div className="mt-4">
              <label className="block">
                <span className="text-xs text-muted">图片（可选）</span>
                <input
                  aria-label="聊天图片"
                  type="file"
                  accept=".png,.jpg,.jpeg,image/png,image/jpeg"
                  className="mt-1 block w-full text-sm text-ink file:mr-3 file:border file:border-line file:bg-panel file:px-3 file:py-1.5 file:text-sm file:text-ink"
                  onChange={(event) => selectImage(event.target.files?.[0] ?? null)}
                />
              </label>
              <p className="mt-2 text-xs text-muted">支持 PNG/JPEG，最大 8 MiB；图片只随本次请求发送。</p>
              {imageURL ? (
                <div className="mt-3 flex items-start gap-3">
                  <img src={imageURL} alt="待发送图片预览" className="max-h-48 max-w-full border border-line object-contain" />
                  <Button type="button" size="sm" variant="outline" disabled={submitting} onClick={clearImage}>移除图片</Button>
                </div>
              ) : null}
            </div>
          ) : null}

          {isFixture ? (
            <div className="mt-4 border-l-2 border-steel bg-canvas px-3 py-2 text-xs text-muted">
              当前选择的是 fixture-only 实现，返回文本仅用于验证编排，不代表真实推理质量。
            </div>
          ) : null}

          <div className="mt-5 flex gap-2">
            <Button size="sm" disabled={!selected || submitting || (!input.trim() && !image)} onClick={handleSubmit}>
              {submitting ? "生成中…" : "发送消息"}
            </Button>
            {submitting ? <Button size="sm" variant="outline" onClick={() => activeRef.current?.abort()}>取消生成</Button> : null}
          </div>

          {error ? (
            <div role="alert" className="mt-4 border-l-2 border-error bg-canvas px-3 py-3 text-sm text-error">{error}</div>
          ) : null}

          {answer || submitting ? (
            <div className="mt-5 border-t border-line pt-4">
              <h3 className="text-sm font-semibold text-ink">模型回答</h3>
              <pre aria-live="polite" className="mt-3 max-h-96 min-h-16 overflow-auto border border-line bg-canvas p-4 font-sans text-sm leading-6 break-words whitespace-pre-wrap text-ink">
                {answer}
              </pre>
            </div>
          ) : null}
        </div>
      ) : null}
    </section>
  );
}

function readImage(file: File): Promise<string> {
  return new Promise((resolve, reject) => {
    const reader = new FileReader();
    reader.addEventListener("load", () => {
      if (typeof reader.result === "string") resolve(reader.result);
      else reject(new Error("无法读取图片。"));
    });
    reader.addEventListener("error", () => reject(new Error("无法读取图片。")));
    reader.readAsDataURL(file);
  });
}
