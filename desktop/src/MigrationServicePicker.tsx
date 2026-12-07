import { Box, Database, Globe } from "lucide-react";
import type { Project, Service } from "./types";

export function isMongoImage(image = "") {
  return image.split("@")[0].split("/").pop()?.split(":")[0] === "mongo";
}

export function isPostgresImage(image = "") {
  const repository = image.split("@")[0].split("/").pop()?.split(":")[0];
  return [
    "postgres",
    "postgresql",
    "postgis",
    "pgvector",
    "timescaledb",
  ].includes(repository ?? "");
}

export function routedService(project: Project): string | undefined {
  const routes = new Set(
    [
      project.published_route?.service,
      project.route_service,
      ...(project.service_routes ?? []).map((route) => route.service),
    ].filter(Boolean),
  );
  if (routes.size === 1) return [...routes][0];
}

export default function MigrationServicePicker({
  services,
  value,
  routed,
  onChange,
  disabled,
  volumes,
}: {
  services: Service[] | null;
  value: string;
  routed?: string;
  onChange: (name: string) => void;
  disabled: boolean;
  volumes: boolean;
}) {
  if (!services)
    return (
      <p role="status">Loading services from the active Compose release…</p>
    );
  if (!services.length)
    return <p>No services are available in this release.</p>;
  return (
    <fieldset className="migration-services" disabled={disabled}>
      <legend>
        {volumes
          ? "Which service owns the files?"
          : "Which service are you preparing?"}
      </legend>
      <div>
        {services.map((entry) => {
          const mongo = isMongoImage(entry.image);
          const database = mongo || isPostgresImage(entry.image);
          const Icon = database
            ? Database
            : entry.name === routed
              ? Globe
              : Box;
          return (
            <label
              key={entry.name}
              className={value === entry.name ? "selected" : ""}
            >
              <input
                type="radio"
                name={volumes ? "volume-owner" : "file-service"}
                value={entry.name}
                checked={value === entry.name}
                onChange={() => onChange(entry.name)}
              />
              <Icon size={17} aria-hidden="true" />
              <span>
                <strong>{entry.name}</strong>
                <small>
                  {database
                    ? mongo
                      ? "MongoDB database"
                      : "PostgreSQL database"
                    : entry.name === routed
                      ? "Serves application traffic"
                      : entry.image || "Compose service"}
                </small>
              </span>
            </label>
          );
        })}
      </div>
    </fieldset>
  );
}
