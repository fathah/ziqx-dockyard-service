import { useEffect, useState } from "react";
import {
  ArrowDown,
  Box,
  Cpu,
  LoaderCircle,
  MemoryStick,
  RefreshCw,
} from "lucide-react";
import Dialog from "./Dialog";
import type { ProcessCache } from "./processCache";
import type { ProcessUsage } from "./types";
import "./ProcessDialog.css";

export type ProcessMetric = "cpu" | "memory";

const metrics = [
  { id: "cpu", label: "CPU", icon: Cpu },
  { id: "memory", label: "Memory", icon: MemoryStick },
] as const;

function memorySize(bytes: number) {
  if (!bytes) return "0 B";
  const unit = Math.min(4, Math.floor(Math.log2(bytes) / 10));
  const value = bytes / 1024 ** unit;
  return (
    value.toLocaleString(undefined, {
      maximumFractionDigits: value < 10 ? 2 : 1,
    }) +
    " " +
    ["B", "KiB", "MiB", "GiB", "TiB"][unit]
  );
}

function cpuShare(percent: number) {
  return percent > 0 && percent < 0.1 ? "<0.1%" : percent.toFixed(1) + "%";
}

function loadError(reason: unknown) {
  const error = String(reason);
  if (error.includes("HTTP_404"))
    return "Update the Dockyard agent in Server details → Updates to see processes.";
  if (error.includes("HTTP_403"))
    return "Viewing processes requires read access to all projects on this server.";
  if (error.includes("HTTP_429"))
    return "The server is busy. Try again in a moment.";
  if (error.includes("PROCESS_STATS_UNAVAILABLE"))
    return "The server couldn’t read process usage. Try again in a moment.";
  return "Couldn’t load processes. Check your server connection and try again.";
}

function ProcessTable({
  rows,
  metric,
}: {
  rows: ProcessUsage[];
  metric: ProcessMetric;
}) {
  const value = (row: ProcessUsage) =>
    metric === "cpu" ? row.cpu_percent : row.memory_bytes;
  const max = value(rows[0]);
  return (
    <div
      className="process-scroll"
      tabIndex={0}
      role="region"
      aria-label="Process rankings"
    >
      <table
        aria-label={`Processes by ${metric === "cpu" ? "CPU" : "memory"} usage`}
      >
        <thead>
          <tr>
            <th scope="col">Process</th>
            <th scope="col" className="process-pid">
              PID
            </th>
            {metrics.map(({ id, label }) => (
              <th
                key={id}
                scope="col"
                aria-sort={metric === id ? "descending" : undefined}
              >
                {metric === id && <ArrowDown size={13} aria-hidden="true" />}
                {label}
              </th>
            ))}
          </tr>
        </thead>
        <tbody>
          {rows.map((row) => (
            <tr key={row.pid}>
              <th scope="row">
                <bdi title={row.name}>{row.name || "Unnamed process"}</bdi>
                {row.container && (
                  <small title={row.container}>
                    <Box size={11} aria-hidden="true" />
                    <span>{row.container}</span>
                  </small>
                )}
                <small className="process-mobile-pid">PID {row.pid}</small>
              </th>
              <td className="process-pid">{row.pid}</td>
              {metrics.map(({ id }) => (
                <td key={id}>
                  <div
                    className={
                      metric === id ? "process-value ranked" : "process-value"
                    }
                  >
                    {metric === id && (
                      <span className="process-bar" aria-hidden="true">
                        <span
                          style={{ width: `${(value(row) / max) * 100}%` }}
                        />
                      </span>
                    )}
                    {id === "cpu"
                      ? cpuShare(row.cpu_percent)
                      : memorySize(row.memory_bytes)}
                  </div>
                </td>
              ))}
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

export default function ProcessDialog({
  cache,
  initialMetric,
  serverName,
  preview,
  close,
}: {
  cache: ProcessCache;
  initialMetric: ProcessMetric;
  serverName: string;
  preview: boolean;
  close: () => void;
}) {
  const [metric, setMetric] = useState(initialMetric);
  const [snapshot, setSnapshot] = useState(cache.current);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const [request, setRequest] = useState(0);

  useEffect(() => {
    let active = true;
    cache
      .refresh()
      .then((result) => {
        if (active) setSnapshot(result);
      })
      .catch((reason) => {
        if (active) setError(loadError(reason));
      })
      .finally(() => {
        if (active) setLoading(false);
      });
    return () => {
      active = false;
    };
  }, [cache, request]);

  const rows = snapshot?.[metric];
  const sampled = snapshot && new Date(snapshot.sampled_at);
  return (
    <Dialog
      className="process-dialog"
      title="Top processes"
      subtitle={
        <p>
          {serverName}
          {preview && " · Sample data"}
        </p>
      }
      close={close}
    >
      <div className="process-toolbar">
        <div
          className="pd-segments"
          role="group"
          aria-label="Rank processes by"
        >
          {metrics.map(({ id, label, icon: Icon }) => (
            <button
              type="button"
              key={id}
              aria-pressed={id === metric}
              onClick={() => setMetric(id)}
            >
              <Icon size={14} aria-hidden="true" />
              {label}
            </button>
          ))}
        </div>
        <div className="process-refresh">
          <small role="status">
            {sampled && (
              <>
                {loading || error ? "Cached" : "Sampled"}{" "}
                <time
                  dateTime={snapshot.sampled_at}
                  title={sampled.toLocaleString()}
                >
                  {sampled.toLocaleTimeString()}
                </time>
              </>
            )}
          </small>
          <button
            type="button"
            className="pd-btn compact"
            onClick={() => {
              setLoading(true);
              setError("");
              setRequest((n) => n + 1);
            }}
            disabled={loading}
          >
            <RefreshCw
              size={13}
              className={loading ? "spin" : ""}
              aria-hidden="true"
            />
            {loading
              ? snapshot
                ? "Refreshing…"
                : "Loading…"
              : error
                ? "Retry"
                : "Refresh"}
          </button>
        </div>
      </div>
      {error && (
        <p className="process-error" role="alert">
          {error}
        </p>
      )}
      {rows?.length ? (
        <ProcessTable key={metric} rows={rows} metric={metric} />
      ) : rows ? (
        <p className="process-empty" role="status">
          {metric === "cpu"
            ? "No CPU activity recorded during this sample."
            : "No resident memory recorded during this sample."}
        </p>
      ) : loading ? (
        <p className="process-empty" role="status">
          <LoaderCircle className="spin" size={18} aria-hidden="true" />
          Sampling server processes…
        </p>
      ) : null}
      {snapshot && (
        <p className="process-note">
          CPU shows the share of all cores. Memory shows resident RAM.
        </p>
      )}
    </Dialog>
  );
}
