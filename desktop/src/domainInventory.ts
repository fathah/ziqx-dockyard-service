export type Provider = { id: string; name: string; kind: "cloudflare" };
export type Zone = {
  id: string;
  name: string;
  status: string;
  account: { id: string; name: string };
  name_servers?: string[];
};
export type RecordData = {
  flags?: number;
  tag?: string;
  value?: string;
  priority?: number;
  weight?: number;
  port?: number;
  target?: string;
};
export type DNSRecord = {
  id: string;
  type: string;
  name: string;
  content: string;
  ttl: number;
  proxied?: boolean;
  proxiable?: boolean;
  priority?: number;
  data?: RecordData;
  modified_on: string;
};
export type Listing<T> = {
  items: T[];
  page: number;
  total_pages: number;
  total: number;
};

export type ZoneCopy = {
  zone: Zone;
  provider: Provider;
  records: DNSRecord[];
  connections?: Provider[];
  error?: string;
};

export type DomainProject = {
  app_id: string;
  state: string;
  domains: string[] | null;
};
export type ServerRoutes = {
  projects: DomainProject[];
  sites: string[] | null;
};
export type DomainServer = {
  id: string;
  name: string;
  ip: string;
  routes?: ServerRoutes;
};
export type Target = { label: string; key: string; server?: DomainServer };
export type Issue = {
  key: string;
  record: DNSRecord;
  hostname: string;
  destination: DomainServer;
  expected: DomainServer;
  project: string;
};
export type Host = {
  name: string;
  records: DNSRecord[];
  targets: Target[];
  route: "Present" | "None" | "Unknown" | "—";
  issues: Issue[];
};

export const cleanName = (v: string) =>
  v.trim().toLowerCase().replace(/\.$/, "");
export function shortName(name: string, zone: string) {
  const full = cleanName(name),
    root = cleanName(zone);
  return full === root
    ? "@"
    : full.endsWith("." + root)
      ? full.slice(0, -root.length - 1)
      : full;
}
export const editableRecordTypes = [
  "A",
  "AAAA",
  "CNAME",
  "TXT",
  "MX",
  "NS",
  "CAA",
  "SRV",
];

export function searchDNSRecords(
  records: DNSRecord[],
  zone: string,
  query: string,
) {
  const term = query.trim().toLowerCase();
  if (!term) return records;
  const type = term.toUpperCase();
  if (
    editableRecordTypes.includes(type) ||
    records.some((record) => record.type === type)
  ) {
    return records.filter((record) => record.type === type);
  }
  return records.filter((record) =>
    [
      record.type,
      record.name,
      shortName(record.name, zone),
      record.content,
      ...Object.values(record.data ?? {}),
    ].some((value) => String(value).toLowerCase().includes(term)),
  );
}

export function normalizedIP(value: string) {
  const v = value.trim();
  if (!v.includes(":")) return v;
  try {
    return new URL("http://[" + v + "]").hostname.slice(1, -1);
  } catch {
    return v.toLowerCase();
  }
}
function matchesHost(pattern: string, host: string) {
  const p = cleanName(pattern);
  return (
    p === host ||
    (p.startsWith("*.") &&
      host.includes(".") &&
      host.slice(host.indexOf(".")) === p.slice(1))
  );
}
export function emailKind(record: DNSRecord, zone: string) {
  const name = cleanName(record.name),
    root = cleanName(zone);
  const content = (record.content ?? "")
    .replace(/"\s*"/g, "")
    .replace(/^"|"$/g, "")
    .trim();
  if (record.type === "MX") return "MX";
  if (
    record.type === "TXT" &&
    name === root &&
    /^v=spf1(?:\s|$)/i.test(content)
  )
    return "SPF";
  if (record.type === "TXT" && name === "_dmarc." + root) return "DMARC";
  if (
    ["CNAME", "TXT"].includes(record.type) &&
    name.endsWith("._domainkey." + root)
  )
    return "DKIM";
  return undefined;
}
function mailProvider(records: DNSRecord[]) {
  const labels = new Set<string>();
  for (const r of records.filter((r) => r.type === "MX")) {
    const mx = cleanName(r.content);
    if (!mx) continue;
    const providers: Record<string, string> = {
      "hostinger.com": "Hostinger",
      "hostinger.in": "Hostinger",
      "titan.email": "Titan",
      "google.com": "Google",
      "googlemail.com": "Google",
      "outlook.com": "Microsoft 365",
      "zoho.com": "Zoho",
      "protonmail.ch": "Proton Mail",
      "icloud.com": "iCloud",
    };
    const suffix = mx.split(".").slice(-2).join(".");
    labels.add(providers[suffix] || mx);
  }
  return [...labels].join(", ");
}
const uniqueTargets = (items: Target[]) => [
  ...new Map(items.map((t) => [t.key, t])).values(),
];

export function describeZone(copy: ZoneCopy, servers: DomainServer[]) {
  const { zone, records } = copy;
  const mail = records.filter((r) => emailKind(r, zone.name));
  const grouped = new Map<string, DNSRecord[]>();
  for (const record of records) {
    if (
      !["A", "AAAA", "CNAME"].includes(record.type) ||
      cleanName(record.name)
        .split(".")
        .some((label) => label.startsWith("_"))
    )
      continue;
    const name = cleanName(record.name);
    const group = grouped.get(name) ?? [];
    group.push(record);
    grouped.set(name, group);
  }
  function resolve(record: DNSRecord, seen: Set<string>): Target[] {
    if (record.type === "CNAME") {
      const target = cleanName(record.content);
      const alias = grouped.get(target);
      if (alias && !seen.has(target) && seen.size < 16)
        return uniqueTargets(
          alias.flatMap((r) => resolve(r, new Set([...seen, target]))),
        );
      const vercel = ["vercel-dns.com", "vercel.app"].some(
        (s) => target === s || target.endsWith("." + s),
      );
      return [
        {
          key: vercel ? "vercel" : "external",
          label: vercel ? "Vercel" : "Elsewhere",
        },
      ];
    }
    const matches = servers.filter(
      (s) => s.ip && normalizedIP(s.ip) === normalizedIP(record.content),
    );
    return matches.length
      ? matches.map((server) => ({
          key: server.id,
          label: server.name,
          server,
        }))
      : [{ key: "external", label: "Elsewhere" }];
  }
  const hosts: Host[] = [...grouped]
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([name, rr]) => {
      const targets = uniqueTargets(
        rr.flatMap((r) => resolve(r, new Set([name]))),
      );
      const local = targets.flatMap((t) => (t.server ? [t.server] : []));
      const routed = (s: DomainServer) =>
        s.routes?.sites?.some((p) => matchesHost(p, name));
      const presence = local.map((s) =>
        routed(s)
          ? "Present"
          : s.routes?.sites == null || s.routes.sites.includes("*")
            ? "Unknown"
            : "None",
      );
      const route = !presence.length
        ? "—"
        : presence.includes("None")
          ? "None"
          : presence.includes("Unknown")
            ? "Unknown"
            : "Present";
      const owners = servers.flatMap((s) =>
        (s.routes?.projects ?? [])
          .filter(
            (p) =>
              p.state === "running" &&
              p.domains?.some((d) => matchesHost(d, name)),
          )
          .map((project) => ({ server: s, project: project.app_id })),
      );
      const issues: Issue[] = [];
      // Only propose an address change when the destination inventory and a unique owner agree.
      if (owners.length === 1 && owners[0].server.ip)
        for (const r of rr) {
          if (r.type === "CNAME") continue;
          const current = resolve(r, new Set());
          const destination =
            current.length === 1 ? current[0].server : undefined;
          const { server: expected, project } = owners[0];
          if (
            destination?.routes?.sites &&
            !destination.routes.sites.includes("*") &&
            !routed(destination) &&
            destination.id !== expected.id
          )
            issues.push({
              key: [r.id, r.modified_on, destination.id, expected.id].join("/"),
              record: r,
              hostname: name,
              destination,
              expected,
              project,
            });
        }
      return { name, records: rr, targets, route, issues };
    });
  const counts = new Map<string, Target & { count: number }>();
  for (const host of hosts)
    for (const target of host.targets) {
      const existing = counts.get(target.key);
      if (existing) existing.count++;
      else counts.set(target.key, { ...target, count: 1 });
    }
  const dmarc = mail.filter((r) => emailKind(r, zone.name) === "DMARC");
  const policy = (dmarc[0]?.content ?? "")
    .replace(/"\s*"/g, "")
    .replace(/^"|"$/g, "")
    .trim();
  const policyTags = policy
    .split(";")
    .map((tag) => tag.trim())
    .filter((tag) => /^p\s*=/i.test(tag));
  const validPolicy =
    /^v=DMARC1\s*;/i.test(policy) &&
    policyTags.length === 1 &&
    /^p\s*=\s*(none|quarantine|reject)$/i.test(policyTags[0]);
  const dmarcStatus =
    dmarc.length === 0
      ? "missing"
      : dmarc.length > 1
        ? "conflict"
        : !validPolicy
          ? "review"
          : /none$/i.test(policyTags[0])
            ? "monitoring"
            : "enforcing";
  const issues = hosts.flatMap((h) => h.issues);
  const onServer = [...counts.values()].some((t) => t.server);
  const incomplete =
    hosts.some((h) => h.route === "Unknown") ||
    (onServer && servers.some((s) => !s.routes));
  const status = copy.error
    ? "Unavailable"
    : zone.status !== "active"
      ? zone.status
      : issues.length
        ? issues.length + (issues.length === 1 ? " issue" : " issues")
        : incomplete
          ? "Route unknown"
          : records.length
            ? "Healthy"
            : "Not in use";
  return {
    ...copy,
    hosts,
    targets: [...counts.values()],
    issues,
    onServer,
    status,
    mail,
    mailProvider: mailProvider(mail),
    dmarcStatus,
    dmarc,
  };
}
export type DomainView = ReturnType<typeof describeZone>;
