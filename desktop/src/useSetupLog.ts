import { useCallback, useRef, useState } from "react";
import { setupAdvice } from "./setupError";

type Transfer = {
  file: string;
  state: "checking" | "uploading" | "verified";
  bytes: number;
  total: number;
};
export type SetupProgress = {
  id: string;
  phase: string;
  transfer?: Transfer;
  caddy_recovery?: boolean;
};
const limit = 80;
const key = (id: string) => `dockyard.setup-log.v1.${id}`;
const validId = (id?: string): id is string =>
  !!id && /^[a-f0-9]{32}$/.test(id);

function readLines(id?: string): string[] {
  try {
    if (!validId(id)) return [];
    const lines: unknown = JSON.parse(localStorage.getItem(key(id)) ?? "[]");
    return Array.isArray(lines)
      ? lines
          .filter((l): l is string => typeof l === "string" && l.length <= 1200)
          .slice(-limit)
      : [];
  } catch {
    return [];
  }
}

function transferText(transfer: Transfer) {
  const { state, file, bytes, total } = transfer;
  if (state === "checking") return `Checking ${file}`;
  if (state === "verified")
    return `Verified ${file} (${total.toLocaleString()} bytes)`;
  return `Uploading ${file} · ${bytes.toLocaleString()} of ${total.toLocaleString()} bytes`;
}

export function useSetupLog(pendingId?: string) {
  const [lines, setLines] = useState(() => readLines(pendingId));
  const [transfer, setTransfer] = useState("");
  const log = useRef({ id: pendingId, lines, last: "", active: false });

  const append = useCallback((text: string) => {
    const current = log.current;
    const line = `${new Date().toLocaleTimeString()}  ${text}`.slice(0, 1200);
    current.lines = [...current.lines, line].slice(-limit);
    setLines(current.lines);
    try {
      if (validId(current.id))
        localStorage.setItem(key(current.id), JSON.stringify(current.lines));
    } catch {
      /* The open wizard still has the log if storage is unavailable. */
    }
  }, []);

  function begin(id?: string) {
    log.current = { id, lines: readLines(id), last: "", active: true };
    setLines(log.current.lines);
    setTransfer("");
    if (id) append("Started setup attempt");
  }

  const progress = useCallback(
    (event: SetupProgress, phaseLabel: string) => {
      const current = log.current;
      if (
        !current.active ||
        !validId(event.id) ||
        (current.id && current.id !== event.id)
      )
        return false;
      if (!current.id) {
        current.id = event.id;
        current.lines = readLines(event.id);
        append("Started setup attempt");
      }
      const t = event.transfer;
      const state = t
        ? `${event.phase}/${t.file}/${t.state}`
        : event.caddy_recovery
          ? "caddy_recovery"
          : event.phase;
      const text = t
        ? transferText(t)
        : event.caddy_recovery
          ? "Using the updated Caddy check with this saved installation"
          : phaseLabel;
      setTransfer(t ? text : "");
      if (state !== current.last) {
        append(text);
        current.last = state;
      }
      return true;
    },
    [append],
  );

  function fail(error: string) {
    log.current.active = false;
    setTransfer("");
    const advice = setupAdvice(error);
    // Only structured, native-generated diagnostics are persisted. Raw SSH
    // output, installer payloads and credentials do not belong in this log.
    append(
      advice
        ? `${advice.title}. ${advice.message} ${advice.action}`
        : "Setup stopped. See the wizard for the error.",
    );
  }

  function complete() {
    const { id } = log.current;
    log.current.active = false;
    try {
      if (validId(id)) localStorage.removeItem(key(id));
    } catch {
      /* A completed installation has no pending log to display. */
    }
  }
  return { lines, transfer, begin, progress, fail, complete };
}
