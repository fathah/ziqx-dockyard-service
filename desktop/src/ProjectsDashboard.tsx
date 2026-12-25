import { useContext, useEffect, useRef, useState, type ReactNode } from "react";
import {
  ArrowUpRight,
  Boxes,
  Check,
  ChevronLeft,
  ChevronRight,
  Cpu,
  Ellipsis,
  Globe2,
  HardDrive,
  LockKeyhole,
  MemoryStick,
  Plus,
  RefreshCw,
  Search,
} from "lucide-react";
import toast from "react-hot-toast";
import * as api from "./api";
import { useProjectPreferences } from "./ProjectPreferences";
import ProjectLogo, { ProjectLogoScope } from "./ProjectLogo";
import { previousHttpsCheck, rememberHttpsCheck } from "./projectHttpsHistory";
import { useServerUpdates } from "./serverUpdates";
import useProjectImageUpdates from "./useProjectImageUpdates";
import type { Inventory, Job, Project } from "./types";
import ProcessDialog, { type ProcessMetric } from "./ProcessDialog";
import type { ProcessCache } from "./processCache";
import "./ProjectsDashboard.css";

type Props = {
  processCache: ProcessCache;
  projects: Project[];
  inventory: Inventory | null;
  jobs: Job[];
  recentProjects: string[];
  serverName: string;
  account?: string;
  enabled: boolean;
  preview: boolean;
  loading: boolean;
  updated?: string;
  select: (id: string, tab?: string, service?: string) => void;
  selectObserved: (id: string) => void;
  create: () => void;
  refresh: () => void;
  openUpdates: () => void;
};
const capitalize = (s: string) =>
  s.charAt(0).toUpperCase() + s.slice(1).replaceAll("_", " ");
function relativeTime(ms: number) {
  const days = Math.floor((Date.now() - ms) / 86400000);
  if (days <= 0) return "Today";
  if (days === 1) return "Yesterday";
  return days < 30
    ? days + " days ago"
    : new Date(ms).toLocaleDateString(undefined, {
        month: "short",
        day: "numeric",
        year: "numeric",
      });
}

function ResourceCards({
  inventory,
  showProcesses,
  clean,
  cleaning,
}: {
  inventory: Inventory | null;
  showProcesses?: (metric: ProcessMetric) => void;
  clean?: () => void;
  cleaning: boolean;
}) {
  const r = inventory?.resources;
  const containers = inventory?.containers;
  const stale = inventory?.warnings.includes("DOCKER_SCAN_FAILED");
  const capacity = (n?: number) =>
    n
      ? (n / 1024 ** 3).toLocaleString(undefined, {
          maximumFractionDigits: 1,
        }) + " GiB"
      : "";
  const cards = [
    {
      name: "CPU",
      icon: Cpu,
      detail: r ? r.cores + " cores" : "",
      percent: r?.cpu_percent,
    },
    {
      name: "Memory",
      icon: MemoryStick,
      detail: capacity(r?.memory_bytes),
      percent: r?.memory_bytes ? r.memory_percent : undefined,
    },
    {
      name: "Disk",
      icon: HardDrive,
      detail: capacity(r?.disk_bytes),
      percent: r?.disk_bytes ? r.disk_percent : undefined,
    },
  ] as const;
  return (
    <section className="pd-metrics" aria-label="Server resources">
      {cards.map(({ name, icon: Icon, detail, percent }) => (
        <article
          key={name}
          className={
            percent !== undefined && percent >= 80
              ? "pd-metric warm"
              : "pd-metric"
          }
        >
          <header>
            <span>
              <Icon size={15} />
              {name}
            </span>
            <small>{detail}</small>
          </header>
          <strong>{percent === undefined ? "—" : percent + "%"}</strong>
          {percent !== undefined ? (
            <progress
              aria-label={name + " utilization"}
              max={100}
              value={percent}
            />
          ) : (
            <small>Reading unavailable</small>
          )}
          {name !== "Disk" && showProcesses && (
            <button
              type="button"
              className="pd-show-processes"
              aria-label={`View processes by ${name} usage`}
              aria-haspopup="dialog"
              onClick={() => showProcesses(name === "CPU" ? "cpu" : "memory")}
            >
              View processes
              <ChevronRight size={13} aria-hidden="true" />
            </button>
          )}
          {name === "Disk" && clean && (
            <button
              className="pd-btn compact"
              disabled={cleaning}
              onClick={clean}
            >
              {cleaning ? "Cleaning…" : "Clean unused images"}
            </button>
          )}
        </article>
      ))}
      <article className="pd-metric">
        <header>
          <span>
            <Boxes size={15} />
            Containers
          </span>
          <small>
            {stale
              ? "Last known"
              : containers?.unhealthy
                ? containers.unhealthy + " unhealthy"
                : ""}
          </small>
        </header>
        <strong>
          {containers ? containers.running : "—"}{" "}
          {containers && <small>running</small>}
        </strong>
        {containers ? (
          <div className="pd-chips">
            <span className={containers.restarting ? "amber" : "green"}>
              {containers.restarting} restarting
            </span>
            <span className={containers.exited ? "neutral" : "green"}>
              {containers.exited} exited
            </span>
          </div>
        ) : (
          <small>Reading unavailable</small>
        )}
      </article>
    </section>
  );
}

export default function ProjectsDashboard({
  projects,
  processCache,
  inventory,
  jobs,
  recentProjects,
  serverName,
  account,
  enabled,
  preview,
  loading,
  updated,
  select,
  selectObserved,
  create,
  refresh,
  openUpdates,
}: Props) {
  const scope = useContext(ProjectLogoScope);
  const { names } = useProjectPreferences();
  const [query, setQuery] = useState("");
  const [env, setEnv] = useState("all");
  const [filter, setFilter] = useState("All");
  const [page, setPage] = useState(0);
  const [checking, setChecking] = useState(false);
  const [latestCheck, setLatestCheck] = useState<{
    project: string;
    host: string;
    result: api.DomainHTTPSCheck;
  }>();

  const [processMetric, setProcessMetric] = useState<ProcessMetric>();
  useEffect(() => {
    if (!enabled) setProcessMetric(undefined);
  }, [enabled]);
  const [cleaning, setCleaning] = useState(false);
  const search = useRef<HTMLInputElement>(null);
  const table = useRef<HTMLElement>(null);
  const { preview: agent } = useServerUpdates();
  const images = useProjectImageUpdates(projects, jobs, enabled && !preview);
  useEffect(() => {
    if (!enabled) return;
    function shortcut(event: KeyboardEvent) {
      if (
        (event.metaKey || event.ctrlKey) &&
        event.key.toLowerCase() === "k" &&
        !document.querySelector('[aria-modal="true"],dialog[open]')
      ) {
        event.preventDefault();
        search.current?.focus();
        search.current?.select();
      }
    }
    window.addEventListener("keydown", shortcut);
    return () => window.removeEventListener("keydown", shortcut);
  }, [enabled]);

  const inventoryById = new Map(inventory?.projects.map((p) => [p.id, p]));
  const managed = new Map(projects.map((p) => [p.id, p]));
  const observed = (inventory?.projects ?? []).filter(
    (p) => !p.managed && !managed.has(p.id),
  );
  const present = observed.filter((p) => p.present);
  const recent = new Map(recentProjects.map((id, index) => [id, index]));
  const sites = new Map<string, string[]>();
  for (const site of inventory?.sites ?? [])
    for (const id of site.project_ids)
      sites.set(id, [...(sites.get(id) ?? []), site.host_matcher]);
  const rows = [...projects.map((p) => p.id), ...observed.map((p) => p.id)]
    .map((id) => {
      const p = managed.get(id);
      const obs = inventoryById.get(id);
      const domains = [
        ...new Set([
          ...(p?.domains ?? []),
          ...(p?.service_routes ?? []).flatMap((r) => r.domains ?? []),
          ...(p?.external_domains ?? []),
          ...(sites.get(id) ?? []),
        ]),
      ];
      const services = new Set(
        (obs?.services ?? []).map((s) => s.name.split("/").pop()!),
      );
      for (const name of Object.keys(p?.service_instances ?? {}))
        services.add(name);
      if (preview && p) {
        services.add("app");
        services.add("worker");
      }
      const updates =
        preview && p?.id === "accounts-production"
          ? [{ service: "app", image: "ghcr.io/ziqx/preview:latest" }]
          : (images?.updates[id] ?? []);
      const recovery = jobs.some(
        (j) => j.project_id === id && j.status === "recovery_required",
      );
      const containerIssue = inventory?.containers?.project_issues?.[id];
      const issue =
        !!containerIssue ||
        recovery ||
        (p
          ? ["failed", "degraded", "recovery_required", "error"].includes(
              p.state,
            )
          : !obs?.present || !!obs.warnings?.length);
      const state = recovery
        ? "Recovery required"
        : containerIssue
          ? containerIssue
          : p
            ? capitalize(p.state)
            : !obs?.present
              ? "Folder missing"
              : obs.warnings?.length
                ? "Review needed"
                : "Unmanaged";
      const tls = (host: string) =>
        latestCheck?.project === id &&
        latestCheck.host === host &&
        latestCheck.result.checked_at * 1000 > Date.now() - 86400000
          ? latestCheck.result
          : previousHttpsCheck(scope, id, host);
      const unchecked = (p?.domains ?? []).find(
        (host) => tls(host)?.state !== "verified",
      );
      const deploy = Math.max(
        0,
        ...(p?.releases ?? []).map((r) => Date.parse(r.created_at) || 0),
        ...Object.values(p?.slots ?? {}).map(
          (r) => Date.parse(r.created_at) || 0,
        ),
        ...Object.values(p?.service_instances ?? {}).map(
          (s) => Date.parse(s.release.created_at) || 0,
        ),
      );
      const canonicalName = p?.app_id ?? obs!.name;
      const name = names[id]?.name || canonicalName;
      const environment = p?.environment ?? obs!.environment;
      const searchText = [
        name,
        canonicalName,
        ...(obs ? [obs.name] : []),
        ...(p?.adoption ? [p.adoption.source_name] : []),
        id,
        ...domains,
        ...services,
        ...(inventory?.containers?.by_project[id] ?? []),
      ]
        .join(" ")
        .toLowerCase();
      const open = (tab?: string, service?: string) =>
        p ? select(id, tab, service) : selectObserved(id);
      return {
        id,
        p,
        name,
        environment,
        domains,
        tls,
        unchecked,
        services,
        updates,
        issue,
        state,
        deploy,
        searchText,
        open,
        present: obs?.present,
        order: recent.get(p ? id : "observed:" + id) ?? Infinity,
      };
    })
    .sort((a, b) => a.order - b.order);
  const pendingUpdates = rows.filter((r) => r.updates.length);
  const problems = rows.filter((r) => r.issue);
  const tlsRow = rows.find((r) => r.unchecked);
  const categories = [
    { label: "All", count: rows.length },
    { label: "Updates", count: pendingUpdates.length },
    { label: "Needs attention", count: problems.length },
  ];
  const filtered = rows.filter(
    (r) =>
      (env === "all" || env === r.environment) &&
      r.searchText.includes(query.trim().toLowerCase()) &&
      (filter === "All" ||
        (filter === "Updates" && r.updates.length) ||
        (filter === "Needs attention" && r.issue) ||
        (filter === "Unmanaged" && !r.p && r.present)),
  );
  const pages = Math.max(1, Math.ceil(filtered.length / 20));
  const current = Math.min(page, pages - 1);
  function focusFilter(value: string) {
    setQuery("");
    setEnv("all");
    setPage(0);
    setFilter(value);
    table.current?.scrollIntoView({ block: "start" });
  }
  async function checkHttps(row: (typeof rows)[number], host: string) {
    setChecking(true);
    try {
      const result = preview
        ? { state: "verified", http_status: 200, checked_at: Date.now() / 1000 }
        : await api.checkDomainHTTPS(row.id, host);
      rememberHttpsCheck(scope, row.id, host, result);
      setLatestCheck({ project: row.id, host, result });
      if (result.state === "verified")
        toast.success(
          (preview ? "Sample HTTPS check passed for " : "HTTPS verified for ") +
            host,
        );
      else toast.error(host + " · " + capitalize(result.state));
    } catch (error) {
      toast.error(String(error));
    } finally {
      setChecking(false);
    }
  }
  async function clean() {
    if (preview) {
      toast("Image cleanup is available on a connected VPS.");
      return;
    }
    if (!account) return;
    setCleaning(true);
    try {
      const result = await api.cleanDanglingImages(account);
      if (result !== null) toast.success(result || "Unused images cleaned.");
    } catch (error) {
      toast.error(String(error));
    } finally {
      setCleaning(false);
    }
  }
  const attention: {
    label: string;
    tone: string;
    detail: ReactNode;
    action: string;
    run: () => void;
    primary?: boolean;
    disabled?: boolean;
  }[] = [];
  if (pendingUpdates.length) {
    const first = pendingUpdates[0];
    attention.push({
      label: "Update",
      tone: "blue",
      detail:
        pendingUpdates.length === 1 ? (
          <>
            <b>{first.name}</b> · New image for {first.updates[0].service}{" "}
            <code>{first.updates[0].image}</code>
          </>
        ) : (
          <>
            <b>{pendingUpdates.length} projects</b> have new service images
          </>
        ),
      action: pendingUpdates.length === 1 ? "Review update" : "View updates",
      primary: true,
      run: () =>
        pendingUpdates.length === 1
          ? first.open("services", first.updates[0].service)
          : focusFilter("Updates"),
    });
  }
  if (tlsRow?.unchecked) {
    const host = tlsRow.unchecked;
    attention.push({
      label: "HTTPS",
      tone: "amber",
      detail: (
        <>
          <b>{host}</b> ·{" "}
          {tlsRow.tls(host)
            ? capitalize(tlsRow.tls(host)!.state)
            : "Certificate check due"}
        </>
      ),
      action: checking ? "Checking…" : "Check now",
      run: () => void checkHttps(tlsRow, host),
      disabled: checking,
    });
  }
  if (present.length)
    attention.push({
      label: "Adopt",
      tone: "neutral",
      detail: (
        <>
          <b>
            {present.length} Compose{" "}
            {present.length === 1 ? "folder" : "folders"}
          </b>{" "}
          available for local management
        </>
      ),
      action: "Review folders",
      run: () => focusFilter("Unmanaged"),
    });
  if (!preview && agent?.update_available)
    attention.push({
      label: "Agent",
      tone: "blue",
      detail: (
        <>
          <b>Dockyard agent</b> · {agent.installed_version || "Installed build"}{" "}
          → {agent.candidate_version}
        </>
      ),
      action: "Review agent update",
      run: openUpdates,
    });
  if (problems.length)
    attention.push({
      label: "Health",
      tone: "amber",
      detail: (
        <>
          <b>
            {problems.length}{" "}
            {problems.length === 1 ? "project needs" : "projects need"}{" "}
            attention
          </b>{" "}
          · Review project status
        </>
      ),
      action: "View projects",
      run: () => focusFilter("Needs attention"),
    });
  return (
    <div className="pd">
      <header className="pd-heading">
        <div>
          <h1>Projects</h1>
          <p>
            {rows.length} on {serverName} · {projects.length} managed by
            Dockyard{inventory && " · " + present.length + " awaiting adoption"}
          </p>
        </div>
        <div className="pd-tools">
          <label className="pd-search">
            <Search size={15} />
            <input
              aria-label="Find project, domain or container"
              ref={search}
              type="search"
              placeholder="Find project, domain or container"
              value={query}
              onChange={(e) => {
                setQuery(e.target.value);
                setPage(0);
              }}
              onKeyDown={(e) => {
                if (e.key === "Escape") {
                  setQuery("");
                  setPage(0);
                }
              }}
            />
            <kbd>⌘K</kbd>
          </label>
          <button className="pd-btn primary" onClick={create}>
            <Plus size={16} />
            New project
          </button>
        </div>
      </header>
      <section
        className="pd-panel pd-attention"
        aria-label="Needs your attention"
      >
        <header>
          <h2>
            Needs your attention{" "}
            <span className="pd-count">{attention.length}</span>
          </h2>
          <small
            title={
              inventory?.last_sync_at
                ? new Date(inventory.last_sync_at).toLocaleString()
                : undefined
            }
          >
            {preview ? "Preview inventory" : "Inventory scans every 5 min"}
          </small>
        </header>
        {attention.map((item) => (
          <div className="pd-task" key={item.label}>
            <span className={"pd-badge " + item.tone}>{item.label}</span>
            <span>{item.detail}</span>
            <button
              disabled={!enabled || item.disabled}
              className={"pd-btn compact" + (item.primary ? " primary" : "")}
              onClick={item.run}
            >
              {item.action}
            </button>
          </div>
        ))}
        {!attention.length && (
          <p className="pd-quiet">
            <Check size={16} />
            {inventory
              ? "No flagged items in the available data."
              : "Inventory unavailable. Refresh to try again."}
          </p>
        )}
      </section>
      <ResourceCards
        inventory={inventory}
        showProcesses={enabled ? setProcessMetric : undefined}
        clean={(preview || account) && enabled ? clean : undefined}
        cleaning={cleaning}
      />
      {enabled && processMetric && (
        <ProcessDialog
          cache={processCache}
          initialMetric={processMetric}
          serverName={serverName}
          preview={preview}
          close={() => setProcessMetric(undefined)}
        />
      )}
      <section
        ref={table}
        className="pd-panel pd-projects"
        aria-label="All projects"
      >
        <header>
          <h2>All projects</h2>
          <div className="pd-table-tools">
            <div className="pd-segments" aria-label="Project filters">
              {[
                ...categories,
                ...(filter === "Unmanaged"
                  ? [{ label: "Unmanaged", count: present.length }]
                  : []),
              ].map((f) => (
                <button
                  key={f.label}
                  aria-pressed={f.label === filter}
                  onClick={() => {
                    setFilter(f.label);
                    setPage(0);
                  }}
                >
                  {f.label} <span>{f.count}</span>
                </button>
              ))}
            </div>
            <label>
              Environment{" "}
              <select
                value={env}
                onChange={(e) => {
                  setEnv(e.target.value);
                  setPage(0);
                }}
              >
                {["all", "production", "staging", "development"].map((v) => (
                  <option value={v} key={v}>
                    {capitalize(v)}
                  </option>
                ))}
              </select>
            </label>
          </div>
        </header>
        <table>
          <thead>
            <tr>
              <th>Project</th>
              <th>Status</th>
              <th>Domain</th>
              <th>Last deploy</th>
              <th>
                <span className="pd-sr">Actions</span>
              </th>
            </tr>
          </thead>
          <tbody>
            {filtered.slice(current * 20, current * 20 + 20).map((r) => (
              <tr key={r.id}>
                <td>
                  <button className="pd-project-link" onClick={() => r.open()}>
                    <ProjectLogo
                      name={r.name}
                      project={r.p ? r.id : "observed:" + r.id}
                    />
                    <span>
                      <b>{r.name}</b>
                      <small>
                        {capitalize(r.environment)}
                        {r.services.size
                          ? " · " +
                            r.services.size +
                            " service" +
                            (r.services.size === 1 ? "" : "s")
                          : ""}
                      </small>
                    </span>
                  </button>
                </td>
                <td>
                  <span
                    className={
                      "pd-badge dot " +
                      (r.issue
                        ? "amber"
                        : r.updates.length
                          ? "blue"
                          : r.p?.state === "running"
                            ? "green"
                            : "neutral")
                    }
                  >
                    {r.updates.length && !r.issue ? "Update ready" : r.state}
                  </span>
                </td>
                <td>
                  {r.domains.length ? (
                    <button
                      className="pd-domain"
                      onClick={() => r.open("domains")}
                    >
                      {r.tls(r.domains[0])?.state === "verified" ? (
                        <LockKeyhole size={13} />
                      ) : (
                        <Globe2 size={13} />
                      )}
                      <span>{r.domains[0]}</span>
                      {r.domains.length > 1 && (
                        <small>+{r.domains.length - 1}</small>
                      )}
                    </button>
                  ) : (
                    <small>—</small>
                  )}
                </td>
                <td>
                  <small
                    title={
                      r.deploy ? new Date(r.deploy).toLocaleString() : undefined
                    }
                  >
                    {r.deploy ? relativeTime(r.deploy) : "—"}
                  </small>
                </td>
                <td>
                  <div className="pd-row-actions">
                    {r.updates.length > 0 && (
                      <button
                        className="pd-btn compact primary"
                        onClick={() => r.open("services", r.updates[0].service)}
                      >
                        Review update
                      </button>
                    )}
                    {r.p ? (
                      <button
                        className="pd-btn compact"
                        onClick={() => r.open("logs")}
                      >
                        Logs
                      </button>
                    ) : (
                      <button
                        className="pd-btn compact"
                        onClick={() => r.open()}
                      >
                        Inspect <ArrowUpRight size={12} />
                      </button>
                    )}
                    {r.p && (
                      <details
                        onBlur={(e) => {
                          if (!e.currentTarget.contains(e.relatedTarget))
                            e.currentTarget.open = false;
                        }}
                        onKeyDown={(e) => {
                          if (e.key === "Escape") {
                            e.currentTarget.open = false;
                            e.currentTarget.querySelector("summary")?.focus();
                          }
                        }}
                      >
                        <summary
                          className="pd-btn compact"
                          aria-label={"More actions for " + r.name}
                        >
                          <Ellipsis size={16} />
                        </summary>
                        <div>
                          {["overview", "services", "releases", "domains"].map(
                            (tab) => (
                              <button key={tab} onClick={() => r.open(tab)}>
                                {capitalize(tab)}
                              </button>
                            ),
                          )}
                        </div>
                      </details>
                    )}
                  </div>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
        {!filtered.length && (
          <div className="pd-empty">
            <Search size={20} />
            <b>
              {rows.length
                ? "No matching projects"
                : inventory
                  ? "No projects yet"
                  : "Inventory unavailable"}
            </b>
            {rows.length ? (
              <button
                className="pd-btn compact"
                onClick={() => focusFilter("All")}
              >
                Clear filters
              </button>
            ) : (
              <small>
                {inventory
                  ? "Create a project to get started."
                  : "Refresh to read your server inventory."}
              </small>
            )}
          </div>
        )}
        <footer>
          <small>
            {filtered.length} {filtered.length === 1 ? "project" : "projects"}
            {updated &&
              " · Read " +
                new Date(updated).toLocaleTimeString([], {
                  hour: "numeric",
                  minute: "2-digit",
                })}
            {images?.incomplete && " · Some image checks unavailable"}
          </small>
          <div>
            <button
              className="pd-icon"
              aria-label="Refresh projects"
              title="Refresh projects"
              disabled={loading}
              onClick={refresh}
            >
              <RefreshCw size={14} className={loading ? "spin" : ""} />
            </button>
            {pages > 1 && (
              <>
                <button
                  className="pd-icon"
                  disabled={!current}
                  aria-label="Previous page"
                  onClick={() => setPage(current - 1)}
                >
                  <ChevronLeft size={15} />
                </button>
                <small>
                  {current + 1} / {pages}
                </small>
                <button
                  className="pd-icon"
                  disabled={current === pages - 1}
                  aria-label="Next page"
                  onClick={() => setPage(current + 1)}
                >
                  <ChevronRight size={15} />
                </button>
              </>
            )}
          </div>
        </footer>
      </section>
    </div>
  );
}
