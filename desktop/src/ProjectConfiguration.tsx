import Button from "./Button";
import { useEffect, useMemo, useRef, useState, type FormEvent } from "react";
import {
  ArrowUpRight,
  FileCode2,
  Fingerprint,
  RefreshCw,
  Settings2,
  AlignLeft,
  Save,
  Upload,
  Plus,
} from "lucide-react";
import toast from "react-hot-toast";
import * as api from "./api";
import Help from "./Help";
import CodeEditor, { type CodeEditorHandle } from "./CodeEditor";
import { composeForEditor, lintCompose } from "./composeLint";
import { addHealthcheck, suggestHealthcheck } from "./composeHealthcheck";
import ComposeHealthchecks from "./ComposeHealthchecks";
import SecretGenerator from "./SecretGenerator";
import AvailablePorts from "./AvailablePorts";
import Select from "./Select";
import { detectComposeRoutes, suggestComposeRoute } from "./composeRoute";
import type { Project } from "./types";

export type HealthcheckRequest = {
  service: string;
  image: string;
  port?: number;
  path: string;
};

type Configuration = {
  release_id: string;
  compose_yaml: string;
  env_file: string;
  env_files?: Record<string, string>;
  env_files_supported?: boolean;
  env_file_names?: string[];
  draft?: boolean;
};
// Compose loads without device verification; the server's .env is fetched separately.
type ComposeConfiguration = Omit<Configuration, "env_file" | "env_files"> & {
  env_file?: string;
};
const validEnvName = (name: string) =>
  /^\.env\.[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$/.test(name) && !name.includes("..");
const sameEnvFiles = (
  left: Record<string, string>,
  right: Record<string, string>,
) =>
  Object.keys(left).length === Object.keys(right).length &&
  Object.keys(left).every((name) => left[name] === right[name]);
// Docker's explanation, if the server sent one (lines after the error code).
function detailOf(error: unknown): string {
  return String(error).split("\n").slice(1).join("\n").trim();
}

function message(error: unknown): string {
  const text = String(error).split("\n")[0];
  if (/HTTP_404/.test(text))
    return "Update the Dockyard service on your VPS in Server details → Updates, then try again.";
  if (/CONFIGURATION_CHANGED/.test(text))
    return "Another release changed this project. Copy your edits, reload the current files, then apply your changes again.";
  if (/SCOPE_REQUIRED|COMPOSE_ACCESS_REQUIRED/.test(text))
    return "Enable Compose management in Server details to edit this project.";
  if (
    /COMPOSE_VALIDATION_FAILED|COMPOSE_RESOLUTION_FAILED|COMPOSE_INVALID/.test(
      text,
    )
  )
    return "Compose validation failed. Check YAML, required .env values, and referenced files on the VPS. Your edits are still here.";
  if (/COMPOSE_ROUTE_SERVICE_MISSING/.test(text))
    return "The service that should receive your domain's traffic isn't in this Compose file. Pick the right one below, then deploy.";
  if (/COMPOSE_ROUTE_INVALID/.test(text))
    return "Choose the service and container port that should receive your domain's traffic.";
  if (/CONFIGURATION_SEAMLESS_TOPOLOGY_CHANGED/.test(text))
    return "Shared resources, service additions/removals, and network changes need Controlled restart. The running site has not been stopped.";
  if (
    /CONFIGURATION_SEAMLESS_INCOMPATIBLE|SERVICE_SEAMLESS_INCOMPATIBLE|SERVICE_HAS_STORAGE|SERVICE_IMAGE_HAS_STORAGE|SERVICE_EXTRA_PORTS|SERVICE_HEALTHCHECK_REQUIRED/.test(
      text,
    )
  )
    return "Seamless deployment requires healthy website services without writable storage or extra published ports. Changes to databases or workers need Controlled restart. The running site has not been stopped.";
  if (/CONFIGURATION_SEAMLESS_UNAVAILABLE/.test(text))
    return "Seamless configuration updates require a running production Compose project with managed domains and an updated VPS service.";
  if (/PROJECT_BUSY/.test(text))
    return "A project operation is still running. Wait for it to finish, then deploy again.";
  if (/ENV_FILES_INVALID/.test(text))
    return "Use names such as .env.frontend or .env.backend. Up to 16 additional files and 64 KiB of environment contents are supported.";
  if (
    /COMPOSE_CONFIG_DIVERGED|ENVIRONMENT_IDENTITY_UNKNOWN|CONFIGURATION_UNAVAILABLE/.test(
      text,
    )
  )
    return "The saved configuration could not be verified. Restore the release files on the VPS before editing.";
  return text.replace(/^Error: /, "");
}

export default function ProjectConfiguration({
  project,
  preview,
  execute,
  onDirtyChange,
  healthcheck,
  onHealthcheckHandled,
}: {
  project: Project;
  preview: boolean;
  onDirtyChange: (dirty: boolean) => void;
  execute: (mutation: unknown) => Promise<void>;
  healthcheck?: HealthcheckRequest;
  onHealthcheckHandled?: () => void;
}) {
  const initial: Configuration | undefined = preview
    ? {
        release_id: "preview",
        compose_yaml:
          "services:\n  web:\n    image: nginx:alpine\n    environment:\n      APP_URL: ${APP_URL}\n",
        env_file: "APP_URL=https://example.com\n",
        env_files: {
          ".env.frontend": "PUBLIC_API_URL=https://api.example.com\n",
        },
        env_files_supported: true,
      }
    : undefined; // Always ask the server: a never-deployed project may have a saved draft.
  const [saved, setSaved] = useState<Configuration | undefined>(initial);
  const [compose, setCompose] = useState(initial?.compose_yaml ?? "");
  const [dotenv, setDotenv] = useState(initial?.env_file ?? "");
  const [envFiles, setEnvFiles] = useState<Record<string, string>>(
    initial?.env_files ?? {},
  );
  const [selectedEnv, setSelectedEnv] = useState(".env");
  const [addingEnv, setAddingEnv] = useState(false);
  const [newEnvName, setNewEnvName] = useState(".env.");
  const [file, setFile] = useState<"compose" | "env">("compose");
  const [busy, setBusy] = useState(false);
  const canSeamless =
    project.mode === "compose" &&
    project.environment === "production" &&
    project.state === "running" &&
    !project.zerodowntime &&
    project.domains.length > 0;
  const [deploymentMode, setDeploymentMode] = useState<"seamless" | "restart">(
    "seamless",
  );
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");
  const [errorDetail, setErrorDetail] = useState("");
  // The editor holds a saved draft that is not (yet) the deployed release.
  const [isDraft, setIsDraft] = useState(false);
  // A saved release's .env stays hidden until device verification (2-minute reuse).
  const [envLoaded, setEnvLoaded] = useState(!!initial);
  const composeEditor = useRef<CodeEditorHandle>(null);
  const isJson = compose.trimStart().startsWith("{");
  const alive = useRef(true);
  useEffect(() => {
    alive.current = true;
    return () => {
      alive.current = false;
    };
  }, []);
  const dirty =
    !!saved &&
    (compose !== saved.compose_yaml ||
      (envLoaded &&
        (dotenv !== saved.env_file ||
          !sameEnvFiles(envFiles, saved.env_files ?? {}))));
  const envFilesSupported = Boolean(saved?.env_files_supported);
  const envNames = [".env", ...Object.keys(envFiles).sort()];
  const selectedEnvValue =
    selectedEnv === ".env" ? dotenv : (envFiles[selectedEnv] ?? "");
  function updateSelectedEnv(value: string) {
    if (selectedEnv === ".env") setDotenv(value);
    else setEnvFiles((files) => ({ ...files, [selectedEnv]: value }));
  }
  function addEnvFile() {
    const name = newEnvName.trim();
    if (!validEnvName(name)) {
      setError(
        "Use a filename such as .env.frontend or .env.backend, without folders or '..'.",
      );
      return;
    }
    if (!Object.hasOwn(envFiles, name) && Object.keys(envFiles).length >= 16) {
      setError("Up to 16 additional environment files are supported.");
      return;
    }
    if (!Object.hasOwn(envFiles, name))
      setEnvFiles((files) => ({ ...files, [name]: "" }));
    setSelectedEnv(name);
    setAddingEnv(false);
    setNewEnvName(".env.");
    setError("");
  }
  useEffect(() => {
    onDirtyChange(dirty);
    return () => onDirtyChange(false);
  }, [dirty, onDirtyChange]);
  // "Add healthcheck" from a service: load the saved files if needed, insert
  // the probe into the editor and leave it unsaved for review and deploy.
  useEffect(() => {
    if (!healthcheck) return;
    onHealthcheckHandled?.();
    const probe = suggestHealthcheck(
      healthcheck.image,
      healthcheck.port,
      healthcheck.path,
    );
    if (!probe) {
      setError(
        `Set ${healthcheck.service}'s container port first, or add a healthcheck by hand.`,
      );
      return;
    }
    const apply = (source: string) => {
      try {
        setCompose(addHealthcheck(source, healthcheck.service, probe));
        setFile("compose");
        setError("");
        setErrorDetail("");
        setNotice(
          `Healthcheck added to ${healthcheck.service} — review it, then Deploy.`,
        );
      } catch (e) {
        setError(message(e));
      }
    };
    if (saved) {
      apply(compose);
      return;
    }
    setBusy(true);
    setError("");
    setErrorDetail("");
    fetchCompose()
      .then((source) => source !== undefined && apply(source))
      .catch((e) => alive.current && setError(message(e)))
      .finally(() => alive.current && setBusy(false));
    // Runs once per request; saved/compose are read at that moment.
  }, [healthcheck]);
  const bytes = (value: string) => new TextEncoder().encode(value).length;
  const envBytes =
    bytes(dotenv) +
    Object.values(envFiles).reduce((sum, value) => sum + bytes(value), 0);
  // The project's web service must exist in the file being deployed.
  const routable =
    project.mode === "compose" &&
    project.domains.length > 0 &&
    !project.zerodowntime &&
    !project.published_route;
  const detection = useMemo(
    () => detectComposeRoutes(compose, dotenv),
    [compose, dotenv],
  );
  const routeMissing =
    routable &&
    !!saved &&
    detection.services.length > 0 &&
    !detection.services.some((s) => s.name === project.route_service);
  const [routeFix, setRouteFix] = useState({ service: "", port: "" });
  useEffect(() => {
    if (!routeMissing) return;
    setRouteFix((current) => {
      if (detection.services.some((s) => s.name === current.service))
        return current;
      const suggestion = suggestComposeRoute(detection);
      return {
        service: suggestion.service,
        port: suggestion.port ? String(suggestion.port) : "",
      };
    });
  }, [routeMissing, detection]);
  const routePortValid =
    Number.isInteger(Number(routeFix.port)) &&
    Number(routeFix.port) > 0 &&
    Number(routeFix.port) <= 65535;
  async function fetchCompose(): Promise<string | undefined> {
    const data = await api.read<ComposeConfiguration>({
      kind: "configuration",
      project: project.id,
    });
    if (!alive.current) return undefined;
    const source = composeForEditor(data.compose_yaml);
    setSaved({ ...data, compose_yaml: source, env_file: "", env_files: {} });
    setCompose(source);
    setDotenv("");
    setEnvFiles({});
    setSelectedEnv(".env");
    setAddingEnv(false);
    setIsDraft(!!data.draft);
    // A draft's .env is on the server too; only a blank new project starts empty.
    setEnvLoaded(
      !data.release_id && !data.draft && !data.env_file_names?.length,
    );
    return source;
  }
  async function load() {
    if (
      dirty &&
      !window.confirm(
        "Discard your unsaved edits and reload the server configuration?",
      )
    )
      return;
    setBusy(true);
    setError("");
    setErrorDetail("");
    try {
      await fetchCompose();
    } catch (e) {
      if (alive.current) setError(message(e));
    } finally {
      if (alive.current) setBusy(false);
    }
  }
  // Open the Compose file as soon as the tab is shown.
  useEffect(() => {
    if (!saved && !healthcheck && !preview) void load();
    // Mount only.
  }, []);
  async function fetchEnv() {
    if (envLoaded || !saved)
      return {
        env_file: dotenv,
        env_files: envFiles,
        supported: envFilesSupported,
      };
    const data = await api.readEnv(project.id);
    if (data.release_id !== saved.release_id)
      throw new Error("Files changed on the server. Reload and try again.");
    if (alive.current) {
      setSaved({
        ...saved,
        env_file: data.env_file,
        env_files: data.env_files ?? {},
        env_files_supported: data.env_files_supported ?? false,
      });
      setDotenv(data.env_file);
      setEnvFiles(data.env_files ?? {});
      setEnvLoaded(true);
    }
    return {
      env_file: data.env_file,
      env_files: data.env_files ?? {},
      supported: data.env_files_supported ?? false,
    };
  }
  async function unlockEnv() {
    setBusy(true);
    setError("");
    setErrorDetail("");
    try {
      await fetchEnv();
    } catch (e) {
      if (alive.current) setError(message(e));
    } finally {
      if (alive.current) setBusy(false);
    }
  }
  async function save() {
    if (!saved) return;
    setBusy(true);
    setError("");
    setErrorDetail("");
    try {
      await api.saveDraft(project.id, {
        compose_yaml: compose,
        ...(envLoaded ? { env_file: dotenv } : {}),
        ...(envLoaded && envFilesSupported ? { env_files: envFiles } : {}),
      });
      if (!alive.current) return;
      setSaved({
        ...saved,
        compose_yaml: compose,
        env_file: envLoaded ? dotenv : saved.env_file,
        env_files: envLoaded ? envFiles : saved.env_files,
      });
      setIsDraft(true);
      toast.success("Saved · not deployed yet");
    } catch (e) {
      if (alive.current) {
        setError(message(e));
        setErrorDetail(detailOf(e));
      }
    } finally {
      if (alive.current) setBusy(false);
    }
  }
  async function deploy(e: FormEvent) {
    e.preventDefault();
    if (!saved) return;
    if (lintCompose(compose).some((p) => p.severity === "error")) {
      setFile("compose");
      setError("Fix the highlighted Compose syntax errors before deploying.");
      return;
    }
    if (routeMissing && (!routeFix.service || !routePortValid)) {
      setFile("compose");
      setError(
        "Choose the service and port that should receive your domain's traffic.",
      );
      return;
    }
    if (canSeamless && deploymentMode === "seamless" && routeMissing) {
      setError(
        "Changing the domain target requires Controlled restart. Choose that deployment strategy to continue.",
      );
      return;
    }
    setBusy(true);
    setError("");
    setErrorDetail("");
    try {
      // Deploy needs the .env; its device verification also covers the deploy prompt.
      const env = await fetchEnv();
      await execute({
        action: "deploy",
        project: project.id,
        data: {
          environment: project.environment,
          ...(canSeamless ? { mode: deploymentMode } : {}),
          compose_yaml: compose,
          env_file: env.env_file,
          ...(env.supported ? { env_files: env.env_files } : {}),
          ...(routeMissing
            ? {
                route_service: routeFix.service,
                route_port: Number(routeFix.port),
              }
            : {}),
          expected_release_id: saved.release_id,
        },
      });
      if (alive.current) {
        // Deploy saved these files as the draft; keep them open.
        setSaved({
          ...saved,
          compose_yaml: compose,
          env_file: env.env_file,
          env_files: env.env_files,
          env_files_supported: env.supported,
        });
        setDotenv(env.env_file);
        setEnvFiles(env.env_files);
        setEnvLoaded(true);
        setIsDraft(true);
      }
    } catch (e) {
      if (alive.current) {
        setError(message(e));
        setErrorDetail(detailOf(e));
      }
    } finally {
      if (alive.current) setBusy(false);
    }
  }
  return (
    <section className="panel project-configuration">
      <div className="configuration-heading">
        <h2>
          Project files{" "}
          <Help label="Project files">
            Edit Compose and environment files, then Save or Deploy them
            together. Named .env files in the project folder can be brought into
            Dockyard management when you open the environment editor.
            {project.adoption &&
              project.adoption.source_name !== project.id &&
              ` Original files in /docker/${project.adoption.source_name} are kept; build contexts and relative paths still use that folder.`}
          </Help>
        </h2>
      </div>
      <p className="configuration-subtitle">
        {project.environment} · /docker/{project.id}/compose.yml and environment
        files
      </p>
      {error && (
        <div className="alert error configuration-error" role="alert">
          <span>{error}</span>
          {errorDetail && <pre>{errorDetail}</pre>}
        </div>
      )}
      {notice && dirty && (
        <p className="alert pending" role="status">
          {notice}
        </p>
      )}
      {!saved ? (
        <div className="configuration-unlock">
          {busy ? (
            <div
              className="configuration-loading"
              role="status"
              aria-label="Loading project files"
            >
              <span className="skeleton-bar">
                <span className="skeleton-fill" />
              </span>
              <span className="skeleton-bar">
                <span className="skeleton-fill" />
              </span>
              <span className="skeleton-bar">
                <span className="skeleton-fill" />
              </span>
            </div>
          ) : (
            <>
              <FileCode2 size={32} />
              <Button
                type="button"
                className="button primary"
                disabled={preview}
                onClick={load}
              >
                <RefreshCw size={18} /> Open files
              </Button>
            </>
          )}
        </div>
      ) : (
        <form onSubmit={deploy}>
          <div className="configuration-toolbar">
            <div className="tabs" role="tablist" aria-label="Project files">
              <Button
                type="button"
                role="tab"
                aria-selected={file === "compose"}
                className={file === "compose" ? "selected" : ""}
                onClick={() => setFile("compose")}
              >
                <FileCode2 size={18} aria-hidden="true" />
                compose.yml
              </Button>
              <Button
                type="button"
                role="tab"
                aria-selected={file === "env"}
                className={file === "env" ? "selected" : ""}
                onClick={() => setFile("env")}
              >
                <Settings2 size={18} aria-hidden="true" />
                .env
              </Button>
            </div>
            <div
              className="configuration-actions"
              role="group"
              aria-label="File actions"
            >
              <Button
                type="button"
                className="button small"
                disabled={busy || preview}
                onClick={async () => {
                  try {
                    const value =
                      file === "compose"
                        ? await api.importCompose()
                        : await api.importEnv();
                    if (value !== null && alive.current) {
                      if (file === "compose")
                        setCompose(composeForEditor(value));
                      else {
                        if (!envLoaded) await fetchEnv();
                        if (!alive.current) return;
                        updateSelectedEnv(value);
                        setEnvLoaded(true);
                      }
                    }
                  } catch (e) {
                    setError(message(e));
                  }
                }}
              >
                <Upload size={15} />{" "}
                {file === "compose"
                  ? "Import Compose"
                  : `Import ${selectedEnv}`}
              </Button>
              {file === "compose" && (
                <>
                  <Button
                    type="button"
                    className="button small"
                    disabled={busy || preview}
                    onClick={() => composeEditor.current?.format()}
                  >
                    <AlignLeft size={15} aria-hidden="true" /> Format
                  </Button>
                  {isJson && (
                    <Button
                      type="button"
                      className="button small"
                      disabled={busy || preview}
                      onClick={() => composeEditor.current?.format(true)}
                    >
                      Convert to YAML
                    </Button>
                  )}
                </>
              )}
              {saved.release_id && (
                <Button
                  type="button"
                  className="button small"
                  disabled={busy || preview}
                  onClick={load}
                >
                  <RefreshCw size={15} aria-hidden="true" /> Reload
                </Button>
              )}
            </div>
          </div>
          {file === "env" && envLoaded && (
            <>
              <div className="env-file-toolbar">
                <Select
                  label="Environment file"
                  value={selectedEnv}
                  options={envNames.map((name) => ({
                    value: name,
                    label: name,
                  }))}
                  onValueChange={(name) => {
                    // The select's form bridge can emit an empty value when
                    // its options change after adding a file.
                    if (envNames.includes(name)) setSelectedEnv(name);
                  }}
                  disabled={busy}
                />
                <Button
                  type="button"
                  className="button small"
                  disabled={busy || preview || !envFilesSupported}
                  title={
                    !envFilesSupported
                      ? "Update Dockyard on the VPS to manage named env files"
                      : "Add an environment file"
                  }
                  onClick={() => setAddingEnv((value) => !value)}
                >
                  <Plus size={14} /> Add file
                </Button>
                <span className="env-file-hint">
                  {!envFilesSupported ? (
                    "Update Dockyard on the VPS to manage additional env files."
                  ) : selectedEnv === ".env" ? (
                    "Main file for Compose variables."
                  ) : (
                    <>
                      Use <code>env_file: {selectedEnv}</code> in the service's
                      Compose settings.
                    </>
                  )}
                </span>
              </div>
              {addingEnv && (
                <div
                  className="env-file-add"
                  role="group"
                  aria-label="Add environment file"
                >
                  <label>
                    Filename
                    <input
                      aria-label="Environment filename"
                      autoFocus
                      value={newEnvName}
                      placeholder=".env.backend"
                      maxLength={69}
                      disabled={busy}
                      onChange={(event) => setNewEnvName(event.target.value)}
                      onKeyDown={(event) => {
                        if (event.key === "Enter") {
                          event.preventDefault();
                          addEnvFile();
                        }
                        if (event.key === "Escape") setAddingEnv(false);
                      }}
                    />
                  </label>
                  <Button
                    type="button"
                    className="button small"
                    onClick={addEnvFile}
                    disabled={busy}
                  >
                    Create file
                  </Button>
                  <Button
                    type="button"
                    className="text-button"
                    onClick={() => setAddingEnv(false)}
                  >
                    Cancel
                  </Button>
                </div>
              )}
            </>
          )}
          <div hidden={file !== "compose"}>
            <ComposeHealthchecks
              source={compose}
              disabled={busy || preview}
              blueGreen={project.zerodowntime}
              onChange={(source, healthcheckDisabled) => {
                setCompose(source);
                if (healthcheckDisabled) setDeploymentMode("restart");
                setNotice(
                  "Health check settings updated — review Compose, then Deploy.",
                );
                setError("");
                setErrorDetail("");
              }}
            />
            <CodeEditor
              ref={composeEditor}
              showToolbar={false}
              value={compose}
              onChange={setCompose}
              readOnly={busy || preview}
              active={file === "compose"}
            />
          </div>
          <div hidden={file !== "env" || envLoaded} className="env-locked">
            <Fingerprint size={28} aria-hidden="true" />
            <Button
              type="button"
              className="button primary"
              disabled={busy || preview}
              onClick={unlockEnv}
            >
              Show .env
            </Button>
          </div>
          <div hidden={file !== "env" || !envLoaded}>
            <CodeEditor
              key={selectedEnv}
              showToolbar={false}
              kind="env"
              value={selectedEnvValue}
              onChange={updateSelectedEnv}
              readOnly={busy || preview}
              active={file === "env"}
            />
          </div>
          <div className="editor-meta">
            <span>
              {file === "compose" ? (isJson ? "JSON" : "YAML") : selectedEnv} ·{" "}
              {bytes(
                file === "compose" ? compose : selectedEnvValue,
              ).toLocaleString()}
              {file === "compose"
                ? " / 65,536 bytes"
                : ` bytes · all env files ${envBytes.toLocaleString()} / 65,536 bytes`}
            </span>
            <span>
              {preview
                ? "Sample files · read-only"
                : dirty
                  ? "Unsaved changes"
                  : isDraft
                    ? "Saved · not deployed"
                    : saved.release_id
                      ? "Deployed"
                      : "New project"}
            </span>
          </div>
          {file === "env" && envLoaded && (
            <p className="configuration-note">
              An empty file clears its saved values. Save and Deploy include all
              environment files.
            </p>
          )}
          {file === "env" && envLoaded && (
            <div className="env-utilities">
              <SecretGenerator />
              <AvailablePorts preview={preview} />
            </div>
          )}
          {routeMissing && (
            <div className="route-fix" role="group" aria-label="Domain traffic">
              <span>
                <strong>{project.domains[0]}</strong> sends traffic to{" "}
                <code>{project.route_service || "no service"}</code>, which
                isn't in this file. Send it to
              </span>
              <Select
                label="Service"
                value={routeFix.service}
                options={detection.services.map((s) => ({
                  value: s.name,
                  label: s.name,
                }))}
                onValueChange={(service) => {
                  const ports =
                    detection.services.find((s) => s.name === service)?.ports ??
                    [];
                  setRouteFix({
                    service,
                    port: ports[0] ? String(ports[0]) : routeFix.port,
                  });
                }}
              />
              <label className="route-fix-port">
                <span>port</span>
                <input
                  type="number"
                  min={1}
                  max={65535}
                  placeholder="3000"
                  value={routeFix.port}
                  onChange={(e) =>
                    setRouteFix({ ...routeFix, port: e.target.value })
                  }
                />
              </label>
            </div>
          )}
          <div className="configuration-footer">
            <div>
              {canSeamless && (
                <Select
                  label="Deployment strategy"
                  value={deploymentMode}
                  options={[
                    { value: "seamless", label: "Seamless update" },
                    { value: "restart", label: "Controlled restart" },
                  ]}
                  onValueChange={(value) =>
                    setDeploymentMode(value as "seamless" | "restart")
                  }
                  disabled={busy}
                />
              )}
              <span>
                {project.zerodowntime
                  ? "Health checks before traffic switches."
                  : canSeamless && deploymentMode === "seamless"
                    ? "Apply app configuration and env changes after health checks. Unchanged services stay running."
                    : "Restarts all services with a brief outage."}
              </span>
            </div>
            <div className="configuration-buttons">
              <Button
                type="button"
                className="button"
                disabled={
                  preview ||
                  busy ||
                  !dirty ||
                  bytes(compose) > 65536 ||
                  envBytes > 65536
                }
                title="Save Compose and all environment files on the VPS without deploying"
                onClick={() => void save()}
              >
                <Save size={15} /> Save
              </Button>
              <Button
                type="submit"
                className="button primary"
                disabled={
                  preview ||
                  busy ||
                  !compose.trim() ||
                  bytes(compose) > 65536 ||
                  envBytes > 65536
                }
              >
                <ArrowUpRight size={15} /> {busy ? "Working…" : "Deploy"}
              </Button>
            </div>
          </div>
        </form>
      )}
    </section>
  );
}
