// Development fixture. All DNS, hostname checks and saved server reads run in memory.
import React from "react";
import { createRoot } from "react-dom/client";
import { mockIPC } from "@tauri-apps/api/mocks";
import { Toaster } from "react-hot-toast";
import { ProviderDomains } from "../src/DomainsWorkspace";
import type { DNSRecord, Provider, Zone } from "../src/domainInventory";
import "../src/style.css";
import "../src/macos.css";

const providers: Provider[] = [
  { id: "first", name: "Studio", kind: "cloudflare" },
  { id: "second", name: "Operations", kind: "cloudflare" },
];
const zones: Zone[] = [
  "example.com",
  "studio.example",
  "garden.example",
  "school.example",
].map((name, i) => ({
  id: String(i + 1).repeat(32),
  name,
  status: "active",
  account:
    i < 2
      ? { id: "a".repeat(32), name: "Studio account" }
      : { id: "b".repeat(32), name: "Operations account" },
  name_servers: ["ada.ns.cloudflare.com", "bob.ns.cloudflare.com"],
}));
let counter = 0;
function record(
  type: string,
  name: string,
  content: string,
  proxied = false,
): DNSRecord {
  return {
    id: (++counter).toString(16).padStart(32, "0"),
    type,
    name,
    content,
    ttl: proxied ? 1 : 300,
    proxied,
    modified_on: new Date().toISOString(),
  };
}
const records: Record<string, DNSRecord[]> = {
  [zones[0].id]: [
    record("A", "demo.example.com", "192.0.2.40", true),
    record("CNAME", "example.com", "cname.vercel-dns.com"),
    { ...record("MX", "example.com", "mx1.hostinger.com"), priority: 5 },
    { ...record("MX", "example.com", "mx2.hostinger.com"), priority: 10 },
    record(
      "TXT",
      "example.com",
      '"v=spf1 include:_spf.mail.hostinger.com ~all"',
    ),
    record("TXT", "_dmarc.example.com", '"v=DMARC1; p=none"'),
    record(
      "CNAME",
      "mail-a._domainkey.example.com",
      "mail-a.dkim.mail.hostinger.com",
    ),
  ],
  [zones[1].id]: [record("A", "studio.example", "192.0.2.12")],
  [zones[2].id]: [],
  [zones[3].id]: [record("CNAME", "school.example", "origin.external.example")],
};
mockIPC(async (command, args: any) => {
  await new Promise((resolve) => setTimeout(resolve, 15));
  if (command === "provider_list") return providers;
  if (command === "provider_zones" || command === "provider_records") {
    const result =
      command === "provider_zones"
        ? zones.filter(
            (z) =>
              z.account.id ===
              (args.provider === "first" ? "a" : "b").repeat(32),
          )
        : (records[args.zone] ?? []);
    const size = command === "provider_zones" ? 1 : 3,
      page = args.pageNumber;
    return {
      items: result.slice((page - 1) * size, page * size),
      page,
      total_pages: Math.max(1, Math.ceil(result.length / size)),
      total: result.length,
    };
  }
  if (command === "domain_server_routes")
    return {
      projects: [
        {
          app_id: "example-app",
          state: "running",
          domains: ["demo.example.com", "studio.example"],
        },
      ],
      sites: ["demo.example.com", "studio.example"],
    };
  if (command === "provider_hostname_https")
    return {
      state: "verified",
      http_status: 200,
      checked_at: Date.now() / 1000,
    };
  if (command === "provider_create_zone") {
    const zone = {
      id: (++counter).toString(16).padStart(32, "0"),
      name: args.name,
      status: "pending",
      account: zones.find((z) => z.account.id === args.account)!.account,
    };
    zones.push(zone);
    records[zone.id] = [];
    return zone;
  }
  if (command === "provider_connect") {
    if (!args.replace)
      providers.push({ id: "extra", name: args.name, kind: "cloudflare" });
    return;
  }
  if (command === "provider_remove") {
    const i = providers.findIndex((p) => p.id === args.provider);
    if (i >= 0) providers.splice(i, 1);
    return;
  }
  if (command === "provider_token_page") return;
  if (command === "provider_write") {
    const change = args.change;
    const list = records[args.zone];
    if (change.action === "create") {
      list.push({
        ...record(
          change.record.type,
          change.record.name,
          change.record.content,
        ),
        ...change.record,
      });
      return;
    }
    const index = list.findIndex((r) => r.id === change.id);
    if (index < 0 || list[index].modified_on !== change.modified_on)
      throw new Error("Refresh and review the changed record.");
    if (change.action === "delete") list.splice(index, 1);
    else
      list[index] = {
        ...list[index],
        ...change.record,
        modified_on: new Date().toISOString(),
      };
    return;
  }
  throw new Error("Unexpected fixture command " + command);
});
createRoot(document.getElementById("root")!).render(
  <main style={{ maxWidth: 1200, margin: "32px auto", padding: "0 24px" }}>
    <ProviderDomains
      preview={false}
      active="ziqx"
      servers={[
        { id: "production", name: "Production VPS", ip: "192.0.2.12" },
        {
          id: "ziqx",
          name: "Ziqx Server",
          ip: "192.0.2.40",
          routes: { projects: [], sites: [] },
        },
      ]}
      routes={<section className="panel">Caddy routes fixture</section>}
    />
    <Toaster />
  </main>,
);
