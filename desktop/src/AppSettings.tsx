import { useEffect, useRef, useState } from "react";
import { jevSettings } from "./api";
import Button from "./Button";
import Dialog from "./Dialog";

export default function AppSettings({
  enabled,
  close,
}: {
  enabled: boolean;
  close: () => void;
}) {
  const [saved, setSaved] = useState<boolean | null>(null);
  const [busy, setBusy] = useState<"save" | "remove" | null>(null);
  const [error, setError] = useState("");
  const [attempt, setAttempt] = useState(0);
  const mounted = useRef(false);

  useEffect(() => {
    mounted.current = true;
    let active = true;
    if (enabled) {
      setError("");
      void jevSettings("status").then(
        (exists) => {
          if (active) setSaved(exists);
        },
        (cause) => {
          if (active) setError(String(cause));
        },
      );
    }
    return () => {
      active = false;
      mounted.current = false;
    };
  }, [enabled, attempt]);

  async function change(action: "save" | "remove") {
    if (!enabled || busy || saved === null) return;
    setBusy(action);
    setError("");
    try {
      const exists = await jevSettings(action);
      if (mounted.current) setSaved(exists);
    } catch (cause) {
      if (mounted.current) setError(String(cause));
    } finally {
      if (mounted.current) setBusy(null);
    }
  }

  return (
    <Dialog title="Settings" close={close} busy={!!busy}>
      <section aria-label="Jev">
        <h3>Jev</h3>
        <p>
          One TypeSafe API key for all your Dockyard projects and servers on
          this Mac.
        </p>
        {enabled ? (
          <>
            <p role="status">
              {busy === "save"
                ? "Enter your key in the Mac prompt."
                : busy === "remove"
                  ? "Removing the API key…"
                  : saved === null
                    ? error
                      ? "Key status unavailable."
                      : "Checking Keychain…"
                    : saved
                      ? "API key saved in Keychain."
                      : "No API key saved."}
            </p>
            {error && (
              <p className="alert error" role="alert">
                {error}
              </p>
            )}
            <div className="controls">
              {saved === null ? (
                error && (
                  <Button
                    className="button small"
                    onClick={() => setAttempt((n) => n + 1)}
                  >
                    Retry Keychain check
                  </Button>
                )
              ) : (
                <>
                  <Button
                    className="button primary"
                    disabled={!!busy}
                    onClick={() => void change("save")}
                  >
                    {saved ? "Replace API key" : "Add API key"}
                  </Button>
                  {saved && (
                    <Button
                      className="button small"
                      disabled={!!busy}
                      onClick={() => void change("remove")}
                    >
                      Remove key
                    </Button>
                  )}
                </>
              )}
            </div>
          </>
        ) : (
          <p>Unlock Dockyard Desktop to manage the API key.</p>
        )}
      </section>
    </Dialog>
  );
}
