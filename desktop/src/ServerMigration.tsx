import { useEffect, useState } from "react";
import Button from "./Button";
import MigrationDatabases from "./MigrationDatabases";
import MigrationVolumes from "./MigrationVolumes";
import * as api from "./api";
import type { Profile, Project, SavedServer, Service } from "./types";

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

export default function ServerMigration({
  source,
  activeServer,
  servers,
}: {
  source: Profile;
  activeServer: string | null | undefined;
  servers: SavedServer[];
}) {
  const [projects, setProjects] = useState<Project[] | null>(null);
  const [destinationId, setDestinationId] = useState("");
  const [project, setProject] = useState("");
  const [loading, setLoading] = useState(true);
  const [busy, setBusy] = useState("");
  const [error, setError] = useState("");
  const [report, setReport] = useState<api.MigrationPreflight | null>(null);
  const [services, setServices] = useState<string[]>([]);
  const [service, setService] = useState("");
  const [helpers, setHelpers] = useState<
    Partial<Record<api.MigratorSide, api.MigratorStatus | string>>
  >({});
  const [receipt, setReceipt] = useState<api.MigrationReceipt | null>(null);
  const [checkedAt, setCheckedAt] = useState("");
  const destinations = servers.filter(({ id, setup_id }) => id !== activeServer && !setup_id);
  const destination = destinations.find(({ id }) => id === destinationId);
  const selected = projects?.find((p) => p.id === project);
  const release = selected?.slots[selected.active_slot ?? ""]?.id;
  const sides = ["source", "destination"] as const;
  const ready = sides.every((side) => {
    const status = helpers[side];
    return typeof status === "object" && status.state === "ready";
  });

  useEffect(() => {
    let active = true;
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
          if (active) setError(String(cause));
        },
      )
      .finally(() => {
        if (active) setLoading(false);
      });
    return () => {
      active = false;
    };
  }, []);

  useEffect(() => {
    let active = true;
    if (!selected) return;
    void api
      .read<{ services: Service[] }>({
        kind: "project",
        project: selected.id,
        view: "services",
      })
      .then(
        ({ services }) => {
          if (!active) return;
          const names = [
            ...new Set(
              services
                .filter((s) => s.slot === selected.active_slot)
                .map((s) => s.name),
            ),
          ].sort();
          setServices(names);
          if (names.length === 1) setService(names[0]);
          if (!names.length)
            setError("Dockyard found no services in the active release.");
        },
        (cause) => {
          if (active) setError(String(cause));
        },
      );
    return () => {
      active = false;
    };
  }, [selected]);

  function clearResult() {
    setReceipt(null);
    setError("");
  }

  async function checkHelpers(
    check: readonly api.MigratorSide[],
    install = false,
  ) {
    if (!activeServer || !destination) return;
    clearResult();
    setBusy(install ? "Setting up the migrator…" : "Checking migrators…");
    try {
      for (const side of check) {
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
        setHelpers((prev) => ({ ...prev, [side]: result }));
      }
    } finally {
      setBusy("");
    }
  }

  async function prepare(verifyOnly: boolean) {
    if (!activeServer || !destination || !service || !release || !ready) return;
    clearResult();
    setBusy(
      verifyOnly
        ? "Verifying the current source and staged files…"
        : "Copying and verifying configuration…",
    );
    try {
      setReceipt(
        await api.migrationPrepare(
          activeServer,
          destination.id,
          project,
          service,
          release,
          verifyOnly,
        ),
      );
      setCheckedAt(new Date().toLocaleString());
    } catch (cause) {
      setError(String(cause));
    } finally {
      setBusy("");
    }
  }

  async function inspect() {
    if (!project || !destination) return;
    setBusy("Checking project conflicts and mounts…");
    setError("");
    setReport(null);
    try {
      setReport(await api.migrationPreflight(project, destination.id));
    } catch (cause) {
      setError(String(cause));
    } finally {
      setBusy("");
    }
  }

  return (
    <section className="panel service-migration">
      <h2>Service migration</h2>
      <p className="muted">
        Stage configuration, Docker volumes, and a PostgreSQL database on another server while {source.name} serves traffic.
      </p>
      <dl className="facts">
        <dt>Source server</dt>
        <dd>
          {source.name} ({source.server_ip || source.server_id})
        </dd>
      </dl>
      <label>
        Destination server
        <select
          value={destination?.id ?? ""}
          disabled={!!busy || !destinations.length}
          onChange={(e) => {
            setDestinationId(e.currentTarget.value);
            setHelpers({});
            setReport(null);
            clearResult();
          }}
        >
          <option value="">
            {destinations.length
              ? "Select a saved server"
              : "Add a server in Manage Servers"}
          </option>
          {destinations.map(({ id, profile }) => (
            <option key={id} value={id}>
              {profile.name} · {profile.server_ip || profile.server_id}
            </option>
          ))}
        </select>
      </label>
      {destination && (
        <section className="migration-result" aria-label="Migrator readiness">
          <h3>Migrator readiness</h3>
          <p className="muted">
            Dockyard checks the helper on each VPS over its saved SSH
            connection. Setup installs the helper independently of the running
            Dockyard service.
          </p>
          <dl className="facts">
            {sides.map((side) => {
              const host = side === "source" ? source : destination.profile;
              const value = helpers[side];
              return (
                <div className="migration-host" key={side}>
                  <dt>
                    {side === "source" ? "Source" : "Destination"} · {host.name}
                  </dt>
                  <dd>
                    {typeof value === "string"
                      ? value
                      : value?.state === "ready"
                        ? "Ready"
                        : value
                          ? "Setup required"
                          : "Awaiting check"}
                    {typeof value === "object" &&
                      value.state === "setup_required" && (
                        <Button
                          type="button"
                          className="button"
                          disabled={!!busy}
                          onClick={() => void checkHelpers([side], true)}
                        >
                          Set up migrator on {host.name}
                        </Button>
                      )}
                  </dd>
                </div>
              );
            })}
          </dl>
          <Button
            type="button"
            className="button"
            disabled={!!busy}
            onClick={() => void checkHelpers(sides)}
          >
            Check both servers
          </Button>
        </section>
      )}
      <label>
        Project
        <select
          value={project}
          disabled={!!busy || loading || !projects?.length}
          onChange={(e) => {
            setProject(e.currentTarget.value);
            setServices([]);
            setService("");
            setReport(null);
            clearResult();
          }}
        >
          <option value="">
            {loading
              ? "Loading projects…"
              : projects?.length
                ? "Select a project"
                : "No running managed Compose projects"}
          </option>
          {projects?.map((p) => (
            <option key={p.id} value={p.id}>
              {p.app_id || p.id} · {p.environment} · {p.id}
            </option>
          ))}
        </select>
      </label>
      <label>
        Compose service
        <select
          value={service}
          disabled={!!busy || !services.length}
          onChange={(e) => {
            setService(e.currentTarget.value);
            clearResult();
          }}
        >
          <option value="">Select a service</option>
          {services.map((name) => (
            <option key={name} value={name}>
              {name}
            </option>
          ))}
        </select>
      </label>
      {service && destination && (
        <section className="migration-result">
          <h3>Configuration copy</h3>
          <p className="muted">
            Includes the shared Compose file, main and named environment files,
            the service’s recorded configuration, and any saved draft. The
            destination stores a private copy outside its live projects.
          </p>
          <div className="controls">
            <Button
              type="button"
              className="button primary"
              disabled={!!busy || !ready || !release}
              onClick={() => void prepare(false)}
            >
              Copy and verify
            </Button>
            <Button
              type="button"
              className="button"
              disabled={!!busy || !ready || !release}
              onClick={() => void prepare(true)}
            >
              Verify existing copy
            </Button>
          </div>
        </section>
      )}
      {busy && <p role="status">{busy}</p>}
      {error && (
        <p className="alert error" role="alert">
          {error}
        </p>
      )}
      {receipt && (
        <section className="migration-result" aria-live="polite">
          <h3>Configuration verified</h3>
          <p>
            {receipt.files.length} files for <strong>{receipt.service}</strong>{" "}
            matched on {destination?.profile.name} at {checkedAt}. Traffic is
            still on {source.name}.
          </p>
          <dl className="facts">
            <dt>Source release</dt>
            <dd>{receipt.release}</dd>
            <dt>Snapshot SHA-256</dt>
            <dd className="mono">{receipt.digest}</dd>
          </dl>
          <details>
            <summary>Verified files</summary>
            <ul>
              {receipt.files.map((f) => (
                <li key={f}>
                  <code>{f}</code>
                </li>
              ))}
            </ul>
          </details>
          <p className="muted">
            Use Docker volumes below to verify service-owned data.
          </p>
        </section>
      )}
      {activeServer && destination && project && service && release && (
        <MigrationVolumes
          key={JSON.stringify([activeServer, destination.id, project, service, release])}
          selection={{ serverAccount: activeServer, destinationId: destination.id, project, service, release }}
          destination={destination.profile.name}
          ready={ready}
          busy={!!busy}
          setBusy={setBusy}
        />
      )}
      {activeServer && destination && project && (
        <MigrationDatabases key={JSON.stringify([activeServer,destination.id,project])}
          selection={{serverAccount:activeServer,destinationId:destination.id,project}}
          destination={destination.profile.name} source={source.name} ready={ready} busy={!!busy} setBusy={setBusy} />
      )}
      {project && destination && (
        <details className="migration-result">
          <summary>Project conflicts and persistent mounts</summary>
          <p className="muted">
            Inspect the running project and the destination’s known domains and
            folders.
          </p>
          <Button
            type="button"
            className="button"
            disabled={!!busy}
            onClick={() => void inspect()}
          >
            Run preflight
          </Button>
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
