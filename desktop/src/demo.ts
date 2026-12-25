import type { Inventory, Job, ProcessSnapshot, Project, Release } from "./types";
const date = "2026-09-29T08:30:00Z";
const release = (n: number): Release => ({
  id: `rel-preview-${n}`,
  image: `ghcr.io/ziqx/preview@sha256:${String(n).repeat(64).slice(0, 64)}`,
  environment_revision: `env-preview-${n}`,
  compose_revision: `compose-preview-${n}`,
  created_at: date,
});
export const demoProjects: Project[] = [
  ["accounts", "production", "running", false, 4100, "blue"],
  ["accounts", "staging", "running", false, 4102, "blue"],
  ["accounts", "development", "stopped", false, 4103, "blue"],
  ["payments", "production", "running", true, 4200, "green"],
  ["search", "production", "running", true, 4300, "blue"],
  ["notifications", "staging", "running", false, 4400, "blue"],
].map(([app, env, state, zero, port, active], i): Project => ({
  id: `${app}-${env}`,
  app_id: String(app),
  environment: env as Project["environment"],
  template_id: i === 0 ? "" : "web-node",
  ...(i === 0
    ? { mode: "compose" as const, route_service: "web", route_port: 80 }
    : {}),
  domains: [`${env === "production" ? "" : env + "."}${app}.example.com`],
  zerodowntime: Boolean(zero),
  blue_port: Number(port),
  green_port: zero ? Number(port) + 1 : undefined,
  active_slot: String(active),
  state: String(state),
  slots: zero
    ? { blue: release(i + 1), green: release(i + 2) }
    : { blue: release(i + 1) },
  releases: [release(i + 1), release(i + 2)],
}));
export const demoInventory: Inventory = {
  resources: { cores: 4, cpu_percent: 23, memory_bytes: 16 * 1024 ** 3, memory_percent: 61, disk_bytes: 200 * 1024 ** 3, disk_percent: 82 },
  containers: { running: 12, restarting: 0, exited: 2, unhealthy: 1, project_issues: {"notifications-staging":"Unhealthy"}, by_project: Object.fromEntries(demoProjects.map(p => [p.id, [p.id + "-app-1", p.id + "-worker-1"]])) },
  last_sync_at: date,
  projects_observed_at: date,
  caddy_observed_at: date,
  docker_observed_at: date,
  projects: [
    {
      id: "existing-example",
      name: "legacy-api",
      environment: "production",
      managed: false,
      present: true,
      compose_files: ["compose.yaml"],
      services: [
        {
          name: "app",
          image: "ghcr.io/ziqx/legacy:latest",
          published_ports: [4500],
        },
        { name: "redis", image: "redis:7", published_ports: [] },
      ],
      warnings: [],
    },
  ],
  sites: [
    {
      host_matcher: "legacy.example.com",
      upstreams: ["127.0.0.1:4500"],
      project_ids: ["existing-example"],
    },
  ],
  reserved_ports: [4500],
  warnings: [],
};
export const demoJobs: Job[] = [
  {
    job_id: "job-preview-01",
    project_id: "payments-production",
    action: "deploy",
    status: "succeeded",
    phase: "complete",
    actor_id: "mac-owner",
    request_id: "req-preview-01",
    created_at: date,
    finished_at: date,
  },
  {
    job_id: "job-preview-02",
    project_id: "accounts-staging",
    action: "restart",
    status: "succeeded",
    phase: "complete",
    actor_id: "mac-owner",
    request_id: "req-preview-02",
    created_at: date,
    finished_at: date,
  },
];

export async function demoProcesses(): Promise<ProcessSnapshot> {
  await new Promise((resolve) => setTimeout(resolve, 750));
  const rows = [
    { pid: 8431, name: "node", container: "accounts-production-app-1", cpu_percent: 9.8, memory_bytes: 618 * 1024 ** 2 },
    { pid: 3062, name: "postgres", container: "payments-production-db-1", cpu_percent: 5.2, memory_bytes: 2355 * 1024 ** 2 },
    { pid: 9637, name: "node", container: "search-production-worker-1", cpu_percent: 3.6, memory_bytes: 387 * 1024 ** 2 },
    { pid: 2317, name: "redis-server", container: "accounts-production-redis-1", cpu_percent: 1.4, memory_bytes: 1468 * 1024 ** 2 },
    { pid: 1142, name: "dockerd", cpu_percent: 1.1, memory_bytes: 192 * 1024 ** 2 },
    { pid: 1575, name: "caddy", cpu_percent: 0.8, memory_bytes: 71 * 1024 ** 2 },
    { pid: 8703, name: "python", container: "notifications-staging-worker-1", cpu_percent: 0.5, memory_bytes: 294 * 1024 ** 2 },
    { pid: 989, name: "containerd", cpu_percent: 0.3, memory_bytes: 98 * 1024 ** 2 },
  ];
  return {
    sampled_at: new Date().toISOString(),
    cpu: rows,
    memory: [...rows].sort((a, b) => b.memory_bytes - a.memory_bytes),
  };
}
