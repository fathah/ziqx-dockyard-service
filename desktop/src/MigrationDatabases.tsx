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
  function listSources() {
    void run("Reading PostgreSQL sources…", async () => {
      pickSource("");
      setSources(null);
      const items = await api.inspectDatabases(selection, "sources");
      setSources(items);
      if (items.length === 1) pickSource(items[0].id);
    });
  }
  function listDatabases() {
    void run("Reading the source database catalog…", async () => {
      setToken("");
      setCatalog(null);
      setCatalog(await api.inspectDatabases(selection, "catalog", endpoint));
    });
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
    });
  }
  function saved() {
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
      },
    );
  }

  function catchUp() {
    if (!dump || !target || !validName) return;
    setVerified(null);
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
    <section className="migration-result" aria-label="Project database">
      <h3>Project database</h3>
      <p className="muted">
        Choose one database on {source}. Its snapshot can come from VPS core
        PostgreSQL or a PostgreSQL container. Restore it into the PostgreSQL
        service in this project’s Compose file on {destination}.
      </p>
      <div className="controls">
        <Button className="button" disabled={blocked} onClick={listSources}>
          Find source databases
        </Button>
        <Button className="button" disabled={blocked} onClick={saved}>
          Load saved dumps
        </Button>
      </div>
      {sources?.length === 0 && (
        <p>
          No local PostgreSQL socket or running PostgreSQL container was found
          on {source}.
        </p>
      )}
      {!!sources?.length && (
        <>
          <label>
            Source PostgreSQL
            <select
              disabled={blocked}
              value={endpoint}
              onChange={(e) => pickSource(e.currentTarget.value)}
            >
              <option value="">Select a PostgreSQL instance</option>
              {sources.map((ep) => (
                <option key={ep.id} value={ep.id}>
                  {ep.kind === "host" ? ep.name : `Docker · ${ep.name}`}
                </option>
              ))}
            </select>
          </label>
          <Button
            className="button"
            disabled={blocked || !endpoint}
            onClick={listDatabases}
          >
            List databases
          </Button>
        </>
      )}
      {catalog && (
        <>
          <label>
            Database to copy
            <select
              disabled={blocked || catalog.recovery}
              value={token}
              onChange={(e) => setToken(e.currentTarget.value)}
            >
              <option value="">Select a database</option>
              {catalog.databases.map((db) => (
                <option key={db.token} value={db.token}>
                  {db.name}
                </option>
              ))}
            </select>
          </label>
          {catalog.recovery && (
            <p>This instance is a replica. Select the source primary.</p>
          )}
          <Button
            className="button primary"
            disabled={blocked || !selectedDB || catalog.recovery}
            onClick={stage}
          >
            Stage selected dump
          </Button>
        </>
      )}
      {dumps?.length === 0 && (
        <p>This project has no saved dumps on {destination}.</p>
      )}
      {!!dumps?.length && (
        <>
          <label>
            Saved dump on {destination}
            <select
              disabled={blocked}
              value={dumpId}
              onChange={(e) => pickDump(e.currentTarget.value)}
            >
              <option value="">Select a snapshot</option>
              {dumps.map((a) => (
                <option key={a.id} value={a.id}>
                  {a.database} · {a.origin} ·{" "}
                  {new Date(a.captured).toLocaleString()}
                </option>
              ))}
            </select>
          </label>
        </>
      )}
      {dump && (
        <>
          <p>
            Snapshot verified · {dump.rows.toLocaleString()} rows ·{" "}
            {dump.tables.toLocaleString()} tables and materialized views ·{" "}
            {dump.large_objects.toLocaleString()} large objects
          </p>
          <details>
            <summary>Dump checksum</summary>
            <code>{dump.sha256}</code>
          </details>
          <p className="muted">
            The source can keep accepting writes. Changes committed after this
            snapshot need a final sync before traffic moves.
          </p>
          <Button className="button" disabled={blocked} onClick={findTargets}>
            Find project PostgreSQL service
          </Button>
        </>
      )}
      {targets?.length === 0 && (
        <p>
          No running PostgreSQL service was found in this project’s Compose file
          on {destination}. The dump is saved. Prepare the project’s database
          service on that server, then check again.
        </p>
      )}
      {!!targets?.length && (
        <label>
          Destination Compose service
          <select
            disabled={blocked}
            value={targetId}
            onChange={(e) => pickTarget(e.currentTarget.value)}
          >
            <option value="">Select a PostgreSQL service</option>
            {targets.map((t) => (
              <option disabled={!!t.problem} value={t.id} key={t.id}>
                {t.compose} / {t.service} · {t.name}
                {t.problem ? ` · ${problems[t.problem] ?? t.problem}` : ""}
              </option>
            ))}
          </select>
        </label>
      )}
      {target && (
        <>
          <label>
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
          <p className="muted">
            Dockyard can create this database or use an empty one with no
            clients. Restored objects use the Compose PostgreSQL login.
            Configure any additional roles and grants separately.
          </p>
          <Button
            className="button primary"
            disabled={blocked || !validName}
            onClick={restore}
          >
            Restore and verify
          </Button>
        </>
      )}
      {verified && (
        <p role="status">
          <strong>Database verified on {destination}</strong> ·{" "}
          {verified.database} · {verified.rows.toLocaleString()} rows matched
          the source snapshot.
        </p>
      )}
      {target && dump && validName && (
        <section className="migration-result" aria-label="Final database sync">
          <h3>Final database sync</h3>
          <p className="muted">
            Sync changes in {dump.database} on {source} to the verified restore
            of {name} on {destination}. Keep the destination database idle. The
            source continues serving traffic.
          </p>
          <Button className="button" disabled={blocked} onClick={catchUp}>
            Sync and verify changes
          </Button>
          {sync && (
            <div role="status">
              <strong>
                {sync.caught_up
                  ? "Caught up at the last check"
                  : "Newer source writes detected"}
              </strong>
              <p>
                {sync.applied.rows.toLocaleString()} rows verified across{" "}
                {sync.applied.tables.toLocaleString()} tables and materialized
                views. Last applied snapshot at{" "}
                {new Date(sync.applied.captured).toLocaleString()}. Source
                checked at {new Date(sync.checked.captured).toLocaleString()}.
              </p>
              <p className="muted">
                {sync.caught_up
                  ? "Later writes can be picked up by running sync again."
                  : "Run sync again to copy writes committed since the applied snapshot."}
              </p>
              <details>
                <summary>Verification details</summary>
                <p>
                  Completed passes · {sync.rounds}
                  <br />
                  Tables copied in the last pass · {sync.applied.changed}
                </p>
                <p>
                  Applied snapshot · <code>{sync.applied.snapshot}</code>
                  <br />
                  Checkpoint fingerprint · <code>{sync.applied.state}</code>
                </p>
              </details>
            </div>
          )}
        </section>
      )}
      {error && (
        <p className="alert error" role="alert">
          {error}
        </p>
      )}
    </section>
  );
}
