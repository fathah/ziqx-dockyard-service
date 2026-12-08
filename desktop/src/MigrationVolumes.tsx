import { useState } from "react";
import Button from "./Button";
import * as api from "./api";

const exclusions: Record<string, string> = {
  mongo: "Use Copy MongoDB for this database volume",
  postgres: "Protected PostgreSQL data",
  shared: "Shared with another service, container, or mount",
  external_or_custom: "External volume, custom storage, or volume subpath",
  anonymous_or_unowned: "Dockyard could not establish Compose ownership",
  unowned: "Compose and Docker ownership do not match",
  not_mounted: "Declared in Compose with no matching active mount",
  mount_bind: "Host bind mount",
  mount_tmpfs: "Temporary in-memory mount",
};
function size(n: number) {
  const units = ["B", "KiB", "MiB", "GiB", "TiB"];
  let unit = 0;
  while (n >= 1024 && unit < units.length - 1) {
    n /= 1024;
    unit += 1;
  }
  return `${n.toLocaleString(undefined, { maximumFractionDigits: 1 })} ${units[unit]}`;
}

export default function MigrationVolumes({
  selection,
  destination,
  ready,
  busy,
  setBusy,
  onCheckProject,
}: {
  selection: api.VolumeSelection;
  destination: string;
  ready: boolean;
  busy: boolean;
  setBusy: (text: string) => void;
  onCheckProject: () => void;
}) {
  const [volumes, setVolumes] = useState<api.MigrationVolume[] | null>(null);
  const [results, setResults] = useState<
    Record<
      string,
      { receipt?: api.VolumeReceipt; error?: string; time?: string }
    >
  >({});
  const [error, setError] = useState("");
  const eligible = (volumes ?? []).filter((v) => v.token);
  async function inspect() {
    setError("");
    setResults({});
    setVolumes(null);
    setBusy("Checking volume ownership…");
    try {
      setVolumes((await api.migrationVolumePlan(selection)).volumes);
    } catch (cause) {
      setError(String(cause));
    } finally {
      setBusy("");
    }
  }
  async function run(items: api.MigrationVolume[], verifyOnly: boolean) {
    setError("");
    setResults((old) => {
      const current = { ...old };
      for (const v of items) if (v.token) delete current[v.token];
      return current;
    });
    try {
      for (const [index, v] of items.entries()) {
        const token = v.token;
        if (!token) continue;
        setBusy(`Checking ${v.name}…`);
        try {
          const receipt = await api.migrationVolumeCopy(
            selection,
            token,
            verifyOnly,
            (p) => {
              const messages = {
                scan: `Reading source volume ${v.name}…`,
                capture: `Reading source volume ${v.name}…`,
                direct_connect: `Connecting the source server to ${destination}…`,
                direct_transfer: `Sending ${v.name} directly to ${destination}…`,
                direct_bytes: `${size(p.bytes)} sent directly to ${destination}`,
                source_verify: `Rechecking ${v.name} for source changes…`,
                destination_verify: `Verifying ${v.name} on ${destination}…`,
              };
              setBusy(messages[p.phase]);
            },
          );
          setResults((old) => ({
            ...old,
            [token]: { receipt, time: new Date().toLocaleString() },
          }));
        } catch (cause) {
          setResults((old) => ({ ...old, [token]: { error: String(cause) } }));
          const remaining = items.length - index - 1;
          if (remaining)
            setError(
              `The batch stopped at ${v.name}. ${remaining} ${remaining === 1 ? "volume is" : "volumes are"} still pending.`,
            );
          break;
        }
      }
    } finally {
      setBusy("");
    }
  }
  return (
    <section className="migration-result" aria-label="Docker volumes">
      <div className="controls">
        <Button
          type="button"
          className={volumes === null ? "button primary" : "button small"}
          disabled={busy || !ready}
          onClick={() => void inspect()}
        >
          Inspect volumes
        </Button>
        {eligible.length > 1 && (
          <Button
            type="button"
            className="button primary"
            disabled={busy || !ready}
            onClick={() => void run(eligible, false)}
          >
            Copy and verify {eligible.length} volumes
          </Button>
        )}
      </div>
      {error && (
        <div className="migration-notice" role="alert">
          <strong>
            {volumes === null
              ? "Couldn’t inspect volumes for " + selection.service
              : "Volume copy stopped"}
          </strong>
          <p>{error}</p>
          {volumes === null && (
            <Button
              className="button small"
              disabled={busy}
              onClick={onCheckProject}
            >
              Check project and mounts
            </Button>
          )}
        </div>
      )}
      {volumes?.length === 0 && (
        <p role="status">{selection.service} has no Docker volumes to copy.</p>
      )}
      {eligible.length > 0 && (
        <p>
          The source server copies files directly to a detached volume on {destination}.
        </p>
      )}
      {volumes?.map((v) => {
        const result = v.token ? results[v.token] : undefined;
        return (
          <div
            className="migration-volume"
            key={JSON.stringify([v.name, v.targets])}
          >
            <h4>{v.name || v.targets[0]}</h4>
            {v.name && <div className="muted mono">{v.targets.join(", ")}</div>}
            {v.token ? (
              <div className="controls">
                <Button
                  type="button"
                  className="button"
                  disabled={busy || !ready}
                  onClick={() => void run([v], false)}
                >
                  Copy and verify volume
                </Button>
                <Button
                  type="button"
                  className="button"
                  disabled={busy || !ready}
                  onClick={() => void run([v], true)}
                >
                  Verify existing volume
                </Button>
              </div>
            ) : (
              <p>
                Excluded ·{" "}
                {exclusions[v.reason ?? ""] ?? "Unsupported mount type"}
              </p>
            )}
            {result?.error && (
              <p className="alert error" role="alert">
                {result.error}
              </p>
            )}
            {result?.receipt && (
              <div aria-live="polite">
                <p>
                  <strong>Verified on {destination}</strong> · {result.time}
                </p>
                <dl className="facts">
                  <dt>Staged Docker volume</dt>
                  <dd className="mono">{result.receipt.staged}</dd>
                  <dt>Verified contents</dt>
                  <dd>
                    {size(result.receipt.bytes)} ·{" "}
                    {result.receipt.entries.toLocaleString()} filesystem entries
                  </dd>
                  <dt>SHA-256</dt>
                  <dd className="mono">{result.receipt.digest}</dd>
                </dl>
              </div>
            )}
          </div>
        );
      })}
    </section>
  );
}
