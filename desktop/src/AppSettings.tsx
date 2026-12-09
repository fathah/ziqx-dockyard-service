import { useEffect, useState } from "react";
import { Cloud, KeyRound, LockKeyhole } from "lucide-react";
import {
  jevSettings,
  r2Settings,
  testR2Connection,
  type R2Destination,
} from "./api";
import Button from "./Button";
import Dialog from "./Dialog";
import { ProjectNameBackup } from "./ProjectPreferences";
import "./AppSettings.css";

export default function AppSettings({
  enabled,
  close,
  configureR2 = false,
}: {
  enabled: boolean;
  close: () => void;
  configureR2?: boolean;
}) {
  const [jev, setJev] = useState<boolean>();
  const [r2, setR2] = useState<R2Destination | null>();
  const [editing, setEditing] = useState(configureR2);
  const [account, setAccount] = useState("");
  const [bucket, setBucket] = useState("");
  const [keyId, setKeyId] = useState("");
  const [busy, setBusy] = useState("");
  const [testResult, setTestResult] = useState("");
  const [removing, setRemoving] = useState("");
  const [errors, setErrors] = useState<Record<string, string>>({});
  const [attempt, setAttempt] = useState(0);
  useEffect(() => {
    let active = true;
    if (enabled) {
      setErrors({});
      const failed = (provider: string, e: unknown) => {
        if (active) setErrors((old) => ({ ...old, [provider]: String(e) }));
      };
      jevSettings("status").then(
        (v) => {
          if (active) setJev(v);
        },
        (e) => failed("jev", e),
      );
      r2Settings("status").then(
        (v) => {
          if (active) {
            setR2(v);
            setAccount(v?.account_id ?? "");
            setBucket(v?.bucket ?? "");
          }
        },
        (e) => failed("r2", e),
      );
    }
    return () => {
      active = false;
    };
  }, [enabled, attempt]);

  async function change(provider: "jev" | "r2", action: "save" | "remove") {
    if (!enabled || busy) return;
    setBusy(provider);
    if (provider === "r2") setTestResult("");
    setErrors((old) => ({ ...old, [provider]: "" }));
    try {
      if (provider === "jev") setJev(await jevSettings(action));
      else {
        const result = await r2Settings(
          action,
          action === "save"
            ? { account_id: account.trim(), bucket: bucket.trim() }
            : undefined,
          action === "save" ? keyId.trim() : undefined,
        );
        setR2(result);
        setAccount(result?.account_id ?? "");
        setBucket(result?.bucket ?? "");
        setKeyId("");
        setEditing(false);
      }
      setRemoving("");
    } catch (e) {
      setErrors((old) => ({ ...old, [provider]: String(e) }));
    } finally {
      setBusy("");
    }
  }

  async function testConnection() {
    if (!enabled || !r2 || busy) return;
    setBusy("test");
    setTestResult("");
    setErrors((old) => ({ ...old, r2: "" }));
    try {
      const result = await testR2Connection(r2);
      setTestResult(
        result.remaining_object
          ? `Upload verified for ${r2.bucket}. Cleanup failed. The test object is at ${result.remaining_object}.`
          : `Upload verified for ${r2.bucket}. The test file was removed.`,
      );
    } catch (e) {
      setErrors((old) => ({ ...old, r2: String(e) }));
    } finally {
      setBusy("");
    }
  }

  function actions(provider: "jev" | "r2", saved: boolean | undefined) {
    if (!enabled) return null;
    if (saved === undefined)
      return errors[provider] ? (
        <Button
          className="button small"
          onClick={() => setAttempt((n) => n + 1)}
        >
          Retry Keychain check
        </Button>
      ) : (
        <span role="status">Checking Keychain…</span>
      );
    if (removing === provider)
      return (
        <div className="settings-actions">
          <span>
            Remove {provider === "r2" ? "R2 credentials" : "the Jev key"} from
            this Mac?
          </span>
          <Button
            className="button small"
            disabled={!!busy}
            onClick={() => setRemoving("")}
          >
            Cancel
          </Button>
          <Button
            className="button small danger"
            disabled={!!busy}
            onClick={() => void change(provider, "remove")}
          >
            Remove
          </Button>
        </div>
      );
    if (provider === "r2" && editing)
      return (
        <form
          className="settings-form"
          onSubmit={(e) => {
            e.preventDefault();
            void change("r2", "save");
          }}
        >
          <label>
            Cloudflare account ID
            <input
              required
              maxLength={32}
              pattern="[0-9a-fA-F]{32}"
              placeholder="32-character account ID"
              autoComplete="off"
              value={account}
              onChange={(e) => setAccount(e.target.value)}
            />
          </label>
          <label>
            Bucket name
            <input
              required
              minLength={3}
              maxLength={63}
              placeholder="my-database-backups"
              value={bucket}
              onChange={(e) => setBucket(e.target.value)}
            />
          </label>
          <label>
            Access key ID
            <input
              required
              pattern="[0-9a-fA-F]{32}"
              maxLength={32}
              autoComplete="off"
              value={keyId}
              onChange={(e) => setKeyId(e.target.value)}
            />
          </label>
          <p>
            Use an R2 key with Object Read &amp; Write access to this bucket.
            Enter the secret access key in the next Mac prompt.
          </p>
          <div className="settings-actions">
            <Button
              className="button primary small"
              disabled={!!busy}
              type="submit"
            >
              {busy ? "Saving…" : "Continue"}
            </Button>
            <Button
              className="button small"
              disabled={!!busy}
              type="button"
              onClick={() => {
                setEditing(false);
                setKeyId("");
              }}
            >
              Cancel
            </Button>
          </div>
        </form>
      );
    return (
      <div className="settings-actions">
        <Button
          className="button small"
          disabled={!!busy}
          onClick={() => {
            setRemoving("");
            if (provider === "jev") void change("jev", "save");
            else {
              setEditing(true);
              setAccount(r2?.account_id ?? "");
              setBucket(r2?.bucket ?? "");
            }
          }}
        >
          {busy === provider
            ? "Waiting for Mac…"
            : provider === "jev"
              ? saved
                ? "Replace API key"
                : "Add API key"
              : saved
                ? "Edit destination"
                : "Set up R2"}
        </Button>
        {provider === "r2" && saved && (
          <Button
            className="button small"
            disabled={!!busy}
            onClick={() => void testConnection()}
          >
            {busy === "test" ? "Testing connection…" : "Test connection"}
          </Button>
        )}
        {saved && (
          <Button
            className="text-button"
            disabled={!!busy}
            onClick={() => setRemoving(provider)}
          >
            Remove
          </Button>
        )}
      </div>
    );
  }

  if (enabled && editing) {
    return (
      <Dialog
        title={r2 ? "Edit backup destination" : "Set up Cloudflare R2"}
        subtitle={<p>Choose the bucket for your PostgreSQL backups.</p>}
        className="integrations-dialog"
        close={close}
        busy={!!busy}
      >
        {actions("r2", r2 === undefined ? undefined : !!r2)}
        {errors.r2 && (
          <p className="alert error" role="alert">
            {errors.r2}
          </p>
        )}
        <footer>
          <LockKeyhole size={13} />
          Credentials are stored in this Mac’s Keychain.
        </footer>
      </Dialog>
    );
  }

  return (
    <Dialog
      title="Settings"
      className="integrations-dialog"
      close={close}
      busy={!!busy}
      subtitle={<p>Manage integrations for all projects on this Mac.</p>}
    >
      {(["jev", "r2"] as const).map((provider) => {
        const isR2 = provider === "r2";
        const saved = isR2 ? (r2 === undefined ? undefined : !!r2) : jev;
        return (
          <section
            key={provider}
            className="integration"
            aria-label={isR2 ? "Cloudflare R2" : "Jev"}
          >
            <div className="integration-heading">
              <span
                className={isR2 ? "integration-icon r2" : "integration-icon"}
              >
                {isR2 ? <Cloud size={19} /> : <KeyRound size={18} />}
              </span>
              <div>
                <h3>{isR2 ? "Cloudflare R2" : "Jev"}</h3>
                <p>{isR2 ? "Database backups" : "Database detection"}</p>
              </div>
              {enabled && saved !== undefined && (
                <span
                  className={"integration-state" + (saved ? " configured" : "")}
                >
                  {saved ? "Configured" : "Not set up"}
                </span>
              )}
            </div>
            <p>
              {isR2 ? (
                r2 ? (
                  <>
                    Backup bucket <code>{r2.bucket}</code>
                  </>
                ) : (
                  "Save PostgreSQL dumps to your own R2 bucket."
                )
              ) : (
                "Use your TypeSafe API key to identify a project’s database."
              )}
            </p>
            {actions(provider, saved)}
            {isR2 && testResult && <p role="status">{testResult}</p>}
            {errors[provider] && (
              <p role="alert" className="alert error">
                {errors[provider]}
              </p>
            )}
          </section>
        );
      })}
      {enabled && <ProjectNameBackup />}
      <footer>
        <LockKeyhole size={13} />
        {enabled
          ? "Credentials are stored in this Mac’s Keychain."
          : "Unlock Dockyard Desktop to manage credentials."}
      </footer>
    </Dialog>
  );
}
