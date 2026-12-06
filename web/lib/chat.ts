import { isRecord } from "@/lib/api";

export type ChatContentPart =
  | { type: "text"; text: string }
  | { type: "image_url"; image_url: { url: string } };

export interface ChatMessage {
  role: "system" | "developer" | "user" | "assistant";
  content: string | ChatContentPart[];
}

interface StreamChatOptions {
  model: string;
  messages: ChatMessage[];
  maxTokens?: number;
  signal: AbortSignal;
  onDelta: (text: string) => void;
}

export async function streamChat({ model, messages, maxTokens = 256, signal, onDelta }: StreamChatOptions): Promise<string> {
  let response: Response;
  try {
    response = await fetch("/v1/chat/completions", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ model, messages, stream: true, max_tokens: maxTokens }),
      cache: "no-store",
      signal,
    });
  } catch (error) {
    if (signal.aborted) throw error;
    throw new Error("无法连接 OmniRuntime 服务。请确认 Go 和 Web 服务已启动。");
  }
  if (!response.ok) {
    const payload: unknown = await response.json().catch(() => null);
    const message = isRecord(payload) && isRecord(payload.error) && typeof payload.error.message === "string"
      ? payload.error.message
      : `聊天请求失败，HTTP ${response.status}。`;
    throw new Error(message);
  }
  if (!response.body) throw new Error("聊天响应没有可读流。");

  const reader = response.body.getReader();
  const decoder = new TextDecoder();
  let buffer = "";
  let result = "";
  let finished = false;
  try {
    while (!finished) {
      const { value, done } = await reader.read();
      buffer += decoder.decode(value, { stream: !done });
      if (done) buffer += "\n\n";
      let boundary = buffer.search(/\r?\n\r?\n/);
      while (boundary >= 0) {
        const separator = buffer.slice(boundary).match(/^\r?\n\r?\n/)?.[0] ?? "\n\n";
        const event = buffer.slice(0, boundary);
        buffer = buffer.slice(boundary + separator.length);
        const data = event.split(/\r?\n/).filter((line) => line.startsWith("data:")).map((line) => line.slice(5).trimStart()).join("\n");
        if (data === "[DONE]") {
          finished = true;
          break;
        }
        if (data) {
          const payload: unknown = JSON.parse(data);
          if (isRecord(payload) && isRecord(payload.error) && typeof payload.error.message === "string") {
            throw new Error(payload.error.message);
          }
          const delta = readDelta(payload);
          if (delta) {
            result += delta;
            onDelta(delta);
          }
        }
        boundary = buffer.search(/\r?\n\r?\n/);
      }
      if (done) break;
    }
  } finally {
    await reader.cancel().catch(() => undefined);
  }
  if (!finished) throw new Error("聊天流在 [DONE] 前结束。");
  return result;
}

function readDelta(payload: unknown): string {
  if (!isRecord(payload) || !Array.isArray(payload.choices) || payload.choices.length !== 1) {
    throw new Error("聊天流返回了无法识别的数据。");
  }
  const choice = payload.choices[0];
  if (!isRecord(choice) || !isRecord(choice.delta)) throw new Error("聊天流缺少 choice delta。");
  const content = choice.delta.content;
  if (content === undefined) return "";
  if (typeof content !== "string") throw new Error("聊天流 content 不是字符串。");
  return content;
}
