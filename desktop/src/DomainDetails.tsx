import { useState } from "react";
import { invoke } from "@tauri-apps/api/core";
import {
  ArrowLeft,
  ChevronDown,
  Cloud,
  Fingerprint,
  Plus,
  RefreshCw,
  Search,
  TriangleAlert,
  X,
} from "lucide-react";
import toast from "react-hot-toast";
import Button from "./Button";
import Dialog from "./Dialog";
import { ErrorBox, RecordEditor } from "./DomainProviders";
import HostnameEditor, { type HostEdit } from "./HostnameEditor";
import {
  editableRecordTypes,
  emailKind,
  searchDNSRecords,
  shortName,
} from "./domainInventory";
import type { DNSRecord, DomainServer, DomainView } from "./domainInventory";
import type { DomainHTTPSCheck } from "./api";

function CheckHTTPS({ view, record }: { view: DomainView; record: DNSRecord }) {
  const [status, setStatus] = useState("");
  const [busy, setBusy] = useState(false);
  const [detail, setDetail] = useState("");
  if (!/^[a-z0-9.-]+$/i.test(record.name)) return <>—</>;
  return (
    <Button
      className={
        "button small dw-https " + (status === "Verified" ? "good" : "")
      }
      disabled={busy}
      aria-label={(status || "Check HTTPS") + " · " + record.name}
      title={detail || "Check the public certificate and HTTP response"}
      onClick={async () => {
        setBusy(true);
        try {
          const result = await invoke<DomainHTTPSCheck>(
            "provider_hostname_https",
            {
              provider: view.provider.id,
              zone: view.zone.id,
              record: record.id,
              hostname: record.name,
            },
          );
          const messages: Record<string, string> = {
            dns_failed: "DNS failed",
            private_address: "Private IP",
            invalid_certificate: "Invalid certificate",
            https_failed: "HTTPS failed",
            invalid_hostname: "Invalid hostname",
          };
          setStatus(
            result.state === "verified"
              ? "Verified"
              : messages[result.state] || "Failed",
          );
          setDetail(
            (result.http_status ? "HTTP " + result.http_status + " · " : "") +
              new Date(result.checked_at * 1000).toLocaleString(),
          );
        } catch (e) {
          setStatus("Retry");
          setDetail(String(e));
          toast.error(String(e));
        } finally {
          setBusy(false);
        }
      }}
    >
      {busy ? "Checking…" : status || "Check"}
    </Button>
  );
}

type RecordEdit = { record: DNSRecord | null; dmarc?: boolean };
export default function DomainDetails({
  view,
  servers,
  serverIP,
  back,
  refresh,
  loading,
  syncedAt,
}: {
  view: DomainView;
  servers: DomainServer[];
  serverIP?: string;
  back: () => void;
  refresh: () => void;
  loading: boolean;
  syncedAt?: number;
}) {
  const [edit, setEdit] = useState<HostEdit | null>(null);
  const [recordEdit, setRecordEdit] = useState<RecordEdit | null>(null);
  const [emailOpen, setEmailOpen] = useState(false);
  const [dismissed, setDismissed] = useState<string[]>([]);
  const [raw, setRaw] = useState(false);
  const [query, setQuery] = useState("");
  const [pageNo, setPageNo] = useState(1);
  const [removing, setRemoving] = useState<DNSRecord | null>(null);
  const [removeError, setRemoveError] = useState("");
  const [busy, setBusy] = useState(false);
  const searching = !view.error && Boolean(query.trim());
  const rawRecords = searchDNSRecords(view.records, view.zone.name, query);
  const last = Math.max(1, Math.ceil(rawRecords.length / 50)),
    page = Math.min(pageNo, last);
  const issue = view.issues.find((i) => !dismissed.includes(i.key));
  const done = () => {
    setRecordEdit(null);
    setEdit(null);
    refresh();
  };
  return (
    <section className="domain-workspace">
      <Button className="text-button dw-back" onClick={back}>
        <ArrowLeft size={14} /> All domains
      </Button>
      <header className="dw-heading">
        <div className="dw-title">
          <h1>{view.zone.name}</h1>
          <span className="dw-pill">Cloudflare</span>
        </div>
        <div className="dw-actions">
          <Button
            className="button small dw-icon"
            title="Refresh domain"
            aria-label="Refresh domain"
            disabled={loading}
            onClick={refresh}
          >
            <RefreshCw size={15} className={loading ? "dw-spin" : ""} />
          </Button>
          <Button
            className="button primary small"
            disabled={loading || !!view.error}
            onClick={() => setEdit({ record: null })}
          >
            <Plus size={15} /> Add hostname
          </Button>
        </div>
      </header>
      {view.error && <ErrorBox error={view.error} />}
      {view.zone.status !== "active" && (
        <div className="dw-alert">
          <TriangleAlert size={16} />
          <span>
            {view.zone.name} is {view.zone.status}.
            {view.zone.name_servers?.length
              ? " Cloudflare nameservers: " + view.zone.name_servers.join(", ")
              : ""}
          </span>
        </div>
      )}
      {issue && (
        <div className="dw-alert">
          <TriangleAlert size={16} />
          <span>
            <b>{shortName(issue.hostname, view.zone.name)}</b> points to{" "}
            {issue.destination.name} · {issue.project} runs on{" "}
            {issue.expected.name}
          </span>
          <Button
            className="button primary small"
            onClick={() =>
              setEdit({ record: issue.record, suggested: issue.expected })
            }
          >
            Fix
          </Button>
          <Button
            className="button small dw-icon"
            aria-label="Dismiss issue"
            onClick={() => setDismissed((d) => [...d, issue.key])}
          >
            <X size={13} />
          </Button>
        </div>
      )}
      <div className={"dw-layout " + (edit ? "editing" : "")}>
        <div className="dw-primary">
          {!view.error && (
            <label className="dw-search dw-record-search">
              <Search size={14} aria-hidden="true" />
              <input
                type="search"
                aria-label="Search DNS records by type, name, or value"
                placeholder="Search by type, name, or value"
                value={query}
                onChange={(e) => {
                  setQuery(e.target.value);
                  setPageNo(1);
                }}
              />
            </label>
          )}
          <div className="dw-card dw-scroll" hidden={searching}>
            <table className="dw-table dw-hosts">
              <thead>
                <tr>
                  <th>Hostname</th>
                  <th>Points to</th>
                  <th>Proxy</th>
                  <th>Route</th>
                  <th>HTTPS</th>
                  <th aria-label="Edit hostname" />
                </tr>
              </thead>
              <tbody>
                {view.hosts.map((h) => {
                  const proxied = h.records.some((r) => r.proxied),
                    mixed = proxied && h.records.some((r) => !r.proxied);
                  const proxy = mixed
                    ? "Mixed proxy settings"
                    : proxied
                      ? "Proxied"
                      : "DNS only";
                  const short = shortName(h.name, view.zone.name);
                  return (
                    <tr
                      key={h.name}
                      className={
                        edit?.record &&
                        h.records.some((r) => r.id === edit.record?.id)
                          ? "is-selected"
                          : ""
                      }
                    >
                      <td title={h.name}>
                        <b>{short}</b>
                        {short === "@" && " root"}
                      </td>
                      <td>
                        <div
                          className="dw-chips"
                          title={h.records
                            .map((r) => r.type + " " + r.content)
                            .join("\n")}
                        >
                          {h.targets.map((t) => (
                            <span
                              key={t.key}
                              className={"dw-pill " + (t.server ? "blue" : "")}
                            >
                              {t.label}
                            </span>
                          ))}
                        </div>
                      </td>
                      <td>
                        <span
                          title={proxy}
                          aria-label={proxy}
                          role="img"
                          className={"dw-cloud " + (proxied ? "on" : "")}
                        >
                          <Cloud
                            size={17}
                            fill={proxied && !mixed ? "currentColor" : "none"}
                          />
                        </span>
                      </td>
                      <td>
                        {h.route === "—" ? (
                          "—"
                        ) : (
                          <span
                            className={
                              "dw-pill " +
                              (h.route === "Present"
                                ? "good"
                                : h.route === "None"
                                  ? "warn"
                                  : "")
                            }
                          >
                            {h.route}
                          </span>
                        )}
                      </td>
                      <td>
                        <CheckHTTPS
                          key={[view.zone.id, h.name, syncedAt].join("/")}
                          view={view}
                          record={h.records[0]}
                        />
                      </td>
                      <td>
                        <Button
                          className="button small"
                          aria-label={"Edit " + h.name}
                          onClick={() => setEdit({ record: h.records[0] })}
                        >
                          Edit
                        </Button>
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
            {!view.hosts.length && (
              <p className="dw-empty">
                {view.error ? "Hostnames unavailable." : "No hostnames yet."}
              </p>
            )}
          </div>
          {!view.error && !searching && (
            <section className="dw-card dw-mail">
              <header>
                <button
                  className="dw-mail-label"
                  aria-expanded={emailOpen}
                  aria-controls="dw-email-records"
                  onClick={() => setEmailOpen(!emailOpen)}
                >
                  Email
                </button>
                <div className="dw-chips">
                  {view.mailProvider && (
                    <span className="dw-pill">{view.mailProvider}</span>
                  )}
                  {(["MX", "SPF", "DKIM", "DMARC"] as const).map((k) => {
                    const present = view.mail.some(
                      (r) => emailKind(r, view.zone.name) === k,
                    );
                    const review =
                      k === "DMARC" && view.dmarcStatus !== "enforcing";
                    return (
                      present && (
                        <span
                          key={k}
                          className={"dw-pill " + (review ? "warn" : "good")}
                        >
                          {k}
                          {review ? " " + view.dmarcStatus : ""}
                        </span>
                      )
                    );
                  })}
                  {!view.mail.length && (
                    <span className="dw-muted">No email records</span>
                  )}
                </div>
                {view.mail.length > 0 && view.dmarcStatus !== "enforcing" && (
                  <Button
                    className="button small"
                    onClick={() =>
                      view.dmarc.length > 1
                        ? setEmailOpen(true)
                        : setRecordEdit({
                            record: view.dmarc[0] ?? null,
                            dmarc: true,
                          })
                    }
                  >
                    {view.dmarc.length ? "Review DMARC" : "Add DMARC"}
                  </Button>
                )}
                <Button
                  className="button small dw-icon"
                  aria-label={
                    emailOpen
                      ? "Collapse email records"
                      : "Expand email records"
                  }
                  aria-controls="dw-email-records"
                  aria-expanded={emailOpen}
                  onClick={() => setEmailOpen(!emailOpen)}
                >
                  <ChevronDown className={emailOpen ? "dw-up" : ""} size={15} />
                </Button>
              </header>
              {emailOpen && (
                <div id="dw-email-records" className="dw-scroll">
                  <table
                    className="dw-table dw-mail-table"
                    aria-label="Email DNS records"
                  >
                    <tbody>
                      {view.mail.map((r) => (
                        <tr key={r.id}>
                          <td>
                            <span title={r.type} className="dw-pill">
                              {emailKind(r, view.zone.name) === "DKIM"
                                ? "DKIM"
                                : r.type}
                            </span>
                          </td>
                          <td>{shortName(r.name, view.zone.name)}</td>
                          <td>
                            <code title={r.content}>
                              {r.type === "MX" && r.priority != null
                                ? r.priority + " "
                                : ""}
                              {r.content}
                            </code>
                          </td>
                          <td>
                            <Button
                              className="button small"
                              aria-label={"Edit " + r.type + " " + r.name}
                              onClick={() => setRecordEdit({ record: r })}
                            >
                              Edit
                            </Button>
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              )}
            </section>
          )}
          {!view.error && (
            <section className="dw-advanced">
              {!searching && (
                <button
                  className="dw-record-toggle"
                  aria-expanded={raw}
                  onClick={() => setRaw(!raw)}
                >
                  <ChevronDown size={14} className={raw ? "dw-up" : ""} />
                  All DNS records ({view.records.length})
                </button>
              )}
              {(searching || raw) && (
                <div className="dw-card">
                  <div className="dw-toolbar">
                    <h2 aria-live="polite">
                      {rawRecords.length}{" "}
                      {rawRecords.length === 1 ? "DNS record" : "DNS records"}
                    </h2>
                    <Button
                      className="button small"
                      onClick={() => setRecordEdit({ record: null })}
                    >
                      <Plus size={14} /> Add record
                    </Button>
                  </div>
                  <div className="dw-scroll">
                    <table className="dw-table" aria-label="All DNS records">
                      <thead>
                        <tr>
                          <th>Type</th>
                          <th>Name / value</th>
                          <th>TTL</th>
                          <th aria-label="Record actions" />
                        </tr>
                      </thead>
                      <tbody>
                        {rawRecords
                          .slice((page - 1) * 50, page * 50)
                          .map((r) => (
                            <tr key={r.id}>
                              <td>{r.type}</td>
                              <td>
                                {shortName(r.name, view.zone.name)}
                                <small>
                                  {r.content || JSON.stringify(r.data)}
                                </small>
                              </td>
                              <td>{r.ttl === 1 ? "Auto" : r.ttl + "s"}</td>
                              <td>
                                <div className="dw-actions">
                                  <Button
                                    className="button small"
                                    disabled={
                                      !editableRecordTypes.includes(r.type)
                                    }
                                    onClick={() => setRecordEdit({ record: r })}
                                  >
                                    Edit
                                  </Button>
                                  <Button
                                    className="button small"
                                    onClick={() => {
                                      setRemoveError("");
                                      setRemoving(r);
                                    }}
                                  >
                                    Delete
                                  </Button>
                                </div>
                              </td>
                            </tr>
                          ))}
                      </tbody>
                    </table>
                  </div>
                  {!rawRecords.length && (
                    <p className="dw-empty">No matching records.</p>
                  )}
                  {last > 1 && (
                    <div className="dw-pager">
                      <Button
                        className="button small"
                        disabled={page === 1}
                        onClick={() => setPageNo(page - 1)}
                      >
                        Previous
                      </Button>
                      {page} / {last}
                      <Button
                        className="button small"
                        disabled={page === last}
                        onClick={() => setPageNo(page + 1)}
                      >
                        Next
                      </Button>
                    </div>
                  )}
                  {!!view.zone.name_servers?.length && (
                    <p className="dw-note">
                      Nameservers · {view.zone.name_servers.join(", ")}
                    </p>
                  )}
                </div>
              )}
            </section>
          )}
        </div>
        {edit && (
          <HostnameEditor
            key={[edit.record?.id ?? "new", edit.suggested?.id].join("/")}
            view={view}
            servers={servers}
            edit={edit}
            pick={setEdit}
            close={() => setEdit(null)}
            done={done}
          />
        )}
      </div>
      {recordEdit && (
        <RecordEditor
          provider={view.provider.id}
          zone={view.zone}
          record={recordEdit.record}
          serverIP={serverIP}
          defaults={
            recordEdit.dmarc && !recordEdit.record
              ? {
                  type: "TXT",
                  name: "_dmarc." + view.zone.name,
                  content: "v=DMARC1; p=none",
                }
              : undefined
          }
          close={() => setRecordEdit(null)}
          done={() => {
            setRecordEdit(null);
            refresh();
          }}
        />
      )}
      {removing && (
        <Dialog
          title="Delete DNS record?"
          close={() => setRemoving(null)}
          busy={busy}
        >
          <p>
            {removing.type} · {removing.name}
          </p>
          <p className="dns-content">{removing.content}</p>
          <ErrorBox error={removeError} />
          <div className="provider-dialog-actions">
            <Button
              className="button"
              disabled={busy}
              onClick={() => setRemoving(null)}
            >
              Cancel
            </Button>
            <Button
              className="button danger"
              disabled={busy}
              onClick={async () => {
                setBusy(true);
                try {
                  await invoke("provider_write", {
                    provider: view.provider.id,
                    zone: view.zone.id,
                    change: {
                      action: "delete",
                      id: removing.id,
                      modified_on: removing.modified_on,
                    },
                  });
                  toast.success("DNS record deleted");
                  setRemoving(null);
                  refresh();
                } catch (e) {
                  setRemoveError(String(e));
                } finally {
                  setBusy(false);
                }
              }}
            >
              <Fingerprint size={14} />
              {busy ? "Deleting…" : "Delete record"}
            </Button>
          </div>
        </Dialog>
      )}
    </section>
  );
}
