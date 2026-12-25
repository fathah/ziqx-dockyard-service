import assert from "node:assert/strict";
import test from "node:test";
import { createProcessCache } from "../src/processCache.ts";

test("process readings load on demand, share a pending request and refresh on reopen", async () => {
  const calls = [];
  const cache = createProcessCache(() => {
    const request = Promise.withResolvers();
    calls.push(request);
    return request.promise;
  });
  assert.equal(calls.length, 0);
  assert.equal(cache.current(), undefined);
  const opening = cache.refresh();
  assert.equal(cache.refresh(), opening);
  assert.equal(calls.length, 1);
  const first = { sampled_at: "2026-12-25T12:00:00Z", cpu: [{ pid: 31 }], memory: [{ pid: 42 }] };
  calls[0].resolve(first);
  assert.equal(await opening, first);

  const reopening = cache.refresh();
  assert.equal(calls.length, 2);
  assert.equal(cache.current(), first);
  const next = { ...first, sampled_at: "2026-12-25T12:05:00Z", cpu: [{ pid: 42 }] };
  calls[1].resolve(next);
  await reopening;
  assert.equal(cache.current(), next);
});

test("a failed refresh retains the sample and permits retry without leaking across sessions", async () => {
  const old = { cpu: [], memory: [], sampled_at: "2026-12-25T12:00:00Z" };
  const next = { ...old, sampled_at: "2026-12-25T12:06:00Z" };
  let count = 0;
  const cache = createProcessCache(async () => {
    count++;
    if (count === 2) throw new Error("offline");
    return count === 1 ? old : next;
  });
  await cache.refresh();
  await assert.rejects(cache.refresh(), /offline/);
  assert.equal(cache.current(), old);
  const otherServer = createProcessCache(async () => next);
  assert.equal(otherServer.current(), undefined);
  await cache.refresh();
  assert.equal(cache.current(), next);
  assert.equal(otherServer.current(), undefined);
});
