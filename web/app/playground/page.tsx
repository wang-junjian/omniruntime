import { AppShell } from "@/components/app-shell";
import { Playground } from "@/components/playground";

export default function PlaygroundPage() {
  return (
    <AppShell
      section="playground"
      title="Playground"
      description="上传 16 kHz 单声道 16-bit PCM WAV 到已加载的 ASR 实例，查看真实识别文本和实测耗时。"
    >
      <Playground />
    </AppShell>
  );
}
