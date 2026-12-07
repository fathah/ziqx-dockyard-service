import { useEffect, useState } from "react";
import * as api from "./api";
import { startServiceImagePolling } from "./serviceImagePoller";
import type { Project, Job } from "./types";

// Check registry metadata for two projects at a time. Never prepare images here.
export default function useProjectImageUpdates(
  projects: Project[],
  jobs: Job[],
  enabled: boolean,
) {
  const blocked = new Set(
    jobs
      .filter((j) =>
        ["recovery_required", "running", "queued"].includes(j.status),
      )
      .map((j) => j.project_id),
  );
  const targets = JSON.stringify(
    projects
      .filter(
        (p) =>
          p.mode === "compose" &&
          p.state === "running" &&
          p.slots[p.active_slot ?? ""] &&
          !blocked.has(p.id),
      )
      .map((p) => [p.id, p.slots[p.active_slot!].id, p.service_instances]),
  );
  const [results, setResults] = useState<{
    targets: string;
    updates: Record<string, api.ServiceImageStatus[]>;
    incomplete: boolean;
  }>();
  useEffect(() => {
    if (!enabled) return;
    let active = true;
    let timer: ReturnType<typeof setTimeout>;
    const checks = new Set<ReturnType<typeof startServiceImagePolling>>();
    const list: [string, string][] = JSON.parse(targets);
    const updates: Record<string, api.ServiceImageStatus[]> = {};
    const unavailable = new Set<string>();

    function scan(fresh: boolean) {
      if (!active) return;
      let index = 0;
      function next() {
        if (!active) return;
        if (index >= list.length || document.visibilityState === "hidden") {
          if (!checks.size) {
            clearTimeout(timer);
            timer = setTimeout(() => scan(true), 300000);
          }
          return;
        }
        const [project, release] = list[index++];
        const check = startServiceImagePolling({
          request: (_retry, refresh) =>
            api.serviceImages(
              project,
              release,
              undefined,
              false,
              fresh && refresh,
            ),
          publish: (task) => {
            if (task.status !== "ready" && task.status !== "failed") return;
            check.stop();
            checks.delete(check);
            if (
              task.status === "failed" ||
              task.services?.some((item) => item.status === "unknown")
            ) {
              unavailable.add(project);
            } else {
              unavailable.delete(project);
            }
            updates[project] =
              task.services?.filter((item) => item.status === "available") ??
              [];
            setResults({
              targets,
              updates: { ...updates },
              incomplete: unavailable.size > 0,
            });
            next();
          },
        });
        checks.add(check);
      }
      next();
      next();
    }
    scan(false);
    return () => {
      active = false;
      clearTimeout(timer);
      for (const check of checks) check.stop();
    };
  }, [targets, enabled]);
  return enabled && results?.targets === targets ? results : undefined;
}
