import { AppShell } from "@/components/app-shell";
import { TaskList } from "@/components/task-list";

export default function TasksPage() {
  return (
    <AppShell
      section="tasks"
      title="任务"
      description="查看持久化下载和删除任务的真实进度、字节数与错误。断线后通过 REST 重新同步，不靠事件回放恢复状态。"
    >
      <TaskList />
    </AppShell>
  );
}
