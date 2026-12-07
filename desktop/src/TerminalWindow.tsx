import { useEffect, useState } from "react";
import { invoke } from "@tauri-apps/api/core";
import { getCurrentWebviewWindow } from "@tauri-apps/api/webviewWindow";
import TerminalPage from "./TerminalPage";
import type { ShellRequest } from "./api";

type Context = { server: string | null; request: ShellRequest | null };

export default function TerminalWindow() {
  const [context, setContext] = useState<Context>();
  const [error, setError] = useState("");
  useEffect(() => {
    let current = true;
    let revision = 0;
    const refresh = async () => {
      const turn = ++revision;
      try {
        const next = await invoke<Context>("terminal_window_context");
        if (current && revision === turn) setContext(next);
      } catch (cause) {
        if (current && revision === turn) setError(String(cause));
      }
    };
    const listening = getCurrentWebviewWindow().listen(
      "terminal-target-changed",
      refresh,
    );
    void listening
      .then(() => {
        if (current) void refresh();
      })
      .catch((cause) => {
        if (current) setError(String(cause));
      });
    return () => {
      current = false;
      void listening.then((stop) => stop()).catch(() => {});
    };
  }, []);
  return (
    <main className="detached-terminal" aria-label="Terminal window">
      {error ? (
        <p role="alert">{error}</p>
      ) : !context ? (
        <p role="status">Opening terminal…</p>
      ) : context.server ? (
        <TerminalPage
          visible
          native
          server={context.server}
          request={context.request}
          report={() =>
            setError("Dockyard is locked. Reopen Terminal after unlocking.")
          }
        />
      ) : (
        <p>Set up SSH for this server to use Terminal.</p>
      )}
    </main>
  );
}
