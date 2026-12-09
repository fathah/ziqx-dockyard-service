import { useEffect, useRef, useState, type ReactNode } from "react";
import {
  ChevronLeft,
  ChevronRight,
  Columns3,
  CloudUpload,
  Database,
  LockKeyhole,
  X,
  RefreshCw,
  Search,
} from "lucide-react";
import CopyButton from "./CopyButton";
import toast from "react-hot-toast";
import "./MigrationWorkspace.css";
import "./DatabaseBrowser.css";
import Button from "./Button";
import MigrationSearchSelect from "./MigrationSearchSelect";
import * as api from "./api";

// Each selection owns its request. Unmounting on a server, database, or table
// change also discards its loaded rows and any in-flight response.
function Load<T>({
  load,
  children,
  pending,
}: {
  load: () => Promise<T>;
  children: (data: T) => ReactNode;
  pending: string;
}) {
  const [state, setState] = useState<{ value: T } | { error: string } | null>(
    null,
  );
  const [attempt, setAttempt] = useState(0);
  useEffect(() => {
    let current = true;
    setState(null);
    load()
      .then((value) => {
        if (current) setState({ value });
      })
      .catch((error) => {
        if (current) setState({ error: String(error) });
      });
    return () => {
      current = false;
    };
    // The parent keys this component by the entire selection.
  }, [attempt]);
  if (!state)
    return (
      <p className="muted" role="status">
        {pending}
      </p>
    );
  if ("error" in state)
    return (
      <div role="alert" className="alert error">
        {state.error}{" "}
        <Button
          className="button small"
          onClick={() => setAttempt(attempt + 1)}
        >
          Retry
        </Button>
      </div>
    );
  return <>{children(state.value)}</>;
}
type Connection = {
  project: string;
  account: string;
  endpoint: string;
  token: string;
};
const label = (t: api.BrowserTable) => `${t.schema}.${t.name}`;
const cellText = (v: string | null) =>
  v === null ? "NULL" : v === "" ? "Empty string" : v;

type BrowserProps = {
  account: string;
  project: string;
  server: string;
  name: string;
  openBackupSettings: () => void;
};
export default function DatabaseBrowser({
  account,
  project,
  server,
  name,
  openBackupSettings,
}: BrowserProps) {
  const [generation, setGeneration] = useState(0);
  const [install, setInstall] = useState(false);
  return (
    <section
      className="database-browser"
      aria-label={`Database browser for ${name}`}
    >
      <div className="database-access">
        <span>
          <LockKeyhole size={12} /> Read-only
        </span>
        <button
          className="db-control db-icon"
          title="Refresh instances"
          aria-label="Refresh instances"
          onClick={() => {
            setInstall(false);
            setGeneration((n) => n + 1);
          }}
        >
          <RefreshCw size={14} />
        </button>
      </div>
      <Load
        key={JSON.stringify([account, project, generation])}
        load={() => api.browserHelper(account, install)}
        pending={
          install
            ? "Installing the database helper…"
            : "Checking database access…"
        }
      >
        {(helper) =>
          helper.state === "setup_required" ? (
            <div className="db-message">
              <p>
                Set up the migrator on {server} to browse this project’s
                databases.
              </p>
              <Button
                className="button small"
                onClick={() => {
                  setInstall(true);
                  setGeneration((n) => n + 1);
                }}
              >
                Set up migrator
              </Button>
            </div>
          ) : (
            <Load
              load={() => api.browseDatabase(account, project, "instances")}
              pending="Finding PostgreSQL instances…"
            >
              {(instances) => (
                <Instances
                  account={account}
                  project={project}
                  instances={instances}
                  openSettings={openBackupSettings}
                />
              )}
            </Load>
          )
        }
      </Load>
    </section>
  );
}

type BrowserSelection = Pick<Connection, "account" | "project"> & {
  openSettings: () => void;
};
function Instances({
  account,
  project,
  instances,
  openSettings,
}: BrowserSelection & { instances: api.DatabaseEndpoint[] }) {
  const [endpoint, setEndpoint] = useState(
    instances.length === 1 ? instances[0].id : "",
  );
  if (!instances.length)
    return (
      <p className="db-message">
        No running PostgreSQL instance is linked to this project.
      </p>
    );
  const instance = instances.find((i) => i.id === endpoint);
  return (
    <>
      {instances.length === 1 ? (
        <span className="db-instance" title={instances[0].name}>
          <Database size={13} />
          {instances[0].name}
        </span>
      ) : (
        <MigrationSearchSelect
          label="PostgreSQL instance"
          value={endpoint}
          onChange={setEndpoint}
          disabled={false}
          placeholder="Select instance"
          searchPlaceholder="Search instances…"
          options={instances.map((i) => ({ value: i.id, label: i.name }))}
        />
      )}
      {instance && (
        <Load
          key={endpoint}
          load={() => api.browseDatabase(account, project, "catalog", endpoint)}
          pending="Loading databases…"
        >
          {(catalog) => (
            <Databases
              account={account}
              project={project}
              instance={instance}
              catalog={catalog}
              openSettings={openSettings}
            />
          )}
        </Load>
      )}
    </>
  );
}

function Databases({
  account,
  project,
  instance,
  catalog,
  openSettings,
}: BrowserSelection & {
  instance: api.DatabaseEndpoint;
  catalog: api.DatabaseCatalog;
}) {
  const databases = catalog.databases;
  const [token, setToken] = useState(
    databases.length === 1
      ? databases[0].token
      : (databases.find((d) => d.name === instance.default_db)?.token ?? ""),
  );
  const connection = { account, project, endpoint: instance.id, token };
  const selected = databases.find((db) => db.token === token);
  return (
    <>
      <MigrationSearchSelect
        label="Database"
        value={token}
        onChange={setToken}
        disabled={!databases.length}
        placeholder="Select database"
        searchPlaceholder="Search databases…"
        options={databases.map((d) => ({ value: d.token, label: d.name }))}
      />
      {selected && (
        <Backup
          key={`backup-${token}`}
          connection={connection}
          name={selected.name}
          openSettings={openSettings}
        />
      )}
      {!databases.length ? (
        <p className="db-message">
          No databases are available on this instance.
        </p>
      ) : (
        token && (
          <Load
            key={token}
            load={() =>
              api.browseDatabase(account, project, "tables", instance.id, token)
            }
            pending="Loading schemas and tables…"
          >
            {(tables) => <Tables tables={tables} connection={connection} />}
          </Load>
        )
      )}
    </>
  );
}

function Backup({
  connection: c,
  name,
  openSettings,
}: {
  connection: Connection;
  name: string;
  openSettings: () => void;
}) {
  const [busy, setBusy] = useState(false);
  const [bytes, setBytes] = useState(0);
  const [receipt, setReceipt] = useState("");
  const [error, setError] = useState("");
  async function backup() {
    if (busy) return;
    setBusy(true);
    setError("");
    setReceipt("");
    setBytes(0);
    try {
      const dest = await api.r2Settings("status");
      if (!dest) {
        openSettings();
        return;
      }
      const path = await api.backupDatabase(
        c.account,
        c.project,
        c.endpoint,
        c.token,
        dest,
        setBytes,
      );
      setReceipt(path);
      toast.success(`Backed up ${name} to ${dest.bucket}.`);
    } catch (e) {
      setError(String(e));
      toast.error(`Backup failed for ${name}.`);
    } finally {
      setBusy(false);
    }
  }
  return (
    <>
      <button
        className="db-control db-backup"
        title={`Back up ${name} to Cloudflare R2`}
        disabled={busy}
        onClick={() => void backup()}
      >
        <CloudUpload size={14} />
        {busy
          ? bytes
            ? `Uploaded ${(bytes / 1048576).toFixed(1)} MiB`
            : "Preparing backup…"
          : "Back up"}
      </button>
      {receipt && (
        <div className="db-feedback" role="status">
          <span>
            Backup saved · <code>{receipt}</code>
          </span>
          <CopyButton label="Copy path" text={receipt} />
        </div>
      )}
      {error && (
        <div className="db-feedback alert error" role="alert">
          <span>{error}</span>
          <button className="db-control" onClick={openSettings}>
            R2 settings
          </button>
        </div>
      )}
    </>
  );
}

function Tables({
  connection,
  tables,
}: {
  connection: Connection;
  tables: api.BrowserTable[];
}) {
  const [query, setQuery] = useState("");
  const [selected, setSelected] = useState(
    tables.find((t) => t.schema === "public" && !t.name.startsWith("_"))?.oid ??
      tables[0]?.oid,
  );
  const input = useRef<HTMLInputElement>(null);
  useEffect(() => {
    const focus = (e: KeyboardEvent) => {
      if (
        e.key === "/" &&
        !e.metaKey &&
        !e.ctrlKey &&
        !e.altKey &&
        !document.querySelector("dialog[open]") &&
        !(
          e.target instanceof Element &&
          e.target.closest("input,textarea,select,[contenteditable=true]")
        )
      ) {
        e.preventDefault();
        input.current?.focus();
      }
    };
    window.addEventListener("keydown", focus);
    return () => window.removeEventListener("keydown", focus);
  }, []);
  const groups = new Map<string, api.BrowserTable[]>();
  for (const t of tables) {
    if (!label(t).toLowerCase().includes(query.trim().toLowerCase())) continue;
    if (!groups.has(t.schema)) groups.set(t.schema, []);
    groups.get(t.schema)!.push(t);
  }
  const table = tables.find((t) => t.oid === selected);
  return (
    <>
      <span className="db-count">
        {tables.length} {tables.length === 1 ? "table" : "tables"}
      </span>
      {table ? (
        <div className="db-layout">
          <aside className="db-catalog" aria-label="Tables">
            <div className="db-find">
              <Search size={13} />
              <input
                ref={input}
                aria-label="Find table"
                placeholder="Find table"
                value={query}
                onChange={(e) => setQuery(e.target.value)}
              />
              <kbd>/</kbd>
            </div>
            <div className="db-names">
              {Array.from(groups, ([schema, items]) => (
                <section key={schema}>
                  <h3>{schema}</h3>
                  {items.map((t) => (
                    <button
                      key={t.oid}
                      title={label(t)}
                      aria-pressed={selected === t.oid}
                      onClick={() => setSelected(t.oid)}
                    >
                      {t.name}
                    </button>
                  ))}
                </section>
              ))}
              {!groups.size && <p>No matching tables.</p>}
            </div>
          </aside>
          <TableView key={table.oid} connection={connection} table={table} />
        </div>
      ) : (
        <p className="db-message">
          This database has no user tables or populated materialized views.
        </p>
      )}
    </>
  );
}

type Mode = "Data" | "Structure" | "SQL";
function TableView({
  connection: c,
  table,
}: {
  connection: Connection;
  table: api.BrowserTable;
}) {
  const [mode, setMode] = useState<Mode>("Data");
  const [offset, setOffset] = useState(0);
  const [column, setColumn] = useState(0);
  const [revision, setRevision] = useState(0);
  const [query, setQuery] = useState("");
  const [hidden, setHidden] = useState<string[]>([]);
  const ident = (v: string) => '"' + v.replaceAll('"', '""') + '"';
  const sql = `SELECT *\nFROM ${ident(table.schema)}.${ident(table.name)}\nLIMIT 50;`;
  const heading = (
    <div className="db-view-title">
      <h3 title={label(table)}>{table.name}</h3>
      <div className="db-modes" role="group" aria-label="Table view">
        {(["Data", "Structure", "SQL"] as const).map((m) => (
          <button key={m} aria-pressed={mode === m} onClick={() => setMode(m)}>
            {m}
          </button>
        ))}
      </div>
    </div>
  );
  return (
    <section className="db-surface" aria-label={label(table)}>
      {mode === "SQL" ? (
        <>
          <header>{heading}</header>
          <div className="db-sql">
            <label htmlFor="db-sql">Sample SELECT query</label>
            <textarea readOnly id="db-sql" value={sql} spellCheck={false} />
            <CopyButton label="Copy SQL" text={sql} />
          </div>
        </>
      ) : (
        <Load
          key={`${offset}.${column}.${revision}`}
          load={() =>
            api.browseDatabase(
              c.account,
              c.project,
              "rows",
              c.endpoint,
              c.token,
              table.oid,
              offset,
              column,
            )
          }
          pending="Loading table…"
        >
          {(page) => {
            const visible = page.columns
              .map((_, i) => i)
              .filter((i) => !hidden.includes(page.columns[i].name));
            const fields = visible.length
              ? visible
              : page.columns.map((_, i) => i);
            return (
              <>
                <header>
                  {heading}
                  <div className="db-tools">
                    {mode === "Data" && (
                      <>
                        <input
                          className="db-row-search"
                          type="search"
                          aria-label="Filter rows on this page"
                          placeholder="Filter this page…"
                          value={query}
                          onChange={(e) => setQuery(e.target.value)}
                        />
                        <details
                          className="db-columns"
                          onBlur={(e) => {
                            if (!e.currentTarget.contains(e.relatedTarget))
                              e.currentTarget.open = false;
                          }}
                          onKeyDown={(e) => {
                            if (e.key === "Escape") {
                              e.currentTarget.open = false;
                              e.currentTarget.querySelector("summary")?.focus();
                            }
                          }}
                        >
                          <summary className="db-control">
                            <Columns3 size={13} /> Columns
                          </summary>
                          <div>
                            {page.columns.map((col, i) => (
                              <label key={col.name}>
                                <input
                                  type="checkbox"
                                  checked={fields.includes(i)}
                                  disabled={
                                    fields.length === 1 && fields[0] === i
                                  }
                                  onChange={(e) =>
                                    setHidden(
                                      e.target.checked
                                        ? hidden.filter((h) => h !== col.name)
                                        : [...hidden, col.name],
                                    )
                                  }
                                />
                                {col.name}
                              </label>
                            ))}
                          </div>
                        </details>
                      </>
                    )}
                    <button
                      className="db-control db-icon"
                      title="Refresh table"
                      aria-label="Refresh table"
                      onClick={() => setRevision((n) => n + 1)}
                    >
                      <RefreshCw size={13} />
                    </button>
                  </div>
                </header>
                {mode === "Data" ? (
                  <>
                    <DataGrid
                      connection={c}
                      page={page}
                      fields={fields}
                      query={query}
                    />
                    <footer>
                      <span>Page {1 + offset / 50} · 50 rows per page</span>
                      <div>
                        {offset > 50 && (
                          <button
                            className="db-control"
                            onClick={() => setOffset(0)}
                          >
                            First
                          </button>
                        )}
                        <button
                          className="db-control"
                          disabled={!offset}
                          onClick={() => setOffset(offset - 50)}
                        >
                          Prev
                        </button>
                        <button
                          className="db-control"
                          disabled={!page.more}
                          onClick={() => setOffset(offset + 50)}
                        >
                          Next
                        </button>
                      </div>
                    </footer>
                  </>
                ) : (
                  <div className="db-overflow">
                    <table className="db-structure">
                      <thead>
                        <tr>
                          <th>Column</th>
                          <th>Type</th>
                          <th>Key</th>
                        </tr>
                      </thead>
                      <tbody>
                        {page.columns.map((col) => (
                          <tr key={col.name}>
                            <td>{col.name}</td>
                            <td>{col.type}</td>
                            <td>
                              {col.key && (
                                <span className="db-key" title="Primary key">
                                  PK
                                </span>
                              )}
                              {col.foreign && (
                                <span
                                  className="db-key foreign"
                                  title="Foreign key"
                                >
                                  FK
                                </span>
                              )}
                              {!col.key && !col.foreign && "—"}
                            </td>
                          </tr>
                        ))}
                      </tbody>
                    </table>
                  </div>
                )}
                {page.total_columns > 32 && (
                  <footer>
                    <span>
                      Columns {column + 1}–{column + page.columns.length} of{" "}
                      {page.total_columns}
                    </span>
                    <div>
                      <button
                        className="db-control"
                        disabled={!column}
                        onClick={() => setColumn(column - 32)}
                      >
                        Previous columns
                      </button>
                      <button
                        className="db-control"
                        disabled={column + 32 >= page.total_columns}
                        onClick={() => setColumn(column + 32)}
                      >
                        Next columns
                      </button>
                    </div>
                  </footer>
                )}
              </>
            );
          }}
        </Load>
      )}
    </section>
  );
}

function DataGrid({
  connection,
  page,
  fields,
  query,
}: {
  connection: Connection;
  page: api.BrowserPage;
  fields: number[];
  query: string;
}) {
  const [inspected, setInspected] = useState<number | null>(null);
  const opener = useRef<HTMLButtonElement | null>(null);
  const closeButton = useRef<HTMLButtonElement>(null);
  const filter = query.trim().toLowerCase();
  const matches = page.rows
    .map((_, i) => i)
    .filter(
      (i) =>
        !filter ||
        fields.some((j) =>
          cellText(page.rows[i].cells[j].value).toLowerCase().includes(filter),
        ),
    );
  const show = inspected !== null && matches.includes(inspected);
  useEffect(() => {
    if (show) closeButton.current?.focus();
  }, [show]);
  function close() {
    setInspected(null);
    opener.current?.focus();
  }
  return (
    <div
      className={"db-data" + (show ? " inspecting" : "")}
      onKeyDown={(e) => {
        if (e.key === "Escape" && show) close();
      }}
    >
      <div className="db-overflow" tabIndex={0} aria-label="Table data">
        <table className="db-records">
          <thead>
            <tr>
              {fields.map((i) => (
                <th key={i}>
                  {page.columns[i].name} <small>{page.columns[i].type}</small>
                </th>
              ))}
            </tr>
          </thead>
          <tbody>
            {matches.map((i) => (
              <tr
                key={page.rows[i].version}
                data-selected={show && inspected === i}
              >
                {fields.map((j) => {
                  const cell = page.rows[i].cells[j];
                  return (
                    <td key={j}>
                      <button
                        aria-label={`Inspect ${page.columns[j].name} in row ${page.offset + i + 1}`}
                        className={
                          cell.value === null || cell.value === ""
                            ? "empty"
                            : page.columns[j].key
                              ? "key"
                              : ""
                        }
                        onClick={(e) => {
                          opener.current = e.currentTarget;
                          setInspected(i);
                        }}
                      >
                        {cellText(cell.value)}
                        {cell.clipped ? "…" : ""}
                      </button>
                    </td>
                  );
                })}
              </tr>
            ))}
          </tbody>
        </table>
        {!matches.length && (
          <p className="db-empty-state">
            {page.rows.length
              ? "No matching rows on this page."
              : page.offset
                ? "There are no rows on this page."
                : "This table is empty."}
          </p>
        )}
      </div>
      {show && (
        <aside className="db-inspector" aria-label="Row details">
          <div className="db-inspector-head">
            <strong>Row {page.offset + inspected + 1}</strong>
            <CopyButton
              label={
                page.total_columns !== page.columns.length ||
                page.rows[inspected].cells.some((c) => c.clipped)
                  ? "Copy preview"
                  : "Copy JSON"
              }
              text={JSON.stringify(
                Object.fromEntries(
                  page.columns.map((c, j) => {
                    const cell = page.rows[inspected].cells[j];
                    return [
                      c.name,
                      cell.clipped ? cell.value + "…" : cell.value,
                    ];
                  }),
                ),
                null,
                2,
              )}
            />
            <button
              ref={closeButton}
              className="db-control db-icon"
              aria-label="Close row details"
              onClick={close}
            >
              <X size={13} />
            </button>
          </div>
          <dl key={inspected}>
            {page.columns.map((col, j) => (
              <div key={col.name}>
                <dt>{col.name}</dt>
                <dd>
                  <CellValue
                    page={page}
                    row={inspected}
                    index={j}
                    connection={connection}
                  />
                </dd>
              </div>
            ))}
          </dl>
        </aside>
      )}
    </div>
  );
}

function CellValue({
  page,
  row,
  index,
  connection: c,
}: {
  page: api.BrowserPage;
  row: number;
  index: number;
  connection: Connection;
}) {
  const [offset, setOffset] = useState<number | null>(null);
  const cell = page.rows[row].cells[index];
  const col = page.columns[index];
  if (offset === null)
    return (
      <>
        {cellText(cell.value)}
        {cell.clipped && (
          <>
            …{" "}
            <button className="db-link" onClick={() => setOffset(0)}>
              Read full value
            </button>
          </>
        )}
      </>
    );
  return (
    <Load
      key={offset}
      pending="Reading value…"
      load={() =>
        api.browseDatabase(
          c.account,
          c.project,
          "cell",
          c.endpoint,
          c.token,
          page.table.oid,
          offset,
          page.column_offset + index,
          page.rows[row].version,
        )
      }
    >
      {(v) =>
        v.column.name !== col.name || v.column.type !== col.type ? (
          <span role="alert">The column changed. Refresh the table.</span>
        ) : (
          <>
            {cellText(v.value)}
            {(offset > 0 || v.more) && (
              <div className="db-chunks">
                <button
                  className="db-control"
                  disabled={!offset}
                  aria-label="Previous text"
                  onClick={() => setOffset(offset - 4096)}
                >
                  <ChevronLeft size={12} />
                </button>
                <span>From {offset + 1}</span>
                <button
                  className="db-control"
                  aria-label="Next text"
                  disabled={!v.more}
                  onClick={() => setOffset(offset + 4096)}
                >
                  <ChevronRight size={12} />
                </button>
              </div>
            )}
          </>
        )
      }
    </Load>
  );
}
