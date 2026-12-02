import { AppShell } from "@/components/app-shell";
import { Playground } from "@/components/playground";
import { SpeechPlayground } from "@/components/speech-playground";

export default function PlaygroundPage() {
  return (
    <AppShell
      section="playground"
      title="Playground"
      description="上传 WAV 到 ASR 实例，或向 TTS 实例提交文本并播放合成 WAV。两个区域共享同源服务，但保留独立表单状态。"
    >
      <Playground />
      <SpeechPlayground />
    </AppShell>
  );
}
