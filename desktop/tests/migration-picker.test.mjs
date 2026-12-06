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
