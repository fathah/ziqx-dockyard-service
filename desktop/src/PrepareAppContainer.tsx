import { useState } from "react";
import Button from "./Button";
import * as api from "./api";

export default function PrepareAppContainer({
  account,
  server,
  project,
  busy,
  setBusy,
  prepared,
}: {
  account: string;
  server: string;
  project: string;
  busy: boolean;
  setBusy: (value: boolean) => void;
  prepared: (name: string) => void;
}) {
  const [plan, setPlan] = useState<api.AppPreparation | null>(null);
  const [needsHelper, setNeedsHelper] = useState(false);
  const [error, setError] = useState("");
  async function review(install = false) {
    setBusy(true);
    setError("");
    setPlan(null);
    try {
      const helper = await api.browserHelper(account, install);
      setNeedsHelper(helper.state !== "ready");
      if (helper.state === "ready")
        setPlan(await api.prepareAppContainer(account, project));
    } catch (e) {
      setError(String(e));
    } finally {
      setBusy(false);
    }
  }
  async function create(token: string) {
    setBusy(true);
    setError("");
    try {
      const result = await api.prepareAppContainer(account, project, token);
      prepared(result.prepared);
    } catch (e) {
      setError(String(e));
      setPlan(null);
    } finally {
      setBusy(false);
    }
  }
  return (
    <section aria-label="Prepare the destination app">
      <h3>Prepare the app on {server}</h3>
      <p>
        Use the copied Compose and environment files to create the app. It stays
        stopped while you finish syncing data.
      </p>
      {plan && (
        <>
          <dl>
            <div>
              <dt>Already on {server}</dt>
              <dd>{plan.present.join(", ")}</dd>
            </div>
            <div>
              <dt>Still to create</dt>
              <dd>{plan.missing.join(", ") || "None"}</dd>
            </div>
          </dl>
          {plan.options.map((o) => (
            <div className="controls" key={o.service}>
              <Button
                type="button"
                className="button primary"
                disabled={busy}
                onClick={() => void create(o.token)}
              >
                Prepare {o.service} stopped
              </Button>
              <code>{o.image}</code>
            </div>
          ))}
          {plan.missing.some(
            (s) => !plan.options.some((o) => o.service === s),
          ) && (
            <p>
              Review the storage and Compose settings for{" "}
              <strong>
                {plan.missing
                  .filter((s) => !plan.options.some((o) => o.service === s))
                  .join(", ")}
              </strong>{" "}
              before creating it.
            </p>
          )}
        </>
      )}
      {needsHelper && (
        <p>
          This server needs the bundled migration helper to review its
          containers.
        </p>
      )}
      {error && (
        <p className="alert error" role="alert">
          {error}
        </p>
      )}
      {!plan && (
        <Button
          type="button"
          className="button primary"
          disabled={busy}
          onClick={() => void review(needsHelper)}
        >
          {busy
            ? "Checking destination…"
            : needsHelper
              ? "Set up helper and review"
              : "Review missing app container"}
        </Button>
      )}
    </section>
  );
}
