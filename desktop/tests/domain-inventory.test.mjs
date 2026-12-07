import test from "node:test";
import assert from "node:assert/strict";
import { describeZone, emailKind, shortName } from "../src/domainInventory.ts";
const zone = {
  id: "zone",
  name: "example.org",
  status: "active",
  account: { id: "a", name: "Studio" },
};
const provider = { id: "p", name: "Studio", kind: "cloudflare" };
const rec = (type, name, content) => ({
  id: type + name + content,
  type,
  name,
  content,
  modified_on: "first",
  ttl: 300,
});
const addr = rec("A", "app.example.org", "192.0.2.2");
const servers = [
  {
    id: "prod",
    name: "Production",
    ip: "192.0.2.1",
    routes: {
      projects: [
        { app_id: "store", state: "running", domains: ["app.example.org"] },
      ],
      sites: ["app.example.org"],
    },
  },
  {
    id: "dest",
    name: "Destination",
    ip: "192.0.2.2",
    routes: { projects: [], sites: [] },
  },
];
const view = (records, known = servers) =>
  describeZone({ zone, provider, records }, known);
test("matches origin addresses even behind a proxy, and pins the proposed change to the exact record", () => {
  const v = view([
    { ...addr, proxied: true },
    rec("CNAME", "www.example.org", "app.example.org."),
  ]);
  assert.equal(v.hosts.length, 2);
  assert.equal(v.targets[0].count, 2);
  assert.deepEqual(
    v.issues.map((i) => [i.record.id, i.project, i.expected.id]),
    [[addr.id, "store", "prod"]],
  );
  assert.equal(v.hosts[0].route, "None");
});
test("unknown inventory, multiple owners and existing wildcard routing do not suggest changing an address", () => {
  assert.equal(
    view([addr], [servers[0], { ...servers[1], routes: undefined }]).status,
    "Route unknown",
  );
  assert.equal(
    view([addr], [servers[0], { ...servers[1], routes: servers[0].routes }])
      .issues.length,
    0,
  );
  assert.equal(
    view(
      [addr],
      [
        servers[0],
        { ...servers[1], routes: { projects: [], sites: ["*.example.org"] } },
      ],
    ).issues.length,
    0,
  );
  assert.equal(
    view(
      [rec("A", "deep.app.example.org", "192.0.2.2")],
      [{ ...servers[1], routes: { projects: [], sites: ["*.example.org"] } }],
    ).hosts[0].route,
    "None",
  );
});
test("normalizes IPv6 and follows local aliases without looping", () => {
  const s = { ...servers[0], ip: "2001:db8::1" };
  const v = view(
    [
      rec("AAAA", "root.example.org", "2001:0db8:0:0:0:0:0:1"),
      rec("CNAME", "a.example.org", "b.example.org"),
      rec("CNAME", "b.example.org", "a.example.org"),
    ],
    [s],
  );
  assert.equal(v.hosts.length, 3);
  assert.equal(
    v.hosts.find((h) => h.name === "root.example.org").targets[0].server.id,
    "prod",
  );
  assert.ok(v.hosts.find((h) => h.name === "a.example.org").targets.length);
});
test("aggregates hostnames once and separates mail configuration from app hostnames", () => {
  const rows = [
    addr,
    rec("AAAA", addr.name, "2001:db8::22"),
    rec("MX", zone.name, "mx1.hostinger.com."),
    rec("TXT", zone.name, '"v=spf1 ~all"'),
    rec("TXT", "_dmarc.example.org", '"v=DMARC1; p=none"'),
    rec("CNAME", "s._domainkey.example.org", "mail.hostinger.com"),
  ];
  const v = view(rows);
  assert.equal(v.hosts.length, 1);
  assert.equal(v.mail.length, 4);
  assert.equal(v.mailProvider, "Hostinger");
  assert.equal(v.dmarcStatus, "monitoring");
  assert.equal(
    emailKind(
      rec("TXT", "_dmarc.other.example.org", "v=DMARC1; p=none"),
      zone.name,
    ),
    undefined,
  );
  assert.equal(shortName(zone.name, zone.name), "@");
  assert.equal(shortName("store.example.org.", zone.name), "store");
  assert.equal(view([rec("MX", zone.name, ".")]).mailProvider, "");
});
test("zone status distinguishes a successful empty listing from an inaccessible zone", () => {
  assert.equal(view([]).status, "Not in use");
  assert.equal(
    describeZone({ zone, provider, records: [], error: "Denied" }, servers)
      .status,
    "Unavailable",
  );
});

test("an existing malformed DMARC record stays editable without proposing a second record", () => {
  const bad = rec("TXT", "_dmarc.example.org", "p=invalid");
  assert.equal(view([bad]).dmarcStatus, "review");
  assert.equal(view([bad]).dmarc[0].id, bad.id);
  assert.equal(
    view([bad, rec("TXT", bad.name, "v=DMARC1; p=reject")]).dmarcStatus,
    "conflict",
  );
});
