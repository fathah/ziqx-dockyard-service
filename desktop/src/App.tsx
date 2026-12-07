import PrepareAppContainer from "./PrepareAppContainer";
import Button from "./Button";
import AppSettings from "./AppSettings";
import { version as desktopVersion } from "../package.json";
import useRecentProjects from "./useRecentProjects";
import DomainHTTPS from "./DomainHTTPS";
import { domainTarget } from "./domainRoutes";
import DatabaseBrowser from "./DatabaseBrowser";
import ServerDetailsTabs, { type ServerDetailsTab } from "./ServerDetailsTabs";
import ServerManager from "./ServerManager";
import ServerMigration from "./ServerMigration";
import ServerDiagnostics from "./ServerDiagnostics";
import ServerUpdater from "./ServerUpdater";
import HomeServerUpdate from "./HomeServerUpdate";
import { ServerUpdatesProvider, useServerUpdateSession } from "./serverUpdates";
import {
  useCallback,
  useEffect,
  useRef,
  useState,
  type FormEvent,
  type ReactNode,
} from "react";
import {
  Activity,
  ArrowDownLeft,
  ArrowRight,
  ArrowUpRight,
  Box,
  Check,
  ChevronLeft,
  CircleAlert,
  ChevronRight,
  Cloud,
  Code2,
  Database,
  FileCode2,
  Fingerprint,
  FolderGit2,
  Globe2,
  History,
  Layers3,
  LayoutDashboard,
  LoaderCircle,
  LockKeyhole,
  Plus,
  RefreshCw,
  Search,
  Server,
  Settings2,
  ShieldCheck,
  Terminal,
  Upload,
  X,
  Zap,
} from "lucide-react";
import { listen } from "@tauri-apps/api/event";
import toast from "react-hot-toast";
import * as api from "./api";
import SetupWizard from "./SetupWizard";
import CodeEditor from "./CodeEditor";
import { composeForEditor, lintCompose } from "./composeLint";
import ProjectConfiguration, {
  type HealthcheckRequest,
} from "./ProjectConfiguration";
import ProjectLogo, { ProjectLogoScope } from "./ProjectLogo";
import ProjectHeader, { ProjectSummary } from "./ProjectHeader";
import ProjectLogs from "./ProjectLogs";
import ServiceUpdate from "./ServiceUpdate";
import ServicesWorkspace, { serviceKey } from "./ServicesWorkspace";
import {
  serviceUpdatesNeedServerUpgrade,
  serviceUpdateUnavailableReason,
} from "./serviceUpdateAvailability";
import useServiceImages from "./useServiceImages";
import JobsTable from "./JobsTable";
import CopyButton from "./CopyButton";
import DomainConnection from "./DomainConnection";
import { ConnectionHealth } from "./ServerRepair";
import TerminalPage, { type ShellRequest } from "./TerminalPage";
import { ProviderDomains } from "./DomainProviders";
import Help from "./Help";
import Accordion from "./Accordion";
import Select from "./Select";
import { flavorIdentity, projectIdentity } from "./projectNaming";
import { demoInventory, demoJobs, demoProjects } from "./demo";
import dockyardIcon from "../src-tauri/icons/icon.png";
import type {
  Environment,
  Inventory,
  MigrationAssessment,
  Job,
  Pending,
  Project,
  Profile,
  Release,
  SavedServer,
  Service,
  Session,
} from "./types";

type Page =
  | "projects"
  | "deployments"
  | "domains"
  | "inventory"
  | "audit"
  | "security"
  | "terminal";
type Modal =
  | { kind: "create"; appID?: string }
  | {
      kind: "routes";
      project: Project;
      service?: string;
      domains?: string[];
      unlink?: boolean;
    }
  | { kind: "deploy" | "stop" | "rollback"; project: Project }
  | null;
type Audit = { event_id: number; event: Record<string, unknown> };
const nav = [
  { id: "projects", label: "Projects", icon: LayoutDashboard },
  { id: "deployments", label: "Deployments", icon: Layers3 },
  { id: "domains", label: "Domains", icon: Globe2 },
  { id: "inventory", label: "VPS inventory", icon: Database },
  { id: "audit", label: "Audit trail", icon: History },
  { id: "terminal", label: "Terminal", icon: Terminal },
] as const;
const environments: Environment[] = ["production", "staging", "development"];
const labels: Record<Environment, string> = {
  production: "Production",
  staging: "Staging",
  development: "Development",
};
const instanceLabel = (slot: string) =>
  ({
    blue: "Instance 1",
    green: "Instance 2",
    active: "Live instance",
    inactive: "Standby instance",
  })[slot] ?? slot;
const operationLabel = (action: string) =>
  ({
    blue_green: "Seamless updates",
    service_update: "Service update",
    route_setup: "Configure route",
    route_repair: "Route repair",
    migrate: "Enable local management",
    project_adopt: "Enable local management",
  })[action.replaceAll("-", "_")] ?? action.charAt(0).toUpperCase() + action.slice(1).replaceAll("_", " ");
const activityVerb = (action: string) =>
  ({
    start: "Starting",
    restart: "Restarting",
    stop: "Stopping",
    deploy: "Deploying",
    rollback: "Rolling back",
    route_setup: "Connecting domain for",
    route_unlink: "Unlinking domain from",
    "route-setup": "Connecting domain for",
    service_update: "Updating",
    "service-update": "Updating",
    route_repair: "Repairing route for",
  })[action] ?? `${operationLabel(action)} ·`;
// Human project name for job lists; falls back to the internal ID.
const projectName = (projects: Project[], id: string) => {
  const p = projects.find((x) => x.id === id);
  if (!p) return id;
  return p.environment === "production"
    ? p.app_id
    : `${p.app_id} · ${p.environment}`;
};
const ago = (s?: string) =>
  s
    ? new Date(s).toLocaleString(undefined, {
        month: "short",
        day: "numeric",
        hour: "2-digit",
        minute: "2-digit",
      })
    : "Not observed";
function Tag({
  children,
  tone = "neutral",
}: {
  children: ReactNode;
  tone?: string;
}) {
  return <span className={`tag ${tone}`}>{children}</span>;
}
function Empty({
  icon: Icon = Box,
  title,
  children,
}: {
  icon?: typeof Box;
  title: string;
  children?: ReactNode;
}) {
  return (
    <div className="empty">
      <Icon size={30} />
      <h3>{title}</h3>
      {children && <p>{children}</p>}
    </div>
  );
}
function Skeleton({
  width,
  height = 14,
  radius = 5,
}: {
  width: string | number;
  height?: number;
  radius?: number;
}) {
  return (
    <span
      className="t-skel skeleton-bar"
      style={{ width, height, borderRadius: radius }}
      aria-hidden="true"
    >
      <span className="t-skel-skeleton is-pulsing">
        <span className="skeleton-fill" />
      </span>
    </span>
  );
}
function SkeletonStats({ count = 3 }: { count?: number }) {
  return (
    <div
      className={`stats-grid ${count === 3 ? "three" : ""}`}
      aria-label="Loading summary"
      role="status"
    >
      {Array.from({ length: count }, (_, index) => (
        <div className="stat skeleton-stat" key={index}>
          <div>
            <Skeleton width="48%" height={11} />
            <Skeleton width={18} height={18} radius={6} />
          </div>
          <Skeleton width={62} height={38} radius={7} />
        </div>
      ))}
    </div>
  );
}
function SkeletonProjectTable() {
  return (
    <div className="project-table" role="status" aria-label="Loading projects">
      <div className="table-head">
        <span>Project</span>
        <span>State</span>
        <span>Deployment</span>
        <span>Route</span>
        <span />
      </div>
      {Array.from({ length: 6 }, (_, index) => (
        <div className="project-row skeleton-project-row" key={index}>
          <span className="project-name">
            <Skeleton width={34} height={36} radius={8} />
            <span className="skeleton-lines">
              <Skeleton width={index % 2 ? 150 : 116} height={16} />
              <Skeleton width={108} height={11} />
            </span>
          </span>
          <Skeleton width={78} height={25} />
          <span className="skeleton-lines">
            <Skeleton width="75%" height={14} />
            <Skeleton width="60%" height={11} />
          </span>
          <span className="skeleton-lines">
            <Skeleton width="78%" height={14} />
            <Skeleton width="50%" height={11} />
          </span>
          <Skeleton width={10} height={16} />
        </div>
      ))}
    </div>
  );
}
function SkeletonRows({
  count = 3,
  label = "Loading server data",
}: {
  count?: number;
  label?: string;
}) {
  return (
    <div role="status" aria-label={label}>
      {Array.from({ length: count }, (_, index) => (
        <div className="inventory-row skeleton-list-row" key={index}>
          <Skeleton width={42} height={42} radius={9} />
          <div className="skeleton-lines">
            <Skeleton width={index % 2 ? 185 : 138} height={17} />
            <Skeleton width={index % 2 ? 120 : 155} height={12} />
          </div>
          <Skeleton width={82} height={24} />
        </div>
      ))}
    </div>
  );
}
function Brand() {
  return (
    <>
      <img className="brand-mark" src={dockyardIcon} alt="" />
      <span>
        dockyard<span className="brand-dot">.</span>
      </span>
    </>
  );
}
function LockedScreen({
  loading,
  retry,
  busy,
  error,
  unlock,
  savedServers,
  revealServers,
  switchServer,
  overlay = false,
}: {
  loading: boolean;
  retry: boolean;
  busy: boolean;
  error: string;
  unlock: (stay: boolean) => void;
  savedServers: SavedServer[] | null;
  revealServers?: () => void;
  switchServer: (id: string) => void;
  overlay?: boolean;
}) {
  const dialog = useRef<HTMLDialogElement>(null);
  const [stay, setStay] = useState(true);
  // A modal dialog sits above other open dialogs and makes the workspace inert.
  useEffect(() => {
    const node = dialog.current;
    if (overlay && node && !node.open) node.showModal();
    return () => node?.close();
  }, [overlay]);
  const card = (
    <div className="lock-card">
      <div className="lock-brand">
        <Brand />
      </div>
      <div className="lock-symbol">
        <LockKeyhole size={28} />
      </div>
      <h1>Locked</h1>
      {error && (
        <p className="lock-error" role="alert">
          {error}
        </p>
      )}
      <div className="lock-actions">
        <Button
          type="button"
          className="button primary lock-unlock"
          disabled={loading || busy}
          onClick={() => unlock(stay)}
          autoFocus={!loading}
        >
          <Fingerprint size={19} />
          {loading
            ? "Checking this Mac…"
            : busy
              ? "Waiting for macOS…"
              : retry
                ? "Retry"
                : "Unlock with Touch ID"}
        </Button>
        {!retry && (
          <label className="lock-stay">
            <input
              type="checkbox"
              role="switch"
              checked={stay}
              disabled={loading || busy}
              onChange={(e) => setStay(e.target.checked)}
            />
            <span className="lock-stay-track" aria-hidden="true" />
            Keep unlocked for 1 hour
          </label>
        )}
        {savedServers?.length ? (
          <label className="workspace-server">
            Saved servers
            <select
              value=""
              disabled={busy}
              onChange={(e) => switchServer(e.currentTarget.value)}
            >
              <option value="" disabled>
                Choose a server
              </option>
              {savedServers.map(({ id, profile }) => (
                <option key={id} value={id}>
                  {profile.name} · {profile.server_ip || profile.server_id}
                </option>
              ))}
            </select>
          </label>
        ) : revealServers && (
          <Button
            type="button"
            className="text-button"
            disabled={loading || busy}
            onClick={revealServers}
          >
            Switch server
          </Button>
        )}
      </div>
    </div>
  );
  return overlay ? (
    <dialog
      ref={dialog}
      className="lock-screen lock-overlay"
      aria-label="Dockyard is locked"
      onCancel={(e) => e.preventDefault()}
    >
      {card}
    </dialog>
  ) : (
    <main className="lock-screen">{card}</main>
  );
}
function App() {
  const [preview, setPreview] = useState(!api.native);
  const [session, setSession] = useState<Session>({
    unlocked: false,
    profile: null,
    jobs: [],
  });
  const [sessionReady, setSessionReady] = useState(!api.native);
  const [sessionLoadFailed, setSessionLoadFailed] = useState(false);
  const [hasEnrollment, setHasEnrollment] = useState(false);
  const [savedServers, setSavedServers] = useState<SavedServer[]>([]);
  const readyServers = savedServers.filter((server) => !server.setup_id);
  const [savedServerError, setSavedServerError] = useState("");
  const [lockedServers, setLockedServers] = useState<SavedServer[] | null>(null);
  const [switching, setSwitching] = useState(false);
  const switchInProgress = useRef(false);
  const [page, setPage] = useState<Page>("projects");
  const [initialServerTab, setInitialServerTab] = useState<ServerDetailsTab>("connection");
  const [shellRequest, setShellRequest] = useState<ShellRequest | null>(null);
  const [projects, setProjects] = useState<Project[]>([]);
  const [inventory, setInventory] = useState<Inventory | null>(null);
  const [jobs, setJobs] = useState<Job[]>([]);
  const [pending, setPending] = useState<Pending>(null);
  const [audit, setAudit] = useState<Audit[]>([]);
  const [selected, setSelected] = useState<string | null>(null);
  const activeServer = session.server_account;
  const serverScope = preview
    ? "preview"
    : activeServer && activeServer !== "primary"
      ? `saved-server:${activeServer}`
      : `server:${session.profile?.server_ip ?? ""}`;
  const recentProjects = useRecentProjects(serverScope, selected);
  const [projectSection, setProjectSection] = useState("overview");
  const [modal, setModal] = useState<Modal>(null);
  const [settingsOpen, setSettingsOpen] = useState(false);
  const [error, setError] = useState("");
  const [loading, setLoading] = useState(false);
  const [jobsReady, setJobsReady] = useState(false);
  const [authBusy, setAuthBusy] = useState(false);
  const serverUpdates = useServerUpdateSession(
    session.profile,
    api.native &&
      !preview &&
      session.unlocked &&
      !authBusy &&
      !!session.profile?.server_ip,
  );
  const [setupDialog, setSetupDialog] = useState<{
    serverAccount?: string;
    pending?: SavedServer;
  } | null>(null);
  const [updated, setUpdated] = useState<string>();
  const epoch = useRef(0);
  const unlocked = useRef(false);
  const refreshing = useRef<number | null>(null);
  const locked =
    api.native &&
    (!sessionReady ||
      sessionLoadFailed ||
      (hasEnrollment && !session.unlocked));
  // A workspace that was open stays rendered behind the lock overlay.
  const overlayLocked = locked && sessionReady && !!session.profile;
  const canUse = preview || session.unlocked || overlayLocked;
  function openServerDetails(tab: ServerDetailsTab = "connection") {
    setInitialServerTab(tab);
    setSelected(null);
    setError("");
    setPage("security");
  }
  const loseSession = useCallback(() => {
    epoch.current++;
    unlocked.current = false;
    setSession((s) => ({ ...s, unlocked: false, profile: null, jobs: [] }));
    setPreview(false);
    setProjects([]);
    setInventory(null);
    setJobs([]);
    setAudit([]);
    setPending(null);
    setModal(null);
    setSettingsOpen(false);
    setSelected(null);
    setInitialServerTab("connection");
    setShellRequest(null);
    setLockedServers(null);
    setSavedServers([]);
    setSavedServerError("");
    setUpdated(undefined);
    setLoading(false);
    setJobsReady(false);
    setSetupDialog(null);
    setError("");
  }, []);
  // Locking keeps the workspace mounted behind the lock overlay.
  const lockSession = useCallback(() => {
    epoch.current++;
    unlocked.current = false;
    setSession((s) => ({ ...s, unlocked: false, stay_until: null }));
    setSettingsOpen(false);
    setSetupDialog(null);
    setLockedServers(null);
    setLoading(false);
  }, []);
  const report = useCallback(
    (e: unknown) => {
      if (switchInProgress.current) return;
      const message = String(e);
      if (message.includes("SESSION_LOCKED")) {
        const version = epoch.current;
        const showLocked = () => {
          if (version !== epoch.current || switchInProgress.current) return;
          lockSession();
          setError("Your session is locked. Authenticate to continue.");
        };
        void api.sessionInfo().then((info) => {
          if (!info.unlocked) showLocked();
        }, showLocked);
      } else setError(message);
    },
    [lockSession],
  );
  // Workspace errors are toasts; the lock screen keeps its inline message.
  useEffect(() => {
    if (!error || locked) return;
    toast.error(error, { id: error });
    setError("");
  }, [error, locked]);
  const refresh = useCallback(
    async (ids?: string[]) => {
      if (!unlocked.current) return;
      const version = epoch.current;
      if (refreshing.current === version) return;
      refreshing.current = version;
      setLoading(true);
      setError("");
      try {
        // Saved writes are local state; keep them current even while the VPS
        // service is stopped and the project read cannot connect.
        const pending = await api.pendingInfo();
        if (epoch.current !== version) return;
        setPending(pending);
        const data = await api.read<{ projects: Project[] }>({
          kind: "projects",
        });
        if (epoch.current !== version) return;
        setProjects(data.projects ?? []);
        const inv = await api
          .read<Inventory>({ kind: "inventory" })
          .catch((e) => {
            if (epoch.current === version) report(e);
            return null;
          });
        if (epoch.current !== version) return;
        setInventory(inv);
        setUpdated(new Date().toISOString());
        const info = await api.sessionInfo();
        if (epoch.current !== version) return;
        if (!info.unlocked) {
          lockSession();
          return;
        }
        setSession((s) => ({ ...info, stay_until: s.stay_until }));
        const tracked = Array.from(new Set([...(ids ?? info.jobs)])).slice(
          0,
          10,
        );
        const fetched: Job[] = [];
        for (const job of tracked) {
          try {
            fetched.push(await api.read<Job>({ kind: "job", job }));
          } catch (e) {
            if (epoch.current === version) report(e);
          }
        }
        if (epoch.current !== version) return;
        setJobs(fetched);
        const remaining = await api.pendingInfo();
        if (epoch.current === version) setPending(remaining);
      } catch (e) {
        if (epoch.current === version) report(e);
      } finally {
        if (refreshing.current === version) refreshing.current = null;
        if (epoch.current === version) {
          setLoading(false);
          setJobsReady(true);
        }
      }
    },
    [report, lockSession],
  );
  useEffect(() => {
    if (!api.native) return;
    let disposed = false;
    let off: (() => void) | undefined;
    api
      .sessionInfo()
      .then((s) => {
        if (!disposed) {
          setSession(s);
          setHasEnrollment(Boolean(s.enrolled || s.unlocked));
          setSessionLoadFailed(false);
          setSessionReady(true);
          unlocked.current = s.unlocked;
          if (s.unlocked) void refresh();
        }
      })
      .catch((e) => {
        if (!disposed) {
          setSessionLoadFailed(true);
          setSessionReady(true);
          report(e);
        }
      });
    listen("session-locked", () => {
      lockSession();
    })
      .then((u) => {
        if (disposed) u();
        else off = u;
      })
      .catch(report);
    return () => {
      disposed = true;
      off?.();
    };
  }, [lockSession, refresh, report]);
  useEffect(() => {
    if (preview || !session.unlocked) return;
    const timer = setInterval(() => void refresh(), 30000);
    return () => clearInterval(timer);
  }, [preview, session.unlocked, refresh]);
  const reloadServers = useCallback(async () => {
    const version = epoch.current;
    try {
      const entries = await api.savedServers();
      if (version !== epoch.current) return;
      setSavedServers(entries);
      setSavedServerError("");
    } catch (cause) {
      if (version === epoch.current) setSavedServerError(String(cause));
    }
  }, []);
  useEffect(() => {
    if (api.native && session.unlocked && !preview) void reloadServers();
  }, [activeServer, preview, reloadServers, session.unlocked]);
  const closeSetup = useCallback(() => {
    setSetupDialog(null);
    if (unlocked.current) void reloadServers();
  }, [reloadServers]);

  async function revealServers() {
    setAuthBusy(true);
    setError("");
    try {
      setLockedServers((await api.savedServers(true)).filter((server) => !server.setup_id));
    } catch (cause) {
      report(cause);
    } finally {
      setAuthBusy(false);
    }
  }

  async function switchServer(id: string) {
    if (
      !id ||
      switchInProgress.current ||
      authBusy ||
      (session.unlocked && id === activeServer)
    ) return;
    switchInProgress.current = true;
    setSwitching(true);
    setAuthBusy(true);
    setError("");
    epoch.current++;
    unlocked.current = false;
    try {
      const next = await api.switchServer(id);
      loseSession();
      setSavedServers(lockedServers ?? savedServers);
      setPage("projects");
      setProjectSection("overview");
      setSession(next);
      setHasEnrollment(true);
      setSessionLoadFailed(false);
      unlocked.current = true;
      switchInProgress.current = false;
      void refresh(next.jobs);
    } catch (cause) {
      switchInProgress.current = false;
      if (String(cause).includes("SESSION_LOCKED")) lockSession();
      else unlocked.current = session.unlocked;
      setLoading(false);
      setError(String(cause));
    } finally {
      switchInProgress.current = false;
      setSwitching(false);
      setAuthBusy(false);
    }
  }

  async function authenticate(method: "enroll" | "unlock", stay = false) {
    if (!api.native) {
      setError(
        "Install the native macOS app to enroll a server. This browser preview has no API access.",
      );
      return;
    }
    // Unlocking resumes the workspace where it was; enrolling starts fresh.
    const resume = method === "unlock" && !preview && !!session.profile;
    if (resume) lockSession();
    else loseSession();
    setPreview(false);
    setAuthBusy(true);
    setError("");
    try {
      const s =
        method === "unlock" ? await api.unlock(stay) : await api.enroll();
      epoch.current++;
      unlocked.current = true;
      setSession(s);
      setLockedServers(null);
      setHasEnrollment(true);
      setSessionLoadFailed(false);
      setPreview(false);
      if (!resume) setPage("projects");
      if (s.stay_until)
        toast.success(
          `Staying unlocked until ${new Date(s.stay_until).toLocaleTimeString([], { hour: "numeric", minute: "2-digit" })}`,
        );
      await refresh(s.jobs);
    } catch (e) {
      report(e);
    } finally {
      setAuthBusy(false);
    }
  }
  async function perform(mutation: unknown) {
    if (preview)
      throw new Error("Preview is read-only. Enroll this Mac to manage a VPS.");
    if (!activeServer) throw new Error("SESSION_LOCKED");
    const version = epoch.current;
    let result: { job_id: string };
    try {
      result = await api.mutate(mutation, activeServer);
    } finally {
      const saved = await api.pendingInfo().catch(() => undefined);
      if (version === epoch.current && saved !== undefined) setPending(saved);
    }
    if (version !== epoch.current) return;
    toast.success(`Operation accepted · ${result.job_id}`);
    setModal(null);
    await refresh([result.job_id, ...session.jobs]);
    setPage("deployments");
    setSelected(null);
  }
  async function simple(action: "start" | "restart", project: Project) {
    try {
      await perform({ action, project: project.id });
    } catch (e) {
      report(e);
    }
  }
  // Accepted operations wait in the VPS queue; follow them until each ends.
  const activeJobs = jobs.filter(
    (j) => j.status === "queued" || j.status === "running",
  );
  const activeKey = activeJobs.map((j) => j.job_id).join(",");
  useEffect(() => {
    if (!activeKey || preview || !api.native) return;
    const ids = activeKey.split(",");
    const timer = setInterval(async () => {
      try {
        const latest: Job[] = [];
        for (const job of ids)
          latest.push(await api.read<Job>({ kind: "job", job }));
        if (
          latest.some((j) => j.status !== "queued" && j.status !== "running")
        ) {
          clearInterval(timer);
          await refresh();
          return;
        }
        setJobs((current) =>
          current.map((j) => latest.find((l) => l.job_id === j.job_id) ?? j),
        );
      } catch {
        // Keep the bar; the next tick or a manual refresh retries.
      }
    }, 3000);
    return () => clearInterval(timer);
  }, [activeKey, preview, refresh]);
  const runningJob = activeJobs.find((j) => j.status === "running");
  const queuedJobs = activeJobs.filter((j) => j.status === "queued");
  async function doResolve() {
    if (!activeServer) return;
    const version = epoch.current;
    try {
      const result = await api.resolvePending(activeServer);
      if (version !== epoch.current) return;
      if (result.outcome === "not_applied" || result.outcome === "not_sent")
        toast.success("Unaccepted request discarded. You can submit a new operation.");
      else if (result.outcome === "applied")
        toast.success(`Found it · ${result.status?.replaceAll("_", " ")}`);
      await refresh();
    } catch (e) {
      if (version === epoch.current) report(e);
    } finally {
      const saved = await api.pendingInfo().catch(() => undefined);
      if (version === epoch.current && saved !== undefined) setPending(saved);
    }
  }
  async function doRetry() {
    if (!activeServer) return;
    const version = epoch.current;
    try {
      await api.retry(activeServer);
      if (version === epoch.current) await refresh();
    } catch (e) {
      if (version === epoch.current) report(e);
    } finally {
      const saved = await api.pendingInfo().catch(() => undefined);
      if (version === epoch.current && saved !== undefined) setPending(saved);
    }
  }
  async function retrySessionInfo() {
    setAuthBusy(true);
    setError("");
    try {
      const s = await api.sessionInfo();
      setSession(s);
      setHasEnrollment(Boolean(s.enrolled || s.unlocked));
      setSessionLoadFailed(false);
      unlocked.current = s.unlocked;
      if (s.unlocked) await refresh();
    } catch (e) {
      setError(String(e));
    } finally {
      setAuthBusy(false);
    }
  }
  const shownProjects = preview ? demoProjects : projects;
  const shownInventory = preview ? demoInventory : inventory;
  const shownJobs = preview ? demoJobs : jobs;
  const project = shownProjects.find((p) => p.id === selected);
  const migrationServer =
    api.native && !preview && session.unlocked && session.profile && activeServer
      ? {
          source: session.profile,
          activeServer,
          servers: savedServers,
          openSettings: () => setSettingsOpen(true),
        }
      : null;
  const observedProject = selected?.startsWith("observed:")
    ? shownInventory?.projects.find(
        (p) => !p.managed && p.id === selected.slice("observed:".length),
      )
    : undefined;
  const projectCount =
    shownProjects.length +
    (shownInventory?.projects.filter((p) => !p.managed).length ?? 0);
  const busy = authBusy || loading;
  const initialWorkspaceLoading = !preview && loading && !updated;
  const lockScreen = (
    <LockedScreen
      overlay={overlayLocked}
      loading={!sessionReady}
      retry={sessionLoadFailed}
      busy={authBusy}
      error={sessionReady ? error : ""}
      savedServers={lockedServers}
      revealServers={
        hasEnrollment && !sessionLoadFailed ? () => void revealServers() : undefined
      }
      switchServer={(id) => void switchServer(id)}
      unlock={(stay) => {
        if (sessionLoadFailed) void retrySessionInfo();
        else void authenticate("unlock", stay);
      }}
    />
  );
  if (locked && !overlayLocked) return lockScreen;
  return (
    <ServerUpdatesProvider value={serverUpdates}>
      <ProjectLogoScope.Provider value={serverScope}>
        {locked && lockScreen}
        <div
          key={activeServer ?? "workspace"}
          inert={switching}
          className={
            page === "terminal" && canUse
              ? "app-shell terminal-layout"
              : "app-shell"
          }
        >
          <aside className="sidebar">
            <div className="brand">
              <Brand />
            </div>
            {session.unlocked && !preview && readyServers.length > 1 && (
              <label className="workspace-server">
                {switching ? "Switching server…" : "Server"}
                <select
                  value={activeServer ?? ""}
                  onChange={(event) => void switchServer(event.currentTarget.value)}
                  disabled={authBusy}
                >
                  {readyServers.map(({ id, profile }) => (
                    <option key={id} value={id}>
                      {profile.name} · {profile.server_ip || profile.server_id}
                    </option>
                  ))}
                </select>
              </label>
            )}
            <div className="nav-label">Workspace</div>
            <nav>
              {nav.map((n) => (
                <Button
                  type="button"
                  key={n.id}
                  className={page === n.id ? "nav-item active" : "nav-item"}
                  onClick={() => {
                    setPage(n.id);
                    setSelected(null);
                    setError("");
                  }}
                >
                  <n.icon size={16} />
                  <span>{n.label}</span>
                  {n.id === "projects" &&
                    canUse &&
                    !initialWorkspaceLoading && <small>{projectCount}</small>}
                </Button>
              ))}
            </nav>
            <div className="sidebar-bottom">
              <Button
                type="button"
                className="nav-item"
                aria-haspopup="dialog"
                onClick={() => setSettingsOpen(true)}
              >
                <Settings2 size={16} />
                <span>Settings</span>
              </Button>
              <div
                className={
                  page === "security" ? "server-footer active" : "server-footer"
                }
              >
                <Button
                  type="button"
                  className="server-summary"
                  onClick={() => openServerDetails()}
                  aria-label="Open server details"
                >
                  <span className="server-symbol">
                    <Server size={18} />
                  </span>
                  <span className="server-summary-copy">
                    <strong>
                      {preview
                        ? "Preview workspace"
                        : (session.profile?.name ?? "Your VPS")}
                    </strong>
                    <span className="server-status">
                      <i
                        className={
                          session.unlocked && !preview
                            ? "green-dot"
                            : "gray-dot"
                        }
                      />
                      {preview
                        ? "Sample data"
                        : session.unlocked
                          ? "Connected"
                          : "Not connected"}
                    </span>
                  </span>
                </Button>
                <Button
                  type="button"
                  className="sidebar-lock"
                  aria-label="Lock session"
                  title="Lock session"
                  onClick={() => {
                    if (preview) loseSession();
                    else lockSession();
                    setPreview(false);
                    if (api.native) void api.lock();
                  }}
                >
                  <LockKeyhole size={16} />
                </Button>
              </div>
            </div>
          </aside>
          <main className="main">
            {preview && (
              <div className="preview-banner">
                <FileCode2 size={15} />
                <span>
                  <strong>Preview</strong> · Sample data
                </span>
                <Button
                  type="button"
                  onClick={() => {
                    setPreview(false);
                    openServerDetails();
                  }}
                >
                  Connect your VPS <ArrowRight size={14} />
                </Button>
              </div>
            )}
            {activeJobs.length > 0 && !preview && canUse && (
              <div className="activity-bar running" role="status">
                <LoaderCircle size={14} className="spin" aria-hidden="true" />
                <span>
                  {runningJob
                    ? `${activityVerb(runningJob.action)} ${projectName(projects, runningJob.project_id)}…`
                    : `${operationLabel(queuedJobs[0].action)} · ${projectName(projects, queuedJobs[0].project_id)} is queued`}
                  {runningJob &&
                    queuedJobs.length > 0 &&
                    ` · ${queuedJobs.length} queued`}
                </span>
                <button
                  type="button"
                  className="activity-link"
                  onClick={() => {
                    setPage("deployments");
                    setSelected(null);
                  }}
                >
                  Show
                </button>
              </div>
            )}
            {pending && !preview && canUse && (
              <div className="activity-bar unconfirmed" role="status">
                <CircleAlert size={14} aria-hidden="true" />
                <span>
                  {`${operationLabel(pending.action)} · ${projectName(projects, pending.project)} wasn't confirmed`}
                </span>
                <button
                  type="button"
                  className="activity-link"
                  disabled={busy}
                  title="Send the same request again"
                  onClick={() => void doRetry()}
                >
                  Send again
                </button>
                <Button
                  type="button"
                  className="button small"
                  disabled={busy}
                  onClick={() => void doResolve()}
                >
                  Check & clear
                </Button>
              </div>
            )}
            <div
              className={
                page === "terminal" && canUse
                  ? "content content-terminal"
                  : "content"
              }
            >
              {canUse && (
                <TerminalPage
                  visible={page === "terminal"}
                  native={api.native && !preview}
                  server={session.profile?.server_ip}
                  request={shellRequest}
                  report={report}
                />
              )}
              {page === "security" ? (
                <Security
                  initialTab={initialServerTab}
                  migration={
                    migrationServer && <ServerMigration key={activeServer} {...migrationServer} />
                  }
                  profile={session.profile}
                  unlocked={session.unlocked && !preview}
                  native={api.native}
                  busy={authBusy}
                  savedServers={savedServers}
                  activeServer={activeServer}
                  savedServerError={savedServerError}
                  reloadServers={reloadServers}
                  switchServer={(id) => void switchServer(id)}
                  authenticate={authenticate}
                  setup={(pending) => setSetupDialog({ serverAccount: activeServer ?? undefined, pending })}
                  explore={() => setPreview(true)}
                  openOperations={() => {
                    setSelected(null);
                    setPage("deployments");
                  }}
                  openDomains={() => {
                    setSelected(null);
                    setPage("domains");
                  }}
                  forget={async () => {
                    loseSession();
                    setPreview(false);
                    setAuthBusy(true);
                    try {
                      await api.forget();
                      loseSession();
                      setSession({ unlocked: false, profile: null, jobs: [] });
                      setHasEnrollment(false);
                      toast.success(
                        "Local enrollment removed. Revoke its key on the VPS to remove server access.",
                      );
                    } catch (e) {
                      report(e);
                    } finally {
                      setAuthBusy(false);
                    }
                  }}
                />
              ) : !canUse ? (
                <Connect
                  busy={authBusy}
                  authenticate={authenticate}
                  setup={() => setSetupDialog({})}
                  explore={() => setPreview(true)}
                />
              ) : page === "terminal" ? null : project ? (
                <ProjectDetail
                  key={project.id + String(preview)}
                  project={project}
                  migration={
                    migrationServer && (
                      <ServerMigration
                        key={JSON.stringify([
                          activeServer, project.id, project.active_slot,
                          project.slots[project.active_slot ?? ""]?.id, project.service_instances,
                        ])}
                        {...migrationServer}
                        currentProject={project}
                      />
                    )
                  }
                  initialTab={projectSection}
                  preview={preview}
                  enabled={preview || session.unlocked}
                  jobs={shownJobs}
                  refreshWorkspace={refresh}
                  openDeployments={() => {
                    setSelected(null);
                    setPage("deployments");
                  }}
                  open={setModal}
                  action={simple}
                  execute={perform}
                  report={report}
                  openServerDetails={() => openServerDetails()}
                  openShell={
                    api.native && !preview && session.profile?.server_ip
                      ? (s) => {
                          setShellRequest({
                            composeProject:
                              project.adoption?.compose_project ??
                              `dy-${session.profile!.server_id}-${project.id}-${s.slot}`,
                            composeService:
                              project.service_instances?.[s.name]?.name,
                            service: s.name,
                            nonce: Date.now(),
                          });
                          setPage("terminal");
                        }
                      : undefined
                  }
                />
              ) : observedProject ? (
                <ObservedProjectDetail
                  key={activeServer + ":" + observedProject.id}
                  serverAccount={activeServer || undefined}
                  project={observedProject}
                  serverName={session.profile?.name || session.profile?.server_id || "this server"}
                  inventory={shownInventory}
                  preview={preview}
                  perform={perform}
                  back={() => setSelected(null)}
                  openServerDetails={() => openServerDetails()}
                  browseDatabases={
                    api.native && !preview && session.unlocked && activeServer && session.profile?.server_ip
                      ? () => openServerDetails("databases")
                      : undefined
                  }
                />
              ) : page === "projects" ? (
                <Projects
                  serverUpdate={
                    api.native && !preview && session.profile?.server_ip ? (
                      <HomeServerUpdate
                        openOperations={() => {
                          setSelected(null);
                          setPage("deployments");
                        }}
                      />
                    ) : undefined
                  }
                  projects={shownProjects}
                  recentProjects={recentProjects}
                  inventory={shownInventory}
                  updated={updated}
                  loading={loading}
                  initialLoading={initialWorkspaceLoading}
                  select={(id) => {
                    setProjectSection("overview");
                    setSelected(id);
                  }}
                  selectObserved={(id) => setSelected(`observed:${id}`)}
                  create={() => setModal({ kind: "create" })}
                  refresh={() => {
                    if (!preview) void refresh();
                    else toast("This preview uses sample data.");
                  }}
                />
              ) : page === "deployments" ? (
                <Jobs
                  jobs={shownJobs}
                  projects={projects}
                  preview={preview}
                  loading={!preview && !jobsReady}
                  refresh={refresh}
                  report={report}
                />
              ) : page === "domains" ? (
                <ProviderDomains
                  preview={preview}
                  serverIP={session.profile?.server_ip}
                  routes={
                    <Domains
                      projects={shownProjects}
                      inventory={shownInventory}
                      loading={initialWorkspaceLoading}
                      select={(id) => {
                        setProjectSection("domains");
                        setPage("projects");
                        setSelected(id);
                      }}
                      open={setModal}
                    />
                  }
                />
              ) : page === "inventory" ? (
                <InventoryView
                  inventory={shownInventory}
                  loading={loading}
                  initialLoading={initialWorkspaceLoading}
                  refresh={() => {
                    if (!preview) void refresh();
                  }}
                />
              ) : (
                <AuditView
                  preview={preview}
                  events={audit}
                  setEvents={setAudit}
                  report={report}
                />
              )}
            </div>
            {page !== "terminal" && (
              <footer className="footer">
                <span>
                  <span className="tiny-mark">D</span>DOCKYARD{" "}
                  <span className="footer-dot">/</span> Service manager.
                </span>
                <span>
                  {preview
                    ? "Read-only preview"
                    : updated
                      ? `Last read ${ago(updated)}`
                      : "Awaiting private connection"}
                  <span className="footer-dot">·</span>v{desktopVersion}
                </span>
              </footer>
            )}
          </main>
          {settingsOpen && !locked && (
            <AppSettings
              enabled={api.native && !preview && session.unlocked}
              close={() => setSettingsOpen(false)}
            />
          )}
          {modal && canUse && (
            <OperationModal
              modal={modal}
              projects={shownProjects}
              observedIDs={(shownInventory?.projects ?? [])
                .filter((p) => !p.managed)
                .map((p) => p.id)}
              preview={preview}
              close={() => setModal(null)}
              perform={perform}
              report={report}
            />
          )}
          {setupDialog && (
            <SetupWizard
              serverAccount={setupDialog.serverAccount}
              pending={setupDialog.pending}
              close={closeSetup}
              ready={(s) => {
                if ("added_server" in s) {
                  closeSetup();
                  if (unlocked.current) toast.success("Server added. You can select it in Migration.");
                  return;
                }
                epoch.current++;
                unlocked.current = true;
                setSession(s);
                setHasEnrollment(true);
                setPreview(false);
                setSetupDialog(null);
                setPage("projects");
                toast.success(
                  "Dockyard is running on your VPS. Your server IP and connection are saved in Keychain.",
                );
                void refresh(s.jobs);
              }}
            />
          )}
        </div>
      </ProjectLogoScope.Provider>
    </ServerUpdatesProvider>
  );
}
function Connect({
  busy,
  authenticate,
  setup,
  explore,
}: {
  busy: boolean;
  authenticate: (m: "enroll" | "unlock") => void;
  setup: () => void;
  explore: () => void;
}) {
  return (
    <div className="connect">
      <div className="connect-visual">
        <div className="orbit orbit-one" />
        <div className="orbit orbit-two" />
        <div className="connect-icon">
          <Box size={44} />
        </div>
        <span className="orbit-node node-one">
          <Server size={21} />
        </span>
        <span className="orbit-node node-two">
          <ShieldCheck size={21} />
        </span>
        <span className="orbit-node node-three">
          <Layers3 size={21} />
        </span>
      </div>
      <h1>
        Connect your VPS{" "}
        <Help label="server connection">
          Set up Dockyard on an Ubuntu VPS, or import credentials for a server
          already configured. A saved connection unlocks with Touch ID.
        </Help>
      </h1>
      <div className="connect-actions">
        <Button
          type="button"
          className="button primary"
          disabled={busy}
          onClick={setup}
        >
          <Server size={17} />
          Set up Dockyard on your server
        </Button>
      </div>

      <div className="connect-actions">
        <Button
          type="button"
          className="button"
          disabled={busy}
          onClick={() => authenticate("enroll")}
        >
          <ShieldCheck size={17} />
          {busy ? "Waiting for macOS…" : "Import existing enrollment"}
        </Button>
        <Button
          type="button"
          className="button"
          disabled={busy}
          onClick={() => authenticate("unlock")}
        >
          <Fingerprint size={16} />
          Unlock with Touch ID
        </Button>
      </div>
      <Button type="button" className="text-button" onClick={explore}>
        Explore the interface <ArrowRight size={14} />
      </Button>
      <div className="trust-row">
        <span>
          <Check size={14} />
          Private HTTPS only
        </span>
        <span>
          <Check size={14} />
          macOS Keychain
        </span>
        <span>
          <Check size={14} />
          Touch ID required
        </span>
      </div>
    </div>
  );
}
function Projects({
  serverUpdate,
  projects,
  recentProjects,
  inventory,
  updated,
  loading,
  initialLoading,
  select,
  selectObserved,
  create,
  refresh,
}: {
  serverUpdate?: ReactNode;
  projects: Project[];
  recentProjects: string[];
  inventory: Inventory | null;
  updated?: string;
  loading: boolean;
  initialLoading: boolean;
  select: (s: string) => void;
  selectObserved: (id: string) => void;
  create: () => void;
  refresh: () => void;
}) {
  const [filter, setFilter] = useState("all");
  const [query, setQuery] = useState("");
  const [page, setPage] = useState(0);
  const observed = (inventory?.projects ?? []).filter((p) => !p.managed);
  const entries = [
    ...projects.map((project) => ({ kind: "managed" as const, project })),
    ...observed.map((project) => ({ kind: "observed" as const, project })),
  ];
  const recentOrder = new Map(recentProjects.map((id, index) => [id, index]));
  entries.sort((a, b) => {
    const key = (entry: (typeof entries)[number]) =>
      entry.kind === "observed"
        ? `observed:${entry.project.id}`
        : entry.project.id;
    return (
      (recentOrder.get(key(a)) ?? Infinity) -
      (recentOrder.get(key(b)) ?? Infinity)
    );
  });
  const filtered = entries.filter(({ kind, project }) => {
    const domains =
      kind === "managed"
        ? project.domains
        : (inventory?.sites ?? [])
            .filter((site) => site.project_ids.includes(project.id))
            .map((site) => site.host_matcher);
    const name = kind === "managed" ? project.app_id : project.name;
    return (
      (filter === "all" || project.environment === filter) &&
      `${name} ${project.id} ${domains.join(" ")}`
        .toLowerCase()
        .includes(query.toLowerCase())
    );
  });
  const maxPage = Math.max(0, Math.ceil(filtered.length / 20) - 1);
  const slice = filtered.slice(
    Math.min(page, maxPage) * 20,
    Math.min(page, maxPage) * 20 + 20,
  );
  if (initialLoading) {
    return (
      <>
        <div className="page-heading">
          <h1>Projects</h1>
          <Button type="button" className="button primary" onClick={create}>
            <Plus size={17} /> New project
          </Button>
        </div>
        {serverUpdate}
        <SkeletonStats />
        <div className="section-heading">
          <h2>Projects</h2>
          <RefreshCw size={16} className="spin" />
        </div>
        <div className="filters skeleton-filters" aria-hidden="true">
          <Skeleton width={390} height={37} radius={6} />
          <Skeleton width={195} height={36} radius={6} />
        </div>
        <SkeletonProjectTable />
      </>
    );
  }
  return (
    <>
      <div className="page-heading">
        <div>
          <h1>
            Projects{" "}
            <Help label="project management">
              Dockyard deployments and existing Compose stacks from /docker
              appear here. Choose Manage on this server to enable controls for an existing stack.
            </Help>
          </h1>
        </div>
        <Button type="button" className="button primary" onClick={create}>
          <Plus size={17} />
          New project
        </Button>
      </div>
      {serverUpdate}
      <div className="stats-grid three">
        <Stat
          label="Projects"
          value={entries.length}
          icon={Box}
          note="Dockyard deployments and existing Compose stacks"
        />
        <Stat
          label="Managed"
          value={projects.length}
          icon={Layers3}
          note="Projects Dockyard can deploy and control"
        />
        <Stat
          label="Existing Compose"
          value={observed.length}
          icon={FolderGit2}
          note="Read-only stacks found in /docker"
        />
      </div>
      <div className="workspace-grid">
        <div className="project-area">
          <div className="section-heading">
            <h2>
              Projects <span>{entries.length}</span>
            </h2>
            <Button
              type="button"
              className="icon-button"
              aria-label="Refresh workspace"
              title="Refresh workspace"
              disabled={loading}
              onClick={refresh}
            >
              <RefreshCw size={16} className={loading ? "spin" : ""} />
            </Button>
          </div>
          <div className="filters">
            <div className="segments">
              {["all", ...environments].map((e) => (
                <Button
                  type="button"
                  key={e}
                  className={filter === e ? "selected" : ""}
                  onClick={() => {
                    setFilter(e);
                    setPage(0);
                  }}
                >
                  {e === "all" ? "All environments" : labels[e as Environment]}
                </Button>
              ))}
            </div>
            <label className="search">
              <Search size={15} />
              <input
                aria-label="Search projects"
                placeholder="Find a project…"
                value={query}
                onChange={(e) => {
                  setQuery(e.target.value);
                  setPage(0);
                }}
              />
              <kbd>⌕</kbd>
            </label>
          </div>
          <div className="project-table">
            <div className="table-head">
              <span>Project</span>
              <span>State</span>
              <span>Deployment</span>
              <span>Route</span>
              <span />
            </div>
            {slice.map((entry) => {
              if (entry.kind === "observed") {
                const p = entry.project;
                const sites = (inventory?.sites ?? []).filter((site) =>
                  site.project_ids.includes(p.id),
                );
                const ports = p.services.flatMap((s) => s.published_ports);
                return (
                  <Button
                    type="button"
                    className="project-row"
                    key={`observed:${p.id}`}
                    onClick={() => selectObserved(p.id)}
                  >
                    <span className="project-name">
                      <ProjectLogo
                        project={`observed:${p.id}`}
                        name={p.name}
                        tone="sand"
                      />
                      <span>
                        <strong>{p.name}</strong>
                        <span className="env-label">
                          <i className="env-dot production" />
                          Production · existing
                        </span>
                      </span>
                    </span>
                    <span>
                      <Tag tone={p.present ? "neutral" : "red"}>
                        {p.present ? "Observed" : "Missing folder"}
                      </Tag>
                    </span>
                    <span className="deployment-label">
                      <FolderGit2 size={14} />
                      <span>
                        Existing Compose
                        <small>{p.services.length} services · read-only</small>
                      </span>
                    </span>
                    <span className="route-label">
                      <span>{sites[0]?.host_matcher ?? "No linked route"}</span>
                      <small>
                        {ports.length
                          ? `:${ports[0]} observed port`
                          : "No observed port"}
                        {sites.length > 1 ? ` · +${sites.length - 1} more` : ""}
                      </small>
                    </span>
                    <ChevronRight size={16} />
                  </Button>
                );
              }
              const p = entry.project;
              return (
                <Button
                  type="button"
                  className="project-row"
                  key={p.id}
                  onClick={() => select(p.id)}
                >
                  <span className="project-name">
                    <ProjectLogo project={p.id} name={p.app_id} />
                    <span>
                      <strong>{p.app_id}</strong>
                      <span className="env-label">
                        <i className={`env-dot ${p.environment}`} />
                        {labels[p.environment]}
                      </span>
                    </span>
                  </span>
                  <span>
                    <Tag
                      tone={
                        p.state === "running"
                          ? "green"
                          : p.state === "stopped"
                            ? "neutral"
                            : "amber"
                      }
                    >
                      <i
                        className={
                          p.state === "running" ? "green-dot" : "gray-dot"
                        }
                      />
                      {p.state.replaceAll("_", " ")}
                    </Tag>
                  </span>
                  <span className="deployment-label">
                    {p.zerodowntime ? <Layers3 size={14} /> : <Box size={14} />}
                    <span>
                      {p.zerodowntime ? "Seamless updates" : "Single instance"}
                      <small>
                        {p.active_slot ? "Live instance" : "Not deployed"}
                      </small>
                    </span>
                  </span>
                  <span className="route-label">
                    <span>
                      {p.domains[0] ?? p.external_domains?.[0] ?? "No domain"}
                    </span>
                    <small>
                      :{p.active_slot === "green" ? p.green_port : p.blue_port}
                      {p.domains.length > 1
                        ? ` · +${p.domains.length - 1} more`
                        : ""}
                    </small>
                  </span>
                  <ChevronRight size={16} />
                </Button>
              );
            })}
            {slice.length === 0 && (
              <Empty
                title={
                  entries.length
                    ? "No matching projects"
                    : inventory === null
                      ? "Inventory unavailable"
                      : "No projects found"
                }
              >
                {entries.length === 0 && inventory === null
                  ? "Refresh to read existing Compose stacks."
                  : entries.length === 0
                    ? "Create a project or check VPS inventory."
                    : undefined}
              </Empty>
            )}
          </div>
          <div className="table-footer">
            <span>
              {filtered.length} {filtered.length === 1 ? "project" : "projects"}
              {updated ? ` · Read ${ago(updated)}` : ""}
            </span>
            <div>
              <Button
                type="button"
                aria-label="Previous page"
                disabled={page === 0}
                onClick={() => setPage((p) => p - 1)}
              >
                <ChevronLeft size={15} />
              </Button>
              <span>
                {Math.min(page, maxPage) + 1} / {maxPage + 1}
              </span>
              <Button
                type="button"
                aria-label="Next page"
                disabled={page >= maxPage}
                onClick={() => setPage((p) => p + 1)}
              >
                <ChevronRight size={15} />
              </Button>
            </div>
          </div>
        </div>
      </div>
    </>
  );
}
function Stat({
  label,
  value,
  icon: Icon,
  note,
}: {
  label: string;
  value: number;
  icon: typeof Box;
  note: string;
}) {
  return (
    <div className="stat">
      <div>
        <span>
          {label}
          <Help label={label.toLowerCase()}>{note}</Help>
        </span>
        <Icon size={17} />
      </div>
      <strong>{value}</strong>
    </div>
  );
}
export function ProjectDetail({
  project: p,
  migration,
  initialTab = "overview",
  preview,
  enabled = true,
  open,
  action,
  execute,
  report,
  openServerDetails,
  jobs = [],
  refreshWorkspace,
  openDeployments,
  openShell,
}: {
  project: Project;
  migration?: ReactNode;
  preview: boolean;
  enabled?: boolean;
  open: (m: Modal) => void;
  action: (a: "start" | "restart", p: Project) => Promise<void>;
  execute: (m: unknown) => Promise<void>;
  report: (e: unknown) => void;
  openServerDetails: () => void;
  initialTab?: string;
  jobs?: Job[];
  refreshWorkspace?: () => Promise<void>;
  openDeployments?: () => void;
  openShell?: (service: Service) => void;
}) {
  const [tab, setTab] = useState(initialTab);
  const [migrationOpened, setMigrationOpened] = useState(initialTab === "migrate");
  const [configDirty, setConfigDirty] = useState(false);
  const [healthcheckRequest, setHealthcheckRequest] =
    useState<HealthcheckRequest>();
  const [services, setServices] = useState<Service[]>([]);
  const [updatingService, setUpdatingService] = useState<Service>();
  const [selectedServiceKey, setSelectedServiceKey] = useState("");
  const [logsTarget, setLogsTarget] = useState<Service>();
  const [connectingService, setConnectingService] = useState<Service>();
  const [servicesLoading, setServicesLoading] = useState(!preview);
  const [servicesError, setServicesError] = useState(false);
  const [statusError, setStatusError] = useState(false);
  const [servicesRefresh, setServicesRefresh] = useState(0);
  const [dnsLoading, setDnsLoading] = useState(!preview);
  const [status, setStatus] = useState<{
    health: string;
    route: string;
    busy: boolean;
    public_tls_state: string;
  }>();
  const [busy, setBusy] = useState(false);
  const [starting, setStarting] = useState(false);
  const [dns, setDNS] = useState<
    { hostname: string; assigned: boolean; dns_record_id?: string }[]
  >([]);
  const serviceRevision = JSON.stringify(p.service_instances ?? {});
  const operationRevision = JSON.stringify(
    jobs
      .filter((job) => job.project_id === p.id)
      .map((job) => [job.job_id, job.status, job.finished_at]),
  );
  const recoveryJob = jobs.find(
    (job) => job.project_id === p.id && job.status === "recovery_required",
  );
  const projectOperation = jobs.find(
    (job) =>
      job.project_id === p.id && ["queued", "running"].includes(job.status),
  );
  const imageCheck = useServiceImages(
    p.id,
    p.slots[p.active_slot ?? "blue"]?.id ?? "",
    enabled &&
      !preview &&
      p.mode === "compose" &&
      p.state === "running" &&
      (tab === "overview" || tab === "services") &&
      !projectOperation &&
      !recoveryJob &&
      !status?.busy,
    undefined,
    JSON.stringify([servicesRefresh, serviceRevision, operationRevision]),
  );
  const imageUpdates =
    imageCheck?.services?.filter((s) => s.status === "available") ?? [];
  const startBlocked =
    preview ||
    starting ||
    p.state !== "stopped" ||
    !p.active_slot ||
    !p.slots[p.active_slot] ||
    Boolean(recoveryJob || projectOperation || status?.busy);
  async function startProject() {
    if (startBlocked) return;
    setStarting(true);
    try {
      await action("start", p);
    } catch (error) {
      report(error);
    } finally {
      setStarting(false);
    }
  }
  const needsServerUpdate =
    p.mode === "compose" &&
    services.some(
      (s) => s.slot === p.active_slot && serviceUpdatesNeedServerUpgrade(s),
    );
  function updateBlockedReason(s: Service) {
    if (servicesLoading || (!preview && !status && !statusError))
      return "Checking service availability…";
    if (servicesError || statusError)
      return "Could not check services. Refresh to try again.";
    if (recoveryJob)
      return "An interrupted operation needs recovery. Open Deployments.";
    if (p.state !== "running")
      return "Start this project before updating services.";
    if (starting || projectOperation || status?.busy)
      return "Another operation is running. Refresh when it finishes.";
    if (!s.updatable) return serviceUpdateUnavailableReason(s);
    return "";
  }
  useEffect(() => {
    let cancelled = false;
    if (!enabled) return;
    if (preview) {
      setServicesLoading(false);
      setDnsLoading(false);
      setServices([
        {
          name: "app",
          depends_on: [],
          updatable: true,
          seamless: p.environment === "production" && !p.zerodowntime,
          container_ports: [3000],
          host_ports: [
            p.active_slot === "green"
              ? (p.green_port ?? p.blue_port)
              : p.blue_port,
          ],
          update_reason: "This flavor uses a controlled restart.",
          slot: p.active_slot ?? "blue",
          image: p.releases[0].image,
          template_id: p.template_id,
          environment_revision: "env-preview",
        },
        {
          name: "worker",
          host_ports: [],
          depends_on: ["app"],
          updatable: true,
          seamless: false,
          update_reason: "Background workers use a controlled restart.",
          slot: p.active_slot ?? "blue",
          image: p.releases[0].image,
          template_id: "worker-node",
          environment_revision: "env-preview",
        },
      ]);
      setDNS(p.domains.map((hostname) => ({ hostname, assigned: true })));
      return;
    }
    setServicesLoading(true);
    setServicesError(false);
    setStatusError(false);
    setStatus(undefined);
    setDnsLoading(true);
    setServices([]);
    setDNS([]);
    void api
      .read<{ services: Service[] }>({
        kind: "project",
        project: p.id,
        view: "services",
      })
      .then((d) => {
        if (!cancelled) {
          setServices(d.services ?? []);
        }
      })
      .catch((e) => {
        if (!cancelled) {
          setServicesError(true);
          report(e);
        }
      })
      .finally(() => {
        if (!cancelled) setServicesLoading(false);
      });
    void api
      .read<NonNullable<typeof status>>({
        kind: "project",
        project: p.id,
        view: "status",
      })
      .then((projectStatus) => {
        if (!cancelled) setStatus(projectStatus);
      })
      .catch((e) => {
        if (!cancelled) {
          setStatusError(true);
          report(e);
        }
      });
    void api
      .read<
        | { hostname: string; assigned: boolean; dns_record_id?: string }[]
        | {
            domains: {
              hostname: string;
              assigned: boolean;
              dns_record_id?: string;
            }[];
          }
      >({ kind: "project", project: p.id, view: "domains" })
      .then((d) => {
        if (!cancelled) setDNS(Array.isArray(d) ? d : (d.domains ?? []));
      })
      .catch((e) => {
        if (!cancelled) report(e);
      })
      .finally(() => {
        if (!cancelled) setDnsLoading(false);
      });
    return () => {
      cancelled = true;
    };
  }, [
    p.id,
    p.releases.at(-1)?.id,
    p.domains.join(),
    p.state,
    p.active_slot,
    p.service_updates,
    serviceRevision,
    operationRevision,
    servicesRefresh,
    preview,
    enabled,
    report,
  ]);
  async function check() {
    setBusy(true);
    try {
      if (preview) {
        setStatus({
          health: "preview",
          route: "preview",
          busy: false,
          public_tls_state: "unverified",
        });
        return;
      }
      setStatus(
        await api.read({ kind: "project", project: p.id, view: "status" }),
      );
    } catch (e) {
      report(e);
    } finally {
      setBusy(false);
    }
  }
  return (
    <>
      <ProjectHeader
        project={p}
        onAddFlavor={() => open({ kind: "create", appID: p.app_id })}
        onDeploy={() =>
          p.mode === "compose"
            ? setTab("configuration")
            : open({ kind: "deploy", project: p })
        }
      />
      <nav className="tabs project-tabs" aria-label="Project sections">
        {[
          { id: "overview", label: "Overview", icon: LayoutDashboard },
          { id: "services", label: "Services", icon: Box },
          ...(p.mode === "compose"
            ? [{ id: "configuration", label: "Configuration", icon: FileCode2 }]
            : []),
          { id: "releases", label: "Releases", icon: History },
          { id: "logs", label: "Logs", icon: Terminal },
          { id: "domains", label: "Domains", icon: Globe2 },
          { id: "migrate", label: "Migrate", icon: Server },
        ].map(({ id, label }) => (
          <Button
            key={id}
            type="button"
            aria-pressed={tab === id}
            className={tab === id ? "selected" : ""}
            onClick={() => {
              if (
                id !== tab &&
                configDirty &&
                !window.confirm("Discard your unsaved configuration edits?")
              )
                return;
              if (id === "migrate") setMigrationOpened(true);
              setTab(id);
            }}
          >
            <span>{label}</span>
          </Button>
        ))}
      </nav>
      {migrationOpened && (
        <div hidden={tab !== "migrate"}>
          {p.mode !== "compose" || p.state !== "running" || !p.slots[p.active_slot ?? ""]?.id ? (
            <section className="panel">
              <h2>Migrate this project</h2>
              <p>Migration needs a running Compose project with an active release.</p>
            </section>
          ) : migration || (
            <section className="panel">
              <h2>Migrate this project</h2>
              <p>Unlock Dockyard Desktop to copy this project to another saved server.</p>
            </section>
          )}
        </div>
      )}
      {(tab === "overview" || tab === "services") &&
        imageUpdates.length > 0 && (
          <div className="project-image-notice" role="status">
            <span className="project-image-notice-icon">
              <ArrowUpRight size={18} />
            </span>
            <p>
              A new image is available for{" "}
              <strong>
                {imageUpdates.map((item) => item.service).join(", ")}
              </strong>
              .
            </p>
            <div>
              <Button
                type="button"
                className="text-button"
                onClick={() => {
                  const service = services.find(
                    (item) =>
                      item.slot === p.active_slot &&
                      item.name === imageUpdates[0].service,
                  );
                  if (service) setSelectedServiceKey(serviceKey(service));
                  setTab("services");
                }}
              >
                Review
              </Button>
              <Button
                type="button"
                className="button primary small"
                disabled={
                  servicesLoading ||
                  !services.some(
                    (service) =>
                      service.slot === p.active_slot &&
                      service.name === imageUpdates[0].service &&
                      !updateBlockedReason(service),
                  )
                }
                onClick={() => {
                  const service = services.find(
                    (item) =>
                      item.slot === p.active_slot &&
                      item.name === imageUpdates[0].service,
                  );
                  if (service && !updateBlockedReason(service)) {
                    setSelectedServiceKey(serviceKey(service));
                    setUpdatingService(service);
                    setTab("services");
                  }
                }}
              >
                Update
              </Button>
            </div>
          </div>
        )}
      {tab === "configuration" && (
        <ProjectConfiguration
          project={p}
          preview={preview}
          execute={execute}
          onDirtyChange={setConfigDirty}
          healthcheck={healthcheckRequest}
          onHealthcheckHandled={() => setHealthcheckRequest(undefined)}
        />
      )}
      {tab === "overview" && (
        <>
          <ProjectSummary
            project={p}
            onConfigure={() => setTab("services")}
            onDomains={() => setTab("domains")}
          />
          {p.adoption && (
            <p className="alert pending">
              {p.published_route
                ? "Managed in place · configure domains through Dockyard. Containers and their published ports stay in place."
                : p.service_updates
                  ? "Managed in place · individual app updates use Dockyard's website routes. Database services remain in this project."
                  : "Managed in place · Caddy routes remain in the existing Caddyfile. Update individual services from Services."}
            </p>
          )}
          <div className="detail-grid">
            <section className="panel">
              <div className="section-heading">
                <h2>App instances</h2>
                <Tag>
                  {p.zerodowntime
                    ? "Traffic switch after readiness"
                    : "Brief maintenance on deploy"}
                </Tag>
              </div>
              <div className="slot-grid">
                {(p.zerodowntime ? ["blue", "green"] : ["blue"]).map((s) => (
                  <div
                    key={s}
                    className={`slot-card ${s} ${p.active_slot === s ? "serving" : ""}`}
                  >
                    <div>
                      <span className="eyebrow">{instanceLabel(s)}</span>
                      <Tag tone={p.active_slot === s ? "green" : "neutral"}>
                        {p.active_slot === s ? "Live" : "Standby"}
                      </Tag>
                    </div>
                    <Server size={28} />
                    <h3>
                      127.0.0.1:
                      {s === p.active_slot &&
                      p.route_service &&
                      p.service_instances?.[p.route_service]?.port
                        ? p.service_instances[p.route_service].port
                        : s === "blue"
                          ? p.blue_port
                          : p.green_port}
                    </h3>
                    <p>
                      {s === p.active_slot &&
                      p.route_service &&
                      p.service_instances?.[p.route_service]
                        ? p.service_instances[p.route_service].release.id
                        : (p.slots[s]?.id ?? "No release recorded")}
                    </p>
                    <small className="mono">
                      {p.slots[s]?.image.split("@")[1]?.slice(0, 22) ??
                        "Awaiting Compose deployment"}
                      …
                    </small>
                  </div>
                ))}
              </div>
              <p className="muted">
                Instances show recorded metadata. Check live status to verify
                container health and the Caddy route.
              </p>
            </section>
            <section className="panel">
              <div className="section-heading">
                <h2>Live verification</h2>
                <Button
                  type="button"
                  className="button small"
                  disabled={busy}
                  onClick={() => void check()}
                >
                  <RefreshCw size={14} />
                  Check now
                </Button>
              </div>
              <details className="connection-details">
                <summary>Connection details</summary>
                <dl className="facts">
                  <dt>Container health</dt>
                  <dd>{status?.health ?? "Not checked"}</dd>
                  <dt>Caddy route</dt>
                  <dd>{status?.route ?? "Not checked"}</dd>
                  <dt>Job in progress</dt>
                  <dd>{status ? String(status.busy) : "Not checked"}</dd>
                  <dt>Public HTTPS</dt>
                  <dd>
                    {p.domains.length ? (
                      <Button
                        type="button"
                        className="text-button"
                        onClick={() => setTab("domains")}
                      >
                        Check domains
                      </Button>
                    ) : (
                      "No domains assigned"
                    )}
                  </dd>
                </dl>
              </details>
              <hr />
              <h3>Service controls</h3>
              <div className="controls">
                <Button
                  type="button"
                  className="button"
                  disabled={startBlocked}
                  onClick={() => void startProject()}
                >
                  <Zap size={14} />
                  {starting ? "Starting…" : "Start"}
                </Button>
                <Button
                  type="button"
                  className="button"
                  onClick={() => action("restart", p)}
                >
                  <RefreshCw size={14} />
                  Restart
                </Button>
                <Button
                  type="button"
                  className="button danger"
                  onClick={() => open({ kind: "stop", project: p })}
                >
                  Stop services
                </Button>
              </div>
              <p className="muted">
                Stopping preserves Compose files, releases and data volumes.
              </p>
            </section>
          </div>
        </>
      )}
      {tab === "services" && (
        <section className="services-section">
          {p.mode === "compose" && p.state === "stopped" && !recoveryJob && (
            <div className="service-update-notice" role="status">
              <div>
                <strong>Project stopped</strong>
                <p>
                  Service updates become available once this project is running.
                  Start its last recorded release, then return here after the
                  startup operation succeeds.
                </p>
                {(projectOperation || status?.busy) && (
                  <p>
                    Another operation is in progress. Wait for it to finish.
                  </p>
                )}
              </div>
              <Button
                type="button"
                className="button primary"
                disabled={startBlocked}
                onClick={() => void startProject()}
              >
                <Zap size={16} /> {starting ? "Starting…" : "Start project"}
              </Button>
            </div>
          )}
          {!servicesLoading && needsServerUpdate && (
            <div className="service-update-notice" role="status">
              <div>
                <strong>Server update required</strong>
                <p>
                  Install the latest Dockyard server in Server details →
                  Updates, then refresh Services to check individual and replica
                  updates. Updating Dockyard keeps your application containers
                  running.
                </p>
              </div>
              <Button
                type="button"
                className="button small"
                onClick={openServerDetails}
              >
                <Server size={14} /> Server details
              </Button>
            </div>
          )}
          {recoveryJob && (
            <div className="service-update-notice" role="alert">
              <div>
                <strong>Recovery required</strong>
                <p>
                  This project has an operation awaiting recovery. Resolve it in
                  Deployments, then refresh Services. Other projects can
                  continue.
                </p>
              </div>
              {openDeployments && (
                <Button
                  type="button"
                  className="button small"
                  onClick={openDeployments}
                >
                  <Layers3 size={14} /> View recovery
                </Button>
              )}
            </div>
          )}
          <ServicesWorkspace
            project={p}
            services={services}
            loading={servicesLoading}
            error={servicesError}
            images={imageCheck}
            selectedKey={selectedServiceKey}
            onSelect={setSelectedServiceKey}
            blockedReason={updateBlockedReason}
            controlsBlocked={Boolean(
              recoveryJob || projectOperation || status?.busy,
            )}
            onRefresh={() => {
              setServicesRefresh((n) => n + 1);
              if (!preview) void refreshWorkspace?.();
            }}
            onUpdate={setUpdatingService}
            onConnect={setConnectingService}
            onLogs={(service) => {
              setLogsTarget(service);
              setTab("logs");
            }}
            onShell={openShell}
          />
          {updatingService && (
            <ServiceUpdate
              key={p.id + updatingService.name}
              project={p}
              service={
                services.find(
                  (s) =>
                    s.name === updatingService.name &&
                    s.slot === updatingService.slot,
                ) ?? updatingService
              }
              preview={preview}
              execute={execute}
              onClose={() => setUpdatingService(undefined)}
              onAddHealthcheck={(port, path) => {
                setHealthcheckRequest({
                  service: updatingService.name,
                  image: updatingService.image ?? "",
                  port,
                  path,
                });
                setUpdatingService(undefined);
                setTab("configuration");
              }}
            />
          )}
          {connectingService && (
            <DomainConnection
              project={p}
              service={connectingService}
              preview={preview}
              execute={execute}
              close={() => setConnectingService(undefined)}
              blocked={Boolean(recoveryJob || projectOperation || status?.busy)}
            />
          )}
        </section>
      )}
      {tab === "releases" && (
        <section className="panel">
          <div className="section-heading">
            <h2>Release history</h2>
            <span className="muted">
              Rollback restores containers; database data is preserved.
            </span>
          </div>
          {[...p.releases].reverse().map((r, i) => (
            <div className="release-row" key={r.id}>
              <span className="timeline-dot">
                <Check size={14} />
              </span>
              <div>
                <strong>{r.id}</strong>
                <p>{ago(r.created_at)}</p>
                <code>{r.image}</code>
              </div>
              <Tag>{r.compose_revision ? "Compose" : "Legacy"}</Tag>
              <Button
                type="button"
                className="button small"
                onClick={() =>
                  open({ kind: "rollback", project: { ...p, releases: [r] } })
                }
              >
                Rollback <ArrowDownLeft size={14} />
              </Button>
            </div>
          ))}
          {!p.releases.length && (
            <Empty title="No releases yet">
              Deploy a Compose stack to create a release.
            </Empty>
          )}
        </section>
      )}
      {tab === "logs" && (
        <ProjectLogs
          key={`${p.id}/${logsTarget ? serviceKey(logsTarget) : "default"}`}
          initialService={logsTarget?.name}
          initialSlot={logsTarget?.slot}
          project={p}
          services={services}
          servicesLoading={servicesLoading}
          servicesError={servicesError}
          preview={preview}
          enabled={enabled}
          report={report}
        />
      )}
      {tab === "domains" && (
        <section className="panel">
          <div className="section-heading">
            <h2>Domains</h2>
            {(p.mode !== "compose" || p.zerodowntime) && (
              <Button
                type="button"
                className="button small"
                onClick={() => open({ kind: "routes", project: p })}
              >
                <Settings2 size={14} /> Edit routes
              </Button>
            )}
          </div>
          {dnsLoading && (
            <SkeletonRows count={3} label="Loading project domains" />
          )}
          {!dnsLoading && !dns.length && !p.external_domains?.length && (
            <Empty title="No connected domains">
              Connect a domain from a service in the Services tab.
            </Empty>
          )}
          {(p.external_domains ?? []).map((hostname) => (
            <div className="domain-row" key={hostname}>
              <Globe2 size={20} />
              <div>
                <strong>{hostname}</strong>
                <p>Current Caddyfile site · kept as is</p>
              </div>
            </div>
          ))}
          {dns.map((d) => (
            <div className="domain-row" key={d.hostname}>
              <Globe2 size={20} />
              <div>
                <strong>{d.hostname}</strong>
                <p>
                  {p.mode === "compose" && !p.zerodowntime
                    ? (() => {
                        if (!d.assigned) return "No service assigned";
                        const target = domainTarget(p, d.hostname);
                        const service = target?.service;
                        const port = target?.container_port;
                        return service
                          ? `${service}${port ? ` · container port ${port}` : ""}`
                          : "Service domain";
                      })()
                    : d.dns_record_id
                      ? "Cloudflare record tracked"
                      : "DNS record not tracked"}
                </p>
                {d.assigned && p.state === "stopped" ? (
                  <small>Routing activates after a healthy start.</small>
                ) : (
                  <DomainHTTPS
                    project={p.id}
                    hostname={d.hostname}
                    revision={JSON.stringify([
                      p.service_routes,
                      p.service_instances,
                      p.active_slot,
                      p.slots,
                      p.state,
                    ])}
                    disabled={preview || !d.assigned}
                  />
                )}
              </div>
              <Tag tone={d.assigned && p.state === "running" ? "green" : ""}>
                {d.assigned
                  ? p.state === "stopped"
                    ? "Pending activation"
                    : "Assigned"
                  : "Unassigned"}
              </Tag>
              <Button
                type="button"
                className="button small"
                disabled={
                  p.mode === "compose" && !p.zerodowntime
                    ? Boolean(recoveryJob || projectOperation || status?.busy)
                    : Boolean(d.dns_record_id)
                }
                onClick={() => {
                  if (preview) {
                    report("Preview is read-only.");
                    return;
                  }
                  if (p.mode === "compose" && !p.zerodowntime) {
                    open({
                      kind: "routes",
                      project: p,
                      service: d.assigned
                        ? domainTarget(p, d.hostname)?.service
                        : undefined,
                      domains: [d.hostname],
                    });
                    return;
                  }
                  void execute({
                    action: "dns",
                    project: p.id,
                    hostname: d.hostname,
                  }).catch(report);
                }}
              >
                <Cloud size={14} />
                {p.mode === "compose" && !p.zerodowntime
                  ? "Connect / DNS"
                  : "Create DNS"}
              </Button>
              {d.assigned && p.mode === "compose" && !p.zerodowntime && (
                <Button
                  type="button"
                  className="button small"
                  disabled={Boolean(
                    recoveryJob || projectOperation || status?.busy,
                  )}
                  onClick={() =>
                    open({
                      kind: "routes",
                      project: p,
                      service: domainTarget(p, d.hostname)?.service,
                      domains: [d.hostname],
                      unlink: true,
                    })
                  }
                >
                  Unlink
                </Button>
              )}
            </div>
          ))}
        </section>
      )}
    </>
  );
}
export function Jobs({
  jobs,
  projects,
  preview,
  loading,
  refresh,
  report,
}: {
  jobs: Job[];
  projects: Project[];
  preview: boolean;
  loading: boolean;
  refresh: () => Promise<void>;
  report: (e: unknown) => void;
}) {
  const [found, setFound] = useState<Job | null>(null);
  const [lookingUp, setLookingUp] = useState(false);
  return (
    <>
      <div className="page-heading">
        <div>
          <h1>
            Deployments{" "}
            <Help label="tracked deployments">
              The latest operations tracked by this Mac. Paste a job ID in the
              search box to look one up.
            </Help>
          </h1>
        </div>
        <Button
          type="button"
          className="button"
          onClick={() => {
            if (!preview) void refresh();
          }}
        >
          <RefreshCw size={15} />
          Refresh
        </Button>
      </div>
      <section className="panel">
        {loading && <SkeletonRows count={3} label="Loading operations" />}
        {lookingUp && <SkeletonRows count={1} label="Looking up operation" />}
        {!loading && (jobs.length > 0 || found) && (
          <JobsTable
            jobs={[
              ...(found ? [found] : []),
              ...jobs.filter((j) => j.job_id !== found?.job_id),
            ]}
            projects={projects}
            operationLabel={operationLabel}
            projectName={projectName}
            preview={preview}
            refresh={refresh}
            report={report}
            lookup={async (id) => {
              if (preview) return;
              setLookingUp(true);
              try {
                setFound(await api.read<Job>({ kind: "job", job: id }));
              } catch (e) {
                report(e);
              } finally {
                setLookingUp(false);
              }
            }}
          />
        )}
        {!jobs.length && !found && !loading && !lookingUp && (
          <Empty icon={Layers3} title="No deployments yet">
            Deploy a Compose stack to get started.
          </Empty>
        )}
      </section>
    </>
  );
}

function Domains({
  projects,
  inventory,
  loading,
  select,
  open,
}: {
  projects: Project[];
  inventory: Inventory | null;
  loading: boolean;
  select: (s: string) => void;
  open: (m: Modal) => void;
}) {
  if (loading) {
    return (
      <>
        <section className="panel">
          <h2>Managed routes</h2>
          <SkeletonRows label="Loading managed routes" />
        </section>
        <section className="panel">
          <h2>Observed Caddy sites</h2>
          <SkeletonRows label="Loading Caddy sites" />
        </section>
      </>
    );
  }
  return (
    <>
      <section className="panel">
        <h2>Managed routes</h2>
        {projects.flatMap((p) =>
          p.domains.map((d) => (
            <div className="domain-row" key={d}>
              <Globe2 size={20} />
              <div>
                <Button
                  type="button"
                  className="text-button"
                  onClick={() => select(p.id)}
                >
                  {d} <ArrowUpRight size={13} />
                </Button>
                <p>
                  {p.app_id} · {domainTarget(p, d)?.service || "Website"}
                  {p.state === "stopped"
                    ? " · Pending activation"
                    : ` · 127.0.0.1:${domainTarget(p, d)?.host_port || (p.active_slot === "green" ? p.green_port : p.blue_port)}`}
                </p>
              </div>
              <Tag>{labels[p.environment]}</Tag>
              <Button
                type="button"
                className="button small"
                onClick={() =>
                  open({
                    kind: "routes",
                    project: p,
                    service: domainTarget(p, d)?.service,
                    domains: [d],
                  })
                }
              >
                Edit route
              </Button>
              {p.mode === "compose" && !p.zerodowntime && (
                <Button
                  type="button"
                  className="button small"
                  onClick={() =>
                    open({
                      kind: "routes",
                      project: p,
                      service: domainTarget(p, d)?.service,
                      domains: [d],
                      unlink: true,
                    })
                  }
                >
                  Unlink
                </Button>
              )}
            </div>
          )),
        )}
        {!projects.length && <Empty title="No managed domains" />}
        {projects
          .filter((p) => p.adoption && !p.domains.length)
          .map((p) => (
            <div className="domain-row" key={p.id}>
              <Globe2 size={20} />
              <div>
                <strong>{p.external_domains?.join(", ") || p.app_id}</strong>
                <p>{p.app_id} · No Dockyard-managed route</p>
              </div>
              <Button
                type="button"
                className="button small"
                onClick={() => select(p.id)}
              >
                Configure route
              </Button>
            </div>
          ))}
      </section>
      <section className="panel">
        <h2>Observed Caddy sites</h2>
        <p className="muted">
          SQLite inventory · last observed {ago(inventory?.caddy_observed_at)} ·
          read-only
        </p>
        {inventory?.sites.map((s, i) => (
          <div className="domain-row" key={i}>
            <FileCode2 size={20} />
            <div>
              <strong>{s.host_matcher}</strong>
              <p className="mono">
                {s.upstreams.join(", ") || "No reverse-proxy upstream"}
              </p>
            </div>
            <Tag>Observed</Tag>
          </div>
        ))}
        {!inventory?.sites.length && <Empty title="No observed sites" />}
      </section>
    </>
  );
}
function ObservedProjectDetail({
  project,
  serverName,
  serverAccount,
  inventory,
  preview,
  perform,
  back,
  openServerDetails,
  browseDatabases,
}: {
  project: Inventory["projects"][number];
  serverName: string;
  serverAccount?: string;
  inventory: Inventory | null;
  preview: boolean;
  perform: (mutation: unknown) => Promise<void>;
  back: () => void;
  openServerDetails: () => void;
  browseDatabases?: () => void;
}) {
  const [reviewOpen, setReviewOpen] = useState(false);
  const sites = (inventory?.sites ?? []).filter((site) =>
    site.project_ids.includes(project.id),
  );
  return (
    <>
      <div className="page-heading">
        <div>
          <Button type="button" className="text-button" onClick={back}>
            <ChevronLeft size={15} /> Projects
          </Button>
          <div className="observed-project-identity">
            <ProjectLogo
              project={`observed:${project.id}`}
              name={project.name}
              editable
            />
            <h1>{project.name}</h1>
          </div>
          <p>/docker/{project.name}</p>
        </div>
        <div className="heading-actions">
          <Tag>Existing Compose · read-only</Tag>
          {browseDatabases && (
            <Button type="button" className="button" onClick={browseDatabases}>
              <Database size={15} /> Browse databases
            </Button>
          )}
          <Button
            type="button"
            className="button primary"
            onClick={() => setReviewOpen(true)}
          >
            Manage on this server <ArrowRight size={16} />
          </Button>
        </div>
      </div>
      <div className="detail-meta">
        <Tag tone={project.present ? "green" : "red"}>
          {project.present ? "Folder present" : "Folder missing"}
        </Tag>
        <span>Production</span>
        <span>Observed {ago(inventory?.projects_observed_at)}</span>
      </div>
      <section className="panel">
        <div className="section-heading">
          <h2>Services in the Compose file</h2>
          <span className="count">{project.services.length}</span>
        </div>
        <p className="muted">
          {project.compose_files.join(" · ") || "Compose filename unavailable"}
        </p>
        {project.services.map((service) => (
          <div className="inventory-row" key={service.name}>
            <span className="job-icon">
              <Box size={17} />
            </span>
            <div>
              <strong>{service.name}</strong>
              {service.image && <p>{service.image}</p>}
            </div>
            <span className="mono">
              {service.published_ports.length
                ? service.published_ports.map((port) => `:${port}`).join(" · ")
                : "No published port"}
            </span>
          </div>
        ))}
        {!project.services.length && (
          <Empty title="Service metadata unavailable" />
        )}
      </section>
      <section className="panel">
        <div className="section-heading">
          <h2>Linked Caddy routes</h2>
        </div>
        {sites.map((site) => (
          <div className="inventory-row" key={site.host_matcher}>
            <Globe2 size={17} />
            <div>
              <strong>{site.host_matcher}</strong>
              <p>{site.upstreams.join(" · ")}</p>
            </div>
          </div>
        ))}
        {!sites.length && <p className="muted">No linked route found.</p>}
      </section>
      {project.warnings.length > 0 && (
        <div className="alert pending">
          Some metadata could not be read: {project.warnings.join(", ")}.
        </div>
      )}
      {reviewOpen && (
        <LocalManagementReview
          project={project}
          serverName={serverName}
          serverAccount={serverAccount}
          preview={preview}
          perform={perform}
          close={() => setReviewOpen(false)}
          openServerDetails={openServerDetails}
          browseDatabases={browseDatabases}
        />
      )}
    </>
  );
}
const migrationLabels: Record<string, string> = {
  INVENTORY_FRESH: "Refresh VPS inventory and resolve scan warnings.",
  SOURCE_PRESENT: "Restore the project folder before enabling management.",
  SOURCE_METADATA_COMPLETE: "Resolve Compose metadata warnings.",
  SINGLE_COMPOSE_FILE:
    "Multiple Compose files or overrides need a reviewed merge.",
  PROJECT_ID_SUPPORTED: "Project name must fit Dockyard's naming rules.",
  NO_MANUAL_CADDY_CUTOVER:
    "A live Caddy route needs a reviewed traffic switch.",
  NO_EXISTING_PUBLISHED_PORTS:
    "A live published port needs a replacement port and traffic switch.",
  APPROVED_TEMPLATES_CONFIGURED:
    "This VPS needs approved deployment templates before it can manage this stack.",
  SOURCE_FILE_TRUSTED:
    "The Compose file and its parent folders need safe root ownership.",
  SOURCE_FILE_READABLE: "The Compose file could not be read safely.",
  APP_TEMPLATE_UNAMBIGUOUS:
    "The app image must match exactly one approved template and use a digest.",
  COMPOSE_POLICY_COMPATIBLE:
    "Convert unsupported Compose settings to Dockyard's secure subset.",
  STATELESS_STACK: "Persistent volumes need a separate data migration plan.",
};
function localManagementCheckError(error: string) {
  if (error.includes("HTTP_404: NOT_FOUND")) {
    return "Update the Dockyard service on this VPS to check existing projects for local management.";
  }
  if (error.includes("HTTP_404: PROJECT_NOT_FOUND")) {
    return "This project is no longer in the VPS inventory. Refresh the inventory and try again.";
  }
  if (error.includes("SESSION_LOCKED")) {
    return "Your session locked. Unlock with Touch ID, then try again.";
  }
  return "Dockyard could not check the local stack. Check the server connection and try again.";
}
function LocalManagementReview({
  project,
  serverName,
  serverAccount,
  preview,
  close,
  openServerDetails,
  browseDatabases,
  perform,
}: {
  project: Inventory["projects"][number];
  serverName: string;
  serverAccount?: string;
  preview: boolean;
  close: () => void;
  openServerDetails: () => void;
  browseDatabases?: () => void;
  perform: (mutation: unknown) => Promise<void>;
}) {
  const [assessment, setAssessment] = useState<MigrationAssessment | null>(
    null,
  );
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [preparedService, setPreparedService] = useState("");
  const [revision, setRevision] = useState(0);
  useEffect(() => {
    if (preview) return;
    let active = true;
    setAssessment(null);
    setError("");
    api
      .read<MigrationAssessment>({ kind: "migration", project: project.id })
      .then((value) => {
        if (active) setAssessment(value);
      })
      .catch((cause) => {
        if (active) setError(String(cause));
      });
    return () => {
      active = false;
    };
  }, [preview, project.id, revision]);
  const messages: Record<string, string> = {
    PROJECT_DIRECTORY_EXISTS:
      "The snapshot folder already exists. Check that folder on the VPS before retrying; Dockyard will not overwrite it.",
    APP_ENVIRONMENT_EXISTS:
      "This application's production environment is already managed. Open that project instead.",
    PROJECT_EXISTS:
      "This project is already managed. Close this dialog and refresh Projects.",
    RECOVERY_REQUIRED:
      "A previous server operation needs recovery. Review its details in Deployments before enabling management.",
    MIGRATION_UNAVAILABLE:
      "Update the VPS service from Server details to enable adoption.",
    MIGRATION_CONTAINERS_NOT_FOUND:
      "Docker could not confirm any containers for this project folder. Local management requires an existing Compose stack.",
    MIGRATION_COMPOSE_IDENTITY_UNKNOWN:
      "The containers do not identify one Compose project and folder. Review their Compose labels before adoption.",
    MIGRATION_SERVICE_MISMATCH:
      "Docker’s containers and the services in this Compose file differ. Review the missing services to enable management.",
    MIGRATION_SOURCE_UNSAFE:
      "A Compose file is linked, outside the project folder, or too large. Use regular files inside the project folder.",
    MIGRATION_SOURCE_UNREADABLE:
      "Dockyard could not read the existing Compose files. Check their location and access on the VPS.",
    COMPOSE_VALIDATION_FAILED:
      "Docker could not validate the existing Compose configuration. Check its YAML and required environment values.",
    DOCKER_UNAVAILABLE:
      "Docker could not be reached. Check the Docker service in Server details.",
    PROJECT_ID_SUPPORTED:
      "The project folder name must use lowercase letters, numbers and hyphens, starting with a letter.",
  };
  const blocked =
    assessment?.checks.filter((c) => c.status === "blocked") ?? [];
  const oldServer = !!assessment && assessment.strategy !== "adopt_in_place";
  const containerCheckBlocked = blocked.some(
    ({ code }) => code === "MIGRATION_CONTAINERS_NOT_FOUND" || code === "MIGRATION_SERVICE_MISMATCH",
  );
  return (
    <div className="modal-backdrop">
      <section
        className="modal wide migration-modal operation-modal"
        role="dialog"
        aria-modal="true"
        aria-labelledby="local-management-title"
      >
        <div className="modal-heading">
          <div>
            <span className="eyebrow">Local project management</span>
            <h2 id="local-management-title">Manage {project.name} on {serverName}</h2>
          </div>
          <Button
            type="button"
            className="icon-button"
            disabled={busy}
            aria-label="Close"
            onClick={close}
          >
            <X size={19} />
          </Button>
        </div>
        <div className="wizard-body">
          <p>
            This check determines whether Dockyard can deploy and control the
            existing Compose project on {serverName}.
          </p>
          {preview && (
            <div className="alert pending">
              Connect to your VPS to check this project.
            </div>
          )}
          {error && (
            <div className="alert error" role="alert">
              {error.includes("MIGRATION_SOURCE_CHANGED")
                ? "The stack changed since this review. Check the containers again before enabling management."
                : error.includes("SCOPE_REQUIRED") ||
                    error.includes("COMPOSE_ACCESS_REQUIRED")
                  ? "Enable Compose management in Server details, then try again."
                  : (messages[error.split(": ").at(-1) ?? ""] ??
                    localManagementCheckError(error))}
            </div>
          )}
          {!preview && !error && !assessment && (
            <SkeletonRows count={3} label="Checking existing stack" />
          )}
          {oldServer && (
            <div className="alert pending">
              Update the VPS service to version 0.4.0 or later to enable local project management.
            </div>
          )}
          {preparedService && <p className="migration-success" role="status"><strong>{preparedService}</strong> was created and verified stopped on {serverName}.</p>}
          {!oldServer && assessment && (
            <>
              {assessment.execution_available ? (
                <div className="migration-result">
                  <strong>
                    Ready to manage · {assessment.service_count} services
                  </strong>
                  <Check size={20} />
                </div>
              ) : (
                blocked.map((check) => (
                  <div className="alert pending" key={check.code}>
                    <span>
                      {messages[check.code] ??
                        migrationLabels[check.code] ??
                        "The stack could not be verified. Check the server connection and try again."}
                    </span>
                  </div>
                ))
              )}
              {serverAccount && !preview && blocked.some((c) => c.code === "MIGRATION_SERVICE_MISMATCH") && (
                <PrepareAppContainer account={serverAccount} server={serverName} project={project.id} busy={busy} setBusy={setBusy}
                  prepared={(name) => { setPreparedService(name); setRevision((n) => n + 1); }} />
              )}
              {containerCheckBlocked && (
                <details>
                  <summary>Check the database copy</summary>
                  <p>
                    Destination setup starts only PostgreSQL. The app container
                    can still be pending after a successful restore. To check
                    the restore, open <strong>{project.name} → Migrate → Database</strong> on the source server.
                  </p>
                  {browseDatabases && (
                    <Button type="button" className="button small" onClick={browseDatabases}>
                      <Database size={14} /> Browse databases on {serverName}
                    </Button>
                  )}
                </details>
              )}
              {assessment.execution_available && (
                <p>
                  Enabling management saves the current configuration and gives
                  you deployment controls and logs. Future redeployments use a
                  single instance and may briefly interrupt service.
                </p>
              )}
            </>
          )}
        </div>
        <div className="modal-footer">
          <Button
            type="button"
            className="button"
            disabled={busy}
            onClick={close}
          >
            Close
          </Button>
          {assessment?.execution_available &&
          assessment.source_sha256 &&
          !oldServer ? (
            <Button
              type="button"
              className="button primary"
              disabled={busy || preview || !!error}
              onClick={async () => {
                setBusy(true);
                setError("");
                try {
                  await perform({
                    action: "migrate",
                    project: project.id,
                    source_sha256: assessment.source_sha256,
                  });
                  close();
                } catch (e) {
                  setError(String(e));
                } finally {
                  setBusy(false);
                }
              }}
            >
              <Fingerprint size={18} />
              {busy ? "Enabling management…" : "Enable management with Touch ID"}
            </Button>
          ) : null}
          {(oldServer ||
            error.includes("HTTP_404") ||
            error.includes("SCOPE_REQUIRED") ||
            error.includes("COMPOSE_ACCESS_REQUIRED")) && (
            <Button
              type="button"
              className="button primary"
              disabled={busy}
              onClick={openServerDetails}
            >
              Server details <ArrowRight size={15} />
            </Button>
          )}
          {!preview && (error || (!oldServer && blocked.length > 0)) && (
            <Button
              type="button"
              className="button"
              disabled={busy}
              onClick={() => setRevision((n) => n + 1)}
            >
              Recheck project <RefreshCw size={15} />
            </Button>
          )}
        </div>
      </section>
    </div>
  );
}
function InventoryView({
  inventory: i,
  loading,
  initialLoading,
  refresh,
}: {
  inventory: Inventory | null;
  loading: boolean;
  initialLoading: boolean;
  refresh: () => void;
}) {
  if (initialLoading) {
    return (
      <>
        <div className="page-heading">
          <h1>VPS inventory</h1>
        </div>
        <SkeletonStats />
        <section className="panel">
          <h2>Observed projects</h2>
          <SkeletonRows count={5} label="Loading VPS inventory" />
        </section>
      </>
    );
  }
  return (
    <>
      <div className="page-heading">
        <div>
          <h1>
            VPS inventory{" "}
            <Help label="VPS inventory">
              Existing /docker projects and Caddy sites are synced as production
              inventory. Open an existing project and choose Manage on this
              server to enable deployment controls.
            </Help>
          </h1>
        </div>
        <Button
          type="button"
          className="button"
          disabled={loading}
          onClick={refresh}
        >
          <RefreshCw size={15} />
          Read inventory
        </Button>
      </div>
      <div className="stats-grid three">
        <Stat
          label="Observed projects"
          value={i?.projects.length ?? 0}
          icon={FolderGit2}
          note={`Last observed ${ago(i?.projects_observed_at)}`}
        />
        <Stat
          label="Caddy sites"
          value={i?.sites.length ?? 0}
          icon={Globe2}
          note={`Last observed ${ago(i?.caddy_observed_at)}`}
        />
        <Stat
          label="Reserved ports"
          value={i?.reserved_ports.length ?? 0}
          icon={Server}
          note={`Docker observed ${ago(i?.docker_observed_at)}`}
        />
      </div>
      {i?.warnings.map((w) => (
        <div className="alert pending" key={w}>
          {w}
        </div>
      ))}
      <section className="panel">
        {i?.projects.map((p) => (
          <div className="inventory-row" key={p.id}>
            <ProjectLogo
              project={p.managed ? p.id : `observed:${p.id}`}
              name={p.name}
              tone="sand"
            />
            <div>
              <strong>/docker/{p.name}</strong>
              <p>
                {p.compose_files.join(" · ")} · {p.services.length} services
              </p>
              <div className="chips">
                {p.services.map((s) => (
                  <Tag key={s.name}>
                    {s.name}
                    {s.published_ports.length
                      ? ` :${s.published_ports.join(", :")}`
                      : ""}
                  </Tag>
                ))}
              </div>
              {p.warnings.map((w) => (
                <p key={w} className="warning">
                  {w}
                </p>
              ))}
            </div>
            <div>
              <Tag tone={p.present ? "green" : "red"}>
                {p.present ? "Present" : "Missing directory"}
              </Tag>
              <p>{p.environment}</p>
              <Tag>{p.managed ? "Managed" : "Observed only"}</Tag>
            </div>
          </div>
        ))}
        {!i?.projects.length && (
          <Empty icon={Database} title="No inventory available">
            Refresh after connecting your server.
          </Empty>
        )}
      </section>
    </>
  );
}
function AuditView({
  preview,
  events,
  setEvents,
  report,
}: {
  preview: boolean;
  events: Audit[];
  setEvents: (s: Audit[]) => void;
  report: (e: unknown) => void;
}) {
  const [busy, setBusy] = useState(false);
  const [more, setMore] = useState(true);
  async function load(reset = false) {
    if (preview) return;
    setBusy(true);
    try {
      const after = reset ? 0 : (events.at(-1)?.event_id ?? 0);
      const d = await api.read<{ events: Audit[] }>({ kind: "audit", after });
      setEvents(reset ? d.events : [...events, ...d.events]);
      setMore(d.events.length === 100);
    } catch (e) {
      report(e);
    } finally {
      setBusy(false);
    }
  }
  useEffect(() => {
    if (!events.length) void load(true);
  }, []);
  return (
    <>
      <div className="page-heading">
        <div>
          <h1>
            Audit trail{" "}
            <Help label="audit trail">
              Server audit events include the actor and request ID. Viewing them
              requires permission to read all projects.
            </Help>
          </h1>
        </div>
        <Button
          type="button"
          className="button"
          disabled={preview || busy}
          onClick={() => void load(true)}
        >
          <RefreshCw size={15} />
          Read from start
        </Button>
      </div>
      <section className="panel">
        {events.map((e) => {
          const field = (key: string, fallback = "") =>
            typeof e.event[key] === "string"
              ? (e.event[key] as string)
              : fallback;
          return (
            <div className="audit-event" key={e.event_id}>
              <Tag>#{e.event_id}</Tag>
              <div className="audit-summary">
                <strong>
                  {field("Action", "Event")} · {field("ProjectID", "Server")}
                </strong>
                <p>
                  {field("ActorID", "Unknown actor")} · {ago(field("Time"))}
                </p>
                {field("Code") && <p className="warning">{field("Code")}</p>}
                <details className="connection-details">
                  <summary>Event details</summary>
                  <pre>{JSON.stringify(e.event, null, 2)}</pre>
                </details>
              </div>
              <Tag tone={field("Status") === "succeeded" ? "green" : "neutral"}>
                {field("Status", "Recorded")}
              </Tag>
            </div>
          );
        })}
        {busy && events.length === 0 && (
          <SkeletonRows count={5} label="Loading audit trail" />
        )}
        {events.length === 0 && !busy && (
          <Empty
            icon={History}
            title={
              preview
                ? "Audit events appear after connecting"
                : "No audit events loaded"
            }
          />
        )}
        {events.length > 0 && more && (
          <Button
            type="button"
            className="button"
            disabled={busy}
            onClick={() => void load()}
          >
            Load next 100
          </Button>
        )}
      </section>
    </>
  );
}
function Security({
  initialTab,
  profile: p,
  migration,
  unlocked,
  native,
  busy,
  savedServers,
  activeServer,
  savedServerError,
  reloadServers,
  switchServer,
  authenticate,
  setup,
  explore,
  forget,
  openOperations,
  openDomains,
}: {
  initialTab: ServerDetailsTab;
  profile: Profile | null;
  migration: ReactNode;
  unlocked: boolean;
  native: boolean;
  busy: boolean;
  savedServers: SavedServer[];
  activeServer: string | null | undefined;
  savedServerError: string;
  reloadServers: () => Promise<void>;
  switchServer: (id: string) => void;
  authenticate: (m: "enroll" | "unlock") => void;
  setup: (pending?: SavedServer) => void;
  explore: () => void;
  forget: () => void;
  openOperations: () => void;
  openDomains: () => void;
}) {
  return (
    <>
      <div className="page-heading">
        <div>
          <h1>
            Server details{" "}
            <Help label="connection security">
              Access uses this Mac’s dedicated credentials. Revoke other client
              keys on the VPS to limit access. A compromised Mac or copied
              credentials can impersonate a client. Production builds should be
              signed and notarized.
            </Help>
          </h1>
        </div>
        <Tag tone={unlocked ? "green" : "neutral"}>
          <LockKeyhole size={14} />
          {unlocked ? "Unlocked" : "Locked"}
        </Tag>
      </div>
      <ServerDetailsTabs
        initialTab={initialTab}
        key={
          p
            ? `${p.server_id}:${p.key_id}:${p.server_certificate_sha256}`
            : "unenrolled"
        }
        connection={
          <section className="panel enrollment-panel">
            <div className="server-card-header">
              <div className="security-symbol">
                <ShieldCheck size={28} />
              </div>
              <div>
                <h2>
                  {p?.name ?? "Connect your VPS"}
                  <Help label="enrollment">
                    Set up a new Ubuntu VPS, or import an enrollment for an
                    existing Dockyard server. Credentials are stored in macOS
                    Keychain. Removing local enrollment does not revoke its key
                    on the VPS.
                  </Help>
                </h2>
                {p?.server_ip && (
                  <p className="mono server-address">
                    {p.server_ip}:{p.ssh_port}
                  </p>
                )}
              </div>
            </div>
            {p && (
              <dl className="facts">
                <dt>API origin</dt>
                <dd className="mono">{p.origin}</dd>
                <dt>Server ID</dt>
                <dd>{p.server_id}</dd>
                <dt>Credential ID</dt>
                <dd>{p.key_id}</dd>
                <dt>Actor</dt>
                <dd>{p.actor_id}</dd>
                <dt>Server certificate pin</dt>
                <dd className="mono">{p.server_certificate_sha256}</dd>
                {p.server_ip && (
                  <>
                    <dt>SSH fingerprint</dt>
                    <dd className="mono">{p.ssh_fingerprint}</dd>
                  </>
                )}
              </dl>
            )}
            <div className="controls">
              {!p && (
                <Button
                  type="button"
                  className="button primary"
                  disabled={busy}
                  onClick={() => setup()}
                >
                  <Server size={15} />
                  Set up your server
                </Button>
              )}
              {!p && (
                <Button
                  type="button"
                  className="button primary"
                  disabled={!native || busy}
                  onClick={() => authenticate("enroll")}
                >
                  <Plus size={15} />
                  Import existing enrollment
                </Button>
              )}
              {!unlocked && (
                <Button
                  type="button"
                  className="button"
                  disabled={!native || busy}
                  onClick={() => authenticate("unlock")}
                >
                  <Fingerprint size={15} />
                  Unlock with Touch ID
                </Button>
              )}
            </div>
            {!native && (
              <p className="muted">Preview · use the Mac app to connect.</p>
            )}
            <div className="enrollment-secondary-actions">
              {p && native && savedServers.length < 2 && (
                <Button
                  type="button"
                  className="text-button danger-text"
                  disabled={busy}
                  onClick={forget}
                >
                  Remove local enrollment
                </Button>
              )}
              {!p && (
                <Button type="button" className="text-button" onClick={explore}>
                  Explore sample workspace <ArrowRight size={14} />
                </Button>
              )}
            </div>
          </section>
        }
        servers={
          native && unlocked && activeServer ? (
            <ServerManager
              servers={savedServers}
              active={activeServer}
              busy={busy}
              error={savedServerError}
              reload={reloadServers}
              select={switchServer}
              setup={setup}
            />
          ) : (
            <section className="panel">
              <h2>Manage Servers</h2>
              <p className="muted">Unlock Dockyard Desktop to manage saved servers.</p>
            </section>
          )
        }
        security={
          <section className="panel security-list">
            <h2>Layered access controls</h2>
            {[
              {
                icon: ShieldCheck,
                title: "Client certificate",
                text: "The server checks the client CA and certificate fingerprint. Rust verifies the enrolled CA, SAN, expiry and exact server certificate pin.",
              },
              {
                icon: Code2,
                title: "Signed requests",
                text: "HMAC includes the server, actor, scope, exact route and body hash. The server enforces scopes and project permissions.",
              },
              {
                icon: LockKeyhole,
                title: "Touch ID & Keychain",
                text: "Touch ID unlocks the app. It stays unlocked while active and locks after five minutes away. Sensitive changes require a fresh scan.",
              },
              {
                icon: History,
                title: "Safe retries",
                text: "Exact payloads and retry IDs are saved in Keychain before submission. An unconfirmed write blocks another write until it is checked; accepted writes wait in the VPS queue.",
              },
              {
                icon: Server,
                title: "Private connection",
                text: "API access uses a private connection and restricted SSH tunnel. Terminal access uses a separate root SSH connection. Touch ID is requested when your last Dockyard verification is more than two minutes old.",
              },
            ].map((s) => (
              <div className="security-item" key={s.title}>
                <s.icon size={20} />
                <div>
                  <h3>
                    {s.title}
                    <Help label={s.title}>{s.text}</Help>
                  </h3>
                </div>
                <Check size={15} />
              </div>
            ))}
          </section>
        }
        access={
          p?.server_ip && native && unlocked ? (
            <ServerAccess
              openDomains={openDomains}
              openDeployments={openOperations}
            />
          ) : (
            <section className="panel">
              <h2>Required server access</h2>
              <p className="muted">
                {!native
                  ? "Use the Mac app to check server access and deployment health."
                  : !p?.server_ip
                    ? "Connect an enrolled VPS to check server access and deployment health."
                    : "Unlock with Touch ID from the Connection tab to run server checks."}
              </p>
            </section>
          )
        }
        updates={
          p?.server_ip && native && unlocked ? (
            <ServerUpdater openOperations={openOperations} />
          ) : (
            <section className="panel">
              <h2>Server updates</h2>
              <p className="muted">
                {!native
                  ? "Use the Mac app to check for server updates."
                  : !p?.server_ip
                    ? "Connect an enrolled VPS to check for updates."
                    : "Unlock with Touch ID from the Connection tab to check for updates."}
              </p>
            </section>
          )
        }
        databases={
          p && native && unlocked && activeServer ? <DatabaseBrowser key={activeServer} account={activeServer} server={p.name || p.server_id}/> :
          <section className="panel"><h2>Databases</h2><p className="muted">Unlock an enrolled server in Dockyard Desktop to browse PostgreSQL tables and rows.</p></section>
        }
        migration={
          migration || (
            <section className="panel">
              <h2>Service migration</h2>
              <p className="muted">
                Open Dockyard Desktop and unlock the source server to prepare a
                service on another saved server.
              </p>
            </section>
          )
        }
      />
    </>
  );
}
function ServerAccess({
  openDomains,
  openDeployments,
}: {
  openDomains: () => void;
  openDeployments: () => void;
}) {
  const [report, setReport] = useState<api.ServerAccessReport | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [checkedAt, setCheckedAt] = useState<Date | null>(null);
  async function check() {
    setBusy(true);
    setError("");
    setReport(null);
    try {
      setReport(await api.checkServerAccess());
      setCheckedAt(new Date());
    } catch (e) {
      setError(String(e));
    } finally {
      setBusy(false);
    }
  }
  async function prepare() {
    setBusy(true);
    setError("");
    try {
      const next = await api.prepareServerAccess();
      setReport(next);
      setCheckedAt(new Date());
      if (next.update_directory === "ready")
        toast.success("Updater access is ready.");
    } catch (e) {
      setError(String(e));
    } finally {
      setBusy(false);
    }
  }
  const rows = report
    ? ([
        [
          "Root SSH",
          report.root_ssh,
          "Full server access for this Mac's pinned SSH connection.",
        ],
        [
          "Updater folder",
          report.update_directory === "ready",
          "A private, root-owned directory holds temporary update files.",
        ],
        [
          "Installed binaries",
          report.installed_binaries,
          "Dockyard binaries must be root-owned and executable.",
        ],
        [
          "SQLite database",
          report.database,
          "The updater needs access to back up the Dockyard database.",
        ],
        [
          "Dockyard service",
          report.service_active,
          "The service must be running before an update.",
        ],
      ] as const)
    : [];
  return (
    <section className="panel server-access">
      <div className="server-updater-heading">
        <div>
          <h2>Required server access</h2>
          <p className="muted">
            Check permissions, routes, and deployment readiness before updating
            services.
          </p>
        </div>
        <Button
          type="button"
          className="button"
          disabled={busy}
          onClick={() => void check()}
        >
          <RefreshCw size={16} />
          {busy ? "Checking…" : "Check access"}
        </Button>
      </div>
      {busy && (
        <p className="muted" role="status">
          Checking the server over its pinned SSH connection… This may take up
          to a minute.
        </p>
      )}
      {!busy && report && checkedAt && (
        <p className="muted server-access-checked">
          Checked at {checkedAt.toLocaleTimeString()} · Run again after changing
          server settings.
        </p>
      )}
      <div className="server-access-row">
        <span>
          Compose management{" "}
          <Help label="Compose management">
            Allows this Mac to deploy Compose stacks with full server
            privileges. Update the server before enabling access. Dockyard
            restarts briefly.
          </Help>
        </span>
        {report?.checks?.find((check) => check.id === "compose_access")
          ?.status === "ready" ? (
          <Tag tone="green">Enabled</Tag>
        ) : (
          <Button
            type="button"
            className="button"
            disabled={busy}
            onClick={async () => {
              setBusy(true);
              setError("");
              try {
                await api.enableComposeManagement();
                setReport(await api.checkServerAccess());
                setCheckedAt(new Date());
                toast.success("Compose management enabled.");
              } catch (e) {
                setError(String(e));
              } finally {
                setBusy(false);
              }
            }}
          >
            Enable with Touch ID
          </Button>
        )}
      </div>
      {report && (
        <>
          <ServerDiagnostics
            report={report}
            onRepaired={(next) => {
              setReport(next);
              setCheckedAt(new Date());
              toast.success("Server repair verified.");
            }}
            recheck={() => void check()}
            openDomains={openDomains}
            openDeployments={openDeployments}
          />
          <h3 className="server-access-updater-heading">Updater access</h3>
          <div className="server-access-grid">
            {rows.map(([label, allowed, detail]) => (
              <div className="server-access-row" key={label}>
                <span>
                  {label} <Help label={label}>{detail}</Help>
                </span>
                <Tag tone={allowed ? "green" : "neutral"}>
                  {allowed
                    ? "Ready"
                    : label === "Updater folder" &&
                        report.update_directory === "can_prepare"
                      ? "Needs setup"
                      : "Needs review"}
                </Tag>
              </div>
            ))}
          </div>
          {report.update_directory === "can_prepare" && (
            <Button
              type="button"
              className="button primary"
              disabled={busy}
              onClick={() => void prepare()}
            >
              Prepare updater access with Touch ID
            </Button>
          )}
          {report.update_directory === "manual_review" && (
            <p className="muted">
              Review ownership and permissions for
              /var/lib/dockyard-desktop-updates on the VPS.
            </p>
          )}
          {(!report.installed_binaries ||
            !report.database ||
            !report.service_active) && (
            <p className="muted">
              Review the flagged VPS items before updating. Dockyard will not
              change binaries, database permissions, or services from this
              check.
            </p>
          )}
        </>
      )}
      {error && (
        <div className="alert error" role="alert">
          {error}
        </div>
      )}
    </section>
  );
}
function composeError(error: unknown): string {
  const message = String(error);
  const explanations: Record<string, string> = {
    STATE_DIVERGED:
      "Dockyard could not reconcile the saved and live route state. Open Server details → Access & health and check Saved and live routes before retrying.",
    CADDY_UNAVAILABLE:
      "Dockyard could not read Caddy’s live configuration. Open Server details → Access & health and check the Private Caddy connection.",
    ADOPTED_ROUTES_PRESERVED:
      "This project keeps its existing Caddy routes. Update those routes in the server Caddyfile.",
    SCOPE_REQUIRED:
      "This Mac does not have permission for this project. Enable Compose management in Server details to allow access.",
    COMPOSE_ACCESS_REQUIRED:
      "Enable Compose management in Server details first.",
    COMPOSE_VALIDATION_FAILED:
      "Docker Compose could not validate this stack. Check YAML, required .env values, and referenced files on the VPS.",
    COMPOSE_INVALID:
      "Docker Compose could not validate the resolved configuration. Check the Compose file and referenced files on the VPS.",
    COMPOSE_ROUTE_SERVICE_MISSING:
      "The web service chosen for Caddy is missing from this Compose file.",
    COMPOSE_ROUTE_NOT_CONFIGURED:
      "Choose which Compose service receives this domain's traffic.",
    COMPOSE_ROUTE_INVALID:
      "Choose a web service and its container port when assigning domains.",
    COMPOSE_BLUE_GREEN_INCOMPATIBLE:
      "This stack cannot run two independent copies. Use a single instance for shared storage, host ports or fixed container names.",
    COMPOSE_BLUE_GREEN_HEALTHCHECK_REQUIRED:
      "Add a healthcheck to every service for seamless updates deployment, or use a single instance.",
    COMPOSE_NO_ACTIVE_SERVICES:
      "No active services were found. Check your Compose profiles and .env settings.",
  };
  return (
    Object.entries(explanations).find(([code]) =>
      message.includes(code),
    )?.[1] ?? message
  );
}
function OperationModal({
  modal: m,
  projects,
  observedIDs,
  preview,
  close,
  perform,
  report,
}: {
  modal: NonNullable<Modal>;
  projects: Project[];
  observedIDs: string[];
  preview: boolean;
  close: () => void;
  perform: (m: unknown) => Promise<void>;
  report: (e: unknown) => void;
}) {
  const p = m.kind === "create" ? undefined : m.project;
  const [step, setStep] = useState(
    m.kind === "create" || m.kind === "deploy" ? 0 : 1,
  );
  const [env, setEnv] = useState<Environment | "">("");
  const [existingApp, setExistingApp] = useState(
    m.kind === "create" ? (m.appID ?? "") : "",
  );
  const [projectName, setProjectName] = useState("");
  const [nameConflicts, setNameConflicts] = useState<
    Pick<Project, "id" | "app_id" | "environment">[]
  >([]);
  const identity = existingApp
    ? flavorIdentity(
        existingApp,
        env,
        [...projects, ...nameConflicts],
        observedIDs,
      )
    : projectIdentity(
        projectName,
        env,
        [...projects, ...nameConflicts],
        observedIDs,
      );
  const [routeService, setRouteService] = useState("web");
  const [routePort, setRoutePort] = useState("80");
  // A Compose project without a web service: connecting a domain picks the
  // service and redeploys, because the port binding is part of the release.
  const connecting =
    m.kind === "routes" &&
    p?.mode === "compose" &&
    !p.route_service &&
    !p.published_route &&
    !(p.adoption && !p.domains.length);
  const [routeServices, setRouteServices] = useState<Service[]>([]);
  useEffect(() => {
    if (!connecting || preview || !p) return;
    void api
      .read<{ services: Service[] }>({
        kind: "project",
        project: p.id,
        view: "services",
      })
      .then((d) => {
        const items = (d.services ?? []).filter(
          (s, i, all) => all.findIndex((x) => x.name === s.name) === i,
        );
        setRouteServices(items);
        const web = items.find((s) => s.container_ports?.length) ?? items[0];
        if (web) {
          setRouteService(web.name);
          setRoutePort(String(web.container_ports?.[0] ?? ""));
        }
      })
      .catch(() => setRouteServices([]));
  }, [connecting, preview, p?.id]);
  const [domains, setDomains] = useState(p?.domains.join("\n") ?? "");
  const zero = false;
  const [compose, setCompose] = useState("");
  const [variables, setVariables] = useState("");
  const [confirmation, setConfirmation] = useState("");
  const [release, setRelease] = useState(p?.releases.at(-1)?.id ?? "");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [accessRequired, setAccessRequired] = useState(false);
  const name =
    m.kind === "create"
      ? existingApp
        ? "Add project flavor"
        : "New project"
      : m.kind === "deploy"
        ? "Deploy Compose"
        : m.kind === "routes"
          ? "Edit Caddy routes"
          : m.kind === "stop"
            ? "Stop services"
            : "Rollback release";
  const target =
    m.kind === "deploy"
      ? projects.find((x) => x.app_id === p?.app_id && x.environment === env)
      : p;
  function choose(e: Environment) {
    setEnv(e);
  }
  async function submit(e: FormEvent) {
    e.preventDefault();
    if (preview) {
      setError("Preview is read-only. Connect your VPS to submit operations.");
      return;
    }
    if (
      m.kind === "deploy" &&
      (!compose.trim() ||
        lintCompose(compose).some((p) => p.severity === "error"))
    ) {
      setError(
        "Enter Compose configuration and fix the highlighted syntax errors.",
      );
      return;
    }
    setBusy(true);
    setError("");
    try {
      let mutation: unknown;
      if (m.kind === "create") {
        if (!identity)
          throw new Error("Enter a project name and choose an environment.");
        mutation = {
          action: "create",
          data: {
            id: identity.id,
            app_id: identity.app_id,
            environment: env,
            ...(domains.trim()
              ? { route_service: routeService, route_port: Number(routePort) }
              : {}),
            domains: domains
              .split(/[\n,]+/)
              .map((s) => s.trim())
              .filter(Boolean),
            zerodowntime: env === "production" && zero && !!domains.trim(),
          },
        };
      } else if (m.kind === "deploy") {
        if (!target)
          throw new Error(
            "Create this application environment before deploying.",
          );
        let vars: unknown;
        if (target.mode !== "compose" && variables.trim()) {
          vars = JSON.parse(variables);
          if (
            !vars ||
            Array.isArray(vars) ||
            typeof vars !== "object" ||
            Object.values(vars).some((v) => typeof v !== "string")
          )
            throw new Error(
              "Environment variables must be a JSON object of string values.",
            );
        }
        mutation = {
          action: "deploy",
          project: target.id,
          data: {
            environment: env,
            compose_yaml: compose,
            ...(target.mode === "compose"
              ? variables
                ? { env_file: variables }
                : {}
              : vars !== undefined
                ? { variables: vars }
                : {}),
          },
        };
      } else if (connecting) {
        const list = domains
          .split(/[\n,]+/)
          .map((s) => s.trim())
          .filter(Boolean);
        if (!list.length) throw new Error("Enter a domain to connect.");
        const config = await api.read<{
          release_id: string;
          compose_yaml: string;
        }>({ kind: "configuration", project: p!.id });
        if (!config.compose_yaml.trim())
          throw new Error(
            "Add this project's Compose file in Configuration first.",
          );
        const env = await api.readEnv(p!.id);
        mutation = {
          action: "deploy",
          project: p!.id,
          data: {
            environment: p!.environment,
            compose_yaml: config.compose_yaml,
            env_file: env.env_file,
            expected_release_id: config.release_id,
            domains: list,
            route_service: routeService,
            route_port: Number(routePort),
          },
        };
      } else if (m.kind === "routes")
        mutation = {
          action: "routes",
          project: p!.id,
          data: {
            domains: domains
              .split(/[\n,]+/)
              .map((s) => s.trim())
              .filter(Boolean),
          },
        };
      else if (m.kind === "stop")
        mutation = { action: "stop", project: p!.id, confirmation };
      else
        mutation = {
          action: "rollback",
          project: p!.id,
          release_id: release || null,
        };
      await perform(mutation);
      setVariables("");
      setCompose("");
    } catch (e) {
      if (
        m.kind === "create" &&
        /SCOPE_REQUIRED|COMPOSE_ACCESS_REQUIRED/.test(String(e))
      ) {
        setAccessRequired(true);
        setError(
          "This Mac is not allowed to create projects on this server yet.",
        );
      } else if (
        m.kind === "create" &&
        identity &&
        env &&
        /APP_ENVIRONMENT_EXISTS|PROJECT_EXISTS|PROJECT_DIRECTORY_EXISTS/.test(
          String(e),
        )
      ) {
        setNameConflicts((items) => [
          ...items,
          { ...identity, environment: env },
        ]);
        setError(
          existingApp
            ? "This flavor or folder was just created on the server. Refresh projects before trying again."
            : "That name was just taken on the server. A new available name is ready below; review and submit again.",
        );
      } else setError(composeError(e));
    } finally {
      setBusy(false);
    }
  }
  useEffect(() => {
    function key(e: KeyboardEvent) {
      if (e.key === "Escape" && !e.defaultPrevented && !busy) close();
    }
    if (m.kind === "routes" && p?.mode === "compose" && !p.zerodowntime) return;
    document.addEventListener("keydown", key);
    return () => document.removeEventListener("keydown", key);
  }, [busy, close]);
  if (m.kind === "routes" && p?.mode === "compose" && !p.zerodowntime)
    return (
      <DomainConnection
        project={p}
        initialService={m.kind === "routes" ? m.service : undefined}
        domains={m.kind === "routes" ? m.domains : undefined}
        unlink={m.kind === "routes" ? m.unlink : undefined}
        preview={preview}
        execute={perform}
        close={close}
      />
    );
  return (
    <div className="modal-backdrop">
      <section
        className={`modal operation-modal ${m.kind === "deploy" ? "wide" : ""}`}
        role="dialog"
        aria-modal="true"
        aria-labelledby="modal-title"
      >
        <div className="modal-heading">
          <div>
            <div className="eyebrow">
              {m.kind === "create" ? "Dockyard" : p?.app_id}
            </div>
            <h2 id="modal-title">{name}</h2>
          </div>
          <Button
            type="button"
            className="icon-button"
            aria-label="Close dialog"
            disabled={busy}
            onClick={close}
          >
            <X size={20} />
          </Button>
        </div>
        {(m.kind === "create" || m.kind === "deploy") && (
          <div className="wizard-steps">
            <span className={step === 0 ? "current" : "done"}>
              <i>{step > 0 ? <Check size={12} /> : 1}</i>Environment
            </span>
            <span className={step === 1 ? "current" : ""}>
              <i>2</i>
              {m.kind === "create" ? "Configuration" : "Compose & review"}
            </span>
          </div>
        )}
        {step === 0 ? (
          <div className="wizard-body">
            {m.kind === "create" && (
              <Select
                label="Project"
                value={existingApp}
                onValueChange={(value) => {
                  setExistingApp(value);
                  setEnv("");
                }}
                options={[
                  { value: "", label: "Create a new project" },
                  ...[...new Set(projects.map((p) => p.app_id))]
                    .sort()
                    .map((app) => ({
                      value: app,
                      label: `${app} · add a flavor`,
                    })),
                ]}
              />
            )}
            <h3>
              Flavor / environment{" "}
              <Help label="environments">
                Each app has separate development, staging and production
                environments. Seamless updates deployment is available only for
                stateless production stacks. Development and staging use one
                instance.
              </Help>
            </h3>
            <div className="environment-options">
              {environments.map((e) => (
                <Button
                  type="button"
                  key={e}
                  className={env === e ? "chosen" : ""}
                  disabled={
                    m.kind === "create" &&
                    !!existingApp &&
                    projects.some(
                      (p) => p.app_id === existingApp && p.environment === e,
                    )
                  }
                  onClick={() => choose(e)}
                >
                  <span className={`env-option-icon ${e}`}>
                    <Layers3 size={21} />
                  </span>
                  <span>
                    <strong>{labels[e]}</strong>
                    <small>
                      {m.kind === "create" &&
                      existingApp &&
                      projects.some(
                        (p) => p.app_id === existingApp && p.environment === e,
                      )
                        ? "Already created"
                        : e === "production"
                          ? "Seamless updates available"
                          : "Single instance"}
                    </small>
                    {m.kind === "deploy" && (
                      <small>
                        {projects.find(
                          (x) => x.app_id === p?.app_id && x.environment === e,
                        )?.id ?? "Create this environment first"}
                      </small>
                    )}
                  </span>
                  <span className="radio-choice">{env === e && <i />}</span>
                </Button>
              ))}
            </div>
            {m.kind === "create" && (
              <p className="muted">
                Each flavor has its own services, .env, Compose file, ports and
                Caddy domains. Supply the files for this flavor after creating
                it.
              </p>
            )}
            <div className="modal-footer">
              <span />
              <Button
                type="button"
                className="button primary"
                disabled={!env || (m.kind === "deploy" && !target)}
                onClick={() => setStep(1)}
              >
                Continue <ArrowRight size={15} />
              </Button>
            </div>
          </div>
        ) : (
          <form onSubmit={submit}>
            <div className="wizard-body">
              {error && (
                <div className="alert error" role="alert">
                  {error}
                </div>
              )}
              {accessRequired && m.kind === "create" && (
                <div className="project-access-recovery">
                  <Button
                    type="button"
                    className="button primary"
                    disabled={busy || preview}
                    onClick={async () => {
                      setBusy(true);
                      try {
                        await api.enableComposeManagement();
                        setAccessRequired(false);
                        setError("");
                        toast.success(
                          "Access enabled. You can submit this project now.",
                        );
                      } catch (e) {
                        setError(String(e));
                      } finally {
                        setBusy(false);
                      }
                    }}
                  >
                    <Fingerprint size={18} /> Enable access with Touch ID
                  </Button>
                  <Help label="enable project access">
                    Grants this Mac full Compose management on the server using
                    root SSH. Dockyard restarts briefly; running containers stay
                    up.
                  </Help>
                </div>
              )}
              {m.kind === "create" && !existingApp && (
                <>
                  <label htmlFor="project-name">
                    Project name
                    <input
                      id="project-name"
                      required
                      maxLength={120}
                      placeholder="e.g. Payments"
                      autoComplete="off"
                      value={projectName}
                      onChange={(e) => setProjectName(e.target.value)}
                      aria-describedby={
                        identity ? "project-name-preview" : undefined
                      }
                    />
                    {identity && (
                      <small
                        id="project-name-preview"
                        className="project-name-preview"
                        aria-live="polite"
                      >
                        {identity.adjusted
                          ? "Name already in use. Will create "
                          : "Will create "}
                        <strong>{identity.id}</strong>
                      </small>
                    )}
                  </label>
                </>
              )}
              {m.kind === "create" && existingApp && (
                <p>
                  Project <strong>{existingApp}</strong> · {env && labels[env]}
                </p>
              )}
              {m.kind === "create" && identity && (
                <p className="muted">
                  Files: <code>/docker/{identity.id}/compose.yml</code> and{" "}
                  <code>.env</code>
                </p>
              )}
              {(m.kind === "create" || m.kind === "routes") && (
                <>
                  <label htmlFor="project-domains">
                    <span className="field-title">
                      Domains
                      <Help label="project domains">
                        Optional: enter one domain per line to route traffic
                        through Caddy. Without domains, Compose controls
                        published ports.
                      </Help>
                    </span>
                    <textarea
                      id="project-domains"
                      required={p?.mode !== "compose" && m.kind === "routes"}
                      rows={3}
                      placeholder="app.example.com"
                      value={domains}
                      onChange={(e) => setDomains(e.target.value)}
                    />
                  </label>
                  {domains.trim() && (m.kind === "create" || connecting) && (
                    <div className="form-grid">
                      {connecting && routeServices.length > 0 ? (
                        <Select
                          label="Web service"
                          value={routeService}
                          options={routeServices.map((s) => ({
                            value: s.name,
                            label: s.name,
                          }))}
                          onValueChange={(name) => {
                            setRouteService(name);
                            const port = routeServices.find(
                              (s) => s.name === name,
                            )?.container_ports?.[0];
                            if (port) setRoutePort(String(port));
                          }}
                        />
                      ) : (
                        <label>
                          Web service
                          <input
                            required
                            value={routeService}
                            onChange={(e) => setRouteService(e.target.value)}
                            placeholder="web"
                          />
                        </label>
                      )}
                      <label>
                        Container port
                        <input
                          required
                          type="number"
                          min={1}
                          max={65535}
                          value={routePort}
                          onChange={(e) => setRoutePort(e.target.value)}
                        />
                      </label>
                    </div>
                  )}
                  {connecting && domains.trim() && (
                    <p className="configuration-note">
                      Connecting a domain redeploys {p?.app_id} so the web
                      service&apos;s port is published for Caddy. A host port is
                      chosen automatically.
                    </p>
                  )}
                  {domains.trim() && !connecting && (
                    <p className="configuration-note">
                      Host ports are managed automatically. Choose the service
                      and its container port; Dockyard keeps domain routing in
                      sync.
                    </p>
                  )}
                </>
              )}
              {m.kind === "deploy" && (
                <>
                  <div className="deploy-summary">
                    <div>
                      <Tag tone={env === "production" ? "green" : "neutral"}>
                        {env && labels[env]}
                      </Tag>
                      <strong>{target?.id}</strong>
                    </div>
                    <span>
                      {target?.zerodowntime
                        ? "Alternate slot → health checks → traffic switch"
                        : "Single instance · maintenance expected"}
                    </span>
                  </div>
                  <div className="section-heading">
                    <span className="field-title">
                      <label htmlFor="compose">Docker Compose YAML</label>
                      <Help label="Compose requirements">
                        {target?.mode === "compose"
                          ? "Docker Compose validates your stack. Referenced build contexts and files must already exist on the VPS. Seamless updates requires isolated services with health checks."
                          : "This older project uses its existing server template policy."}
                      </Help>
                    </span>
                    <Button
                      type="button"
                      className="button small"
                      disabled={preview || busy}
                      onClick={async () => {
                        try {
                          const yaml = await api.importCompose();
                          if (yaml) setCompose(composeForEditor(yaml));
                        } catch (e) {
                          setError(String(e));
                        }
                      }}
                    >
                      <Upload size={14} />
                      Import file
                    </Button>
                  </div>
                  <CodeEditor
                    value={compose}
                    onChange={setCompose}
                    readOnly={preview || busy}
                  />
                  <div className="editor-meta">
                    <span>
                      {new TextEncoder()
                        .encode(compose)
                        .length.toLocaleString()}{" "}
                      / 65,536 bytes
                    </span>
                  </div>
                  <label htmlFor="app-variables">
                    <span className="field-title">
                      {target?.mode === "compose"
                        ? ".env"
                        : "Environment variables (JSON)"}
                      <Help label="environment variables">
                        {target?.mode === "compose"
                          ? "Paste .env contents, or leave blank to reuse saved values. For a new project, blank means no values. Enter # empty to replace the saved file with an empty environment."
                          : "Leave blank to reuse the current snapshot. Enter {} for an empty environment."}
                      </Help>
                    </span>
                    {target?.mode === "compose" ? (
                      <CodeEditor
                        kind="env"
                        value={variables}
                        onChange={setVariables}
                        readOnly={preview || busy}
                      />
                    ) : (
                      <textarea
                        id="app-variables"
                        className="code-editor short"
                        rows={3}
                        spellCheck={false}
                        placeholder={
                          target?.mode === "compose"
                            ? "APP_URL=https://app.example.com"
                            : '{"APP_URL": "https://app.example.com"}'
                        }
                        value={variables}
                        onChange={(e) => setVariables(e.target.value)}
                      />
                    )}
                  </label>
                  {target?.mode === "compose" && (
                    <Button
                      type="button"
                      className="button small"
                      disabled={preview || busy}
                      onClick={async () => {
                        try {
                          const value = await api.importEnv();
                          if (value !== null)
                            setVariables(value || "# empty\n");
                        } catch (e) {
                          setError(String(e));
                        }
                      }}
                    >
                      <Upload size={14} /> Import .env
                    </Button>
                  )}
                </>
              )}
              {m.kind === "stop" && (
                <>
                  <div className="note warning-note">
                    <Activity size={20} />
                    <p>
                      Stops all services in <strong>{p?.id}</strong>. Serving
                      traffic will be interrupted. Compose files and volumes are
                      retained.
                    </p>
                  </div>
                  <label>
                    Type the project ID to confirm
                    <input
                      required
                      autoComplete="off"
                      placeholder={p?.id}
                      value={confirmation}
                      onChange={(e) => setConfirmation(e.target.value)}
                    />
                  </label>
                </>
              )}
              {m.kind === "rollback" && (
                <>
                  <p>
                    Restore a recorded Compose release for{" "}
                    <strong>{p?.id}</strong>. Persistent data is retained;
                    database changes are not reversed.
                  </p>
                  <Select
                    label="Release"
                    value={release}
                    onValueChange={setRelease}
                    options={
                      p?.releases.map((r) => ({
                        value: r.id,
                        label: `${r.id} · ${ago(r.created_at)}`,
                      })) ?? []
                    }
                  />
                </>
              )}
            </div>
            <div className="modal-footer">
              {m.kind === "create" || m.kind === "deploy" ? (
                <Button
                  className="text-button"
                  type="button"
                  disabled={busy}
                  onClick={() => setStep(0)}
                >
                  <ChevronLeft size={14} />
                  Environment
                </Button>
              ) : (
                <span className="muted">Touch ID required</span>
              )}
              <Button
                className={`button ${m.kind === "stop" ? "danger" : "primary"}`}
                disabled={
                  busy ||
                  preview ||
                  (m.kind === "create" && !identity) ||
                  (m.kind === "stop" && confirmation !== p?.id) ||
                  (m.kind === "deploy" &&
                    (new TextEncoder().encode(compose).length > 65536 ||
                      new TextEncoder().encode(variables).length > 65536))
                }
                type="submit"
              >
                {preview
                  ? "Preview · read-only"
                  : busy
                    ? "Submitting…"
                    : m.kind === "stop"
                      ? "Review stop"
                      : connecting
                        ? "Connect & deploy"
                        : "Review & submit"}
                <ArrowRight size={15} />
              </Button>
            </div>
          </form>
        )}
      </section>
    </div>
  );
}
export default App;
