import assert from "node:assert/strict";
import test from "node:test";
import React from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { createServer } from "vite";

test("migration labels the Compose database and suggests only an unambiguous application route", async () => {
  const vite = await createServer({
    server: { middlewareMode: true, hmr: false, ws: false },
    appType: "custom",
  });
  try {
    const { default: Picker, routedService } = await vite.ssrLoadModule(
      "/src/MigrationServicePicker.tsx",
    );
    assert.equal(routedService({}), undefined);
    assert.equal(
      routedService({
        route_service: "cartex",
        published_route: { service: "cartex" },
      }),
      "cartex",
    );
    assert.equal(
      routedService({
        service_routes: [{ service: "cartex" }, { service: "api" }],
      }),
      undefined,
    );
    const html = renderToStaticMarkup(
      React.createElement(Picker, {
        services: [
          { name: "cartex", image: "registry.example/cartex:1" },
          {
            name: "store",
            image: "registry.example:5000/team/postgres:16@sha256:abcd",
          },
        ],
        value: "cartex",
        routed: "cartex",
        disabled: false,
        volumes: false,
        onChange() {},
      }),
    );
    assert.match(html, /Serves application traffic/);
    assert.match(html, /PostgreSQL database/);
    assert.match(html, /type="radio"/);
  } finally {
    await vite.close();
  }
});

test("database copies pause for empty tables and recognize large-object data", async () => {
  const vite = await createServer({
    server: { middlewareMode: true, hmr: false, ws: false },
    appType: "custom",
  });
  try {
    const { default: DatabaseMigration, emptySnapshot } = await vite.ssrLoadModule("/src/MigrationDatabases.tsx");
    assert.equal(emptySnapshot({ tables: 0, rows: 0, large_objects: 0 }), true);
    assert.equal(emptySnapshot({ tables: 4, rows: 0, large_objects: 0 }), true);
    assert.equal(emptySnapshot({ tables: 0, rows: 0, large_objects: 1 }), false);
    assert.equal(emptySnapshot({ tables: 1, rows: 1, large_objects: 0 }), false);
    const html = renderToStaticMarkup(React.createElement(DatabaseMigration, {
      selection: {serverAccount: "source", destinationId: "destination", project: "billing"},
      projectName: "Billing", service: "web", source: "Old VPS", destination: "New VPS",
      ready: true, busy: false, setBusy() {},
    }));
    assert.match(html, /Find my database/);
    assert.match(html, /Choose manually/);
    assert.doesNotMatch(html, /Finish copy to|Sync newer writes|Database copied and verified/);
  } finally {
    await vite.close();
  }
});
