import { AppShell } from "@/components/app-shell";
import { ModelList } from "@/components/model-list";

export default function Home() {
  return (
    <AppShell
      section="models"
      title="我的模型"
      description="粘贴仓库地址即可自动识别模型，查看独立模型卡片和调用 API，并管理下载、校验、加载与运行状态。"
    >
      <ModelList />
    </AppShell>
  );
}
