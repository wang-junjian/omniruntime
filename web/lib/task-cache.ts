import type { QueryClient } from "@tanstack/react-query";

import type { TaskListResponse, TaskView } from "@/lib/tasks";

export function upsertTask(queryClient: QueryClient, task: TaskView): void {
  queryClient.setQueryData<TaskListResponse>(["tasks"], (current) => {
    const tasks = current?.tasks ?? [];
    const exists = tasks.some((item) => item.id === task.id);
    const updated = exists ? tasks.map((item) => (item.id === task.id ? task : item)) : [task, ...tasks];
    return { tasks: updated };
  });
  queryClient.setQueryData(["task", task.id], task);
}
