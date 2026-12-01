"use client";

import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";

import { Button } from "@/components/ui/button";
import { formatBytes, formatDate } from "@/lib/format";
import { upsertTask } from "@/lib/task-cache";
import { cancelTask, fetchTasks, type TaskKind, type TaskStatus } from "@/lib/tasks";

export function TaskList() {
  const queryClient = useQueryClient();
  const tasksQuery = useQuery({ queryKey: ["tasks"], queryFn: fetchTasks });
  const cancelMutation = useMutation({
    mutationFn: cancelTask,
    onSuccess: (task) => {
      upsertTask(queryClient, task);
      if (task.status === "cancelled") {
        void queryClient.invalidateQueries({ queryKey: ["models"] });
      }
    },
  });

  return (
    <section aria-label="任务清单" aria-busy={tasksQuery.isFetching} className="px-5 py-6 sm:px-8 lg:px-10">
      <div className="mb-5 flex min-h-9 items-center justify-between gap-4">
        <p className="text-sm text-muted" aria-live="polite">
          {tasksQuery.data ? `${tasksQuery.data.tasks.length} 个持久化任务，按创建时间倒序` : "正在读取任务"}
        </p>
        <Button variant="outline" size="sm" disabled={tasksQuery.isFetching} onClick={() => void tasksQuery.refetch()}>
          {tasksQuery.isFetching ? "正在获取" : "通过 REST 同步"}
        </Button>
      </div>

      {tasksQuery.isPending ? (
        <div role="status" className="border-y border-line bg-panel px-5 py-12 text-sm text-muted">正在读取任务文件对应的真实状态。</div>
      ) : null}

      {tasksQuery.isError ? (
        <div role="alert" className="border-y border-error/30 bg-panel px-5 py-6">
          <h2 className="text-sm font-semibold text-error">无法读取任务</h2>
          <p className="mt-2 text-sm text-muted">{errorMessage(tasksQuery.error)}</p>
          <Button variant="outline" size="sm" className="mt-4" onClick={() => void tasksQuery.refetch()}>重试请求</Button>
        </div>
      ) : null}

      {cancelMutation.isError ? (
        <div role="alert" className="mb-4 border-y border-error/30 bg-panel px-5 py-4 text-sm text-error">
          取消失败：{errorMessage(cancelMutation.error)}
        </div>
      ) : null}

      {tasksQuery.data && !tasksQuery.isError && tasksQuery.data.tasks.length === 0 ? (
        <div className="border-y border-line bg-panel px-5 py-12 text-sm text-muted">尚无下载、删除、加载或卸载任务。</div>
      ) : null}

      {tasksQuery.data && !tasksQuery.isError && tasksQuery.data.tasks.length > 0 ? (
        <ul className="border-y border-line bg-panel">
          {tasksQuery.data.tasks.map((task) => {
            const cancellable = task.status === "queued" || task.status === "running";
            return (
              <li key={task.id} className="border-t border-line px-5 py-5 first:border-t-0 sm:px-6">
                <div className="flex flex-wrap items-start justify-between gap-3">
                  <div className="min-w-0">
                    <h2 className="text-sm font-semibold text-ink">
                      {taskKindLabel(task.kind)} · {statusLabel(task.status)}
                    </h2>
                    <code className="mt-1 block font-mono text-xs break-all text-muted">{task.id}</code>
                  </div>
                  {cancellable ? (
                    <Button variant="outline" size="sm" disabled={cancelMutation.isPending} onClick={() => cancelMutation.mutate(task.id)}>
                      取消任务
                    </Button>
                  ) : null}
                </div>

                <dl className="mt-4 grid gap-4 text-xs sm:grid-cols-2 lg:grid-cols-4">
                  <TaskFact label="模型" value={task.model_id} mono />
                  <TaskFact label="进度" value={`${Math.floor(task.progress * 100)}%`} />
                  <TaskFact label="字节" value={`${formatBytes(task.bytes_done)} / ${formatBytes(task.bytes_total)}`} />
                  <TaskFact label="创建时间" value={formatDate(task.created_at)} />
                </dl>
                {task.status === "queued" || task.status === "running" ? (
                  <progress aria-label={`任务 ${task.id} 进度`} className="mt-4 h-2 w-full accent-steel" max={1} value={task.progress} />
                ) : null}
                <p className="mt-3 text-xs text-muted">更新时间：{formatDate(task.updated_at)}</p>
                {task.error ? (
                  <div role="alert" className="mt-3 border-l-2 border-error bg-canvas px-3 py-3 text-xs text-error">
                    {task.error.code}：{task.error.message}
                  </div>
                ) : null}
              </li>
            );
          })}
        </ul>
      ) : null}
    </section>
  );
}

function TaskFact({ label, value, mono = false }: { label: string; value: string; mono?: boolean }) {
  return (
    <div>
      <dt className="text-muted">{label}</dt>
      <dd className={`mt-1 break-words text-ink ${mono ? "font-mono" : ""}`}>{value}</dd>
    </div>
  );
}

function taskKindLabel(kind: TaskKind): string {
  const labels: Record<TaskKind, string> = {
    download: "下载模型",
    delete: "删除模型文件",
    load: "加载模型",
    unload: "卸载模型",
  };
  return labels[kind];
}

function statusLabel(status: TaskStatus): string {
  const labels: Record<TaskStatus, string> = {
    queued: "排队中",
    running: "执行中",
    succeeded: "已完成",
    failed: "失败",
    cancelled: "已取消",
  };
  return labels[status];
}

function errorMessage(error: unknown): string {
  return error instanceof Error ? error.message : "请求失败。";
}
