import { useState } from "react";
import { Plus, Server } from "lucide-react";
import Button from "./Button";
import * as api from "./api";
import type { SavedServer } from "./types";

export default function ServerManager({
  servers,
  active,
  busy,
  error,
  reload,
  select,
  setup,
}: {
  servers: SavedServer[];
  active: string | null | undefined;
  busy: boolean;
  error: string;
  reload: () => Promise<void>;
  select: (id: string) => void;
  setup: (pending?: SavedServer) => void;
}) {
  const [working, setWorking] = useState(false);
  const [actionError, setActionError] = useState("");

  async function change(action: () => Promise<void>) {
    setWorking(true);
    setActionError("");
    try {
      await action();
      await reload();
    } catch (cause) {
      setActionError(String(cause));
    } finally {
      setWorking(false);
    }
  }

  return (
    <section className="panel">
      <div className="section-heading">
        <h2>Manage Servers</h2>
        <div className="controls">
          <Button
            type="button"
            className="button"
            disabled={busy || working}
            onClick={() => void change(api.addServer)}
          >
            Import enrollment file
          </Button>
          <Button
            type="button"
            className="button primary"
            disabled={busy || working}
            onClick={() => setup()}
          >
            <Plus size={16} /> Add server
          </Button>
        </div>
      </div>
      {(actionError || error) && (
        <p className="alert error" role="alert">
          {actionError || error}
        </p>
      )}
      <ul className="saved-server-list">
        {servers.map((server) => {
          const { id, profile, setup_id } = server;
          return (
            <li key={id}>
              <Server size={18} aria-hidden="true" />
              <div>
                <strong>{profile.name}</strong>
                <p className="muted">
                  {profile.server_ip
                    ? `${profile.server_ip}:${profile.ssh_port}`
                    : profile.origin}
                </p>
              </div>
              {id === active ? (
                <span className="muted">Current server</span>
              ) : setup_id ? (
                <Button
                  type="button"
                  className="button small"
                  disabled={busy || working}
                  onClick={() => setup(server)}
                >
                  Resume setup
                </Button>
              ) : (
                <div className="controls">
                  <Button
                    type="button"
                    className="button small"
                    disabled={busy || working}
                    onClick={() => select(id)}
                  >
                    Switch
                  </Button>
                  <Button
                    type="button"
                    className="text-button danger-text"
                    disabled={busy || working}
                    onClick={() => void change(() => api.removeServer(id))}
                    aria-label={`Remove ${profile.name} from this Mac`}
                  >
                    Remove
                  </Button>
                </div>
              )}
            </li>
          );
        })}
      </ul>
    </section>
  );
}
