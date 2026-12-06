import { useState } from "react";
import * as api from "./api";
import Button from "./Button";

const problems: Record<string, string> = {
  unavailable: "PostgreSQL is unavailable",
  same_cluster: "Same cluster as the source",
  storage:
    "PostgreSQL data needs a writable named volume or persistent directory",
  read_only: "Read-only replica",
  older_version: "Older PostgreSQL major version",
};
const phases = [
  ["snapshot", "Source snapshot"],
  ["restore", "Restore"],
  ["sync", "Sync changes"],
] as const;
type Phase = (typeof phases)[number][0];

export default function MigrationDatabases({
  selection,
  source,
  destination,
  ready,
  busy,
  setBusy,
}: {
  selection: api.DatabaseSelection;
  source: string;
  destination: string;
  ready: boolean;
  busy: boolean;
  setBusy: (text: string) => void;
}) {
  const [sources, setSources] = useState<api.DatabaseEndpoint[] | null>(null);
  const [endpoint, setEndpoint] = useState("");
  const [catalog, setCatalog] = useState<api.DatabaseCatalog | null>(null);
  const [token, setToken] = useState("");
  const [dumps, setDumps] = useState<api.DatabaseDump[] | null>(null);
  const [dumpId, setDumpId] = useState("");
  const [targets, setTargets] = useState<api.DatabaseTarget[] | null>(null);
  const [targetId, setTargetId] = useState("");
  const [name, setName] = useState("");
  const [verified, setVerified] = useState<api.DatabaseRestore | null>(null);
  const [sync, setSync] = useState<api.DatabaseSync | null>(null);
  const [error, setError] = useState("");
  const [phase, setPhase] = useState<Phase>("snapshot");
  const blocked = busy || !ready;
  const dump = dumps?.find((d) => d.id === dumpId);
  const target = targets?.find((t) => t.id === targetId && !t.problem);
  const selectedDB = catalog?.databases.find((db) => db.token === token);
  const validName =
    name.length > 0 &&
    new TextEncoder().encode(name).length <= 63 &&
    !["template0", "template1"].includes(name) &&
    !name.includes("\0");
  async function run(label: string, action: () => Promise<void>) {
    setError("");
    setBusy(label);
    try {
      await action();
    } catch (cause) {
      setError(String(cause));
    } finally {
      setBusy("");
    }
  }
  function pickSource(id: string) {
    setEndpoint(id);
    setCatalog(null);
    setToken("");
    setError("");
  }
  function pickDump(id: string) {
    setDumpId(id);
    setTargets(null);
    setTargetId("");
    setName("");
    setVerified(null);
    setSync(null);
    setError("");
  }
  function pickTarget(id: string, choices = targets) {
    const choice = choices?.find((t) => t.id === id && !t.problem);
    setTargetId(choice?.id ?? "");
    setName(
      choice?.default_db && choice.default_db !== "postgres"
        ? choice.default_db
        : (dump?.database ?? ""),
    );
    setVerified(null);
    setSync(null);
    setError("");
  }
  async function loadCatalog(id: string) {
    pickSource(id);
    if (id) setCatalog(await api.inspectDatabases(selection, "catalog", id));
  }
  function listSources() {
    void run("Reading PostgreSQL sources…", async () => {
      pickSource("");
      setSources(null);
      const items = await api.inspectDatabases(selection, "sources");
      setSources(items);
      if (items.length === 1) await loadCatalog(items[0].id);
    });
  }
  function listDatabases(id: string) {
    void run("Reading the source database catalog…", () => loadCatalog(id));
  }
  function stage() {
    if (!selectedDB) return;
    void run("Opening a consistent database snapshot…", async () => {
      const a = await api.stageDatabase(
        selection,
        endpoint,
        selectedDB.token,
        (p) => {
          if (p.phase === "transfer")
            setBusy(
              `Copying database dump · ${(p.bytes / 1048576).toLocaleString(undefined, { maximumFractionDigits: 1 })} MiB transferred`,
            );
          if (p.phase === "source_verify")
            setBusy(
              "Reading table and large-object fingerprints from the source snapshot…",
            );
          if (p.phase === "destination_verify")
            setBusy("Verifying the saved dump on the destination…");
        },
      );
      setDumps((items) => [a, ...(items ?? []).filter((d) => d.id !== a.id)]);
      pickDump(a.id);
      setPhase("restore");
    });
  }
  function saved() {
    setPhase("restore");
    void run("Finding saved project dumps…", async () => {
      const previous = dumpId;
      pickDump("");
      setDumps(null);
      const items = await api.inspectDatabases(selection, "dumps");
      setDumps(items);
      if (items.some((d) => d.id === previous)) pickDump(previous);
      else if (items.length === 1) pickDump(items[0].id);
    });
  }
  function findTargets() {
    void run(
      "Finding PostgreSQL in the destination project’s Compose file…",
      async () => {
        pickTarget("");
        setTargets(null);
        const items = await api.inspectDatabases(selection, "targets", dumpId);
        setTargets(items);
        const available = items.filter((t) => !t.problem);
        if (available.length === 1) pickTarget(available[0].id, items);
      },
    );
  }
  function restore() {
    if (!dump || !target || !validName) return;
    setVerified(null);
    setSync(null);
    void run(
      "Restoring the dump and verifying its contents on the destination…",
      async () => {
        setVerified(
          await api.restoreDatabase(selection, dump.id, target, name),
        );
        setPhase("sync");
      },
    );
  }

  function catchUp() {
    if (!dump || !target || !validName) return;
    setSync(null);
    void run(
      "Comparing the staged database with a fresh source snapshot…",
      async () => {
        setSync(
          await api.syncDatabase(
            selection,
            dump.id,
            target,
            name,
            (progress) => {
              const labels = {
                compare:
                  "Checking the destination and reading a source snapshot…",
                transfer: `Copying changed tables · ${(progress.bytes / 1048576).toLocaleString(undefined, { maximumFractionDigits: 1 })} MiB`,
                verify:
                  "Verifying row values, sequences and large objects before commit…",
                recheck: "Checking the source for newer writes…",
              };
              setBusy(labels[progress.phase]);
            },
          ),
        );
      },
    );
  }
  return (
    <section className="migration-db" aria-label="Project database">
      <h3>Copy a PostgreSQL database</h3>
      <p>
        Choose the database this project uses on {source}. Its copy goes into
        the project’s Compose database on {destination}.
      </p>
      <nav aria-label="Database steps" className="migration-db-steps">
        {phases.map(([id, label], i) => (
          <button
            key={id}
            type="button"
            aria-current={phase === id ? "step" : undefined}
            disabled={
              blocked || (id === "sync" && (!dump || !target || !validName))
            }
            onClick={() => {
              setError("");
              setPhase(id);
            }}
          >
            {i + 1}. {label}
          </button>
        ))}
      </nav>
      {phase === "snapshot" && (
        <div className="migration-db-stage">
          <h4>Choose the source database</h4>
          <p>
            Select the VPS core instance if the app uses shared PostgreSQL. For
            a Compose database, select the project’s PostgreSQL container.
          </p>
          <div className="controls">
            <Button
              className={sources ? "button small" : "button primary"}
              disabled={blocked}
              onClick={listSources}
            >
              {sources ? "Refresh instances" : "Find source databases"}
            </Button>
            <Button className="button small" disabled={blocked} onClick={saved}>
              Use a saved snapshot
            </Button>
          </div>
          {sources?.length === 0 && (
            <p role="status">
              No local PostgreSQL instances were found on {source}.
            </p>
          )}
          {!!sources?.length && (
            <label className="migration-field">
              Source PostgreSQL instance
              <select
                disabled={blocked}
                value={endpoint}
                onChange={(e) => listDatabases(e.currentTarget.value)}
              >
                <option value="">Choose an instance</option>
                {sources.map((ep) => (
                  <option key={ep.id} value={ep.id}>
                    {ep.kind === "host" ? ep.name : "Docker · " + ep.name}
                  </option>
                ))}
              </select>
            </label>
          )}
          {catalog && (
            <>
              <label className="migration-field">
                Database to copy
                <select
                  disabled={
                    blocked || catalog.recovery || !catalog.databases.length
                  }
                  value={token}
                  onChange={(e) => setToken(e.currentTarget.value)}
                >
                  <option value="">
                    {catalog.databases.length
                      ? "Choose a database"
                      : "No databases available"}
                  </option>
                  {catalog.databases.map((db) => (
                    <option key={db.token} value={db.token}>
                      {db.name}
                    </option>
                  ))}
                </select>
              </label>
              {catalog.recovery && (
                <p role="status">
                  This instance is a replica. Choose the source primary to take
                  a snapshot.
                </p>
              )}
              {selectedDB && (
                <>
                  <p>
                    Save a verified snapshot of{" "}
                    <strong>{selectedDB.name}</strong> on {destination}. The
                    source can keep accepting writes.
                  </p>
                  <Button
                    className="button primary"
                    disabled={blocked || catalog.recovery}
                    onClick={stage}
                  >
                    Copy and verify snapshot
                  </Button>
                </>
              )}
            </>
          )}
        </div>
      )}
      {phase === "restore" && (
        <div className="migration-db-stage">
          <h4>Restore a saved snapshot on {destination}</h4>
          <Button
            className={dumps?.length ? "button small" : "button primary"}
            disabled={blocked}
            onClick={saved}
          >
            {dumps?.length ? "Refresh saved snapshots" : "Load saved snapshots"}
          </Button>
          {dumps?.length === 0 && (
            <p role="status">
              This project has no saved snapshots on {destination}. Choose
              Source snapshot to create one.
            </p>
          )}
          {!!dumps?.length && (
            <label className="migration-field">
              Saved snapshot
              <select
                disabled={blocked}
                value={dumpId}
                onChange={(e) => pickDump(e.currentTarget.value)}
              >
                <option value="">Choose a snapshot</option>
                {dumps.map((a) => (
                  <option key={a.id} value={a.id}>
                    {a.database} · {a.origin} ·{" "}
                    {new Date(a.captured).toLocaleString()}
                  </option>
                ))}
              </select>
            </label>
          )}
          {dump && (
            <>
              <div className="migration-success">
                <strong>Snapshot verified</strong>
                <p>
                  {dump.database} · {dump.rows.toLocaleString()} rows ·{" "}
                  {dump.tables.toLocaleString()} tables and materialized views
                </p>
                <details>
                  <summary>Snapshot details</summary>
                  <p>{dump.large_objects.toLocaleString()} large objects</p>
                  <code>{dump.sha256}</code>
                </details>
              </div>
              <Button
                className={targets ? "button small" : "button primary"}
                disabled={blocked}
                onClick={findTargets}
              >
                Find destination PostgreSQL
              </Button>
            </>
          )}
          {targets?.length === 0 && (
            <p role="status">
              Start the PostgreSQL service from this project’s Compose file on{" "}
              {destination}, then check again. The snapshot is saved.
            </p>
          )}
          {!!targets?.length && (
            <label className="migration-field">
              Destination Compose service
              <select
                disabled={blocked}
                value={targetId}
                onChange={(e) => pickTarget(e.currentTarget.value)}
              >
                <option value="">Choose a PostgreSQL service</option>
                {targets.map((t) => (
                  <option disabled={!!t.problem} value={t.id} key={t.id}>
                    {t.compose} / {t.service} · {t.name}
                    {t.problem
                      ? " · " + (problems[t.problem] ?? t.problem)
                      : ""}
                  </option>
                ))}
              </select>
            </label>
          )}
          {target && dump && (
            <>
              <label className="migration-field">
                Destination database name
                <input
                  disabled={blocked}
                  value={name}
                  onChange={(e) => {
                    setName(e.currentTarget.value);
                    setVerified(null);
                    setSync(null);
                    setError("");
                  }}
                />
              </label>
              <p>
                Restore <strong>{dump.database}</strong> into{" "}
                <strong>{name || "the selected database"}</strong> on{" "}
                {destination}. Dockyard requires a new database or an empty one
                with no connected clients.
              </p>
              <details>
                <summary>Database roles and grants</summary>
                <p>
                  Restored objects use the Compose PostgreSQL login. Configure
                  additional roles and grants separately.
                </p>
              </details>
              <Button
                className="button primary"
                disabled={blocked || !validName}
                onClick={restore}
              >
                Restore and verify
              </Button>
              <Button
                className="button small"
                disabled={blocked || !validName}
                onClick={() => {
                  setError("");
                  setPhase("sync");
                }}
              >
                Use an existing verified restore
              </Button>
            </>
          )}
        </div>
      )}
      {phase === "sync" && dump && target && validName && (
        <div className="migration-db-stage">
          <h4>Sync changes since the snapshot</h4>
          {verified && (
            <div className="migration-success">
              <strong>Database verified on {destination}</strong>
              <p>
                {verified.database} · {verified.rows.toLocaleString()} rows
                matched the snapshot.
              </p>
            </div>
          )}
          <p>
            Copy later writes from <strong>{dump.database}</strong> on {source}{" "}
            into <strong>{name}</strong> on {destination}. Keep the destination
            database idle while the source serves traffic.
          </p>
          <Button
            className="button primary"
            disabled={blocked}
            onClick={catchUp}
          >
            Sync and verify changes
          </Button>
          {sync && (
            <div
              className={
                sync.caught_up ? "migration-success" : "migration-attention"
              }
              role="status"
            >
              <strong>
                {sync.caught_up
                  ? "Caught up at the last check"
                  : "Newer source writes detected"}
              </strong>
              <p>
                {sync.applied.rows.toLocaleString()} rows verified across{" "}
                {sync.applied.tables.toLocaleString()} tables and materialized
                views. Source checked at{" "}
                {new Date(sync.checked.captured).toLocaleString()}.
              </p>
              <p>
                {sync.caught_up
                  ? "Run sync again to include later writes."
                  : "Run sync again to copy writes committed since the applied snapshot."}
              </p>
              <details>
                <summary>Verification details</summary>
                <p>
                  Applied at {new Date(sync.applied.captured).toLocaleString()}{" "}
                  · {sync.rounds} passes · {sync.applied.changed} tables copied
                  in the last pass
                </p>
                <p>
                  Snapshot <code>{sync.applied.snapshot}</code>
                </p>
                <p>
                  Checkpoint <code>{sync.applied.state}</code>
                </p>
              </details>
            </div>
          )}
        </div>
      )}
      {error && (
        <div className="migration-notice" role="alert">
          <strong>
            {phase === "snapshot"
              ? "Source snapshot step stopped"
              : phase === "restore"
                ? "Restore step stopped"
                : "Database sync stopped"}
          </strong>
          <p>{error}</p>
          {phase === "snapshot" && endpoint && !catalog && (
            <Button
              className="button small"
              disabled={blocked}
              onClick={() => listDatabases(endpoint)}
            >
              Retry database list
            </Button>
          )}
        </div>
      )}
    </section>
  );
}
