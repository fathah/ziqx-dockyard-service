import { createContext, useContext, useEffect, useState, type ReactNode } from "react";
import { invoke } from "@tauri-apps/api/core";
import { Settings2, Trash2 } from "lucide-react";
import toast from "react-hot-toast";
import Button from "./Button";
import Dialog from "./Dialog";

type Entry = { folder: string; name: string };
type Names = Record<string, Entry>;
type ProjectRef = { id: string; name: string; folder: string };
type Review = {
  project: string; folder: string; path: string; review: string; observed_id: string;
  containers: { id: string; name: string }[]; volumes: string[]; domains: string[]; route: string | null;
};
type Receipt = { removed: string; observed_id: string; warning?: string };
type NameAction = "list" | "save" | "backup" | "restore";
type Context = {
  names: Names;
  edit?: (target: ProjectRef) => void;
  run?: (action: NameAction, target?: ProjectRef, name?: string) => Promise<void>;
  server?: string;
};
const Preferences = createContext<Context>({ names: {} });
export const useProjectPreferences = () => useContext(Preferences);

export function ProjectPreferences({ account, server, removed, children }: {
  account?: string; server: string;
  removed: (id: string, observedId: string) => void; children: ReactNode;
}) {
  const [names, setNames] = useState<Names>({});
  const [editing, setEditing] = useState<ProjectRef>();
  const [ready, setReady] = useState(false);
  const [loadError, setLoadError] = useState("");
  useEffect(() => {
    if (!account) return;
    let current = true;
    void invoke<Names>("project_names", { action: "list", serverAccount: account })
      .then(data => { if (current) setNames(data); }, e => { if (current) setLoadError(String(e)); })
      .finally(() => { if (current) setReady(true); });
    return () => { current = false; };
  }, [account]);
  async function run(action: NameAction, target?: ProjectRef, name?: string) {
    const data = await invoke<Names>("project_names", {
      serverAccount: account, action, project: target?.id, folder: target?.folder, name,
    });
    setLoadError("");
    setNames(data);
  }
  return <Preferences.Provider value={{ names, edit: account && ready ? setEditing : undefined, run: account ? run : undefined, server }}>
    {children}
    {account && editing && <ProjectDialog key={editing.id} account={account} server={server}
      target={editing} initial={names[editing.id]?.name ?? ""} loadError={loadError}
      close={() => setEditing(undefined)} removed={(receipt) => {
        setEditing(undefined);
        setNames(current => Object.fromEntries(Object.entries(current).filter(([id]) => id !== receipt.removed && id !== receipt.observed_id)));
        removed(receipt.removed, receipt.observed_id);
      }} run={run} />}
  </Preferences.Provider>;
}

export function ProjectTitle({ target }: { target: ProjectRef }) {
  const { names, edit } = useProjectPreferences();
  return <div className="project-display-title">
    <h1>{names[target.id]?.name || target.name}</h1>
    {edit && <Button className="icon-button" aria-label="Project settings" title="Project settings"
      onClick={() => edit(target)}><Settings2 size={17} /></Button>}
  </div>;
}

function ProjectDialog({ account, server, target, initial, loadError, close, removed, run }: {
  account: string; server: string; target: ProjectRef; initial: string; loadError: string; close: () => void;
  removed: (receipt: Receipt) => void; run: NonNullable<Context["run"]>;
}) {
  const [name, setName] = useState(initial);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState(loadError);
  const [review, setReview] = useState<Review>();
  const [confirmation, setConfirmation] = useState("");
  const [withVolumes, setWithVolumes] = useState(false);
  async function save() {
    setBusy(true);
    setError("");
    try {
      await run("save", target, name);
      try {
        await run("backup", target);
        toast.success("Friendly name saved and backed up.");
      } catch (cause) {
        setError("Saved on this Mac. Server backup failed. " + String(cause));
        return;
      }
      close();
    } catch (cause) { setError(String(cause)); }
    finally { setBusy(false); }
  }
  async function remove(apply: boolean) {
    setBusy(true);
    setError("");
    try {
      const result = await invoke<Review | Receipt>("project_remove", { serverAccount: account, project: target.id,
        review: apply ? review?.review : null, confirmation: apply ? confirmation : null, removeVolumes: withVolumes });
      if ("removed" in result && result.removed === target.id) {
        toast.success("Project deleted from " + server + ".");
        if (result.warning) toast.error(result.warning);
        removed(result);
      } else if ("review" in result) {
        setReview(result);
        setConfirmation("");
        setWithVolumes(false);
      }
    } catch (cause) {
      setError(String(cause));
      if (apply) { setReview(undefined); setConfirmation(""); }
    } finally { setBusy(false); }
  }
  return <Dialog title={review ? "Delete project?" : "Project settings"} subtitle={<p>{target.folder} · {server}</p>} close={close} busy={busy}>
    <form className="project-preferences-form" onSubmit={event => {
      event.preventDefault();
      if (busy) return;
      if (review) { if (confirmation === review.folder) void remove(true); }
      else void save();
    }}>
      {review ? <>
        <p>Permanently remove <code>{review.path}</code> and its project containers from {server}.</p>
        {review.containers.length > 0 && <details><summary>{review.containers.length} project container{review.containers.length === 1 ? "" : "s"}</summary>
          <ul>{review.containers.map(c => <li key={c.id}>{c.name}</li>)}</ul></details>}
        {review.route && <p>Dockyard will remove its Caddy route{review.domains.length ? " for " + review.domains.join(", ") : ""}.</p>}
        {review.volumes.length > 0 && <label className="project-delete-volumes">
          <input type="checkbox" checked={withVolumes} onChange={e => setWithVolumes(e.target.checked)} />
          <span>Also delete project volume{review.volumes.length === 1 ? "" : "s"} <code>{review.volumes.join(", ")}</code></span>
        </label>}
        <p className="muted">Dockyard briefly pauses server management during removal. External storage and DNS records are retained.</p>
        <label>Type <strong>{review.folder}</strong> to confirm
          <input autoFocus value={confirmation} autoComplete="off" spellCheck={false} onChange={e => setConfirmation(e.target.value)} />
        </label>
      </> : <label>Friendly name
        <input autoFocus value={name} maxLength={100} placeholder={target.name} onChange={e => setName(e.target.value)} />
      </label>}
      {error && <p className="alert error" role="alert">{error}</p>}
      <div className="project-preferences-actions">
        {!review && <Button type="button" className="text-button project-remove-link" disabled={busy} onClick={() => void remove(false)}>
          <Trash2 size={15} /> Delete project…</Button>}
        <Button type="button" className="button" disabled={busy} onClick={close}>Cancel</Button>
        <Button type="submit" className={review ? "button danger" : "button primary"}
          disabled={busy || (review ? confirmation !== review.folder : false)}>
          {busy ? "Working…" : review ? "Delete permanently" : "Save name"}
        </Button>
      </div>
    </form>
  </Dialog>;
}

export function ProjectNameBackup() {
  const { run, server } = useProjectPreferences();
  const [busy, setBusy] = useState(false);
  const [message, setMessage] = useState("");
  if (!run) return null;
  async function change(action: "backup" | "restore") {
    setBusy(true);
    setMessage("");
    try {
      await run!(action);
      setMessage(action === "backup" ? "Names backed up to " + server + "." : "Names restored from " + server + ".");
    } catch (cause) { setMessage(String(cause)); }
    finally { setBusy(false); }
  }
  return <section className="project-name-backup" aria-label="Project names">
    <h3>Project names</h3>
    <p><code>project-names.json</code> on this Mac · {server}</p>
    <div className="controls"><Button className="button small" disabled={busy} onClick={() => void change("backup")}>Back up names</Button>
      <Button className="button small" disabled={busy} onClick={() => void change("restore")}>Restore names</Button></div>
    {message && <p role="status">{message}</p>}
  </section>;
}
