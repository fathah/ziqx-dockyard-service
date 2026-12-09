import { useEffect, useRef, useState } from "react";
import {
  ArrowLeft,
  ArrowRight,
  CheckCircle2,
  CircleAlert,
  CircleDashed,
  Database,
  Download,
  Files,
  HardDrive,
  LoaderCircle,
  RefreshCw,
  Server,
} from "lucide-react";
import Button from "./Button";
import CopyButton from "./CopyButton";
import { useProjectPreferences } from "./ProjectPreferences";
import MigrationSearchSelect from "./MigrationSearchSelect";
import MigrationDatabases from "./MigrationDatabases";
import MigrationMongo from "./MigrationMongo";
import MigrationServicePicker, {
  routedService,
  isMongoImage,
  isPostgresImage,
} from "./MigrationServicePicker";
import MigrationVolumes from "./MigrationVolumes";
import "./MigrationWorkspace.css";
import * as api from "./api";
import type { Profile, Project, SavedServer, Service } from "./types";

const folderPhases: Record<string, string> = {
  direct_bytes: "Sent directly to the destination",
  direct_connect: "Opening the SSH connection from source to destination",
  direct_transfer: "Copying the project folder directly between servers",
  config_verify: "Checking the saved configuration on the destination",
  config_export: "Reading the source configuration",
  config_stage: "Sending the reviewed configuration",
  config_receipt: "Waiting for the destination configuration receipt",
  config_reconnect: "Reconnecting to check the saved configuration",
  reconnect: "Reconnecting to resume the folder upload",
  capture: "Capturing and verifying the project folder on the source VPS",
  scan: "Reading the project folder",
  verify: "Verifying the destination backup",
  transfer: "Copying the project folder",
};

const sourceBlockers: Record<string, string> = {
  PROJECT_BUSY:
    "The source project has a pending operation. Check Operations before retrying.",
  MIGRATION_FOLDER_UNAVAILABLE:
    "Dockyard could not verify the source project folder.",
  MIGRATION_RUNNING_COMPOSE_REQUIRED:
    "Preflight needs a running managed Compose project.",
  MIGRATION_SOURCE_CHANGED:
    "The source project changed during inspection. Run the check again.",
  MIGRATION_INCOMPLETE_CONTAINER_INVENTORY:
    "Some services from the active release were missing from the Docker inventory.",
  COMPOSE_CONFIG_DIVERGED: "The active Compose revision could not be verified.",
  ENVIRONMENT_IDENTITY_UNKNOWN:
    "The active environment revision could not be verified.",
  CONTAINER_OWNERSHIP_UNKNOWN:
    "Dockyard could not verify ownership of a source container.",
  DOCKER_UNAVAILABLE: "The source Docker inventory could not be read.",
};

const tasks = [
  {
    id: "files",
    name: "App files",
    detail: "Entire project folder",
    Icon: Files,
  },
  {
    id: "database",
    name: "Database",
    detail: "PostgreSQL rows and tables",
    Icon: Database,
  },
  {
    id: "volumes",
    name: "Docker volumes",
    detail: "Files stored by a service",
    Icon: HardDrive,
  },
] as const;
type Task = "setup" | (typeof tasks)[number]["id"];

const sides = ["source", "destination"] as const;
type HelperActivity = "checking" | "installing";
const readinessStates = {
  pending: { label: "Awaiting check", Icon: CircleDashed },
  checking: { label: "Checking…", Icon: LoaderCircle },
  installing: { label: "Installing…", Icon: LoaderCircle },
  ready: { label: "Ready", Icon: CheckCircle2 },
  setup_required: { label: "Setup required", Icon: Download },
  failed: { label: "Check failed", Icon: CircleAlert },
};

function ReadinessRow({
  side,
  name,
  result,
  activity,
  disabled,
  onCheck,
}: {
  side: api.MigratorSide;
  name: string;
  result?: api.MigratorStatus | string;
  activity?: HelperActivity;
  disabled: boolean;
  onCheck: (install: boolean) => void;
}) {
  const state =
    activity ??
    (typeof result === "string" ? "failed" : (result?.state ?? "pending"));
  const { label, Icon } = readinessStates[state];
  const role = side === "source" ? "Source" : "Destination";
  const [message, ...details] =
    typeof result === "string" ? result.split(/\r?\n\s*\r?\n/) : [];
  return (
    <li className="readiness-row">
      <div className="readiness-host">
        <span className="readiness-host-icon" aria-hidden="true">
          <Server size={17} />
        </span>
        <div>
          <small>{role} server</small>
          <strong>{name}</strong>
        </div>
      </div>
      <span
        className="readiness-status"
        data-state={state}
        role="status"
        aria-atomic="true"
      >
        <Icon
          size={13}
          className={activity ? "spin" : undefined}
          aria-hidden="true"
        />
        <span className="readiness-sr-only">
          {role} server {name}.{" "}
        </span>
        {label}
      </span>
      {(state === "failed" || state === "setup_required") && (
        <div className="readiness-followup">
          {state === "failed" && (
            <>
              <p>{message || "The server check could not finish."}</p>
              {details.length > 0 && (
                <details>
                  <summary>Technical details</summary>
                  <pre>{details.join("\n\n")}</pre>
                </details>
              )}
            </>
          )}
          <Button
            className="button small"
            disabled={disabled}
            aria-label={
              state === "failed"
                ? `Retry check on ${name}`
                : `Install helper on ${name}`
            }
            onClick={() => onCheck(state === "setup_required")}
          >
            {state === "failed" ? (
              <RefreshCw size={13} />
            ) : (
              <Download size={13} />
            )}
            {state === "failed" ? "Retry check" : "Install helper"}
          </Button>
        </div>
      )}
    </li>
  );
}

export default function ServerMigration({
  source,
  activeServer,
  servers,
  currentProject,
  openSettings,
}: {
  source: Profile;
  activeServer: string | null | undefined;
  servers: SavedServer[];
  currentProject?: Project;
  openSettings: () => void;
}) {
  const { names } = useProjectPreferences();
  const [projects, setProjects] = useState<Project[] | null>(null);
  const [destinationId, setDestinationId] = useState<string | null>(null);
  const [pickedProject, setPickedProject] = useState("");
  const [loading, setLoading] = useState(true);
  const [projectError, setProjectError] = useState("");
  const [projectAttempt, setProjectAttempt] = useState(0);
  const [busy, setBusy] = useState("");
  const [error, setError] = useState<{title: string; message: string} | null>(null);
  const [report, setReport] = useState<api.MigrationPreflight | null>(null);
  const [task, setTask] = useState<Task>("setup");
  const panel = useRef<HTMLElement>(null);
  const previousTask = useRef<Task>("setup");
  const [checksOpen, setChecksOpen] = useState(false);
  const [checkError, setCheckError] = useState("");
  const [services, setServices] = useState<Service[] | null>(null);
  const [engine, setEngine] = useState<"mongo" | "postgres">("mongo");
  const [serviceError, setServiceError] = useState("");
  const [serviceAttempt, setServiceAttempt] = useState(0);
  const [service, setService] = useState("");
  const [helpers, setHelpers] = useState<
    Partial<Record<api.MigratorSide, api.MigratorStatus | string>>
  >({});
  const [helperActivity, setHelperActivity] = useState<{ side: api.MigratorSide; action: HelperActivity } | null>(null);
  const [receipt, setReceipt] = useState<api.MigrationReceipt | null>(null);
  const folder = receipt?.folder_copy;
  const [folderDetails, setFolderDetails] = useState("");
  const [checkedAt, setCheckedAt] = useState("");
  const destinations = servers.filter(
    ({ id, setup_id }) => id !== activeServer && !setup_id,
  );
  const scoped = !!currentProject;
  const onlyDestination = destinations.length === 1 ? destinations[0].id : null;
  useEffect(() => {
    if (scoped && onlyDestination && destinationId === null)
      setDestinationId(onlyDestination);
  }, [scoped, onlyDestination, destinationId]);
  const destination = destinations.find(({ id }) => id === destinationId);
  const selected =
    currentProject ?? projects?.find((p) => p.id === pickedProject);
  const project = selected?.id ?? "";
  const activeSlot = selected?.active_slot;
  const route = selected && routedService(selected);
  const mongoServices = (services ?? [])
    .filter((s) => isMongoImage(s.image))
    .map((s) => s.name);
  const hasMongo = mongoServices.length > 0;
  const hasPostgres = (services ?? []).some((s) => isPostgresImage(s.image));
  const fileService =
    route ||
    services?.find((s) => !isMongoImage(s.image) && !isPostgresImage(s.image))
      ?.name ||
    services?.[0]?.name ||
    "";
  const release = selected?.slots[selected.active_slot ?? ""]?.id;
  const readyCount = sides.filter((side) => {
    const status = helpers[side];
    return typeof status === "object" && status.state === "ready" && helperActivity?.side !== side;
  }).length;
  const ready = readyCount === sides.length;
  const bothChecked = sides.every((side) => helpers[side] !== undefined);
  useEffect(() => {
    if (
      previousTask.current !== task &&
      (previousTask.current === "setup" || task === "setup")
    ) {
      const selector =
        task === "setup"
          ? ".migration-heading h2"
          : ".migration-tasknav [aria-current]";
      panel.current?.querySelector<HTMLElement>(selector)?.focus();
    }
    previousTask.current = task;
  }, [task]);

  useEffect(() => {
    if (scoped) return;
    let active = true;
    setLoading(true);
    setProjectError("");
    void api
      .read<{ projects: Project[] }>({ kind: "projects" })
      .then(
        ({ projects }) => {
          if (active)
            setProjects(
              projects.filter(
                (p) => p.mode === "compose" && p.state === "running",
              ),
            );
        },
        (cause) => {
          if (active) setProjectError(String(cause));
        },
      )
      .finally(() => {
        if (active) setLoading(false);
      });
    return () => {
      active = false;
    };
  }, [projectAttempt, scoped]);

  useEffect(() => {
    let active = true;
    if (!project) return;
    void api
      .read<{ services: Service[] }>({
        kind: "project",
        project,
        view: "services",
      })
      .then(
        ({ services }) => {
          if (!active) return;
          const choices = [
            ...new Map(
              services
                .filter((s) => s.slot === activeSlot)
                .map((s) => [s.name, s]),
            ).values(),
          ].sort((a, b) => a.name.localeCompare(b.name));
          setServices(choices);
          setService(
            choices.length === 1
              ? choices[0].name
              : (choices.find((s) => s.name === route)?.name ?? ""),
          );
        },
        (cause) => {
          if (active) {
            setServices([]);
            setServiceError(String(cause));
          }
        },
      );
    return () => {
      active = false;
    };
  }, [project, activeSlot, route, release, serviceAttempt]);

  function clearResult() {
    setReceipt(null);
    setFolderDetails("");
    setError(null);
  }

  async function checkHelpers(
    check: readonly api.MigratorSide[],
    install = false,
  ) {
    if (!activeServer || !destination) return;
    const checked = { ...helpers };
    try {
      for (const side of check) {
        setHelperActivity({ side, action: install ? "installing" : "checking" });
        let result: api.MigratorStatus | string;
        try {
          result = await api.migrationHelper(
            activeServer,
            destination.id,
            side,
            install,
          );
        } catch (cause) {
          result = String(cause);
        }
        checked[side] = result;
        setHelpers({ ...checked });
      }
      if (
        scoped &&
        sides.every((side) => {
          const status = checked[side];
          return typeof status === "object" && status.state === "ready";
        })
      )
        setTask("files");
    } finally {
      setHelperActivity(null);
    }
  }

  async function prepare(verifyOnly: boolean) {
    if (!activeServer || !destination || !release || !ready) return;
    clearResult();
    setBusy(
      verifyOnly
        ? "Checking the folder backup…"
        : "Checking the project folder…",
    );
    let phase = "Checking migrators and project configuration";
    let bytes: number | undefined;
    try {
      const selection = {
        serverAccount: activeServer,
        destinationId: destination.id,
        project,
        service: fileService || "project",
        release,
      };
      setReceipt(
        await api.copyProjectFolder(selection, verifyOnly, (progress) => {
          phase = folderPhases[progress.phase] ?? progress.phase;
          const showBytes = progress.phase === "transfer" || progress.phase === "direct_bytes";
          if (showBytes)
            bytes = progress.bytes;
          setBusy(showBytes
            ? `${phase} · ${progress.bytes < 1048576 ? `${Math.ceil(progress.bytes / 1024)} KiB` : `${(progress.bytes / 1048576).toFixed(1)} MiB`}`
            : `${phase}…`);
        }),
      );
      setCheckedAt(new Date().toLocaleString());
    } catch (cause) {
      const detail = String(cause);
      setError({
        title: verifyOnly ? "Folder verification stopped" : "Folder copy stopped",
        message: detail.split("\n\n")[0],
      });
      setFolderDetails([
        new Date().toISOString(),
        `Project: ${projectName || project}`,
        `Source: ${source.name}`,
        `Destination: ${destination.profile.name}`,
        `Action: ${verifyOnly ? "Verify folder backup" : "Copy project folder"}`,
        `Last phase: ${phase}`,
        ...(bytes === undefined ? [] : [`Last reported transfer: ${bytes} bytes`]),
        detail,
      ].join("\n"));
    } finally {
      setBusy("");
    }
  }

  async function inspect() {
    if (!project || !destination) return;
    setChecksOpen(true);
    setBusy("Checking project conflicts and mounts…");
    setCheckError("");
    setReport(null);
    try {
      setReport(await api.migrationPreflight(project, destination.id));
    } catch (cause) {
      setCheckError(String(cause));
    } finally {
      setBusy("");
    }
  }

  const changeContext = () => {
    setChecksOpen(false);
    setCheckError("");
    setReport(null);
    clearResult();
  };
  const projectName =
    (selected && names[selected.id]?.name) || selected?.app_id || selected?.adoption?.source_name || selected?.id;
  const canPrepare = Boolean(activeServer && destination && selected && ready);
  const inSetup = task === "setup";
  const changing = Boolean(busy || helperActivity);
  async function prepareDatabaseFiles() {
    const appService = fileService;
    if (!release || !appService || !activeServer || !destination)
      throw new Error(
        "Dockyard could not identify an application service in this project's Compose configuration.",
      );
    if (
      receipt?.release === release &&
      receipt.service === appService &&
      receipt.files.length > 0 &&
      receipt.project === project &&
      receipt.source === source.server_id &&
      receipt.destination === destination.profile.server_id
    )
      return receipt;
    return api.migrationPrepare(
      activeServer,
      destination.id,
      project,
      appService,
      release,
    );
  }
  const picker = (volumes: boolean) =>
    serviceError ? (
      <div role="alert" className="migration-notice">
        <strong>Services could not be loaded</strong>
        <p>{serviceError}</p>
        <Button
          className="button small"
          disabled={changing}
          onClick={() => {
            setServiceError("");
            setServices(null);
            setServiceAttempt((a) => a + 1);
          }}
        >
          Retry loading services
        </Button>
      </div>
    ) : (
      <MigrationServicePicker
        services={services}
        value={service}
        routed={selected && routedService(selected)}
        onChange={setService}
        disabled={changing}
        volumes={volumes}
      />
    );

  return (
    <section
      ref={panel}
      className="panel migration-workspace"
      aria-label="Project migration"
    >
      <header className="migration-heading">
        <div>
          <h2 tabIndex={-1}>
            {scoped ? `Migrate ${projectName}` : "Migrate a project"}
          </h2>
          <p>
            Prepare a copy on another server while {source.name} serves traffic.
          </p>
        </div>
        {!inSetup && (
          <Button
            className="button small"
            disabled={changing}
            onClick={() => setTask("setup")}
          >
            <ArrowLeft size={14} />{" "}
            {scoped ? "Change destination" : "Change selection"}
          </Button>
        )}
      </header>
      {inSetup ? (
        <section className="migration-setup" aria-label="Project and servers">
          <div className="migration-route">
            <div className="migration-server">
              <span className="migration-caption">
                <Server size={15} /> Source server
              </span>
              <strong>{source.name}</strong>
              <span>{source.server_ip || source.server_id}</span>
            </div>
            <ArrowRight
              className="migration-route-arrow"
              size={18}
              aria-hidden="true"
            />
            <label className="migration-server">
              <span className="migration-caption">
                <Server size={15} /> Destination server
              </span>
              <select
                value={destination?.id ?? ""}
                disabled={changing || !destinations.length}
                onChange={(e) => {
                  setDestinationId(e.currentTarget.value);
                  setHelpers({});
                  changeContext();
                }}
              >
                <option value="">
                  {destinations.length
                    ? "Choose a saved server"
                    : "Add a server in Manage Servers"}
                </option>
                {destinations.map(({ id, profile }) => (
                  <option key={id} value={id}>
                    {profile.name} · {profile.server_ip || profile.server_id}
                  </option>
                ))}
              </select>
            </label>
          </div>
          {!scoped && (
            <MigrationSearchSelect
              label="Project"
              searchPlaceholder="Search projects by name or environment…"
              placeholder={
                loading
                  ? "Loading projects…"
                  : projects?.length
                    ? "Choose a project"
                    : "No running Compose projects"
              }
              options={(projects ?? []).map((p) => ({
                value: p.id,
                label: names[p.id]?.name || p.app_id || p.adoption?.source_name || p.id,
                detail: p.environment,
                keywords: [
                  p.id,
                  p.app_id,
                  p.adoption?.source_name,
                  p.adoption?.compose_project,
                ].join(" "),
              }))}
              value={project}
              disabled={changing || loading || !projects?.length}
              onChange={(id) => {
                setPickedProject(id);
                setServices(null);
                setService("");
                setServiceError("");
                changeContext();
              }}
            />
          )}
          {scoped && !destinations.length && (
            <p>
              Add a destination in{" "}
              <strong>Server details → Manage Servers</strong> to copy this
              project.
            </p>
          )}
          {projectError && (
            <div role="alert" className="migration-notice">
              <p>{projectError}</p>
              <Button
                className="button small"
                disabled={changing}
                onClick={() => setProjectAttempt((a) => a + 1)}
              >
                Retry loading projects
              </Button>
            </div>
          )}
          {destination && (
            <div className="migration-readiness">
              <div className="readiness-heading">
                <div>
                  <h3>Server readiness</h3>
                  <p>Both servers need the migration helper to continue.</p>
                </div>
                <span className="readiness-count">{readyCount} of {sides.length} ready</span>
              </div>
              <ul className="readiness-list">
                {sides.map((side) => (
                  <ReadinessRow
                    key={side}
                    side={side}
                    name={side === "source" ? source.name : destination.profile.name}
                    result={helpers[side]}
                    activity={helperActivity?.side === side ? helperActivity.action : undefined}
                    disabled={changing || !activeServer}
                    onCheck={(install) => void checkHelpers([side], install)}
                  />
                ))}
              </ul>
              {ready && !project && <p>Choose a project above to continue.</p>}
              <div className="controls">
                <Button
                  className={bothChecked ? "button small" : "button primary"}
                  disabled={changing || !activeServer}
                  onClick={() => void checkHelpers(sides)}
                >
                  {bothChecked
                    ? "Recheck servers"
                    : scoped
                      ? "Check servers and continue"
                      : "Check both servers"}
                </Button>
                {ready && (
                  <Button
                    className="button primary"
                    disabled={changing || !canPrepare}
                    onClick={() => setTask("files")}
                  >
                    Continue to migration <ArrowRight size={15} />
                  </Button>
                )}
              </div>
            </div>
          )}
        </section>
      ) : (
        selected &&
        destination && (
          <div className="migration-context">
            <strong>
              {projectName} <small>{selected.environment}</small>
            </strong>
            <span>
              {source.name} <ArrowRight size={14} aria-label="to" />{" "}
              {destination.profile.name}
            </span>
          </div>
        )
      )}
      {canPrepare && destination && selected && activeServer && (
        <div className="migration-workarea" hidden={inSetup}>
          <nav className="migration-tasknav" aria-label="Migration tasks">
            {tasks.map(({ id, name, detail, Icon }) => (
              <button
                type="button"
                key={id}
                aria-current={task === id ? "page" : undefined}
                disabled={changing}
                onClick={() => setTask(id)}
              >
                <Icon size={18} aria-hidden="true" />
                <span>
                  <strong>{name}</strong>
                  <small>
                    {id === "database" && hasMongo
                      ? hasPostgres
                        ? "MongoDB and PostgreSQL"
                        : "MongoDB documents and indexes"
                      : detail}
                  </small>
                </span>
              </button>
            ))}
          </nav>
          <div className="migration-taskbody">
            <section hidden={task !== "files"} aria-label="App files">
              <h3>Copy project folder</h3>
              <p>
                Copy the files in {projectName}, including hidden files and
                configuration, to {destination.profile.name}. Docker volumes are
                copied separately.
              </p>
              <div className="controls">
                <Button
                  className="button primary"
                  disabled={
                    changing ||
                    !release ||
                    (!serviceError && !services && !fileService)
                  }
                  onClick={() => void prepare(false)}
                >
                  Copy project folder
                </Button>
                <Button
                  className="button small"
                  disabled={
                    changing ||
                    !release ||
                    (!serviceError && !services && !fileService)
                  }
                  onClick={() => void prepare(true)}
                >
                  Verify folder backup
                </Button>
              </div>
              {error && (
                <div className="migration-notice" role="alert">
                  <strong>{error.title}</strong>
                  <p>{error.message}</p>
                  {folderDetails && <details>
                    <summary>Show details</summary>
                    <pre style={{whiteSpace: "pre-wrap", overflowWrap: "anywhere"}}>{folderDetails}</pre>
                    <CopyButton text={folderDetails} label="Copy report" />
                  </details>}
                </div>
              )}
              {receipt && folder && (
                <div className="migration-success" role="status">
                  <strong>
                    <CheckCircle2 size={16} />{" "}
                    {folder.installed
                      ? "Project folder ready"
                      : "Folder backup verified"}
                  </strong>
                  <p>
                    {folder.entries.toLocaleString()} entries ·{" "}
                    {(folder.bytes / 1048576).toFixed(1)} MiB on{" "}
                    {destination.profile.name}
                  </p>
                  <p>
                    {folder.installed ? "Project folder" : "Verified backup"}{" "}
                    <code>
                      {folder.installed ? folder.project_path : folder.backup}
                    </code>
                  </p>
                  {!folder.installed && (
                    <p>
                      {folder.reason === "space"
                        ? "Free space on the destination to install the working copy, then copy again."
                        : folder.reason === "existing"
                          ? `An existing project uses ${folder.project_path}. The incoming files are in the backup above.`
                          : "The verified files are available in the backup above."}
                    </p>
                  )}
                  <details>
                    <summary>Copy details</summary>
                    {folder.installed && (
                      <p>
                        Complete backup <code>{folder.backup}</code>
                      </p>
                    )}
                    <p>Verified at {checkedAt}.</p>
                    <p>
                      Source release <code>{receipt.release}</code>
                    </p>
                    <p>
                      SHA-256 <code>{folder.digest}</code>
                    </p>
                  </details>
                  <Button
                    className="button small"
                    disabled={changing}
                    onClick={() => setTask("database")}
                  >
                    Continue to database <ArrowRight size={14} />
                  </Button>
                </div>
              )}
            </section>
            <section
              hidden={task !== "database"}
              aria-label="Database migration"
            >
              {hasMongo && hasPostgres && (
                <div className="controls" aria-label="Database engine">
                  {(["mongo", "postgres"] as const).map((e) => (
                    <Button
                      key={e}
                      className={`button small ${engine === e ? "primary" : ""}`}
                      disabled={changing}
                      aria-pressed={engine === e}
                      onClick={() => setEngine(e)}
                    >
                      {e === "mongo" ? "MongoDB" : "PostgreSQL"}
                    </Button>
                  ))}
                </div>
              )}
              {hasMongo && (!hasPostgres || engine === "mongo") ? (
                <MigrationMongo
                  key={JSON.stringify([
                    activeServer,
                    destination.id,
                    project,
                    release,
                  ])}
                  selection={{
                    serverAccount: activeServer,
                    destinationId: destination.id,
                    project,
                  }}
                  services={mongoServices}
                  destination={destination.profile.name}
                  active={task === "database"}
                  busy={changing}
                  setBusy={setBusy}
                  prepareFiles={prepareDatabaseFiles}
                />
              ) : (
                <MigrationDatabases
                  postgresService={services?.find((s) => isPostgresImage(s.image) && s.containers?.length)?.name}
                  key={JSON.stringify([
                    activeServer,
                    destination.id,
                    project,
                    release,
                    fileService,
                  ])}
                  selection={{
                    serverAccount: activeServer,
                    destinationId: destination.id,
                    project,
                  }}
                  destination={destination.profile.name}
                  source={source.name}
                  projectName={projectName || selected.id}
                  service={fileService}
                  prepareFiles={prepareDatabaseFiles}
                  openSettings={openSettings}
                  ready={ready}
                  busy={changing}
                  setBusy={setBusy}
                />
              )}
            </section>
            <section hidden={task !== "volumes"} aria-label="Service volumes">
              <h3>Copy Docker volumes</h3>
              <p>
                Choose the service that stores files on the VPS. Use Database
                for PostgreSQL and MongoDB data.
              </p>
              {picker(true)}
              {service && release && (
                <MigrationVolumes
                  key={JSON.stringify([
                    activeServer,
                    destination.id,
                    project,
                    service,
                    release,
                  ])}
                  selection={{
                    serverAccount: activeServer,
                    destinationId: destination.id,
                    project,
                    service,
                    release,
                  }}
                  destination={destination.profile.name}
                  ready={ready}
                  busy={changing}
                  setBusy={setBusy}
                  onCheckProject={() => void inspect()}
                />
              )}
            </section>
          </div>
        </div>
      )}
      {busy && (
        <p className="migration-progress" role="status">
          {busy}
        </p>
      )}
      {selected && destination && (
        <details
          className="migration-preflight"
          open={checksOpen}
          onToggle={(e) => setChecksOpen(e.currentTarget.open)}
        >
          <summary>Project checks</summary>
          <p>
            Check the project folder, domains, and persistent mounts for
            conflicts on {destination.profile.name}.
          </p>
          <Button
            className="button small"
            disabled={changing}
            onClick={() => void inspect()}
          >
            Check project
          </Button>
          {checkError && (
            <div className="migration-notice" role="alert">
              {checkError}
            </div>
          )}
          {report && <PreflightResult report={report} />}
        </details>
      )}
    </section>
  );
}

function PreflightResult({ report }: { report: api.MigrationPreflight }) {
  const { source, destination } = report;
  const domains = source.domains ?? [];
  const claimed = new Set(
    destination.projects.flatMap((project) => project.domains ?? []),
  );
  const domainConflicts = domains.filter(
    (domain) =>
      claimed.has(domain) ||
      destination.site_matchers.some(
        (matcher) =>
          matcher === domain ||
          (matcher.startsWith("*.") &&
            domain.split(".").slice(1).join(".") === matcher.slice(2)),
      ),
  );
  const projectConflict = destination.projects.find(
    (project) =>
      project.project_id === source.project_id ||
      (project.app_id === source.app_id &&
        project.environment === source.environment),
  );

  return (
    <section
      className="migration-result"
      aria-label="Preflight result"
      aria-live="polite"
    >
      <h3>Preflight result</h3>
      <dl className="facts">
        <dt>Project folder</dt>
        <dd className="mono">{source.folder}</dd>
        <dt>Active release</dt>
        <dd className="mono">{source.release_id ?? "Unavailable"}</dd>
        <dt>Domains</dt>
        <dd>{domains.length ? domains.join(", ") : "None recorded"}</dd>
        <dt>Destination Caddy inventory</dt>
        <dd>
          {destination.caddy_observed_at
            ? new Date(destination.caddy_observed_at).toLocaleString()
            : "No observation available"}
        </dd>
      </dl>
      <ul>
        {source.blocker && (
          <li>
            {sourceBlockers[source.blocker] ??
              `Source check could not complete (${source.blocker}).`}
          </li>
        )}
        {destination.folder_exists && (
          <li>The project folder already exists on the destination.</li>
        )}
        {projectConflict && (
          <li>
            Destination project {projectConflict.project_id} already uses this
            project ID or app environment.
          </li>
        )}
        {domainConflicts.map((domain) => (
          <li key={domain}>
            {domain} is already in the destination inventory.
          </li>
        ))}
        {!destination.folder_exists &&
          !projectConflict &&
          !domainConflicts.length && (
            <li>
              No folder, project, or domain conflicts found in the destination
              checks.
            </li>
          )}
      </ul>
      {!source.blocker && (
        <>
          <h4>Persistent mounts observed</h4>
          {source.mounts.length ? (
            <ul>
              {source.mounts.map((mount) => (
                <li key={JSON.stringify(mount)}>
                  {mount.service} · {mount.volume || mount.type} ·{" "}
                  <code>{mount.destination}</code>
                  {mount.writable ? " · writable" : " · read-only"}
                </li>
              ))}
            </ul>
          ) : (
            <p>No persistent mounts observed in the inspected containers.</p>
          )}
        </>
      )}
      <p className="muted">
        Use the volume inventory to check ownership before copying service data.
      </p>
    </section>
  );
}
