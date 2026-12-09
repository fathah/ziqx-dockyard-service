import {
  useCallback,
  useEffect,
  useMemo,
  useState,
  type ReactNode,
} from "react";
import { invoke } from "@tauri-apps/api/core";
import {
  ArrowLeft,
  ChevronRight,
  RefreshCw,
  Plus,
  Search,
  Fingerprint,
  TriangleAlert,
} from "lucide-react";
import toast from "react-hot-toast";
import Button from "./Button";
import Dialog from "./Dialog";
import {
  ConnectProvider,
  DomainProvidersPanel,
  ErrorBox,
} from "./DomainProviders";
import DomainDetails from "./DomainDetails";
import { cleanName, describeZone } from "./domainInventory";
import type {
  DNSRecord,
  DomainServer,
  Listing,
  Provider,
  ServerRoutes,
  Zone,
  ZoneCopy,
} from "./domainInventory";
import { cachedDomains, catalogLifetime, domainCatalogFresh, emptyCatalog, invalidateDomainCatalog, loadDomains, type DomainCatalog } from "./domainCatalogCache";
import "./DomainsWorkspace.css";

type Props = {
  preview: boolean;
  servers: DomainServer[];
  active?: string | null;
  routes: ReactNode;
};
const routeCache = new Map<string, { data?: ServerRoutes; at: number; pending?: Promise<ServerRoutes> }>();

function peerRoutes(account: string, ip: string) {
  const key = JSON.stringify([account, ip]);
  const entry = routeCache.get(key) ?? { at: 0 };
  if (entry.pending) return entry.pending;
  if (entry.data && Date.now() - entry.at < catalogLifetime) return Promise.resolve(entry.data);
  routeCache.set(key, entry);
  entry.pending = invoke<ServerRoutes>("domain_server_routes", { account }).then(data => {
    entry.data = data;
    entry.at = Date.now();
    return data;
  }).finally(() => { entry.pending = undefined; });
  return entry.pending;
}
async function pages<T>(command: string, args: object) {
  let number = 1;
  const rows = [];
  while (true) {
    const result = await invoke<Listing<T>>(command, {
      ...args,
      pageNumber: number,
    });
    rows.push(...result.items);
    if (number >= result.total_pages) break;
    number++;
  }
  return rows;
}

async function readCatalog(previous: DomainCatalog) {
  const providers = await invoke<Provider[]>("provider_list");
  const errors: string[] = [];
  const zones = new Map<string, ZoneCopy>();
  for (const provider of providers) {
    try {
      const available = await pages<Zone>(
        "provider_zones",
        { provider: provider.id },
      );
      for (const zone of available) {
        const copy = zones.get(zone.id);
        if (copy) copy.connections?.push(provider);
        else
          zones.set(zone.id, {
            provider,
            zone,
            records: [],
            connections: [provider],
          });
      }
    } catch (e) {
      errors.push(provider.name + " · " + String(e));
      for (const old of previous.zones) {
        if (old.provider.id === provider.id && !zones.has(old.zone.id)) {
          zones.set(old.zone.id, { ...old, provider, connections: [provider], error: String(e) });
        }
      }
    }
  }
  const result = [...zones.values()].sort((a, b) =>
    a.zone.name.localeCompare(b.zone.name),
  );
  const queue = result.values();
  async function readZones() {
    for (const copy of queue) {
      for (const provider of copy.connections ?? [copy.provider]) {
        try {
          copy.records = await pages<DNSRecord>(
            "provider_records",
            { provider: provider.id, zone: copy.zone.id },
          );
          copy.provider = provider;
          delete copy.error;
          break;
        } catch (e) {
          copy.records = previous.zones.find(z => z.zone.id === copy.zone.id)?.records ?? [];
          copy.error = String(e);
        }
      }
    }
  }
  await Promise.all(
    Array.from({ length: Math.min(3, result.length) }, readZones),
  );
  return { providers, zones: result, errors, at: errors.length || result.some(z => z.error) ? previous.at : Date.now() };
}

function synced(at: Date, now: number) {
  const minutes = Math.max(0, Math.floor((now - at.getTime()) / 60000));
  return minutes < 1
    ? "Synced just now"
    : minutes < 60
      ? "Synced " + minutes + " min ago"
      : "Synced " +
        at.toLocaleString([], {
          month: "short",
          day: "numeric",
          hour: "numeric",
          minute: "2-digit",
        });
}

export function ProviderDomains({ preview, servers, active, routes }: Props) {
  const [page, setPage] = useState<"list" | "providers" | "routes">("list");
  const [zoneID, setZoneID] = useState("");
  const [revision, setRevision] = useState(0);
  const [catalog, setCatalog] = useState<DomainCatalog>(() => preview ? emptyCatalog : cachedDomains());
  const [peers, setPeers] = useState<Record<string, ServerRoutes>>({});
  const [unavailable, setUnavailable] = useState<string[]>([]);
  const [loading, setLoading] = useState(!preview && !cachedDomains().at);
  const [search, setSearch] = useState("");
  const [accountFilter, setAccount] = useState("");
  const [filter, setFilter] = useState("All");
  const [adding, setAdding] = useState(false);
  const [connecting, setConnecting] = useState(false);
  const [now, setNow] = useState(Date.now);
  const reload = useCallback(() => { invalidateDomainCatalog(); routeCache.clear(); setRevision(r => r + 1); }, []);
  const peerKey = JSON.stringify(
    servers
      .filter((s) => s.id !== active)
      .map((s) => [s.id, s.ip])
      .sort(),
  );
  useEffect(() => {
    if (preview || page !== "list") return;
    let alive = true;
    const cached = cachedDomains();
    setCatalog(cached);
    setLoading(!domainCatalogFresh());
    void loadDomains(readCatalog)
      .then((snapshot) => {
        if (alive) {
          setCatalog(snapshot);
          setNow(Date.now());
        }
      })
      .catch((e) => {
        if (alive) setCatalog({ ...cachedDomains(), errors: [String(e)] });
      })
      .finally(() => {
        if (alive) setLoading(false);
      });
    return () => {
      alive = false;
    };
  }, [preview, page, revision]);
  useEffect(() => {
    if (preview || page !== "list") return;
    let alive = true;
    const accounts: [string, string][] = JSON.parse(peerKey);
    setPeers(Object.fromEntries(accounts.flatMap(([id, ip]) => {
      const data = routeCache.get(JSON.stringify([id, ip]))?.data;
      return data ? [[id, data]] : [];
    })));
    setUnavailable([]);
    void (async () => {
      for (const [account, ip] of accounts) {
        if (!alive) return;
        try {
          const data = await peerRoutes(account, ip);
          if (alive) setPeers((p) => ({ ...p, [account]: data }));
        } catch {
          if (alive) setUnavailable((p) => [...p, account]);
        }
      }
    })();
    return () => {
      alive = false;
    };
  }, [peerKey, preview, page, revision]);
  useEffect(() => {
    const timer = window.setInterval(() => setNow(Date.now()), 60000);
    return () => clearInterval(timer);
  }, []);
  const allServers = useMemo(
    () =>
      servers.map((s) => (s.id === active ? s : { ...s, routes: peers[s.id] })),
    [servers, peers, active],
  );
  const views = useMemo(
    () => catalog.zones.map((z) => describeZone(z, allServers)),
    [catalog, allServers],
  );
  const accounts = [
    ...new Map(
      catalog.zones.map(({ zone, provider }) => [
        zone.account?.id || provider.id,
        zone.account?.name || provider.name,
      ]),
    ).entries(),
  ];
  const account =
    accounts.some(([id]) => id === accountFilter) ||
    catalog.providers.some((p) => "provider/" + p.id === accountFilter)
      ? accountFilter
      : "";
  const selected = views.find((z) => z.zone.id === zoneID);
  const scoped = views.filter(
    (z) =>
      !account ||
      (z.zone.account?.id || z.provider.id) === account ||
      z.connections?.some((p) => "provider/" + p.id === account),
  );
  const filters = [
    { name: "All", rows: scoped },
    { name: "On your servers", rows: scoped.filter((z) => z.onServer) },
    { name: "Issues", rows: scoped.filter((z) => z.issues.length || z.error) },
    {
      name: "Not on your servers",
      rows: scoped.filter((z) => !z.onServer && !z.error),
    },
  ];
  const query = cleanName(search);
  const visible = (
    filters.find((f) => f.name === filter) ?? filters[0]
  ).rows.filter(
    (v) =>
      v.zone.name.includes(query) ||
      v.hosts.some((h) => h.name.includes(query)),
  );
  const issues = scoped.flatMap((z) =>
    z.issues.map((issue) => ({ zone: z.zone, issue })),
  );
  const first = issues[0];
  const back = () => {
    setZoneID("");
    setPage("list");
  };
  if (page !== "list")
    return (
      <section className="domain-workspace">
        <Button className="text-button dw-back" onClick={back}>
          <ArrowLeft size={14} /> All domains
        </Button>
        {page === "routes" ? (
          routes
        ) : (
          <DomainProvidersPanel
            preview={preview}
            manage={(id) => {
              setAccount("provider/" + id);
              setFilter("All");
              setSearch("");
              back();
            }}
          />
        )}
      </section>
    );
  if (selected)
    return (
      <DomainDetails
        key={selected.zone.id}
        view={selected}
        servers={allServers}
        serverIP={servers.find((s) => s.id === active)?.ip}
        back={back}
        refresh={reload}
        loading={loading}
        syncedAt={catalog.at}
      />
    );
  return (
    <section className="domain-workspace">
      <header className="dw-heading">
        <div>
          <h1>Domains</h1>
          <p>
            Cloudflare
            {accounts.length
              ? " · " +
                accounts.length +
                (accounts.length === 1 ? " account" : " accounts")
              : ""}
            {catalog.at ? " · " + synced(new Date(catalog.at), now) : ""}
            {loading ? " · Syncing…" : ""}
          </p>
        </div>
        <div className="dw-actions">
          <Button className="button small" onClick={() => setPage("providers")}>
            Providers
          </Button>
          <Button
            className="button primary small"
            disabled={preview || loading}
            onClick={() =>
              catalog.providers.length ? setAdding(true) : setConnecting(true)
            }
          >
            <Plus size={15} /> Add domain
          </Button>
        </div>
      </header>
      {catalog.errors.map((error, i) => (
        <ErrorBox key={i} error={error} />
      ))}
      {unavailable.length > 0 && (
        <p className="dw-note" role="status">
          Route inventory unavailable for{" "}
          {unavailable
            .map((id) => servers.find((s) => s.id === id)?.name || id)
            .join(", ")}
          .
        </p>
      )}
      {first && (
        <div className="dw-alert">
          <TriangleAlert size={17} />
          <span className="dw-pill warn">
            {issues.length} {issues.length === 1 ? "issue" : "issues"}
          </span>
          <span>
            <b>{first.issue.hostname}</b> points to{" "}
            {first.issue.destination.name}. {first.issue.project} runs on{" "}
            {first.issue.expected.name}.
          </span>
          <Button
            className="button small"
            onClick={() => setZoneID(first.zone.id)}
          >
            Review
          </Button>
        </div>
      )}
      <section className="dw-card">
        <div className="dw-toolbar">
          <h2>All domains</h2>
          <div className="dw-filters" role="group" aria-label="Filter domains">
            {filters.map((f) => (
              <button
                key={f.name}
                aria-pressed={filter === f.name}
                onClick={() => setFilter(f.name)}
              >
                {f.name} <span>{f.rows.length}</span>
              </button>
            ))}
          </div>
          <select
            aria-label="Filter by account"
            value={account}
            onChange={(e) => setAccount(e.target.value)}
          >
            <option value="">All accounts</option>
            {account.startsWith("provider/") && (
              <option value={account}>
                {catalog.providers.find((p) => "provider/" + p.id === account)
                  ?.name || "Provider"}
              </option>
            )}
            {accounts.map(([id, name]) => (
              <option key={id} value={id}>
                {name}
              </option>
            ))}
          </select>
          <label className="dw-search">
            <Search size={14} />
            <input
              type="search"
              placeholder="Find domain or hostname"
              aria-label="Find domain or hostname"
              value={search}
              onChange={(e) => setSearch(e.target.value)}
            />
          </label>
        </div>
        <div className="dw-scroll">
          <table className="dw-table dw-domain-table">
            <thead>
              <tr>
                <th>Domain</th>
                <th>Points to</th>
                <th>Hostnames</th>
                <th>Email</th>
                <th>Status</th>
                <th aria-label="Open domain" />
              </tr>
            </thead>
            <tbody>
              {visible.map((v) => (
                <tr
                  key={v.zone.id}
                  className={v.issues.length ? "has-issue" : ""}
                  onClick={() => setZoneID(v.zone.id)}
                >
                  <td>
                    <button
                      className="dw-name"
                      onClick={(e) => {
                        e.stopPropagation();
                        setZoneID(v.zone.id);
                      }}
                    >
                      {v.zone.name}
                    </button>
                    <small>{v.zone.account?.name || v.provider.name}</small>
                  </td>
                  <td>
                    <div className="dw-chips">
                      {v.targets.map((t) => (
                        <span
                          key={t.key}
                          className={"dw-pill " + (t.server ? "blue" : "")}
                        >
                          {t.label}
                          {t.count > 1 && " ×" + t.count}
                        </span>
                      ))}
                      {!v.targets.length &&
                        (v.error ? (
                          "—"
                        ) : (
                          <span className="dw-pill">Nothing yet</span>
                        ))}
                    </div>
                  </td>
                  <td>{v.error ? "—" : v.hosts.length}</td>
                  <td>{v.mailProvider || "—"}</td>
                  <td>
                    <span
                      className={
                        "dw-pill " +
                        (v.issues.length || v.error
                          ? "warn"
                          : v.status === "Healthy"
                            ? "good"
                            : "")
                      }
                    >
                      {v.status}
                    </span>
                  </td>
                  <td>
                    <ChevronRight size={15} />
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
        {!visible.length && (
          <div className="dw-empty" role="status">
            {preview
              ? "Connect a provider in the unlocked desktop app."
              : loading && !catalog.at
                ? "Loading domains…"
                : catalog.errors.length && !views.length
                  ? "Domain inventory unavailable."
                  : views.length
                    ? "No matching domains."
                    : catalog.providers.length
                      ? "No domains in these accounts."
                      : "Connect Cloudflare to manage your domains."}
          </div>
        )}
      </section>
      <div className="dw-foot">
        <Button className="text-button" onClick={() => setPage("routes")}>
          Caddy routes
        </Button>
        <Button
          className="text-button"
          disabled={loading || preview}
          onClick={reload}
        >
          <RefreshCw size={13} /> Refresh
        </Button>
      </div>
      {connecting && (
        <ConnectProvider
          provider={null}
          close={() => setConnecting(false)}
          done={() => {
            setConnecting(false);
            reload();
            setAdding(true);
          }}
        />
      )}
      {adding && catalog.providers.length > 0 && (
        <AddDomain
          providers={catalog.providers}
          zones={catalog.zones}
          close={() => setAdding(false)}
          done={(id) => {
            setAdding(false);
            setAccount("");
            setFilter("All");
            setZoneID(id);
            reload();
          }}
        />
      )}
    </section>
  );
}

function AddDomain({
  providers,
  zones,
  close,
  done,
}: {
  providers: Provider[];
  zones: ZoneCopy[];
  close: () => void;
  done: (id: string) => void;
}) {
  const [provider, setProvider] = useState(providers[0].id);
  const accounts = [
    ...new Map(
      zones
        .filter(
          (z) =>
            z.connections?.some((p) => p.id === provider) && z.zone.account?.id,
        )
        .map((z) => [z.zone.account.id, z.zone.account.name]),
    ).entries(),
  ];
  const [account, setAccount] = useState("");
  const [custom, setCustom] = useState("");
  const [name, setName] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const selected = account || accounts[0]?.[0] || "custom";
  return (
    <Dialog title="Add domain to Cloudflare" close={close} busy={busy}>
      <form
        onSubmit={async (e) => {
          e.preventDefault();
          setError("");
          setBusy(true);
          try {
            const zone = await invoke<Zone>("provider_create_zone", {
              provider,
              account: selected === "custom" ? custom.trim() : selected,
              name: cleanName(name),
            });
            toast.success("Domain added to Cloudflare");
            done(zone.id);
          } catch (e) {
            setError(String(e));
          } finally {
            setBusy(false);
          }
        }}
      >
        {providers.length > 1 && (
          <label className="provider-field">
            Connection
            <select
              disabled={busy}
              value={provider}
              onChange={(e) => {
                setProvider(e.target.value);
                setAccount("");
                setCustom("");
              }}
            >
              {providers.map((p) => (
                <option key={p.id} value={p.id}>
                  {p.name}
                </option>
              ))}
            </select>
          </label>
        )}
        {!!accounts.length && (
          <label className="provider-field">
            Cloudflare account
            <select
              disabled={busy}
              value={selected}
              onChange={(e) => setAccount(e.target.value)}
            >
              {accounts.map(([id, name]) => (
                <option key={id} value={id}>
                  {name}
                </option>
              ))}
              <option value="custom">Other account ID</option>
            </select>
          </label>
        )}
        {selected === "custom" && (
          <label className="provider-field">
            Cloudflare account ID
            <input
              required
              disabled={busy}
              value={custom}
              pattern="[a-fA-F0-9]{32}"
              onChange={(e) => setCustom(e.target.value)}
            />
          </label>
        )}
        <label className="provider-field">
          Domain name
          <input
            required
            disabled={busy}
            placeholder="example.com"
            value={name}
            onChange={(e) => setName(e.target.value)}
          />
        </label>
        <p className="muted">
          Cloudflare will provide nameservers for your registrar.
        </p>
        <ErrorBox error={error} />
        <div className="provider-dialog-actions">
          <Button
            type="button"
            className="button"
            disabled={busy}
            onClick={close}
          >
            Cancel
          </Button>
          <Button className="button primary" type="submit" disabled={busy}>
            <Fingerprint size={15} />
            {busy ? "Adding…" : "Add domain"}
          </Button>
        </div>
      </form>
    </Dialog>
  );
}
