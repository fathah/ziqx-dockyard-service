import { useEffect, useId, useRef, useState } from "react";
import {
  Box,
  Check,
  ChevronDown,
  CircleAlert,
  CircleDashed,
  Database,
  LoaderCircle,
  Plus,
  Terminal,
} from "lucide-react";
import Button from "./Button";
import * as api from "./api";
import { isPostgresImage } from "./MigrationServicePicker";
import type { Inventory } from "./types";

const reviewReason = {
  image: "The Compose image differs from the active release. Check the image and tag in the project folder.",
  environment: "The app’s environment differs from its source release. Check the project’s .env and service env_file.",
  storage: "This service mounts persistent storage. Copy its data from the source project’s Migrate tab before creating the container.",
  compose: "This service needs Compose settings outside automatic preparation. Review its service definition on the destination.",
};
type Services = Inventory["projects"][number]["services"];
type Check =
  | { kind: "checking" }
  | { kind: "helper" }
  | { kind: "plan"; plan: api.AppPreparation }
  | { kind: "error"; message: string; image?: string };

export function DestinationServices({
  plan,
  services,
  selected,
  select,
  busy,
}: {
  plan: api.AppPreparation;
  services: Services;
  selected: string;
  select: (name: string) => void;
  busy: boolean;
}) {
  const radioGroup = useId();
  const rows = [
    ...plan.missing.map((name) => ({ name, present: false })),
    ...plan.present.map((name) => ({ name, present: true })),
  ];
  return (
    <ul className="destination-services" aria-label="Containers on this server">
      {rows.map(({ name, present }) => {
        const option = plan.options.find((o) => o.service === name);
        const image =
          option?.image ?? services.find((s) => s.name === name)?.image;
        const Icon = isPostgresImage(image) ? Database : Box;
        const StateIcon = present ? Check : option ? CircleDashed : CircleAlert;
        const state = present ? "present" : option ? "missing" : "blocked";
        const identity = (
          <>
            <span className="destination-service-icon">
              <Icon size={17} aria-hidden="true" />
            </span>
            <strong>{name}</strong>
          </>
        );
        return (
          <li key={name}>
            {option && plan.options.length > 1 ? (
              <label className="destination-service-name">
                <input
                  type="radio"
                  name={radioGroup}
                  checked={selected === name}
                  onChange={() => select(name)}
                  disabled={busy}
                />
                {identity}
              </label>
            ) : (
              <span className="destination-service-name">{identity}</span>
            )}
            <span className="destination-state" data-state={state}>
              <StateIcon size={13} aria-hidden="true" />
              {present ? "Present" : option ? "To create" : "Needs review"}
            </span>
            {!present && !option && plan.blocked?.[name] && (
              <p className="destination-review-reason">{reviewReason[plan.blocked[name]]}</p>
            )}
          </li>
        );
      })}
    </ul>
  );
}

export default function PrepareAppContainer({
  account,
  project,
  services,
  busy,
  setBusy,
  prepared,
  recheck,
  browseDatabases,
}: {
  account: string;
  project: string;
  services: Services;
  busy: boolean;
  setBusy: (value: boolean) => void;
  prepared: (name: string) => void;
  recheck: () => void;
  browseDatabases?: () => void;
}) {
  const [check, setCheck] = useState<Check>({ kind: "checking" });
  const [selection, setSelection] = useState("");
  const [terminalError, setTerminalError] = useState("");
  const [details, setDetails] = useState(false);
  const detailId = useId();
  const active = useRef(false);
  useEffect(() => {
    active.current = true;
    let current = true;
    // Opening the project review requests inspection only. Installation and
    // container creation have separate, explicit actions.
    async function inspect() {
      await Promise.resolve();
      if (!current) return;
      try {
        const helper = await api.browserHelper(account);
        if (!current) return;
        if (helper.state !== "ready") {
          setCheck({ kind: "helper" });
          return;
        }
        const plan = await api.prepareAppContainer(account, project);
        if (current) setCheck({ kind: "plan", plan });
      } catch (e) {
        if (current) setCheck({ kind: "error", message: String(e) });
      }
    }
    void inspect();
    return () => {
      current = false;
      active.current = false;
    };
  }, [account, project]);

  const plan = check.kind === "plan" ? check.plan : undefined;
  const option =
    plan?.options.length === 1
      ? plan.options[0]
      : plan?.options.find((o) => o.service === selection);

  async function install() {
    setBusy(true);
    try {
      const helper = await api.browserHelper(account, true);
      if (!active.current) return;
      if (helper.state !== "ready") {
        setCheck({
          kind: "error",
          message:
            "The migration helper is still unavailable. Check the server connection and try again.",
        });
        return;
      }
      const next = await api.prepareAppContainer(account, project);
      if (active.current) setCheck({ kind: "plan", plan: next });
    } catch (e) {
      if (active.current) setCheck({ kind: "error", message: String(e) });
    } finally {
      if (active.current) setBusy(false);
    }
  }

  async function create() {
    if (!option || busy) return;
    setBusy(true);
    try {
      const result = await api.prepareAppContainer(
        account,
        project,
        option.token,
      );
      if (active.current) prepared(result.prepared);
    } catch (e) {
      // The native confirmation was dismissed before writing. The next attempt
      // will still obtain and compare a fresh reviewed token on the server.
      if (active.current && String(e) !== "Preparation cancelled.") {
        const message = String(e);
        setCheck({ kind: "error", message, image: message.includes("could not pull or inspect") ? option.image : undefined });
      }
    } finally {
      if (active.current) setBusy(false);
    }
  }

  return (
    <>
      <div
        className="project-review-body"
        aria-busy={check.kind === "checking"}
      >
        {check.kind === "checking" && <p role="status">Checking containers…</p>}
        {check.kind === "helper" && (
          <p>Install the migration helper to check this server’s containers.</p>
        )}
        {check.kind === "error" && (
          <p className="project-review-issue" role="alert">
            {check.message}
          </p>
        )}
        {check.kind === "error" && check.image && (
          <div className="project-review-details">
            <code>{check.image}</code>
            {check.image.startsWith("ghcr.io/") && (
              <details>
                <summary>GitHub Packages access</summary>
                <p>In the server’s root terminal, run <code>docker login ghcr.io -u YOUR_GITHUB_USERNAME</code>. At the password prompt, paste a classic token with <code>read:packages</code>.</p>
              </details>
            )}
          </div>
        )}
        {terminalError && <p role="alert">{terminalError}</p>}
        {plan && (
          <>
            <DestinationServices
              plan={plan}
              services={services}
              selected={selection}
              select={setSelection}
              busy={busy}
            />
            {plan.options.length ? (
              <p className="project-review-hint">
                {plan.options.length > 1 && !option
                  ? "Choose an app to create. "
                  : ""}
                The app stays stopped while you finish syncing data.
              </p>
            ) : plan.missing.length === 0 ? (
              <p className="project-review-hint">All containers are present. Recheck the project to enable management.</p>
            ) : <p className="project-review-hint">Project folder <code>{plan.folder}</code></p>}
            <div
              hidden={!details}
              id={detailId}
              className="project-review-details"
            >
              <dl>
                <div>
                  <dt>Project folder</dt>
                  <dd>
                    <code>{plan.folder}</code>
                  </dd>
                </div>
                {(option ? [option] : plan.options).map((o) => (
                  <div key={o.service}>
                    <dt>{o.service} image</dt>
                    <dd>
                      <code>{o.image}</code>
                    </dd>
                  </div>
                ))}
              </dl>
              {browseDatabases && (
                <Button
                  type="button"
                  className="text-button"
                  onClick={browseDatabases}
                  disabled={busy}
                >
                  <Database size={14} /> Browse databases
                </Button>
              )}
            </div>
          </>
        )}
      </div>
      {check.kind !== "checking" && (
        <footer className="project-review-footer">
          {plan && (
            <Button
              type="button"
              className="text-button project-review-disclosure"
              aria-expanded={details}
              aria-controls={detailId}
              disabled={busy}
              onClick={() => setDetails(!details)}
            >
              Details <ChevronDown size={13} />
            </Button>
          )}
          {(check.kind === "error" || (plan && !plan.options.length && plan.missing.length > 0)) && (
            <Button className="button" disabled={busy} onClick={() => {
              setTerminalError("");
              void api.openTerminalWindow(account).catch(e => setTerminalError(String(e)));
            }}><Terminal size={15} /> Open server terminal</Button>
          )}
          {check.kind === "helper" ? (
            <Button
              className="button primary"
              disabled={busy}
              onClick={() => void install()}
            >
              {busy ? "Setting up…" : "Install migration helper"}
            </Button>
          ) : plan?.options.length ? (
            <Button
              className="button primary"
              disabled={busy || !option}
              onClick={() => void create()}
            >
              {busy ? <LoaderCircle size={15} /> : <Plus size={15} />}
              {busy
                ? "Creating container…"
                : option
                  ? "Create " + option.service + " container"
                  : "Create container"}
            </Button>
          ) : (
            <Button className="button" disabled={busy} onClick={recheck}>
              Check again
            </Button>
          )}
        </footer>
      )}
    </>
  );
}
