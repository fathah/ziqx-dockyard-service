import { useState } from "react";
import { invoke } from "@tauri-apps/api/core";
import { ArrowRight, Fingerprint, X } from "lucide-react";
import toast from "react-hot-toast";
import Button from "./Button";
import { ErrorBox } from "./DomainProviders";
import { cleanName, normalizedIP, shortName } from "./domainInventory";
import type { DNSRecord, DomainServer, DomainView } from "./domainInventory";

export type HostEdit = { record: DNSRecord | null; suggested?: DomainServer };

export default function HostnameEditor({
  view,
  servers,
  edit,
  pick,
  close,
  done,
}: {
  view: DomainView;
  servers: DomainServer[];
  edit: HostEdit;
  pick: (edit: HostEdit) => void;
  close: () => void;
  done: () => void;
}) {
  const { record, suggested } = edit;
  const [name, setName] = useState(
    record ? shortName(record.name, view.zone.name) : "",
  );
  const [kind, setKind] = useState(record?.type || "A");
  const [custom, setCustom] = useState(record?.content || "");
  const candidates = servers.filter(
    (s) => s.ip && (s.ip.includes(":") ? "AAAA" : "A") === kind,
  );
  const current = candidates.find(
    (s) => normalizedIP(s.ip) === normalizedIP(record?.content || ""),
  );
  const [target, setTarget] = useState(
    suggested && candidates.some((s) => s.id === suggested.id)
      ? suggested.id
      : current?.id || "custom",
  );
  const [proxied, setProxied] = useState(Boolean(record?.proxied));
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const dest =
    target === "custom"
      ? custom.trim()
      : candidates.find((s) => s.id === target)?.ip || "";
  const value = cleanName(name),
    root = cleanName(view.zone.name);
  const full =
    value === "@" || value === root
      ? root
      : value.endsWith("." + root)
        ? value
        : value + "." + root;
  const sibling =
    record &&
    view.hosts.find((h) => h.name === cleanName(record.name))?.records;
  const changedTarget =
    record && normalizedIP(record.content) !== normalizedIP(dest);
  const changedProxy = !!record && Boolean(record.proxied) !== proxied;
  const canSave =
    !!value && !!dest && (!record || changedTarget || changedProxy);
  return (
    <aside className="dw-inspector dw-card" aria-label="Hostname editor">
      <header>
        <h3>{record ? record.name : "Add hostname"}</h3>
        <Button
          className="button small dw-icon"
          aria-label="Close hostname editor"
          disabled={busy}
          onClick={close}
        >
          <X size={14} />
        </Button>
      </header>
      <form
        onSubmit={async (e) => {
          e.preventDefault();
          if (!canSave) return;
          setBusy(true);
          setError("");
          try {
            const input = {
              type: kind,
              name: full,
              content: dest,
              ttl: proxied ? 1 : (record?.ttl ?? 1),
              proxied,
              priority: null,
              data: null,
            };
            await invoke("provider_write", {
              provider: view.provider.id,
              zone: view.zone.id,
              change: record
                ? {
                    action: "update",
                    id: record.id,
                    modified_on: record.modified_on,
                    record: input,
                  }
                : { action: "create", record: input },
            });
            toast.success(record ? "Hostname updated" : "Hostname added");
            done();
          } catch (e) {
            setError(String(e));
          } finally {
            setBusy(false);
          }
        }}
      >
        <fieldset disabled={busy}>
          {!record && (
            <>
              <label className="dw-field">
                Hostname
                <input
                  required
                  autoFocus
                  maxLength={253}
                  placeholder="@ or subdomain"
                  value={name}
                  onChange={(e) => setName(e.target.value)}
                />
              </label>
              <label className="dw-field">
                Record type
                <select
                  value={kind}
                  onChange={(e) => {
                    setKind(e.target.value);
                    setTarget("custom");
                    setCustom("");
                  }}
                >
                  {["A", "AAAA", "CNAME"].map((k) => (
                    <option key={k}>{k}</option>
                  ))}
                </select>
              </label>
            </>
          )}
          {sibling && sibling.length > 1 && (
            <label className="dw-field">
              DNS record
              <select
                value={record!.id}
                onChange={(e) => {
                  const next = sibling.find((r) => r.id === e.target.value);
                  if (next) pick({ record: next });
                }}
              >
                {sibling.map((r) => (
                  <option key={r.id} value={r.id}>
                    {r.type} · {r.content}
                  </option>
                ))}
              </select>
            </label>
          )}
          <div className="dw-field">
            <span id="dw-target-label">Points to</span>
            <div
              className="dw-targets"
              role="radiogroup"
              aria-labelledby="dw-target-label"
            >
              {candidates.map((s) => (
                <label key={s.id} className={target === s.id ? "selected" : ""}>
                  <input
                    type="radio"
                    name="dw-origin"
                    value={s.id}
                    checked={target === s.id}
                    onChange={() => setTarget(s.id)}
                  />
                  <b>{s.name}</b>
                  <small>
                    {s.ip}
                    {current?.id === s.id ? " · now" : ""}
                  </small>
                </label>
              ))}
              <label className={target === "custom" ? "selected" : ""}>
                <input
                  type="radio"
                  name="dw-origin"
                  value="custom"
                  checked={target === "custom"}
                  onChange={() => setTarget("custom")}
                />
                <b>{kind === "CNAME" ? "Target hostname" : "Other IP"}</b>
                <small>{record && !current ? "now" : ""}</small>
              </label>
            </div>
          </div>
          {target === "custom" && (
            <label className="dw-field">
              {kind === "A"
                ? "IPv4 address"
                : kind === "AAAA"
                  ? "IPv6 address"
                  : "Canonical hostname"}
              <input
                required
                spellCheck={false}
                value={custom}
                onChange={(e) => setCustom(e.target.value)}
                placeholder={
                  kind === "A"
                    ? "192.0.2.10"
                    : kind === "AAAA"
                      ? "2001:db8::10"
                      : "origin.example.com"
                }
              />
            </label>
          )}
          <label className="dw-check">
            Cloudflare proxy
            <input
              type="checkbox"
              checked={proxied}
              disabled={record?.proxiable === false}
              onChange={(e) => setProxied(e.target.checked)}
            />
          </label>
          {(changedTarget || changedProxy || (!record && value && dest)) && (
            <div
              className="dw-diff"
              aria-label="Proposed change"
              aria-live="polite"
            >
              {changedTarget && (
                <div>
                  <del>{record!.content}</del>
                  <ArrowRight size={12} />
                  <ins>{dest}</ins>
                </div>
              )}
              {changedProxy && (
                <div>
                  <del>{record!.proxied ? "Proxied" : "DNS only"}</del>
                  <ArrowRight size={12} />
                  <ins>{proxied ? "Proxied" : "DNS only"}</ins>
                </div>
              )}
              {!record && (
                <div>
                  {full}
                  <ArrowRight size={12} />
                  <ins>{dest}</ins>
                </div>
              )}
            </div>
          )}
          <ErrorBox error={error} />
        </fieldset>
        <footer>
          <Button
            type="button"
            className="button small"
            disabled={busy}
            onClick={close}
          >
            Cancel
          </Button>
          <Button
            type="submit"
            className="button primary small"
            disabled={busy || !canSave}
          >
            <Fingerprint size={14} />
            {busy ? "Saving…" : "Save"}
          </Button>
        </footer>
      </form>
    </aside>
  );
}
