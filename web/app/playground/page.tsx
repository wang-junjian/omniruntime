import { AppShell } from "@/components/app-shell";
import { ChatPlayground } from "@/components/chat-playground";
import { Playground } from "@/components/playground";
import { SpeechPlayground } from "@/components/speech-playground";

export default function PlaygroundPage() {
  return (
    <AppShell
      section="playground"
      title="Playground"
      description="向 LLM 实例发送文本和图片并查看流式回答，上传 WAV 到 ASR 实例，或向 TTS 实例提交文本并播放合成 WAV。"
    >
      <ChatPlayground />
      <Playground />
      <SpeechPlayground />
    </AppShell>
  );
}
