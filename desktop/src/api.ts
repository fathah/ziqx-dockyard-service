import { Channel, invoke, isTauri } from "@tauri-apps/api/core";
import type { Read, Session, Pending, SavedServer, SetupPreview, SetupResult } from "./types";
export const native = isTauri();
export type ShellRequest = {
  composeProject: string;
  composeService?: string;
  service: string;
  nonce: number;
};
export const openTerminalWindow = (account: string, request?: ShellRequest) =>
  invoke<void>("open_terminal_window", { account, request: request ?? null });
export const sessionInfo = () => invoke<Session>("session_info");
export const unlock = (stay = false) => invoke<Session>("unlock", { stay });
export const enroll = () => invoke<Session>("enroll");
export const lock = () => invoke<void>("lock_session");
export const forget = () => invoke<void>("forget_device");
export const jevSettings = (action: "status" | "save" | "remove") =>
  invoke<boolean>("jev_settings", { action });
export const savedServers = (revealLocked = false) =>
  invoke<SavedServer[]>("server_list", { revealLocked });
export const addServer = () => invoke<void>("server_add");
export const switchServer = (id: string) =>
  invoke<Session>("server_switch", { id });
export const removeServer = (id: string) => invoke<void>("server_remove", { id });
type MigrationTarget = {
  project_id: string;
  app_id: string;
  environment: string;
  domains: string[] | null;
};
export type MigrationPreflight = {
  source: MigrationTarget & {
    server_id: string;
    folder: string;
    release_id?: string;
    blocker?: string;
    mounts: {
      service: string;
      type: string;
      volume?: string;
      destination: string;
      writable: boolean;
    }[];
  };
  destination: {
    server_id: string;
    folder_exists: boolean;
    projects: MigrationTarget[];
    site_matchers: string[];
    caddy_observed_at?: string;
  };
};
export const migrationPreflight = (project: string, destinationId: string) =>
  invoke<MigrationPreflight>("migration_preflight", { project, destinationId });
export type MigratorSide = "source" | "destination";
export type MigratorStatus = { server: string; state: "ready" | "setup_required" };
export type FolderReceipt = { backup: string; project_path: string; installed: boolean; reason?: string; bytes: number; entries: number; digest: string };
export type MongoCatalog = { service: string; databases: string[] };
export type MongoResult = { service: string; database: string; documents: number; collections: number; indexes: number; digest: string };
type CopyProgress = { phase: string; bytes: number };
export const mongoCatalog = (selection: DatabaseSelection, mongo: string) =>
  invoke<MongoCatalog>("migration_mongo_catalog", { ...selection, mongo });
export function copyMongo(selection: DatabaseSelection, mongo: string, sourceDb: string, targetDb: string, receipt: MigrationReceipt, report: (p: CopyProgress) => void) {
  const onProgress = new Channel<CopyProgress>();
  onProgress.onmessage = report;
  return invoke<MongoResult>("migration_mongo_copy", { ...selection, mongo, sourceDb, targetDb, digest:receipt.digest, service:receipt.service, onProgress });
}
export function copyProjectFolder(selection: VolumeSelection, verifyOnly: boolean, report: (p: CopyProgress) => void) {
  const onProgress = new Channel<CopyProgress>();
  onProgress.onmessage = report;
  return invoke<MigrationReceipt>("migration_folder_copy", { ...selection, verifyOnly, onProgress });
}
export type MigrationReceipt = {
  folder_copy?: FolderReceipt;
  source: string; destination: string; project: string; service: string;
  release: string; digest: string; files: string[];
};
export const migrationHelper = (serverAccount: string, destinationId: string, side: MigratorSide, install = false) =>
  invoke<MigratorStatus>("migration_helper", { serverAccount, destinationId, side, install });
export const migrationPrepare = (serverAccount: string, destinationId: string, project: string, service: string, release: string, verifyOnly = false) =>
  invoke<MigrationReceipt>("migration_prepare", { serverAccount, destinationId, project, service, release, verifyOnly });
export type VolumeSelection = {
  serverAccount: string; destinationId: string; project: string; service: string; release: string;
};
export type MigrationVolume = {
  name: string; targets: string[]; reason: string | null; token: string | null;
};
export type VolumeProgress = {
  phase: "scan" | "capture" | "direct_connect" | "direct_transfer" | "direct_bytes" | "source_verify" | "destination_verify"; bytes: number;
};
export type VolumeReceipt = {
  source: string; destination: string; project: string; service: string; release: string;
  name: string; staged: string; digest: string; entries: number; bytes: number;
};
export const migrationVolumePlan = (selection: VolumeSelection) =>
  invoke<{ volumes: MigrationVolume[] }>("migration_volume_plan", { ...selection });
export function migrationVolumeCopy(selection: VolumeSelection, token: string, verifyOnly: boolean, report: (p: VolumeProgress) => void) {
  const onProgress = new Channel<VolumeProgress>();
  onProgress.onmessage = report;
  return invoke<VolumeReceipt>("migration_volume_copy", { ...selection, token, verifyOnly, onProgress });
}
export type DatabaseSelection = Pick<VolumeSelection, "serverAccount" | "destinationId" | "project">;
export type DatabaseEndpoint = { id: string; name: string; kind: "docker" | "host"; compose: string; service: string; default_db: string };
export type DatabaseTarget = DatabaseEndpoint & { cluster_id: string; problem: string };
export type DatabaseSetupOption = { service: string; image: string; volume: string; mount: string; token: string };
export type DatabaseSetupPlan = { folder: string; options: DatabaseSetupOption[] };
export const reviewDatabaseSetup = (selection: DatabaseSelection, dump: string, service: string, digest: string) =>
  invoke<DatabaseSetupPlan>("migration_database_setup", { ...selection, dump, service, digest, approval: null });
export const startDestinationDatabase = (selection: DatabaseSelection, dump: string, service: string, digest: string, approval: string) =>
  invoke<DatabaseTarget>("migration_database_setup", { ...selection, dump, service, digest, approval });
export type SourceDatabase = { name: string; token: string };
export type DatabaseChoice = { endpoint: string; instance: string; database: string; token: string };
export const detectDatabase = (selection: DatabaseSelection, service: string) =>
  invoke<{ choice: DatabaseChoice | null; basis: "settings" | "jev" | "uncertain" | "no_candidates" | "settings_unmatched" | "jev_key_missing" }>(
    "migration_database_detect", { ...selection, service });
export type DatabaseCatalog = { databases: SourceDatabase[]; recovery: boolean };
type DatabaseContents = { tables: number; rows: number; large_objects: number; large_bytes: number; data_hash: string };
export type DatabaseDump = DatabaseContents & {
  source: string; destination: string; project: string; id: string; endpoint: string;
  origin: string; database: string; captured: string; bytes: number; sha256: string;
};
export type DatabaseRestore = DatabaseContents & { database: string; digest: string; dump: string; endpoint: string; cluster_id: string };
type DatabaseViews = { sources: DatabaseEndpoint[]; catalog: DatabaseCatalog; dumps: DatabaseDump[]; targets: DatabaseTarget[] };
export const inspectDatabases = <V extends keyof DatabaseViews>(selection: DatabaseSelection, view: V, selector = "") =>
  invoke<DatabaseViews[V]>("migration_database_inspect", { ...selection, view, selector });
type SnapshotProgress = {
  phase: "direct_connect" | "capture" | "direct_transfer" | "direct_bytes" | "source_verify" | "destination_verify";
  bytes: number;
};
export function stageDatabase(selection: DatabaseSelection, endpoint: string, token: string, report: (p: SnapshotProgress) => void) {
  const onProgress = new Channel<SnapshotProgress>();
  onProgress.onmessage = report;
  return invoke<DatabaseDump>("migration_database_dump", { ...selection, endpoint, token, onProgress });
}
export const restoreDatabase = (selection: DatabaseSelection, dump: string, target: DatabaseTarget, database: string) =>
  invoke<DatabaseRestore>("migration_database_restore", { ...selection, dump, endpoint: target.id, cluster: target.cluster_id, database });
export type SyncProgress = { phase: "compare" | "transfer" | "verify" | "recheck"; bytes: number };
export type DatabaseSync = {
  applied: DatabaseContents & { database: string; captured: string; snapshot: string; state: string; changed: number };
  checked: { captured: string; snapshot: string }; caught_up: boolean; rounds: number;
};
export function syncDatabase(selection: DatabaseSelection, dump: string, target: DatabaseTarget, database: string, report: (progress: SyncProgress) => void) {
  const onProgress = new Channel<SyncProgress>();
  onProgress.onmessage = report;
  return invoke<DatabaseSync>("migration_database_sync", { ...selection, dump, endpoint: target.id, cluster: target.cluster_id, database, onProgress });
}
export type R2Destination = { account_id: string; bucket: string };
export const r2Settings = (action: "status" | "save" | "remove", destination?: R2Destination, accessKey?: string) =>
  invoke<R2Destination | null>("r2_settings", { action, destination, accessKey });
export const testR2Connection = (destination: R2Destination) =>
  invoke<{ remaining_object: string | null }>("test_r2_connection", { destination });
export function backupDatabase(serverAccount: string, project: string, endpoint: string, token: string,
  destination: R2Destination, progress: (bytes: number) => void) {
  const onProgress = new Channel<number>();
  onProgress.onmessage = progress;
  return invoke<string>("database_backup", { serverAccount, project, endpoint, token, destination, onProgress });
}
export type BrowserTable = { oid: number; schema: string; name: string };
export type BrowserColumn = { name: string; type: string; key: boolean; foreign?: boolean };
export type BrowserCell = { value: string | null; clipped: boolean };
export type BrowserPage = {
  table: BrowserTable; columns: BrowserColumn[]; offset: number; column_offset: number; total_columns: number;
  rows: { version: string; cells: BrowserCell[] }[]; more: boolean;
};
type BrowserViews = { instances: DatabaseEndpoint[]; catalog: DatabaseCatalog; tables: BrowserTable[]; rows: BrowserPage; cell: { column: BrowserColumn; value: string | null; more: boolean } };
export const browserHelper = (serverAccount: string, install = false) => invoke<MigratorStatus>("database_browser_helper", { serverAccount, install });
export type AppPreparation = {
  folder: string; present: string[]; missing: string[];
  options: { service: string; image: string; token: string; project_env?: boolean }[];
  blocked?: Record<string, "image" | "environment" | "compose" | "storage">;
  prepared: string;
};
export type FolderCompose = { compose: string; sha256: string };
export const folderCompose = (serverAccount: string, project: string, expected: string | null = null, compose: string | null = null, dotenv = false) =>
  invoke<FolderCompose>("folder_compose", { serverAccount, project, expected, compose, dotenv });
export const createStoppedStack = (serverAccount: string, project: string) =>
  invoke<boolean>("create_stopped_stack", { serverAccount, project });
export const prepareAppContainer = (serverAccount: string, project: string, approval: string | null = null) =>
  invoke<AppPreparation>("migration_prepare_app", { serverAccount, project, approval });
export const browseDatabase = <V extends keyof BrowserViews>(serverAccount: string, project: string, view: V, endpoint = "", token = "", relation = 0, offset = 0, columnOffset = 0, rowVersion = "") =>
  invoke<BrowserViews[V]>("database_browse", { serverAccount, project, view, endpoint, token, relation, offset, columnOffset, rowVersion });

export const read = <T>(read: Read) => invoke<T>("read_api", { read });
export const cleanDanglingImages = (serverAccount: string) =>
  invoke<string | null>("clean_dangling_images", {serverAccount});
export type DomainHTTPSCheck = {
  state: string;
  http_status: number | null;
  checked_at: number;
};
export const checkDomainHTTPS = (project: string, hostname: string) =>
  invoke<DomainHTTPSCheck>("check_domain_https", { project, hostname });
export const mutate = (mutation: unknown, serverAccount: string) =>
  invoke<{ job_id: string }>("mutate", { mutation, serverAccount });
export const reconcileJob = (job: string) =>
  invoke<{ status: string; error: string; warning?: string; project_state: string }>(
    "reconcile_job",
    { job },
  );
export const resolvePending = (serverAccount: string) =>
  invoke<{
    outcome: "none" | "not_sent" | "not_applied" | "applied";
    job_id?: string;
    status?: string;
  }>("resolve_pending", { serverAccount });
export const readEnv = (project: string) =>
  invoke<{
    release_id: string;
    env_file: string;
    env_files: Record<string, string>;
    env_files_supported: boolean;
  }>("read_env", { project });
export const saveDraft = (
  project: string,
  data: {
    compose_yaml: string;
    env_file?: string;
    env_files?: Record<string, string>;
  },
) => invoke<{ saved: boolean }>("save_draft", { project, data });
export const retry = (serverAccount: string) =>
  invoke<{ job_id: string }>("retry_pending", { serverAccount });
export const pendingInfo = () => invoke<Pending>("pending_info");
export const importCompose = () => invoke<string | null>("import_compose");
export const importEnv = () => invoke<string | null>("import_env");
export const inspectServer = (request: {
  os: "ubuntu";
  server_ip: string;
  ssh_port: number;
  name: string;
  import_policy: boolean;
}, serverAccount?: string) => invoke<SetupPreview>("setup_inspect", { request, serverAccount });
export const installServer = (id: string, serverAccount?: string) =>
  invoke<SetupResult>("setup_install", { id, serverAccount });
export const resumeSetup = (serverAccount?: string, setupId?: string) =>
  invoke<SetupResult>("setup_resume", { serverAccount, setupId });
export const cancelSetup = (id: string) => invoke<void>("setup_cancel", { id });
export type ServerUpdatePreview = {
  source_commit: string;
  candidate_version: string;
  candidate_source: "github" | "bundled";
  release_check_error: string | null;
  installed_version: string | null;
  installed_commit: string | null;
  version_status:
    | "current"
    | "update_available"
    | "legacy"
    | "legacy_bundle"
    | "server_newer"
    | "same_version_different_build"
    | "bundle_unversioned";
  candidate_dockyard: string;
  candidate_dockyardctl: string;
  installed_dockyard: string;
  installed_dockyardctl: string;
  update_available: boolean;
  jobs: {
    sha256: string;
    active_count: number;
    recovery_count: number;
    active_jobs: UpdateJob[];
    recovery_jobs: UpdateJob[];
  };
};
export type UpdateJob = {
  job_id: string;
  project_id: string;
  status: "queued" | "running" | "recovery_required";
  action: string;
  phase: string;
  error_code: string;
};
export const checkServerUpdate = (refreshRelease = false) =>
  invoke<ServerUpdatePreview>("server_update_check", { refreshRelease });
export const applyServerUpdate = (expected: ServerUpdatePreview, report: (message: string) => void) => {
  const onProgress = new Channel<string>();
  onProgress.onmessage = report;
  return invoke<string>("server_update_apply", { expected, onProgress });
};
export const forgetRootPassword = () =>
  invoke<void>("terminal_forget_password");
export type ServerAccessReport = {
  root_ssh: boolean;
  update_directory: "ready" | "can_prepare" | "manual_review";
  installed_binaries: boolean;
  database: boolean;
  service_active: boolean;
  checks: ServerAccessCheck[];
  recent_jobs: ServerAccessJob[];
};
export type ServerAccessCheck = {
  id: string;
  label: string;
  status: "ready" | "warning" | "failed";
  detail: string;
  repair?: string | null;
};
export type ServerAccessJob = {
  job_id: string;
  project_id: string;
  action: string;
  status: string;
  phase: string;
  error_code: string;
  finished_at: string;
};
export const checkServerAccess = () =>
  invoke<ServerAccessReport>("server_access_check");
export type RepairReview = {
  action: string;
  review_sha256: string;
  changes: string[];
  saved_domains: string[];
  live_domains: string[];
  preserved_domains?: string[];
  changed_sections: string[];
  reloads_caddy: boolean;
  saved_available: boolean;
  live_available: boolean;
};
export const previewServerRepair = (action: string) =>
  invoke<RepairReview>("server_repair_preview", { action });
export const applyServerRepair = (action: string, expected: string) =>
  invoke<ServerAccessReport>("server_repair_apply", { action, expected });
export const prepareServerAccess = () =>
  invoke<ServerAccessReport>("server_access_prepare");

export const enableComposeManagement = () =>
  invoke<void>("server_compose_enable");

export type BlueGreenInput = {
  expected_release_id: string;
  compose_yaml: string;
  env_file: string;
  route_service: string;
  route_port: number;
  readiness_path: string;
  review_sha256?: string;
};
export type BlueGreenReview = {
  review_sha256: string;
  blue_port: number;
  green_port: number;
  domains: string[];
  route_service: string;
  route_port: number;
  imports_routes: boolean;
};
export const previewBlueGreen = (project: string, data: BlueGreenInput) =>
  invoke<BlueGreenReview>("preview_blue_green", { project, data });

export type ServiceUpdateInput = {
  expected_release_id: string;
  service: string;
  mode: "seamless" | "restart";
  container_port?: number;
  readiness_path?: string;
  review_sha256?: string;
};
export type ServiceUpdateReview = {
  load_balancer?: string;
  replicas?: number;
  prepared_image?: string;
  review_sha256: string;
  service: string;
  mode: "seamless" | "restart";
  domains: string[];
  container_port: number;
  host_port: number;
  imports_routes: boolean;
  dependencies_unchanged: boolean;
};
export const previewServiceUpdate = (
  project: string,
  data: ServiceUpdateInput,
) => invoke<ServiceUpdateReview>("preview_service_update", { project, data });

export type ServiceImageStatus = {
  service: string;
  image: string;
  status: "available" | "current" | "pinned" | "unknown";
  current_image?: string;
  latest_image?: string;
  error?: string;
};
export type ImageTask = {
  status: "checking" | "pulling" | "ready" | "failed";
  image?: string;
  services?: ServiceImageStatus[];
  error?: string;
};
export const serviceImages = (
  project: string,
  release: string,
  service?: string,
  retry = false,
  refresh = false,
) =>
  invoke<ImageTask>("service_images", {
    project,
    data: {
      expected_release_id: release,
      ...(service ? { service } : {}),
      ...(retry ? { retry: true } : {}),
      ...(refresh ? { refresh: true } : {}),
    },
  });

export type RouteSetupInput = {
  unlink?: boolean;
  replace_existing_rules?: boolean;
  expected_release_id: string;
  domains: string[];
  service: string;
  container_port: number;
  review_sha256?: string;
};
export type RouteSetupReview = {
  pending_activation?: boolean;
  unlink?: boolean;
  existing_routes?: {
    domains: string[];
    previous_upstream?: string;
    remaining_domains?: string[] | null;
    rules_preserved: boolean;
  }[];
  review_sha256: string;
  domains: string[];
  service: string;
  container_port: number;
  upstream: string;
  imports_routes: boolean;
  containers_unchanged: boolean;
};
export const previewRouteSetup = (project: string, data: RouteSetupInput) =>
  invoke<RouteSetupReview>("preview_route_setup", { project, data });
