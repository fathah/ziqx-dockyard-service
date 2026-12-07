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
      ready: true, busy: false, setBusy() {}, openSettings() {},
    }));
    assert.match(html, /Find my database/);
    assert.match(html, /Choose manually/);
    assert.match(html, /Jev settings/);
    assert.doesNotMatch(html, /Set or replace Jev key/);
    assert.doesNotMatch(html, /Finish copy to|Sync newer writes|Database copied and verified/);
  } finally {
    await vite.close();
  }
});

test("the project Migrate tab pins the project and lists only other ready servers", async () => {
  const vite = await createServer({
    server: { middlewareMode: true, hmr: false, ws: false },
    appType: "custom",
  });
  try {
    const { default: Migration } = await vite.ssrLoadModule("/src/ServerMigration.tsx");
    const source = { name: "Old VPS", server_id: "old" };
    const props = {
      source, activeServer: "source", openSettings() {},
      servers: [
        { id: "source", profile: source },
        { id: "destination", profile: { name: "New VPS" } },
        { id: "pending", profile: { name: "Pending VPS" }, setup_id: "unfinished" },
      ],
    };
    const currentProject = { id: "cartex-id", app_id: "cartex-demo", active_slot: "blue", slots: { blue: { id: "current" } } };
    const html = renderToStaticMarkup(React.createElement(Migration, { ...props, currentProject }));
    assert.match(html, /Migrate cartex-demo/);
    assert.match(html, /option value="destination"/);
    assert.doesNotMatch(html, /role="combobox"|option value="(?:source|pending)"|Copy and verify files/);
    const full = renderToStaticMarkup(React.createElement(Migration, props));
    assert.match(full, /role="combobox"/);
  } finally {
    await vite.close();
  }
});

test("database browsing and migration are project sections", async () => {
  const vite = await createServer({ server: { middlewareMode: true, hmr: false, ws: false }, appType: "custom" });
  try {
    const { default: Tabs } = await vite.ssrLoadModule("/src/ServerDetailsTabs.tsx");
    const html = renderToStaticMarkup(React.createElement(Tabs, {}));
    assert.match(html, /id="[^"]*-connection-tab"[^>]*aria-selected="true"/);
    assert.doesNotMatch(html, /(?:migration|databases)-tab/);
    const { ProjectDetail } = await vite.ssrLoadModule("/src/App.tsx");
    const project = {id:"shop-id", app_id:"shop", environment:"production", mode:"compose", state:"running", active_slot:"blue", slots:{blue:{id:"rel-id",port:1234}}, domains:[], releases:[]};
    const detail = renderToStaticMarkup(React.createElement(ProjectDetail, {project,preview:true,initialTab:"databases",databases:"Only shop databases"}));
    assert.match(detail, /Only shop databases/);
    assert.match(detail, />Migrate</);
  } finally { await vite.close(); }
});

test("the destination app requires a review before container preparation", async () => {
  const vite = await createServer({
    server: { middlewareMode: true, hmr: false, ws: false },
    appType: "custom",
  });
  try {
    const { default: Prepare, DestinationServices } = await vite.ssrLoadModule("/src/PrepareAppContainer.tsx");
    const props = { account: "destination", project: "existing-shop", services: [], busy: false, setBusy() {}, prepared() {}, recheck() {} };
    const html = renderToStaticMarkup(React.createElement(Prepare, props));
    assert.match(html, /Checking containers/);
    assert.doesNotMatch(html, /<button/);
    const plan = { blocked: {storage:"storage"}, present: ["postgres"], missing: ["web", "worker", "storage"], options: [
      {service: "web", image: "example/web:latest", token: "first"},
      {service: "worker", image: "example/worker:latest", token: "second"},
    ] };
    const list = renderToStaticMarkup(React.createElement(DestinationServices, {
      plan, services: [{name: "postgres", image: "postgres:17"}], selected: "worker", select() {}, busy: false,
    }));
    assert.match(list, /web<\/strong>.*?To create/s);
    assert.match(list, /storage<\/strong>.*?Needs review/s);
    assert.match(list, /postgres<\/strong>.*?Present/s);
    assert.match(list, /Copy its data from the source project/);
    assert.equal(list.match(/type="radio"/g)?.length, 2);
    assert.equal(list.match(/checked=""/g)?.length, 1);
    assert.doesNotMatch(list, /example\/web|first|second/);
  } finally {
    await vite.close();
  }
});
