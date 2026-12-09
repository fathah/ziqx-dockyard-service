import assert from "node:assert/strict";
import test from "node:test";

const snapshots = new Map();
globalThis.localStorage = {
  getItem: key => snapshots.get(key) ?? null,
  setItem: (key, value) => snapshots.set(key, value),
  removeItem: key => snapshots.delete(key),
};
let serial = 0;
const freshModule = () => import("../src/domainCatalogCache.ts?instance=" + ++serial);
const provider = { id: "alpha", name: "Account", kind: "cloudflare" };
const copy = () => ({
  at: Date.now(), providers: [provider], errors: [],
  zones: [{ zone: { id: "zone", name: "example.org" }, provider, records: [] }],
});

test("navigation shares one sync and reads the persisted last sync on the next launch", async () => {
  snapshots.clear();
  const cache = await freshModule();
  let finish;
  const fetching = cache.loadDomains(() => new Promise(resolve => { finish = resolve; }));
  assert.equal(fetching, cache.loadDomains(() => assert.fail("duplicate load")));
  finish(copy());
  await fetching;
  assert.equal((await cache.loadDomains(() => assert.fail("fresh cache was fetched"))).zones[0].zone.name, "example.org");
  const reopened = await freshModule();
  assert.equal(reopened.domainCatalogFresh(), true);
  assert.equal(reopened.cachedDomains().zones[0].zone.name, "example.org");
});

test("stale updates preserve records through failure, reopening, and manual refresh", async () => {
  snapshots.clear();
  const cache = await freshModule();
  await cache.loadDomains(async () => ({ ...copy(), at: Date.now() - cache.catalogLifetime - 1 }));
  assert.equal(cache.domainCatalogFresh(), false);
  await assert.rejects(cache.loadDomains(async previous => {
    assert.equal(previous.zones.length, 1);
    throw new Error("offline");
  }), /offline/);
  assert.equal(cache.cachedDomains().zones.length, 1);
  await cache.loadDomains(async () => copy());
  cache.invalidateDomainCatalog();
  const reopened = await freshModule();
  assert.equal(reopened.domainCatalogFresh(), false);
  assert.equal(reopened.cachedDomains().zones.length, 1);
});

test("disconnect discards on-disk data and a late response from the old account", async () => {
  snapshots.clear();
  const cache = await freshModule();
  await cache.loadDomains(async () => copy());
  cache.invalidateDomainCatalog();
  let finish;
  const old = cache.loadDomains(() => new Promise(resolve => { finish = resolve; }));
  cache.invalidateDomainCatalog(true);
  finish(copy());
  assert.equal((await old).zones.length, 0);
  assert.equal((await freshModule()).cachedDomains().zones.length, 0);
});
