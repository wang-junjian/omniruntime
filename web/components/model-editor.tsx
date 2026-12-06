"use client";

import { useEffect, useRef, useState, type ComponentProps, type ReactNode } from "react";

import { Button } from "@/components/ui/button";
import { isRecord } from "@/lib/api";
import type { JsonValue, Manifest } from "@/lib/models";

interface ModelEditorProps {
  model?: Manifest;
  pending: boolean;
  error?: Error | null;
  onClose: () => void;
  onSubmit: (manifest: Manifest, originalID?: string) => void;
}

interface FileForm {
  path: string;
  sizeBytes: string;
  sha256: string;
}

interface ModelForm {
  id: string;
  name: string;
  capability: Manifest["capability"];
  runtime: Manifest["runtime"];
  implementation: string;
  layout: string;
  huggingface: string;
  modelscope: string;
  revision: string;
  streaming: boolean;
  voiceClone: boolean;
  languages: string;
  inputModalities: ("text" | "image")[];
  files: FileForm[];
  diskMB: string;
  ramMB: string;
  license: string;
  defaults: string;
  runtimeOptionsSchema: string;
  voices: string;
}

const inputClass =
  "h-10 w-full border border-line bg-panel px-3 text-sm text-ink outline-none placeholder:text-muted/70 focus-visible:border-steel focus-visible:outline-2 focus-visible:outline-offset-1 focus-visible:outline-steel disabled:cursor-not-allowed disabled:opacity-60";
const textareaClass =
  "min-h-24 w-full resize-y border border-line bg-panel px-3 py-2 font-mono text-xs leading-5 text-ink outline-none placeholder:text-muted/70 focus-visible:border-steel focus-visible:outline-2 focus-visible:outline-offset-1 focus-visible:outline-steel";

export function ModelEditor({ model, pending, error, onClose, onSubmit }: ModelEditorProps) {
  const dialogRef = useRef<HTMLDialogElement>(null);
  const [form, setForm] = useState<ModelForm>(() => makeForm(model));
  const [validationError, setValidationError] = useState<string>();

  useEffect(() => {
    const dialog = dialogRef.current;
    if (!dialog) return;
    dialog.showModal();
    return () => {
      if (dialog.open) dialog.close();
    };
  }, []);

  const update = <Key extends keyof ModelForm>(key: Key, value: ModelForm[Key]) => {
    setForm((current) => ({ ...current, [key]: value }));
    setValidationError(undefined);
  };
  const updateFile = (index: number, key: keyof FileForm, value: string) => {
    setForm((current) => ({
      ...current,
      files: current.files.map((file, fileIndex) => (fileIndex === index ? { ...file, [key]: value } : file)),
    }));
    setValidationError(undefined);
  };

  return (
    <dialog
      ref={dialogRef}
      aria-labelledby="model-editor-title"
      className="m-auto w-[min(60rem,calc(100vw-2rem))] max-w-none border border-line bg-panel p-0 text-ink shadow-2xl backdrop:bg-ink/40"
      onCancel={(event) => {
        event.preventDefault();
        if (!pending) onClose();
      }}
      onClick={(event) => {
        if (pending || event.target !== event.currentTarget) return;
        const bounds = event.currentTarget.getBoundingClientRect();
        if (
          event.clientX < bounds.left ||
          event.clientX > bounds.right ||
          event.clientY < bounds.top ||
          event.clientY > bounds.bottom
        ) {
          onClose();
        }
      }}
    >
      <form
        className="flex max-h-[92dvh] flex-col"
        onSubmit={(event) => {
          event.preventDefault();
          try {
            onSubmit(toManifest(form), model?.id);
          } catch (caught) {
            setValidationError(caught instanceof Error ? caught.message : "模型配置无效。");
          }
        }}
      >
        <header className="flex items-start justify-between gap-4 border-b border-line px-5 py-5 sm:px-7">
          <div>
            <h2 id="model-editor-title" className="text-xl font-semibold tracking-tight">
              {model ? "编辑模型配置" : "创建模型"}
            </h2>
            <p className="mt-1 text-sm leading-6 text-muted">
              {model ? `正在配置 ${model.id}，模型 ID 保持不变。` : "注册一个可下载、校验和加载的本地模型。"}
            </p>
          </div>
          <Button variant="ghost" size="sm" onClick={onClose} disabled={pending} aria-label="关闭模型配置">
            关闭
          </Button>
        </header>

        <div className="min-h-0 flex-1 overflow-y-auto px-5 py-6 sm:px-7">
          {validationError || error ? (
            <div role="alert" className="mb-6 border-l-2 border-error bg-canvas px-4 py-3 text-sm leading-6 text-error">
              {validationError ?? error?.message}
            </div>
          ) : null}

          <FormSection title="基本信息" description="模型 ID 同时用于 manifest 文件名和本地模型目录，只能包含字母、数字、点、下划线和连字符。">
            <div className="grid gap-4 sm:grid-cols-2">
              <TextField
                id="model-id"
                label="模型 ID"
                required
                value={form.id}
                readOnly={model !== undefined}
                aria-readonly={model !== undefined}
                placeholder="例如 qwen3.5-0.8b-q4_0-gguf"
                onChange={(event) => update("id", event.target.value)}
              />
              <TextField
                id="model-name"
                label="显示名称"
                required
                autoFocus={model === undefined}
                value={form.name}
                placeholder="例如 Qwen3.5 0.8B"
                onChange={(event) => update("name", event.target.value)}
              />
              <SelectField
                id="model-capability"
                label="能力"
                value={form.capability}
                onChange={(event) => update("capability", event.target.value as Manifest["capability"])}
              >
                <option value="llm">LLM 文本 / 多模态</option>
                <option value="asr">ASR 语音识别</option>
                <option value="tts">TTS 语音合成</option>
                <option value="vad">VAD 语音活动检测</option>
                <option value="diarization">说话人分离</option>
                <option value="punctuation">标点恢复</option>
                <option value="enhancement">语音增强</option>
                <option value="separation">音源分离</option>
              </SelectField>
              <SelectField
                id="model-runtime"
                label="Runtime"
                value={form.runtime}
                onChange={(event) => update("runtime", event.target.value as Manifest["runtime"])}
              >
                <option value="gguf">GGUF / llama.cpp</option>
                <option value="onnx">ONNX</option>
                <option value="mlx">MLX</option>
              </SelectField>
              <TextField
                id="model-implementation"
                label="实现"
                required
                value={form.implementation}
                placeholder="llama.cpp"
                onChange={(event) => update("implementation", event.target.value)}
              />
              <TextField
                id="model-layout"
                label="文件布局"
                required
                value={form.layout}
                placeholder="gguf-single-file"
                onChange={(event) => {
                  const layout = event.target.value;
                  setForm((current) => ({
                    ...current,
                    layout,
                    inputModalities:
                      layout === "gguf-multimodal" && current.inputModalities.length === 0
                        ? ["text", "image"]
                        : current.inputModalities,
                  }));
                  setValidationError(undefined);
                }}
              />
              <TextField
                id="model-license"
                label="许可证"
                required
                value={form.license}
                placeholder="Apache-2.0"
                onChange={(event) => update("license", event.target.value)}
              />
            </div>
          </FormSection>

          <FormSection title="下载来源" description="至少填写一个上游仓库。revision 应使用固定提交哈希，保证下载内容可复现。">
            <div className="grid gap-4 sm:grid-cols-2">
              <TextField
                id="model-huggingface"
                label="Hugging Face 仓库"
                value={form.huggingface}
                placeholder="org/repository"
                onChange={(event) => update("huggingface", event.target.value)}
              />
              <TextField
                id="model-modelscope"
                label="ModelScope 仓库"
                value={form.modelscope}
                placeholder="org/repository"
                onChange={(event) => update("modelscope", event.target.value)}
              />
              <TextField
                id="model-revision"
                label="固定 revision"
                required
                value={form.revision}
                placeholder="40 位提交哈希"
                onChange={(event) => update("revision", event.target.value)}
              />
            </div>
          </FormSection>

          <FormSection title="能力声明" description="这些信息会展示在模型清单，并决定推理接口接受的输入类型。">
            <div className="grid gap-4 sm:grid-cols-2">
              <TextField
                id="model-languages"
                label="语言（逗号分隔）"
                value={form.languages}
                placeholder="zh, en"
                onChange={(event) => update("languages", event.target.value)}
              />
              <div className="flex flex-wrap items-center gap-5 pt-1 sm:pt-7">
                <CheckboxField
                  id="model-streaming"
                  label="支持流式输出"
                  checked={form.streaming}
                  onChange={(event) => update("streaming", event.target.checked)}
                />
                <CheckboxField
                  id="model-voice-clone"
                  label="支持声音克隆"
                  checked={form.voiceClone}
                  onChange={(event) => update("voiceClone", event.target.checked)}
                />
              </div>
            </div>
            {form.layout === "gguf-multimodal" ? (
              <fieldset className="mt-4">
                <legend className="text-xs font-medium text-muted">输入模态（多模态 GGUF 必须同时支持文本和图像）</legend>
                <div className="mt-2 flex gap-5">
                  {(["text", "image"] as const).map((modality) => (
                    <CheckboxField
                      key={modality}
                      id={`model-modality-${modality}`}
                      label={modality === "text" ? "文本" : "图像"}
                      checked={form.inputModalities.includes(modality)}
                      onChange={(event) =>
                        update(
                          "inputModalities",
                          event.target.checked
                            ? [...form.inputModalities, modality]
                            : form.inputModalities.filter((item) => item !== modality),
                        )
                      }
                    />
                  ))}
                </div>
              </fieldset>
            ) : null}
            {form.capability === "tts" ? (
              <TextAreaField
                id="model-voices"
                label="TTS voices（JSON 数组）"
                className="mt-4"
                value={form.voices}
                onChange={(event) => update("voices", event.target.value)}
                spellCheck={false}
              />
            ) : null}
          </FormSection>

          <FormSection title="模型文件与完整性" description="每个文件都需要上游相对路径、准确字节数和小写 SHA-256；下载后会按这些值重新校验。">
            <ul className="space-y-4">
              {form.files.map((file, index) => (
                <li key={index} className="border border-line bg-canvas p-4">
                  <div className="mb-3 flex items-center justify-between gap-3">
                    <h4 className="text-xs font-semibold text-ink">文件 {index + 1}</h4>
                    <Button
                      variant="ghost"
                      size="sm"
                      disabled={form.files.length === 1}
                      onClick={() => {
                        update(
                          "files",
                          form.files.filter((_, fileIndex) => fileIndex !== index),
                        );
                      }}
                    >
                      移除
                    </Button>
                  </div>
                  <TextField
                    id={`model-file-path-${index}`}
                    label="相对路径"
                    required
                    value={file.path}
                    placeholder="model.gguf"
                    onChange={(event) => updateFile(index, "path", event.target.value)}
                  />
                  <div className="mt-3 grid gap-3 sm:grid-cols-[10rem_minmax(0,1fr)]">
                    <TextField
                      id={`model-file-size-${index}`}
                      label="字节数"
                      required
                      type="number"
                      min="1"
                      step="1"
                      value={file.sizeBytes}
                      onChange={(event) => updateFile(index, "sizeBytes", event.target.value)}
                    />
                    <TextField
                      id={`model-file-sha-${index}`}
                      label="SHA-256"
                      required
                      value={file.sha256}
                      placeholder="64 位小写十六进制"
                      onChange={(event) => updateFile(index, "sha256", event.target.value)}
                    />
                  </div>
                </li>
              ))}
            </ul>
            <Button
              variant="outline"
              size="sm"
              className="mt-4"
              onClick={() => update("files", [...form.files, { path: "", sizeBytes: "", sha256: "" }])}
            >
              添加文件
            </Button>
          </FormSection>

          <FormSection title="运行配置" description="资源信息用于展示容量需求；高级参数必须是合法 JSON，保存时会再次由服务端严格校验。">
            <div className="grid gap-4 sm:grid-cols-2">
              <TextField
                id="model-disk"
                label="磁盘需求（MiB）"
                required
                type="number"
                min="1"
                step="1"
                value={form.diskMB}
                onChange={(event) => update("diskMB", event.target.value)}
              />
              <TextField
                id="model-ram"
                label="内存需求（MiB，可选）"
                type="number"
                min="0"
                step="1"
                value={form.ramMB}
                onChange={(event) => update("ramMB", event.target.value)}
              />
            </div>
            <TextAreaField
              id="model-defaults"
              label="默认运行参数 defaults（JSON 对象）"
              className="mt-4"
              value={form.defaults}
              onChange={(event) => update("defaults", event.target.value)}
              spellCheck={false}
            />
            <TextAreaField
              id="model-runtime-schema"
              label="运行参数定义 runtime_options_schema（JSON 对象）"
              className="mt-4"
              value={form.runtimeOptionsSchema}
              onChange={(event) => update("runtimeOptionsSchema", event.target.value)}
              spellCheck={false}
            />
          </FormSection>
        </div>

        <footer className="flex flex-wrap items-center justify-between gap-3 border-t border-line bg-canvas px-5 py-4 sm:px-7">
          <p className="text-xs leading-5 text-muted">保存后立即更新注册表，并写入对应模型的 manifest 文件。</p>
          <div className="flex gap-2">
            <Button variant="outline" onClick={onClose} disabled={pending}>
              取消
            </Button>
            <Button type="submit" disabled={pending}>
              {pending ? "正在保存" : model ? "保存配置" : "创建模型"}
            </Button>
          </div>
        </footer>
      </form>
    </dialog>
  );
}

function makeForm(model?: Manifest): ModelForm {
  if (!model) {
    return {
      id: "",
      name: "",
      capability: "llm",
      runtime: "gguf",
      implementation: "llama.cpp",
      layout: "gguf-single-file",
      huggingface: "",
      modelscope: "",
      revision: "",
      streaming: true,
      voiceClone: false,
      languages: "zh, en",
      inputModalities: ["text", "image"],
      files: [{ path: "model.gguf", sizeBytes: "", sha256: "" }],
      diskMB: "",
      ramMB: "",
      license: "",
      defaults: JSON.stringify({ context_size: 4096 }, null, 2),
      runtimeOptionsSchema: "{}",
      voices: JSON.stringify([{ id: "default", speaker_id: 0 }], null, 2),
    };
  }
  return {
    id: model.id,
    name: model.name,
    capability: model.capability,
    runtime: model.runtime,
    implementation: model.implementation,
    layout: model.layout,
    huggingface: model.source.huggingface ?? "",
    modelscope: model.source.modelscope ?? "",
    revision: model.source.revision,
    streaming: model.capabilities.streaming,
    voiceClone: model.capabilities.voice_clone,
    languages: model.capabilities.languages.join(", "),
    inputModalities: model.capabilities.input_modalities ?? [],
    files: model.files.map((path) => ({
      path,
      sizeBytes: String(model.file_integrity[path].size_bytes),
      sha256: model.file_integrity[path].sha256,
    })),
    diskMB: String(model.resources.disk_mb),
    ramMB: model.resources.ram_mb === undefined ? "" : String(model.resources.ram_mb),
    license: model.license,
    defaults: JSON.stringify(model.defaults, null, 2),
    runtimeOptionsSchema: JSON.stringify(model.runtime_options_schema, null, 2),
    voices: JSON.stringify(model.capabilities.voices ?? [{ id: "default", speaker_id: 0 }], null, 2),
  };
}

function toManifest(form: ModelForm): Manifest {
  const id = form.id.trim();
  if (!/^[A-Za-z0-9][A-Za-z0-9._-]*$/.test(id) || id === "." || id === "..") {
    throw new Error("模型 ID 格式无效，只能使用字母、数字、点、下划线和连字符。");
  }
  if (!form.huggingface.trim() && !form.modelscope.trim()) {
    throw new Error("至少填写一个 Hugging Face 或 ModelScope 仓库。");
  }
  if (form.files.length === 0) throw new Error("至少声明一个模型文件。");
  const files = form.files.map((file) => file.path.trim());
  if (files.some((path) => !path)) throw new Error("模型文件路径不能为空。");
  if (new Set(files).size !== files.length) throw new Error("模型文件路径不能重复。");
  const fileIntegrity: Manifest["file_integrity"] = {};
  form.files.forEach((file, index) => {
    const size = Number(file.sizeBytes);
    if (!Number.isSafeInteger(size) || size <= 0) throw new Error(`文件 ${index + 1} 的字节数必须是正整数。`);
    const sha256 = file.sha256.trim();
    if (!/^[0-9a-f]{64}$/.test(sha256)) throw new Error(`文件 ${index + 1} 的 SHA-256 必须是 64 位小写十六进制。`);
    fileIntegrity[files[index]] = { size_bytes: size, sha256 };
  });
  if (form.layout === "gguf-multimodal" && (!form.inputModalities.includes("text") || !form.inputModalities.includes("image"))) {
    throw new Error("多模态 GGUF 必须同时声明文本和图像输入。");
  }
  const diskMB = positiveInteger(form.diskMB, "磁盘需求");
  const ramMB = form.ramMB.trim() ? nonNegativeInteger(form.ramMB, "内存需求") : undefined;
  const source: Manifest["source"] = { revision: form.revision.trim() };
  if (form.huggingface.trim()) source.huggingface = form.huggingface.trim();
  if (form.modelscope.trim()) source.modelscope = form.modelscope.trim();
  const voices = form.capability === "tts" ? parseVoices(form.voices) : undefined;
  return {
    id,
    name: form.name.trim(),
    capability: form.capability,
    runtime: form.runtime,
    implementation: form.implementation.trim(),
    layout: form.layout.trim(),
    source,
    files,
    file_integrity: fileIntegrity,
    capabilities: {
      streaming: form.streaming,
      languages: [...new Set(form.languages.split(",").map((language) => language.trim()).filter(Boolean))],
      voice_clone: form.voiceClone,
      input_modalities: form.layout === "gguf-multimodal" ? form.inputModalities : undefined,
      voices,
    },
    defaults: parseObject(form.defaults, "defaults"),
    runtime_options_schema: parseObject(form.runtimeOptionsSchema, "runtime_options_schema") as Manifest["runtime_options_schema"],
    resources: { disk_mb: diskMB, ram_mb: ramMB },
    license: form.license.trim(),
  };
}

function parseObject(value: string, label: string): Record<string, JsonValue> {
  let parsed: unknown;
  try {
    parsed = JSON.parse(value);
  } catch {
    throw new Error(`${label} 不是合法 JSON。`);
  }
  if (!isRecord(parsed)) throw new Error(`${label} 必须是 JSON 对象。`);
  return parsed as Record<string, JsonValue>;
}

function parseVoices(value: string): { id: string; speaker_id: number }[] {
  let parsed: unknown;
  try {
    parsed = JSON.parse(value);
  } catch {
    throw new Error("voices 不是合法 JSON。");
  }
  if (!Array.isArray(parsed) || parsed.length === 0) throw new Error("TTS 模型至少需要一个 voice。");
  return parsed as { id: string; speaker_id: number }[];
}

function positiveInteger(value: string, label: string): number {
  const parsed = Number(value);
  if (!Number.isSafeInteger(parsed) || parsed <= 0) throw new Error(`${label}必须是正整数。`);
  return parsed;
}

function nonNegativeInteger(value: string, label: string): number {
  const parsed = Number(value);
  if (!Number.isSafeInteger(parsed) || parsed < 0) throw new Error(`${label}必须是非负整数。`);
  return parsed;
}

function FormSection({ title, description, children }: { title: string; description: string; children: ReactNode }) {
  return (
    <section className="border-t border-line py-6 first:border-t-0 first:pt-0 last:pb-0">
      <h3 className="text-sm font-semibold text-ink">{title}</h3>
      <p className="mt-1 mb-4 max-w-3xl text-xs leading-5 text-muted">{description}</p>
      {children}
    </section>
  );
}

function TextField({ label, id, ...props }: ComponentProps<"input"> & { label: string; id: string }) {
  return (
    <div>
      <label htmlFor={id} className="mb-1.5 block text-xs font-medium text-muted">
        {label}
      </label>
      <input id={id} className={inputClass} {...props} />
    </div>
  );
}

function SelectField({ label, id, children, ...props }: ComponentProps<"select"> & { label: string; id: string }) {
  return (
    <div>
      <label htmlFor={id} className="mb-1.5 block text-xs font-medium text-muted">
        {label}
      </label>
      <select id={id} className={inputClass} {...props}>
        {children}
      </select>
    </div>
  );
}

function TextAreaField({ label, id, className = "", ...props }: ComponentProps<"textarea"> & { label: string; id: string }) {
  return (
    <div className={className}>
      <label htmlFor={id} className="mb-1.5 block text-xs font-medium text-muted">
        {label}
      </label>
      <textarea id={id} className={textareaClass} {...props} />
    </div>
  );
}

function CheckboxField({ label, id, ...props }: ComponentProps<"input"> & { label: string; id: string }) {
  return (
    <label htmlFor={id} className="flex min-h-9 cursor-pointer items-center gap-2 text-sm text-ink">
      <input id={id} type="checkbox" className="h-4 w-4 accent-steel" {...props} />
      {label}
    </label>
  );
}
