import { useEffect, useRef, useState } from "react";
import * as api from "./api";
import Button from "./Button";
import MigrationSearchSelect from "./MigrationSearchSelect";

const problems: Record<string, string> = {
  unavailable: "PostgreSQL is unavailable",
  same_cluster: "This is the source database cluster",
  storage: "PostgreSQL needs persistent storage",
  read_only: "This PostgreSQL instance is a replica",
  older_version: "This PostgreSQL version is older than the source",
};

export const emptySnapshot = (dump: api.DatabaseDump) =>
  dump.rows === 0 && dump.large_objects === 0;
const databaseName = (target: api.DatabaseTarget, dump: api.DatabaseDump) =>
  target.default_db && target.default_db !== "postgres"
    ? target.default_db
    : dump.database;
const validName = (name: string) =>
  !!name &&
  new TextEncoder().encode(name).length <= 63 &&
  !["template0", "template1"].includes(name) &&
  !name.includes("\0");

export default function MigrationDatabases({
  selection,
  service,
  prepareFiles,
  projectName,
  source,
  destination,
  ready,
  busy,
  setBusy,
  openSettings,
}: {
  selection: api.DatabaseSelection;
  service: string;
  prepareFiles: () => Promise<api.MigrationReceipt>;
  projectName: string;
  source: string;
  destination: string;
  ready: boolean;
  busy: boolean;
  setBusy: (text: string) => void;
  openSettings: () => void;
}) {
  const [group, setGroup] = useState<api.DatabaseGroup>("project");
  const [manual, setManual] = useState(false);
  const [sources, setSources] = useState<api.DatabaseEndpoint[]>([]);
  const [endpoint, setEndpoint] = useState("");
  const [catalog, setCatalog] = useState<api.DatabaseCatalog | null>(null);
  const [choice, setChoice] = useState<api.DatabaseChoice | null>(null);
  const [basis, setBasis] = useState("");
  const [note, setNote] = useState("");
  const [dumps, setDumps] = useState<api.DatabaseDump[] | null>(null);
  const [dump, setDump] = useState<api.DatabaseDump | null>(null);
  const [targets, setTargets] = useState<api.DatabaseTarget[] | null>(null);
  const [target, setTarget] = useState<api.DatabaseTarget | null>(null);
  const [setup, setSetup] = useState<
    (api.DatabaseSetupPlan & { digest: string }) | null
  >(null);
  const [setupToken, setSetupToken] = useState("");
  const [name, setName] = useState("");
  const [verified, setVerified] = useState<api.DatabaseRestore | null>(null);
  const [sync, setSync] = useState<api.DatabaseSync | null>(null);
  const [error, setError] = useState("");
  const [reviewError, setReviewError] = useState("");
  const [emptyApproved, setEmptyApproved] = useState(false);
  const working = useRef(false);
  const mounted = useRef(true);
  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
    };
  }, []);
  const blocked = busy || !ready;
  const eligible = targets?.filter((t) => !t.problem);
  async function run(
    label: string,
    action: () => Promise<void>,
    onFailure: (message: string) => void = setError,
  ) {
    if (blocked || working.current) return;
    working.current = true;
    setError("");
    setReviewError("");
    setBusy(label);
    try {
      await action();
    } catch (e) {
      if (mounted.current) onFailure(String(e));
    } finally {
      working.current = false;
      setBusy("");
    }
  }
  function clearCopy() {
    setReviewError("");
    setDump(null);
    setTargets(null);
    setTarget(null);
    setSetup(null);
    setSetupToken("");
    setName("");
    setVerified(null);
    setSync(null);
    setEmptyApproved(false);
  }
  function startOver() {
    clearCopy();
    setDumps(null);
    setChoice(null);
    setCatalog(null);
    setSources([]);
    setEndpoint("");
    setNote("");
    setError("");
    setManual(false);
  }
  async function openCatalog(id: string) {
    setEndpoint(id);
    setChoice(null);
    setCatalog(null);
    if (!id) return;
    const fresh = await api.inspectDatabases(selection, "catalog", id);
    if (mounted.current) setCatalog(fresh);
  }
  async function browse(next: api.DatabaseGroup) {
    setGroup(next);
    setManual(true);
    setChoice(null);
    setEndpoint("");
    setCatalog(null);
    setSources([]);
    const items = (await api.inspectDatabases(selection, "sources")).filter(
      (s) => (next === "shared" ? s.kind === "host" : s.kind === "docker"),
    );
    if (!mounted.current) return;
    setSources(items);
    if (items.length === 1) await openCatalog(items[0].id);
  }
  function find() {
    void run("Finding the source database…", async () => {
      startOver();
      const result = await api.detectDatabase(selection, service, group);
      if (!mounted.current) return;
      if (result.choice) {
        setChoice(result.choice);
        setBasis(result.basis);
      } else {
        setNote(
          result.basis === "jev_key_missing"
            ? "Choose the database below, or add your TypeSafe API key in Jev settings and try Find my database again."
            : result.basis === "settings_unmatched"
              ? "The app’s connection settings did not identify an available source. Check its database location below."
              : "Choose the database your app uses. Dockyard could not identify a unique match.",
        );
        await browse(group);
      }
    });
  }
  function manualSource(next = group) {
    void run("Loading source databases…", async () => {
      startOver();
      await browse(next);
    });
  }
  async function importDump(
    snapshot: api.DatabaseDump,
    to: api.DatabaseTarget,
    db: string,
  ) {
    if (!mounted.current || !validName(db)) return;
    setBusy("Importing the snapshot and verifying the destination data…");
    const result = await api.restoreDatabase(selection, snapshot.id, to, db);
    if (mounted.current) setVerified(result);
  }
  async function findDestination(snapshot: api.DatabaseDump, auto: boolean) {
    setBusy("Finding the project’s PostgreSQL on " + destination + "…");
    setTargets(null);
    setSetup(null);
    setSetupToken("");
    setTarget(null);
    setName("");
    const list = await api.inspectDatabases(selection, "targets", snapshot.id);
    if (!mounted.current) return;
    setTargets(list);
    const usable = list.filter((t) => !t.problem);
    if (usable.length === 1) {
      const to = usable[0],
        db = databaseName(to, snapshot);
      setTarget(to);
      setName(db);
      if (auto && validName(db)) await importDump(snapshot, to, db);
    }
  }
  function reviewSetup() {
    if (!dump) return;
    void run(
      "Checking the project’s Compose and environment files…",
      async () => {
        const receipt = await prepareFiles();
        if (!mounted.current) return;
        setBusy("Checking PostgreSQL setup on " + destination + "…");
        const plan = await api.reviewDatabaseSetup(
          selection,
          dump.id,
          service,
          receipt.digest,
        );
        if (!mounted.current) return;
        setSetup({ ...plan, digest: receipt.digest });
        setSetupToken(plan.options.length === 1 ? plan.options[0].token : "");
      },
      setReviewError,
    );
  }
  function startDatabase() {
    if (!dump || !setup || !setupToken) return;
    void run(
      "Starting the project’s PostgreSQL on " + destination + "…",
      async () => {
        const to = await api.startDestinationDatabase(
          selection,
          dump.id,
          service,
          setup.digest,
          setupToken,
        );
        if (!mounted.current) return;
        setTargets([to]);
        setTarget(to);
        setSetup(null);
        const db = databaseName(to, dump);
        setName(db);
        await importDump(dump, to, db);
      },
    );
  }
  function copy() {
    if (!choice) return;
    const selected = choice;
    void run("Taking a consistent source snapshot…", async () => {
      const snapshot = await api.stageDatabase(
        selection,
        selected.endpoint,
        selected.token,
        (p) => {
          if (!mounted.current) return;
          if (p.phase === "transfer")
            setBusy(
              "Copying snapshot · " + (p.bytes / 1048576).toFixed(1) + " MiB",
            );
          if (p.phase === "source_verify")
            setBusy("Checking source rows and large objects…");
          if (p.phase === "destination_verify")
            setBusy("Verifying the saved snapshot…");
        },
      );
      if (!mounted.current) return;
      setDump(snapshot);
      setManual(false);
      setDumps(null);
      setEmptyApproved(false);
      if (!emptySnapshot(snapshot)) await findDestination(snapshot, true);
    });
  }
  function resume() {
    if (!dump) return;
    void run("Preparing the destination…", async () => {
      if (emptySnapshot(dump)) setEmptyApproved(true);
      if (target && validName(name)) await importDump(dump, target, name);
      else await findDestination(dump, true);
    });
  }
  function saved() {
    void run("Loading this project’s saved snapshots…", async () => {
      startOver();
      const list = await api.inspectDatabases(selection, "dumps");
      if (mounted.current) setDumps(list);
    });
  }
  function catchUp() {
    if (!dump || !target || !validName(name)) return;
    void run("Checking for writes since the copy…", async () => {
      setSync(null);
      const result = await api.syncDatabase(
        selection,
        dump.id,
        target,
        name,
        (p) => {
          if (!mounted.current) return;
          if (p.phase === "transfer")
            setBusy(
              "Copying changed tables · " +
                (p.bytes / 1048576).toFixed(1) +
                " MiB",
            );
          if (p.phase === "verify")
            setBusy("Verifying the updated destination data…");
          if (p.phase === "recheck")
            setBusy("Checking for newer source writes…");
        },
      );
      if (mounted.current) setSync(result);
    });
  }
  const selectTarget = (t: api.DatabaseTarget) => {
    if (dump) {
      setTarget(t);
      setName(databaseName(t, dump));
      setSync(null);
    }
  };
  const done = !!(verified || sync);
  const empty = dump && emptySnapshot(dump) && !emptyApproved;
  const setupChoice = setup?.options.find((o) => o.token === setupToken);
  return (
    <section className="migration-db" aria-label="Project database">
      <h3>Copy {projectName}’s database</h3>
      <p>
        Copy from {source} into this project’s PostgreSQL on {destination}. Your
        app keeps serving traffic on {source}.
      </p>

      {!dump && !dumps && (
        <>
          {choice ? (
            <div className="migration-db-choice" role="status">
              <strong>{choice.database}</strong>
              <span>
                {choice.instance} · {source}
              </span>
              <small>
                {basis === "settings"
                  ? "Matched the app’s connection settings."
                  : basis === "jev"
                    ? "Suggested by Jev. Review this source before copying."
                    : "Selected manually."}
              </small>
            </div>
          ) : (
            !manual && (
              <p>
                Dockyard checks the app’s connection settings first. If needed,
                Jev compares project, instance and database names.
              </p>
            )
          )}

          {manual && (
            <div className="migration-db-stage">
              <div
                role="group"
                aria-label="Where the source database runs"
                className="migration-db-steps"
              >
                {(["project", "shared"] as const).map((g) => (
                  <button
                    type="button"
                    key={g}
                    disabled={blocked}
                    aria-pressed={group === g}
                    onClick={() => manualSource(g)}
                  >
                    {g === "project"
                      ? "Project’s Compose database"
                      : "Shared VPS PostgreSQL"}
                  </button>
                ))}
              </div>
              {note && <p role="status">{note}</p>}
              {!busy && !sources.length && (
                <p>
                  {group === "project"
                    ? "No PostgreSQL container was found in this project. Choose Shared VPS PostgreSQL if the app uses the server’s database."
                    : "No shared PostgreSQL instance was found on this VPS."}
                </p>
              )}
              {sources.length > 1 && (
                <MigrationSearchSelect
                  label="Source instance"
                  value={endpoint}
                  disabled={blocked}
                  placeholder="Choose an instance"
                  searchPlaceholder="Search instances…"
                  options={sources.map((s) => ({ value: s.id, label: s.name }))}
                  onChange={(id) =>
                    void run("Reading the database list…", () =>
                      openCatalog(id),
                    )
                  }
                />
              )}
              {catalog?.recovery ? (
                <p role="status">
                  This is a read-only replica. Choose the source primary.
                </p>
              ) : (
                catalog && (
                  <MigrationSearchSelect
                    label={
                      sources.length === 1
                        ? "Database on " + sources[0].name
                        : "Source database"
                    }
                    placeholder={
                      catalog.databases.length
                        ? "Choose a database"
                        : "No databases found"
                    }
                    searchPlaceholder="Search databases…"
                    value={choice?.token ?? ""}
                    disabled={blocked || !catalog.databases.length}
                    options={catalog.databases.map((d) => ({
                      value: d.token,
                      label: d.name,
                    }))}
                    onChange={(token) => {
                      const db = catalog.databases.find(
                        (d) => d.token === token,
                      );
                      const ep = sources.find((s) => s.id === endpoint);
                      if (db && ep) {
                        setChoice({
                          endpoint,
                          instance: ep.name,
                          database: db.name,
                          token,
                        });
                        setBasis("manual");
                        setNote("");
                      }
                    }}
                  />
                )
              )}
            </div>
          )}
          <div className="controls">
            {choice ? (
              <Button
                className="button primary"
                disabled={blocked}
                onClick={copy}
              >
                Copy database to {destination}
              </Button>
            ) : (
              <Button
                className="button primary"
                disabled={blocked}
                onClick={find}
              >
                Find my database
              </Button>
            )}
            {!manual && (
              <Button
                className="button small"
                disabled={blocked}
                onClick={() => manualSource()}
              >
                {choice ? "Change source" : "Choose manually"}
              </Button>
            )}
            {!choice && (
              <Button
                type="button"
                className="text-button"
                aria-haspopup="dialog"
                onClick={openSettings}
              >
                Jev settings
              </Button>
            )}
          </div>
          {choice?.database === "postgres" && (
            <p>
              Many installations leave the default <code>postgres</code>{" "}
              database empty. Confirm that your app uses this database.
            </p>
          )}
          <details>
            <summary>Saved snapshots</summary>
            <div className="migration-db-stage">
              <Button
                className="button small"
                disabled={blocked}
                onClick={saved}
              >
                Use a saved snapshot
              </Button>
            </div>
          </details>
        </>
      )}

      {dumps && !dump && (
        <>
          <MigrationSearchSelect
            label="Saved snapshot"
            placeholder={
              dumps.length
                ? "Choose a snapshot"
                : "No snapshots for this project"
            }
            searchPlaceholder="Search snapshots…"
            value=""
            disabled={blocked || !dumps.length}
            options={dumps.map((d) => ({
              value: d.id,
              label: d.database,
              detail: d.origin + " · " + new Date(d.captured).toLocaleString(),
            }))}
            onChange={(id) => {
              const entry = dumps.find((d) => d.id === id);
              if (entry) {
                void run("Opening the saved snapshot…", async () => {
                  clearCopy();
                  setDump(entry);
                  if (!emptySnapshot(entry))
                    await findDestination(entry, false);
                });
              }
            }}
          />
          <Button
            className="button small"
            disabled={blocked}
            onClick={startOver}
          >
            Back to source database
          </Button>
        </>
      )}

      {dump && !done && (
        <>
          <div
            role="status"
            className={empty ? "migration-attention" : "migration-db-choice"}
          >
            <strong>
              {empty
                ? dump.tables === 0
                  ? "No application tables in this snapshot"
                  : "The tables in this snapshot contain no rows"
                : "Snapshot saved on " + destination}
            </strong>
            <p>
              {dump.database} on {dump.origin} · {dump.rows.toLocaleString()}{" "}
              rows · {dump.tables.toLocaleString()} tables and materialized
              views · {dump.large_objects.toLocaleString()} large objects
            </p>
            {empty && (
              <p>
                If you expected data, choose the database your app connects to.
                The import is paused.
              </p>
            )}
          </div>
          {targets && !eligible?.length && (
            <div
              className={
                reviewError ? "migration-notice" : "migration-attention"
              }
              role={reviewError ? "alert" : "status"}
            >
              <strong>
                {reviewError
                  ? "PostgreSQL setup review paused"
                  : targets.length
                    ? "PostgreSQL needs attention on " + destination
                    : "Set up PostgreSQL on " + destination}
              </strong>
              <p>
                {reviewError ||
                  (targets.length
                    ? targets
                        .map(
                          (t) =>
                            t.service +
                            " — " +
                            (problems[t.problem] ?? t.problem),
                        )
                        .join(". ")
                    : "Your snapshot is ready to import. Dockyard couldn’t find a running PostgreSQL service for this project on the destination.")}
              </p>
              {!targets.length && !setup && (
                <Button
                  className="button primary"
                  disabled={blocked}
                  onClick={reviewSetup}
                >
                  {reviewError
                    ? "Retry setup review"
                    : "Review destination setup"}
                </Button>
              )}
              {setup && (
                <div className="migration-db-stage">
                  {setup.options.length > 1 && (
                    <MigrationSearchSelect
                      label="PostgreSQL service to start"
                      placeholder="Choose a database service"
                      searchPlaceholder="Search services…"
                      value={setupToken}
                      disabled={blocked}
                      onChange={setSetupToken}
                      options={setup.options.map((o) => ({
                        value: o.token,
                        label: o.service,
                        detail: o.image,
                      }))}
                    />
                  )}
                  {setupChoice && (
                    <>
                      <p>
                        Start <strong>{setupChoice.service}</strong> from{" "}
                        <code>{setupChoice.image}</code> in{" "}
                        <code>{setup.folder}</code>.
                      </p>
                      <p>
                        Store its database in <code>{setupChoice.volume}</code>{" "}
                        at <code>{setupChoice.mount}</code>. Your app keeps
                        serving traffic on {source}.
                      </p>
                    </>
                  )}
                  <Button
                    className="button primary"
                    disabled={blocked || !setupChoice}
                    onClick={startDatabase}
                  >
                    Set up destination database
                  </Button>
                </div>
              )}
            </div>
          )}
          {eligible && eligible.length > 1 && (
            <MigrationSearchSelect
              label="Destination PostgreSQL service"
              value={target?.id ?? ""}
              disabled={blocked}
              placeholder="Choose a service"
              searchPlaceholder="Search this project’s PostgreSQL services…"
              options={eligible.map((t) => ({
                value: t.id,
                label: t.service,
                detail: t.name,
              }))}
              onChange={(id) => {
                const t = eligible.find((ep) => ep.id === id);
                if (t) selectTarget(t);
              }}
            />
          )}
          {target && (
            <label className="migration-field">
              Database name on {destination}
              <input
                value={name}
                disabled={blocked}
                onChange={(e) => setName(e.currentTarget.value)}
              />
            </label>
          )}
          <div className="controls">
            {empty && (
              <Button
                className="button primary"
                disabled={blocked}
                onClick={() => manualSource()}
              >
                Choose another source
              </Button>
            )}
            <Button
              className={
                empty || (targets && !eligible?.length)
                  ? "button small"
                  : "button primary"
              }
              disabled={
                blocked ||
                (!!eligible && eligible.length > 1 && !target) ||
                (!!target && !validName(name))
              }
              onClick={resume}
            >
              {empty
                ? "Use this empty snapshot"
                : targets && !eligible?.length
                  ? "Check destination again"
                  : "Finish copy to " + destination}
            </Button>
            {!empty && (
              <Button
                className="button small"
                disabled={blocked}
                onClick={startOver}
              >
                Choose another source
              </Button>
            )}
          </div>
          <details>
            <summary>Restore options</summary>
            <div className="migration-db-stage">
              <p>
                The restore requires a new or empty destination database.
                Additional PostgreSQL logins and permissions are configured
                separately.
              </p>
              <Button
                className="button small"
                disabled={blocked}
                onClick={() =>
                  void run("Checking destination databases…", () =>
                    findDestination(dump, false),
                  )
                }
              >
                Review destination before import
              </Button>
              {target && !empty && (
                <Button
                  className="button small"
                  disabled={blocked || !validName(name)}
                  onClick={catchUp}
                >
                  Sync an already verified restore
                </Button>
              )}
            </div>
          </details>
        </>
      )}

      {done && dump && target && (
        <>
          <div className="migration-success" role="status">
            <strong>
              {sync?.caught_up
                ? "Database caught up at the last check"
                : "Database copied and verified"}
            </strong>
            <p>
              {verified?.database || name} on {destination} ·{" "}
              {(sync?.applied.rows ?? verified?.rows ?? 0).toLocaleString()}{" "}
              verified rows
            </p>
            <p>
              {sync && !sync.caught_up
                ? "New writes reached the source during the last sync. Run sync again to include them."
                : "The source is still live. Sync again to include writes made after this copy."}
            </p>
          </div>
          <Button
            className="button primary"
            disabled={blocked}
            onClick={catchUp}
          >
            Sync newer writes
          </Button>
          <p>Keep the app on {destination} stopped while syncing. For the final sync, pause writes on {source}, including background jobs.</p>
          <details>
            <summary>Verification details</summary>
            <p>
              Source snapshot taken {new Date(dump.captured).toLocaleString()} ·{" "}
              {dump.database} on {dump.origin}
            </p>
            <p>
              SHA-256 <code>{dump.sha256}</code>
            </p>
            {sync && (
              <p>
                Last source check{" "}
                {new Date(sync.checked.captured).toLocaleString()}
              </p>
            )}
          </details>
          <Button
            className="button small"
            disabled={blocked}
            onClick={startOver}
          >
            Choose another database
          </Button>
        </>
      )}
      {error && (
        <div role="alert" className="migration-notice">
          <strong>
            {dump ? "Copy paused" : "Source database check stopped"}
          </strong>
          <p>{error}</p>
          {!dump && (
            <Button
              className="button small"
              disabled={blocked}
              onClick={() => manualSource()}
            >
              Choose source manually
            </Button>
          )}
        </div>
      )}
    </section>
  );
}
