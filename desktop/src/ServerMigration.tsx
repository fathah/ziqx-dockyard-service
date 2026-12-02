import { useEffect, useState, type FormEvent } from "react";
import Button from "./Button";
import * as api from "./api";
import type { Profile, Project } from "./types";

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

export default function ServerMigration({ source }: { source: Profile }) {
  const [projects, setProjects] = useState<Project[] | null>(null);
  const [destination, setDestination] = useState<Profile | null>(null);
  const [project, setProject] = useState("");
  const [busy, setBusy] = useState(true);
  const [error, setError] = useState("");
  const [report, setReport] = useState<api.MigrationPreflight | null>(null);

  useEffect(() => {
    let active = true;
    void Promise.allSettled([
      api.read<{ projects: Project[] }>({ kind: "projects" }),
      api.migrationDestination(),
    ]).then(([projectResponse, destinationResponse]) => {
      if (!active) return;
      if (projectResponse.status === "fulfilled") {
        setProjects(projectResponse.value.projects);
      } else {
        setError(String(projectResponse.reason));
      }
      if (destinationResponse.status === "fulfilled") {
        setDestination(destinationResponse.value);
      } else {
        setError(String(destinationResponse.reason));
      }
      setBusy(false);
    });
    return () => {
      active = false;
    };
  }, []);

  async function connect() {
    setBusy(true);
    setError("");
    setReport(null);
    try {
      setDestination(await api.connectMigrationDestination());
    } catch (cause) {
      setError(String(cause));
    } finally {
      setBusy(false);
    }
  }

  async function inspect(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (!project || !destination) return;
    setBusy(true);
    setError("");
    setReport(null);
    try {
      setReport(
        await api.migrationPreflight(
          project,
          destination.server_certificate_sha256,
        ),
      );
    } catch (cause) {
      setError(String(cause));
    } finally {
      setBusy(false);
    }
  }

  return (
    <section className="panel">
      <h2>Project migration</h2>
      <p className="muted">
        Check a project’s active release, mounted data, and known destination
        conflicts.
      </p>
      <dl className="facts">
        <dt>Source</dt>
        <dd>
          {source.name} ({source.server_ip || source.server_id})
        </dd>
        <dt>Destination</dt>
        <dd>
          {destination
            ? `${destination.name} (${destination.server_ip || destination.server_id})`
            : "Choose a Dockyard server"}
        </dd>
      </dl>
      <div className="controls">
        <Button
          type="button"
          className="button"
          disabled={busy}
          onClick={connect}
        >
          {destination ? "Change destination" : "Connect destination"}
        </Button>
      </div>
      <form onSubmit={inspect}>
        <label>
          Project
          <select
            value={project}
            disabled={busy || !projects?.length}
            onChange={(event) => {
              setProject(event.currentTarget.value);
              setReport(null);
              setError("");
            }}
          >
            <option value="">
              {projects?.length === 0
                ? "No managed projects"
                : "Select a project"}
            </option>
            {projects?.map((option) => (
              <option key={option.id} value={option.id}>
                {option.app_id || option.id} · {option.environment} ·{" "}
                {option.id}
              </option>
            ))}
          </select>
        </label>
        <div className="controls">
          <Button
            type="submit"
            className="button primary"
            disabled={busy || !project || !destination}
          >
            Run preflight
          </Button>
          {busy && <span role="status">Checking…</span>}
        </div>
      </form>
      {error && (
        <p className="alert error" role="alert">
          {error}
        </p>
      )}
      {report && <PreflightResult report={report} />}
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
        Shared PostgreSQL, volume ownership and other writers, data restore, and
        DNS cutover require separate verification.
      </p>
    </section>
  );
}
