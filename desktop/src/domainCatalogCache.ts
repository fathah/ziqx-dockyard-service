import type { Provider, ZoneCopy } from "./domainInventory";

export type DomainCatalog = {
  providers: Provider[];
  zones: ZoneCopy[];
  errors: string[];
  at?: number;
};

const storageKey = "dockyard.domain-catalog.v1";
export const catalogLifetime = 5 * 60_000;
export const emptyCatalog: DomainCatalog = { providers: [], zones: [], errors: [] };
let current: DomainCatalog | undefined;
let stale = false;
let pending: Promise<DomainCatalog> | undefined;

export function cachedDomains(): DomainCatalog {
  if (current) return current;
  try {
    const value = JSON.parse(localStorage.getItem(storageKey) ?? "null");
    if (value && Number.isSafeInteger(value.at) && Array.isArray(value.providers) &&
        Array.isArray(value.zones) && value.zones.every((entry: ZoneCopy) =>
          entry?.zone?.name && entry.zone.id && entry.provider?.id && Array.isArray(entry.records) &&
          entry.records.every(r => typeof r?.name === "string" && typeof r.content === "string" && typeof r.type === "string"))) {
      current = { providers: value.providers, zones: value.zones, at: value.at, errors: [] };
      stale = value.stale === true;
    }
  } catch { /* Local storage can be unavailable or full. */ }
  return current ?? emptyCatalog;
}

export function invalidateDomainCatalog(disconnect = false) {
  const previous = cachedDomains();
  pending = undefined;
  stale = true;
  if (disconnect) {
    current = emptyCatalog;
    try { localStorage.removeItem(storageKey); } catch { /* The in-memory cache still works. */ }
  } else if (previous.at) {
    try { localStorage.setItem(storageKey, JSON.stringify({ ...previous, stale: true })); } catch { /* Keep in memory. */ }
  }
}

export function domainCatalogFresh() {
  const snapshot = cachedDomains();
  const age = Date.now() - (snapshot.at ?? 0);
  return !stale && !!snapshot.at && age >= 0 && age < catalogLifetime &&
    !snapshot.errors.length && !snapshot.zones.some(z => z.error);
}

export function loadDomains(read: (previous: DomainCatalog) => Promise<DomainCatalog>): Promise<DomainCatalog> {
  const previous = cachedDomains();
  if (pending) return pending;
  if (domainCatalogFresh()) return Promise.resolve(previous);
  const task = read(previous).then(snapshot => {
    if (pending !== task) return cachedDomains();
    current = snapshot;
    stale = false;
    if (!snapshot.errors.length && !snapshot.zones.some(z => z.error)) {
      try { localStorage.setItem(storageKey, JSON.stringify(snapshot)); } catch { /* Keep in memory. */ }
    }
    return snapshot;
  }).finally(() => { if (pending === task) pending = undefined; });
  pending = task;
  return task;
}
