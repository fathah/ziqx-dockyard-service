import { useEffect, useState } from "react";
import {
  ArrowRight,
  Check,
  CircleAlert,
  Database,
  Fingerprint,
  LoaderCircle,
  RefreshCw,
  Server,
} from "lucide-react";
import Dialog from "./Dialog";
import CodeEditor from "./CodeEditor";
import { isMap, parseDocument } from "yaml";
import Button from "./Button";
import PrepareAppContainer from "./PrepareAppContainer";
import * as api from "./api";
import type { Inventory, MigrationAssessment } from "./types";
import "./LocalManagementReview.css";

const migrationLabels: Record<string, string> = {
  INVENTORY_FRESH: "Refresh VPS inventory and resolve scan warnings.",
  SOURCE_PRESENT: "Restore the project folder before enabling management.",
  SOURCE_METADATA_COMPLETE: "Resolve Compose metadata warnings.",
  SINGLE_COMPOSE_FILE:
    "Multiple Compose files or overrides need a reviewed merge.",
  PROJECT_ID_SUPPORTED: "Project name must fit Dockyard's naming rules.",
  NO_MANUAL_CADDY_CUTOVER:
    "A live Caddy route needs a reviewed traffic switch.",
  NO_EXISTING_PUBLISHED_PORTS:
    "A live published port needs a replacement port and traffic switch.",
  APPROVED_TEMPLATES_CONFIGURED:
    "This VPS needs approved deployment templates before it can manage this stack.",
  SOURCE_FILE_TRUSTED:
    "The Compose file and its parent folders need safe root ownership.",
  SOURCE_FILE_READABLE: "The Compose file could not be read safely.",
  APP_TEMPLATE_UNAMBIGUOUS:
    "The app image must match exactly one approved template and use a digest.",
  COMPOSE_POLICY_COMPATIBLE:
    "Convert unsupported Compose settings to Dockyard's secure subset.",
  STATELESS_STACK: "Persistent volumes need a separate data migration plan.",
};
function localManagementCheckError(error: string) {
  if (error.includes("HTTP_404: NOT_FOUND")) {
    return "Update the Dockyard service on this VPS to check existing projects for local management.";
  }
  if (error.includes("HTTP_404: PROJECT_NOT_FOUND")) {
    return "This project is no longer in the VPS inventory. Refresh the inventory and try again.";
  }
  if (error.includes("SESSION_LOCKED")) {
    return "Your session locked. Unlock with Touch ID, then try again.";
  }
  return "Dockyard could not check the local stack. Check the server connection and try again.";
}
const messages: Record<string, string> = {
  PROJECT_DIRECTORY_EXISTS:
    "The snapshot folder already exists. Check that folder on the VPS before retrying; Dockyard will not overwrite it.",
  APP_ENVIRONMENT_EXISTS:
    "This application's production environment is already managed. Open that project instead.",
  PROJECT_EXISTS:
    "This project is already managed. Close this dialog and refresh Projects.",
  RECOVERY_REQUIRED:
    "A previous server operation needs recovery. Review its details in Deployments before enabling management.",
  MIGRATION_UNAVAILABLE:
    "Update the VPS service from Server details to enable adoption.",
  MIGRATION_CONTAINERS_NOT_FOUND:
    "Docker could not confirm any containers for this project folder. Local management requires an existing Compose stack.",
  MIGRATION_COMPOSE_IDENTITY_UNKNOWN:
    "The containers do not identify one Compose project and folder. Review their Compose labels before adoption.",
  MIGRATION_SERVICE_MISMATCH:
    "Docker’s containers and the services in this Compose file differ. Review the missing services to enable management.",
  MIGRATION_SOURCE_UNSAFE:
    "A Compose file is linked, outside the project folder, or too large. Use regular files inside the project folder.",
  MIGRATION_SOURCE_UNREADABLE:
    "Dockyard could not read the existing Compose files. Check their location and access on the VPS.",
  COMPOSE_VALIDATION_FAILED:
    "Docker could not validate the existing Compose configuration. Check its YAML and required environment values.",
  DOCKER_UNAVAILABLE:
    "Docker could not be reached. Check the Docker service in Server details.",
  PROJECT_ID_SUPPORTED:
    "The project folder name must use lowercase letters, numbers and hyphens, starting with a letter.",
};

export default function LocalManagementReview({
  project,
  serverName,
  serverAccount,
  preview,
  close,
  openServerDetails,
  browseDatabases,
  perform,
}: {
  project: Inventory["projects"][number];
  serverName: string;
  serverAccount?: string;
  preview: boolean;
  close: () => void;
  openServerDetails: () => void;
  browseDatabases?: () => void;
  perform: (mutation: unknown) => Promise<void>;
}) {
  const [assessment, setAssessment] = useState<MigrationAssessment | null>(
    null,
  );
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [created, setCreated] = useState("");
  const [file, setFile] = useState<api.FolderCompose | null>(null);
  const [draft, setDraft] = useState("");
  const [savedFile, setSavedFile] = useState("");
  const [dotenv, setDotenv] = useState(false);
  const [discard, setDiscard] = useState(false);
  const [revision, setRevision] = useState(0);
  function recheck() {
    setCreationError("");
    setAssessment(null);
    setError("");
    setRevision((n) => n + 1);
  }
  useEffect(() => {
    if (preview) return;
    let current = true;
    async function inspect() {
      await Promise.resolve();
      if (!current) return;
      try {
        const result = await api.read<MigrationAssessment>({
          kind: "migration",
          project: project.id,
        });
        if (result.project_id !== project.id)
          throw new Error("Unexpected project");
        if (current) setAssessment(result);
      } catch (cause) {
        if (current) setError(String(cause));
      }
    }
    void inspect();
    return () => {
      current = false;
    };
  }, [preview, project.id, serverAccount, revision]);

  const blocked =
    assessment?.checks.filter((check) => check.status === "blocked") ?? [];
  const oldServer = !!assessment && assessment.strategy !== "adopt_in_place";
  const canPrepare =
    !preview &&
    !oldServer &&
    !error &&
    !assessment?.execution_available &&
    blocked.length > 0 &&
    blocked.every((check) => check.code === "MIGRATION_SERVICE_MISMATCH");
  const emptyStack = !preview && !oldServer && serverAccount && blocked.length === 1 &&
    blocked[0].code === "MIGRATION_CONTAINERS_NOT_FOUND" && project.compose_files.length === 1;
  const [creationError, setCreationError] = useState("");
  async function editFile(save: boolean, environment = dotenv) {
    if (!emptyStack || !serverAccount || busy) return;
    setCreationError("");
    setBusy(true);
    try {
      if (save && file) {
        if (!environment) {
          const doc = parseDocument(draft);
          if (doc.errors.length || !isMap(doc.get("services", true))) {
            throw new Error("Check the YAML syntax and the services section before saving.");
          }
        }
        await api.folderCompose(serverAccount, project.id, file.sha256, draft, environment);
        setFile(null);
        setDraft("");
        setSavedFile(environment ? ".env" : "Compose file");
        recheck();
      } else {
        const current = await api.folderCompose(serverAccount, project.id, null, null, environment);
        setDotenv(environment);
        setFile(current);
        setDraft(current.compose);
        setDiscard(false);
      }
    } catch (cause) {
      setCreationError(String(cause));
    } finally {
      setBusy(false);
    }
  }

  function closeEditor() {
    if (!discard && file && draft !== file.compose) {
      setDiscard(true);
      return;
    }
    setFile(null);
    setDraft("");
    setDiscard(false);
    recheck();
  }

  async function createStopped() {
    if (!emptyStack || !serverAccount || busy) return;
    setBusy(true);
    setCreationError("");
    try {
      if (await api.createStoppedStack(serverAccount, project.id)) {
        setCreated("Containers");
        recheck();
      }
    } catch (cause) {
      setCreationError(String(cause));
    } finally {
      setBusy(false);
    }
  }
  const ready =
    !preview &&
    !oldServer &&
    !error &&
    assessment?.execution_available &&
    !!assessment.source_sha256;
  const needsSetup =
    oldServer ||
    /HTTP_404: NOT_FOUND|SCOPE_REQUIRED|COMPOSE_ACCESS_REQUIRED/.test(error);
  const unavailableMessage = error.includes("MIGRATION_SOURCE_CHANGED")
    ? "The project changed. Check it again before enabling management."
    : /SCOPE_REQUIRED|COMPOSE_ACCESS_REQUIRED/.test(error)
      ? "Enable Compose management in Server details, then check again."
      : (messages[error.split(": ").at(-1) ?? ""] ??
        localManagementCheckError(error));
  async function enable() {
    if (!ready || busy || !assessment?.source_sha256) return;
    setBusy(true);
    try {
      await perform({
        action: "migrate",
        project: project.id,
        source_sha256: assessment.source_sha256,
      });
      close();
    } catch (cause) {
      setError(String(cause));
    } finally {
      setBusy(false);
    }
  }
  if (file) {
    return (
      <Dialog className="project-review-dialog folder-compose-editor" title={dotenv ? ".env" : project.compose_files[0]}
        subtitle={serverName + " · " + project.name} busy={busy} close={closeEditor}>
        <div className="project-review-body">
          <CodeEditor kind={dotenv ? "env" : "compose"} value={draft} onChange={setDraft} readOnly={busy} />
          {creationError && <p className="project-review-issue" role="alert">{creationError}</p>}
          {discard && <p role="alert">Discard your unsaved edits?</p>}
        </div>
        <footer className="project-review-footer">
          {discard ? <>
            <Button className="button" onClick={() => setDiscard(false)}>Keep editing</Button>
            <Button className="button" onClick={closeEditor}>Discard edits</Button>
          </> : <>
            <Button className="button" disabled={busy} onClick={closeEditor}>Cancel</Button>
            <Button className="button primary" disabled={busy || draft === file.compose}
              onClick={() => void editFile(true)}>{busy ? "Saving…" : dotenv ? "Save .env" : "Save Compose"}</Button>
          </>}
        </footer>
      </Dialog>
    );
  }
  return (
    <Dialog
      className="project-review-dialog"
      title={
        (canPrepare && serverAccount ? "Prepare " : "Manage ") + project.name
      }
      subtitle={
        <span className="project-review-server">
          <Server size={14} aria-hidden="true" />
          {serverName}
        </span>
      }
      close={close}
      busy={busy}
    >
      {canPrepare && serverAccount ? (
        <PrepareAppContainer
          account={serverAccount}
          project={project.id}
          services={project.services}
          busy={busy}
          setBusy={setBusy}
          recheck={recheck}
          browseDatabases={browseDatabases}
          prepared={(name) => {
            setBusy(false);
            setCreated(name);
            recheck();
          }}
        />
      ) : (
        <>
          <div className="project-review-body">
            {creationError && <p className="project-review-issue" role="alert">{creationError}</p>}
            {savedFile && <p className="project-review-success" role="status">{savedFile} saved on {serverName}.</p>}
            {created && (
              <p className="project-review-success" role="status">
                <Check size={16} />
                {created} created and stopped
              </p>
            )}
            {preview ? (
              <p>Connect to this VPS to manage the project.</p>
            ) : error ? (
              <p className="project-review-issue" role="alert">
                {unavailableMessage}
              </p>
            ) : !assessment ? (
              <p role="status">
                <LoaderCircle size={15} /> Checking project…
              </p>
            ) : oldServer ? (
              <p>Update the VPS service to enable local project management.</p>
            ) : emptyStack ? (
              <p>Create stopped containers to enable management. You can edit the project files first.</p>
            ) : ready ? (
              <p>Enable deployments and logs for this Compose project.</p>
            ) : (
              <>
                {blocked.length ? (
                  blocked.map(({ code }) => (
                    <p key={code} className="project-review-issue">
                      <CircleAlert size={16} />
                      {messages[code] ??
                        migrationLabels[code] ??
                        "Check the server connection and try again."}
                    </p>
                  ))
                ) : (
                  <p>The project could not be verified. Check again.</p>
                )}
                {browseDatabases &&
                  blocked.some(({ code }) =>
                    [
                      "MIGRATION_CONTAINERS_NOT_FOUND",
                      "MIGRATION_SERVICE_MISMATCH",
                    ].includes(code),
                  ) && (
                    <Button className="text-button" onClick={browseDatabases}>
                      <Database size={14} /> Browse databases
                    </Button>
                  )}
              </>
            )}
          </div>
          {!preview && (assessment || error) && (
            <footer className="project-review-footer">
              {emptyStack && <Button className="button" disabled={busy} onClick={() => void editFile(false, false)}>Edit Compose</Button>}
              {emptyStack && <Button className="button" disabled={busy} onClick={() => void editFile(false, true)}>Edit .env</Button>}
              {emptyStack && (
                <Button className="button primary" disabled={busy} onClick={() => void createStopped()}>
                  Create stopped containers
                </Button>
              )}
              {ready ? (
                <Button
                  className="button primary"
                  disabled={busy}
                  onClick={() => void enable()}
                >
                  <Fingerprint size={16} />
                  {busy ? "Enabling…" : "Enable management"}
                </Button>
              ) : needsSetup ? (
                <Button className="button" onClick={openServerDetails}>
                  Server details <ArrowRight size={15} />
                </Button>
              ) : (
                <Button className="button" disabled={busy} onClick={recheck}>
                  <RefreshCw size={14} /> Check again
                </Button>
              )}
            </footer>
          )}
        </>
      )}
    </Dialog>
  );
}
