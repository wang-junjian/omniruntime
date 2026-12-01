"use client";

import { useQueryClient } from "@tanstack/react-query";
import { useEffect } from "react";

import { upsertTask } from "@/lib/task-cache";
import { parseTaskView } from "@/lib/tasks";

export function EventsSync() {
  const queryClient = useQueryClient();

  useEffect(() => {
    const statuses = new Map<string, string>();
    const events = new EventSource("/api/events");
    const resync = () => {
      void queryClient.invalidateQueries({ queryKey: ["tasks"] });
      void queryClient.invalidateQueries({ queryKey: ["models"] });
    };
    events.onopen = resync;
    events.onerror = resync;
    events.addEventListener("system.notice", resync);
    events.addEventListener("task.updated", (event) => {
      try {
        const task = parseTaskView(JSON.parse((event as MessageEvent).data));
        const previousStatus = statuses.get(task.id);
        upsertTask(queryClient, task);
        statuses.set(task.id, task.status);
        if (previousStatus !== task.status) {
          void queryClient.invalidateQueries({ queryKey: ["models"] });
        }
      } catch {
        resync();
      }
    });
    events.addEventListener("runtime.updated", () => {
      void queryClient.invalidateQueries({ queryKey: ["models"] });
    });
    return () => {
      events.close();
      statuses.clear();
    };
  }, [queryClient]);

  return null;
}
