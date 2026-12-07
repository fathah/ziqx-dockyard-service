import React from "react";
import { createRoot } from "react-dom/client";
import { mockIPC } from "@tauri-apps/api/mocks";
import LocalManagementReview from "../src/LocalManagementReview";
import type { Inventory } from "../src/types";
import "../src/style.css";
import "../src/macos.css";

const missing = ["drive-billing-cron", "ziqxcoreweb"];
if (new URLSearchParams(location.search).has("long")) {
  missing.push("accounting-reconciliation-worker-with-a-long-service-name");
}
const present = ["mongo"];
const project: Inventory["projects"][number] = {
  id: "fixture", name: "ziqx-core-web", environment: "production",
  managed: false, present: true, compose_files: ["compose.yaml"], warnings: [],
  services: [...missing, ...present].map(name => ({
    name, published_ports: [], image: name === "mongo" ? "mongo:7" : "example/web:1",
  })),
};

mockIPC((command, args) => {
  if (command === "read_api") {
    return {
      project_id: project.id, strategy: "adopt_in_place", execution_available: false,
      checks: [{ code: "MIGRATION_SERVICE_MISMATCH", status: "blocked" }],
    };
  }
  if (command === "database_browser_helper") return { state: "ready" };
  if (command === "migration_prepare_app") {
    const name = (args as { approval: string | null }).approval;
    if (name) {
      if (!missing.includes(name)) throw new Error("Unknown fixture service");
      missing.splice(missing.indexOf(name), 1);
      present.push(name);
    }
    return {
      folder: "/docker/fixture", present, missing, prepared: name ?? "",
      options: missing.map(service => ({ service, image: "example/web:1", token: service })),
    };
  }
  throw new Error("Unexpected fixture command " + command);
});

createRoot(document.getElementById("root")!).render(
  <LocalManagementReview project={project} serverName="Ziqx Server" serverAccount="fixture"
    preview={false} close={() => {}} openServerDetails={() => {}} perform={async () => {}} />,
);
