import { useEffect, useState } from "react";
import Button from "./Button";
import MigrationSearchSelect from "./MigrationSearchSelect";
import * as api from "./api";

type Props = {
  selection: api.DatabaseSelection;
  services: string[];
  destination: string;
  active: boolean;
  busy: boolean;
  prepareFiles: () => Promise<api.MigrationReceipt>;
  setBusy: (value: string) => void;
};

export default function MigrationMongo({
  selection,
  services,
  destination,
  active,
  busy,
  prepareFiles,
  setBusy,
}: Props) {
  const [picked, setPicked] = useState("");
  const mongo = services.includes(picked) ? picked : services[0];
  const [names, setNames] = useState<string[] | null>(null);
  const [database, setDatabase] = useState("");
  const [target, setTarget] = useState("");
  const [error, setError] = useState("");
  const [result, setResult] = useState<api.MongoResult | null>(null);
  const [attempt, retry] = useState(0);
  const { serverAccount, destinationId, project } = selection;
  useEffect(() => {
    if (!active || !mongo) return;
    let current = true;
    setNames(null);
    setError("");
    void api
      .mongoCatalog({ serverAccount, destinationId, project }, mongo)
      .then(
        ({ databases }) => {
          if (!current) return;
          setNames(databases);
          setDatabase((old) =>
            databases.includes(old)
              ? old
              : databases.length === 1
                ? databases[0]
                : "",
          );
        },
        (cause) => {
          if (current) {
            setError(String(cause));
            setNames([]);
          }
        },
      );
    return () => {
      current = false;
    };
  }, [active, mongo, attempt, serverAccount, destinationId, project]);
  async function copy() {
    if (!database || !mongo || busy) return;
    setError("");
    setResult(null);
    setBusy("Checking project files…");
    try {
      const files = await prepareFiles();
      setBusy("Checking destination MongoDB…");
      setResult(
        await api.copyMongo(
          selection,
          mongo,
          database,
          target.trim() || database,
          files,
          (p) => {
            const phase =
              p.phase === "dump"
                ? "Reading MongoDB documents and indexes…"
                : p.phase === "restore"
                  ? "Restoring and verifying MongoDB…"
                  : `Transferring MongoDB · ${(p.bytes / 1048576).toFixed(1)} MiB`;
            setBusy(phase);
          },
        ),
      );
    } catch (cause) {
      setError(String(cause));
    } finally {
      setBusy("");
    }
  }
  if (result)
    return (
      <div className="migration-success" role="status">
        <strong>MongoDB copied and verified</strong>
        <p>
          {result.database} on {destination} ·{" "}
          {result.collections.toLocaleString()} collections and views ·{" "}
          {result.documents.toLocaleString()} documents ·{" "}
          {result.indexes.toLocaleString()} indexes
        </p>
        <Button
          className="button small"
          onClick={() => {
            setResult(null);
            setTarget("");
            retry((n) => n + 1);
          }}
        >
          Choose another database
        </Button>
      </div>
    );
  return (
    <>
      <h3>Copy MongoDB to {destination}</h3>
      {services.length > 1 && (
        <MigrationSearchSelect
          label="MongoDB service"
          value={mongo}
          disabled={busy}
          placeholder="Choose a MongoDB service"
          searchPlaceholder="Search services…"
          options={services.map((s) => ({ value: s, label: s }))}
          onChange={(s) => {
            setPicked(s);
            setDatabase("");
            setTarget("");
          }}
        />
      )}
      {names === null && <p role="status">Finding databases in {mongo}…</p>}
      {names && names.length > 0 && (
        <>
          <MigrationSearchSelect
            label={`Source database · ${mongo}`}
            value={database}
            disabled={busy}
            placeholder="Choose a database"
            searchPlaceholder="Search databases…"
            options={names.map((n) => ({ value: n, label: n }))}
            onChange={(n) => {
              setDatabase(n);
              setTarget("");
              setError("");
            }}
          />
          <p>
            For the final copy, pause writes on the source and keep destination
            workers stopped until verification finishes.
          </p>
          <Button
            className="button primary"
            disabled={busy || !database}
            onClick={() => void copy()}
          >
            Copy MongoDB
          </Button>
          <details>
            <summary>Copy options</summary>
            <label className="migration-field">
              Destination database
              <input
                value={target}
                placeholder={database}
                disabled={busy}
                onChange={(e) => setTarget(e.target.value)}
              />
            </label>
          </details>
        </>
      )}
      {names?.length === 0 && !error && (
        <p>No application databases found in {mongo}.</p>
      )}
      {error && (
        <div className="migration-notice" role="alert">
          {error}
        </div>
      )}
      {names?.length === 0 && (
        <Button
          className="button small"
          disabled={busy}
          onClick={() => retry((n) => n + 1)}
        >
          Check databases again
        </Button>
      )}
    </>
  );
}
