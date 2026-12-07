import { useEffect, useState, type ReactNode } from "react";
import {
  ChevronLeft,
  ChevronRight,
  KeyRound,
  RefreshCw,
  Search,
  Table2,
} from "lucide-react";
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
type Connection = { project: string; account: string; endpoint: string; token: string };
const label = (t: api.BrowserTable) => `${t.schema}.${t.name}`;
const cellText = (v: string | null) =>
  v === null ? "NULL" : v === "" ? "Empty string" : v;

export default function DatabaseBrowser({
  account,
  project,
  server,
  name,
}: {
  account: string;
  project: string;
  server: string;
  name: string;
}) {
  const [generation, setGeneration] = useState(0);
  const [install, setInstall] = useState(false);
  return (
    <section className="panel db-browser" aria-label="Database browser">
      <div className="db-heading">
        <div>
          <h2>Databases</h2>
          <p className="muted">
            Browse PostgreSQL for {name} on {server}.
          </p>
        </div>
        <Button
          className="button small"
          onClick={() => {
            setInstall(false);
            setGeneration(generation + 1);
          }}
        >
          <RefreshCw size={14} /> Refresh instances
        </Button>
      </div>
      <Load
        key={JSON.stringify([account, project, generation])}
        load={() => api.browserHelper(account, install)}
        pending={
          install ? "Installing the GitHub release on the server…" : "Checking database access…"
        }
      >
        {(helper) =>
          helper.state === "setup_required" ? (
            <div className="controls">
              <p>
                Set up the migrator on {server} to read its local databases.
              </p>
              <Button
                className="button"
                onClick={() => {
                  setInstall(true);
                  setGeneration(generation + 1);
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
                <Instances project={project} account={account} instances={instances} />
              )}
            </Load>
          )
        }
      </Load>
    </section>
  );
}
function Instances({
  account,
  project,
  instances,
}: {
  account: string;
  project: string;
  instances: api.DatabaseEndpoint[];
}) {
  const [endpoint, setEndpoint] = useState(
    instances.length === 1 ? instances[0].id : "",
  );
  if (!instances.length)
    return <p>No running PostgreSQL instance is linked to this project.</p>;
  return (
    <>
      <MigrationSearchSelect label="PostgreSQL instance" value={endpoint} onChange={setEndpoint} disabled={false}
        placeholder="Select an instance" searchPlaceholder="Search project instances…"
        options={instances.map(ep=>({value:ep.id, label:ep.name}))} />
      {endpoint && (
        <Load
          key={endpoint}
          load={() => api.browseDatabase(account, project, "catalog", endpoint)}
          pending="Loading databases…"
        >
          {(catalog) => (
            <Databases
              project={project}
              account={account}
              endpoint={endpoint}
              catalog={catalog}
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
  endpoint,
  catalog,
}: {
  account: string;
  project: string;
  endpoint: string;
  catalog: api.DatabaseCatalog;
}) {
  const [token, setToken] = useState(
    catalog.databases.length === 1 ? catalog.databases[0].token : "",
  );
  return (
    <>
      <MigrationSearchSelect label="Database" value={token} onChange={setToken} disabled={false}
        placeholder="Select a database" searchPlaceholder="Search databases…"
        options={catalog.databases.map(db=>({value:db.token,label:db.name}))} />
      {token && (
        <Load
          key={token}
          load={() => api.browseDatabase(account, project, "tables", endpoint, token)}
          pending="Loading schemas and tables…"
        >
          {(tables) => (
            <Tables connection={{ account, project, endpoint, token }} tables={tables} />
          )}
        </Load>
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
  const [selected, setSelected] = useState<number | null>(
    tables.length === 1 ? tables[0].oid : null,
  );
  const table = tables.find((t) => t.oid === selected);
  const filtered = tables.filter((t) =>
    label(t).toLowerCase().includes(query.toLowerCase()),
  );
  if (!tables.length)
    return (
      <p>This database has no user tables or populated materialized views.</p>
    );
  return (
    <div className="db-workspace">
      <aside aria-label="Tables">
        <div className="db-search">
          <Search size={14} />
          <input
            aria-label="Filter tables"
            placeholder="Filter tables…"
            value={query}
            onChange={(e) => setQuery(e.target.value)}
          />
        </div>
        <div className="db-tables">
          {filtered.map((t) => (
            <button
              key={t.oid}
              className={selected === t.oid ? "selected" : ""}
              aria-pressed={selected === t.oid}
              onClick={() => setSelected(t.oid)}
            >
              <Table2 size={14} />
              <span>{label(t)}</span>
            </button>
          ))}
          {!filtered.length && <p className="muted">No matching tables.</p>}
        </div>
      </aside>
      <section className="db-table-view">
        {table ? (
          <Rows key={table.oid} connection={connection} table={table} />
        ) : (
          <p className="muted">Select a table to view its rows.</p>
        )}
      </section>
    </div>
  );
}
function Rows({
  connection: c,
  table: t,
}: {
  connection: Connection;
  table: api.BrowserTable;
}) {
  const [offset, setOffset] = useState(0);
  const [col, setCol] = useState(0);
  const [refresh, setRefresh] = useState(0);
  return (
    <>
      <div className="db-heading">
        <h3>{label(t)}</h3>
        <Button
          className="button small"
          onClick={() => setRefresh(refresh + 1)}
        >
          <RefreshCw size={14} /> Refresh rows
        </Button>
      </div>
      {offset > 0 && (
        <Button className="text-button" onClick={() => setOffset(0)}>
          First page
        </Button>
      )}
      <Load
        key={`${offset}.${col}.${refresh}`}
        load={() =>
          api.browseDatabase(
            c.account,
            c.project,
            "rows",
            c.endpoint,
            c.token,
            t.oid,
            offset,
            col,
          )
        }
        pending="Loading rows…"
      >
        {(page) => (
          <>
            <Grid connection={c} page={page} />
            <div className="db-pager">
              <Button
                className="button small"
                disabled={!offset}
                onClick={() => setOffset(offset - 50)}
              >
                <ChevronLeft size={14} /> Previous rows
              </Button>
              <span>
                {page.rows.length
                  ? `Rows ${offset + 1}–${offset + page.rows.length}`
                  : "0 rows"}
              </span>
              <Button
                className="button small"
                disabled={!page.more}
                onClick={() => setOffset(offset + 50)}
              >
                Next rows <ChevronRight size={14} />
              </Button>
            </div>
            {page.total_columns > 32 && (
              <div className="db-pager">
                <Button
                  className="button small"
                  disabled={!col}
                  onClick={() => setCol(col - 32)}
                >
                  Previous columns
                </Button>
                <span>
                  Columns {col + 1}–{col + page.columns.length} of{" "}
                  {page.total_columns}
                </span>
                <Button
                  className="button small"
                  disabled={col + 32 >= page.total_columns}
                  onClick={() => setCol(col + 32)}
                >
                  Next columns
                </Button>
              </div>
            )}
          </>
        )}
      </Load>
    </>
  );
}
function Grid({
  connection: c,
  page,
}: {
  connection: Connection;
  page: api.BrowserPage;
}) {
  const [detail, setDetail] = useState<{ row: number; column: number } | null>(
    null,
  );
  const [chunk, setChunk] = useState(0);
  const selected = detail && page.columns[detail.column];
  return (
    <>
      <div className="db-scroll" tabIndex={0} aria-label="Table data">
        <table>
          <thead>
            <tr>
              {page.columns.map((col) => (
                <th key={col.name} scope="col">
                  <span>
                    {col.key && <KeyRound size={12} aria-label="Primary key" />}
                    {col.name}
                  </span>
                  <small>{col.type}</small>
                </th>
              ))}
            </tr>
          </thead>
          <tbody>
            {page.rows.map((row, i) => (
              <tr key={row.version}>
                {row.cells.map((cell, j) => (
                  <td key={page.columns[j].name}>
                    <button
                      className={
                        cell.value === null || cell.value === ""
                          ? "db-empty"
                          : ""
                      }
                      onClick={() => {
                        setChunk(0);
                        setDetail({ row: i, column: j });
                      }}
                      aria-label={`Inspect ${page.columns[j].name} in row ${page.offset + i + 1}`}
                    >
                      {cellText(cell.value)}
                      {cell.clipped ? "…" : ""}
                    </button>
                  </td>
                ))}
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      {!page.rows.length && (
        <p className="muted">
          {page.offset
            ? "There are no rows on this page."
            : "This table is empty."}
        </p>
      )}
      {detail && selected && (
        <section className="db-detail" aria-label="Cell value">
          <div className="db-heading">
            <h4>
              {selected.name} · row {page.offset + detail.row + 1}
            </h4>
            <Button className="text-button" onClick={() => setDetail(null)}>
              Close value
            </Button>
          </div>
          <Load
            key={`${detail.row}.${detail.column}.${chunk}`}
            load={() =>
              api.browseDatabase(
                c.account,
            c.project,
                "cell",
                c.endpoint,
                c.token,
                page.table.oid,
                chunk,
                page.column_offset + detail.column,
                page.rows[detail.row].version,
              )
            }
            pending="Reading cell value…"
          >
            {(value) =>
              value.column.name !== selected.name ||
              value.column.type !== selected.type ? (
                <p role="alert">The column changed. Refresh the table.</p>
              ) : (
                <>
                  <pre>{cellText(value.value)}</pre>
                  {(value.more || chunk > 0) && (
                    <div className="db-pager">
                      <Button
                        className="button small"
                        disabled={!chunk}
                        onClick={() => setChunk(chunk - 4096)}
                      >
                        Previous text
                      </Button>
                      <span>From character {chunk + 1}</span>
                      <Button
                        className="button small"
                        disabled={!value.more}
                        onClick={() => setChunk(chunk + 4096)}
                      >
                        Next text
                      </Button>
                    </div>
                  )}
                </>
              )
            }
          </Load>
        </section>
      )}
    </>
  );
}
