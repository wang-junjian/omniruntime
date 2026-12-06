"use client";

import { useEffect, useRef, useState } from "react";

import { Button } from "@/components/ui/button";

interface ModelImportProps {
  pending: boolean;
  error?: Error | null;
  onClose: () => void;
  onSubmit: (url: string) => void;
}

export function ModelImport({ pending, error, onClose, onSubmit }: ModelImportProps) {
  const dialogRef = useRef<HTMLDialogElement>(null);
  const [url, setURL] = useState("");
  const [validationError, setValidationError] = useState<string>();

  useEffect(() => {
    const dialog = dialogRef.current;
    if (!dialog) return;
    dialog.showModal();
    return () => {
      if (dialog.open) dialog.close();
    };
  }, []);

  return (
    <dialog
      ref={dialogRef}
      aria-labelledby="model-import-title"
      className="m-auto w-[min(38rem,calc(100vw-2rem))] max-w-none border border-line bg-panel p-0 text-ink shadow-2xl backdrop:bg-ink/40"
      onCancel={(event) => {
        event.preventDefault();
        if (!pending) onClose();
      }}
      onClick={(event) => {
        if (pending || event.target !== event.currentTarget) return;
        const bounds = event.currentTarget.getBoundingClientRect();
        if (event.clientX < bounds.left || event.clientX > bounds.right || event.clientY < bounds.top || event.clientY > bounds.bottom) {
          onClose();
        }
      }}
    >
      <form
        onSubmit={(event) => {
          event.preventDefault();
          const value = url.trim();
          try {
            const parsed = new URL(value);
            if (parsed.protocol !== "https:" && parsed.protocol !== "http:") throw new Error();
          } catch {
            setValidationError("请输入完整的 Hugging Face 或 ModelScope 模型地址。");
            return;
          }
          onSubmit(value);
        }}
      >
        <header className="border-b border-line px-6 py-5 sm:px-7">
          <h2 id="model-import-title" className="text-xl font-semibold tracking-tight">
            添加模型
          </h2>
          <p className="mt-1 text-sm leading-6 text-muted">只需一个仓库地址，其余配置由 OmniRuntime 自动识别。</p>
        </header>

        <div className="px-6 py-6 sm:px-7">
          {validationError || error ? (
            <div role="alert" className="mb-5 border-l-2 border-error bg-canvas px-4 py-3 text-sm leading-6 text-error">
              <strong className="font-semibold">无法添加该模型：</strong>
              {validationError ?? error?.message}
            </div>
          ) : null}

          <label htmlFor="model-repository-url" className="mb-2 block text-sm font-medium text-ink">
            Hugging Face / ModelScope 模型地址
          </label>
          <input
            id="model-repository-url"
            type="url"
            required
            autoFocus
            value={url}
            disabled={pending}
            onChange={(event) => {
              setURL(event.target.value);
              setValidationError(undefined);
            }}
            placeholder="https://huggingface.co/org/model"
            className="h-11 w-full border border-line bg-canvas px-3 font-mono text-sm text-ink outline-none placeholder:font-sans placeholder:text-muted/70 focus-visible:border-steel focus-visible:outline-2 focus-visible:outline-offset-1 focus-visible:outline-steel disabled:opacity-60"
          />
          <div className="mt-4 border-l-2 border-steel bg-steel-soft px-4 py-3 text-xs leading-5 text-muted">
            支持 GGUF、ONNX 和 MLX：自动识别 GGUF LLM、SenseVoice / Kokoro ONNX、VoxCPM2 MLX，生成运行所需文件清单、revision、许可证、大小和 SHA-256。GGUF 优先选择 Q4_K_M 并识别 mmproj 图像能力；不支持的架构或布局会说明具体原因。
          </div>
        </div>

        <footer className="flex items-center justify-end gap-2 border-t border-line bg-canvas px-6 py-4 sm:px-7">
          <Button type="button" variant="outline" onClick={onClose} disabled={pending}>
            取消
          </Button>
          <Button type="submit" disabled={pending}>
            {pending ? "正在识别仓库" : "识别并添加"}
          </Button>
        </footer>
      </form>
    </dialog>
  );
}
