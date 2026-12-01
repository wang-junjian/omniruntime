import { AppShell } from "@/components/app-shell";
import { ModelList } from "@/components/model-list";

export default function Home() {
  return (
    <AppShell
      section="models"
      title="我的模型"
      description="下载 manifest 固定 revision 的模型文件，按实际大小和 SHA-256 校验，并管理真实下载与删除任务。"
    >
      <ModelList />
    </AppShell>
  );
}
