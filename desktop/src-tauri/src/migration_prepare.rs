// Configuration is relayed between pinned SSH connections in native memory.
// Only the verified receipt is serializable back to the webview.
use crate::{
    blocking_task, native, native_task, profile, protocol, servers, session, terminal,
    updater, Control, Enrollment,
};
use serde::{Deserialize, Serialize};
use ssh2::Session;
use std::io::{Read, Write};
use tauri::{AppHandle, State};
use zeroize::Zeroizing;

const BOOTSTRAP: &str = concat!(
    include_str!("../../updater/release_asset.py"), "\n",
    include_str!("../../updater/migrator.py")
);
const MAX_WIRE: usize = 12 << 20;

struct Host {
    id: String,
    name: String,
    key: String,
    pin: String,
    ssh: Option<protocol::SshIdentity>,
}
impl Host {
    fn enrolled(e: &Enrollment) -> Self {
        Self {
            id: e.server_id.clone(),
            name: e.name.clone(),
            key: e.key_id.clone(),
            pin: e.server_certificate_sha256.clone(),
            ssh: e.ssh.clone(),
        }
    }
    fn identity(&self) -> Result<&protocol::SshIdentity, String> {
        self.ssh.as_ref().ok_or_else(|| {
            format!(
                "{} needs a saved enrollment with a pinned SSH connection.",
                self.name
            )
        })
    }
    fn connect(&self, app: &AppHandle) -> Result<Session, String> {
        updater::ssh(app, self.identity()?, None).map_err(|e| format!("{} · {e}", self.name))
    }
}

async fn active_host(
    c: &Control,
    source_account: &str,
) -> Result<(Host, crate::Profile, terminal::Lease), String> {
    let mut inner = c.inner.lock().await;
    let active = session(&mut inner)?;
    active.check_account(source_account)?;
    let e = &active.saved.enrollment;
    Ok((
        Host::enrolled(e),
        profile(e),
        terminal::Lease {
            generation: c.generation.clone(),
            expected: active.generation,
        },
    ))
}
async fn hosts(
    c: &Control,
    source_account: &str,
    destination_id: String,
) -> Result<(Host, Host, terminal::Lease), String> {
    let (from, profile_from, lease) = active_host(c, source_account).await?;
    let saved = blocking_task(move || servers::load(&destination_id)).await?;
    if saved.setup.is_some() || servers::same_server(&profile_from, &profile(&saved.enrollment)) {
        return Err("Choose a different saved server with completed setup.".into());
    }
    let to = Host::enrolled(&saved.enrollment);
    lease.check()?;
    Ok((from, to, lease))
}

async fn unmanaged_compose(c: &State<'_, Control>, project: &str) -> Result<(String, String), String> {
    let inventory = crate::read_api((*c).clone(), protocol::Read::Inventory {}).await?;
    let entry = inventory["projects"].as_array().and_then(|projects| projects.iter().find(|p|
        p["id"].as_str() == Some(project) && p["present"] == true && p["managed"] == false
    )).ok_or("Refresh this server’s inventory and choose an unmanaged project.")?;
    let folder = entry["name"].as_str().filter(|s| protocol::id(s)).ok_or("Invalid project folder.")?.to_owned();
    if !project.starts_with("existing-") || entry["compose_files"].as_array().map(Vec::len) != Some(1) {
        return Err("Choose a project with one Compose file.".into());
    }
    let filename = entry["compose_files"][0].as_str().ok_or("Invalid Compose filename.")?;
    Ok((folder, filename.to_owned()))
}

#[derive(Serialize, Deserialize)]
pub struct FolderCompose {
    compose: String,
    sha256: String,
}

#[tauri::command]
pub async fn folder_compose(
    app: AppHandle,
    c: State<'_, Control>,
    server_account: String,
    project: String,
    expected: Option<String>,
    compose: Option<String>,
    dotenv: Option<bool>,
) -> Result<FolderCompose, String> {
    let _gate = c.server_gate.lock().await;
    let (host, _, lease) = active_host(&c, &server_account).await?;
    let (folder, filename) = unmanaged_compose(&c, &project).await?;
    let dotenv = dotenv.unwrap_or(false);
    let filename = if dotenv { ".env".to_owned() } else { filename };
    if expected.is_some() != compose.is_some() || expected.as_ref().is_some_and(|s| !(hex_digest(s) || dotenv && s == "absent"))
        || compose.as_ref().is_some_and(|s| (!dotenv && s.trim().is_empty()) || s.len() > 64 * 1024) {
        return Err("Check the file contents and the 64 KiB size limit.".into());
    }
    native_task(&c, move || {
        lease.check()?;
        let verb = if compose.is_some() { "Save" } else { "Open" };
        let ssh = updater::ssh(&app, host.identity()?, Some(&format!("{verb} {folder}/{filename} on {}", host.name)))?;
        let bytes = remote(&ssh, &host, "folder-compose",
            &[&folder, &filename, expected.as_deref().unwrap_or("read")],
            compose.as_deref().map(str::as_bytes), 6 * 65536 + 256, &lease)?;
        serde_json::from_slice(&bytes).map_err(|_| "Invalid response from the Compose editor.".into())
    }).await
}

#[tauri::command]
pub async fn create_stopped_stack(
    app: tauri::AppHandle,
    c: State<'_, Control>,
    server_account: String,
    project: String,
) -> Result<bool, String> {
    let _gate = c.server_gate.lock().await;
    let (host, _, lease) = active_host(&c, &server_account).await?;
    let (folder, _) = unmanaged_compose(&c, &project).await?;
    native_task(&c, move || {
        lease.check()?;
        let ssh = updater::ssh(&app, host.identity()?, Some("Review stopped Compose containers"))?;
        lease.check()?;
        let services = updater::stopped_stack_services(&ssh, &folder)?;
        let server_ip = &host.identity()?.server_ip;
        let accepted = native::with_prompt(|| rfd::MessageDialog::new()
            .set_title("Create stopped containers?")
            .set_description(format!("Prepare {folder} on {} ({})?\n\nServices: {}\n\nDocker will pull missing images and create the containers and their Compose networks and volumes. The services will stay stopped.", host.name, server_ip, services.join(", ")))
            .set_buttons(rfd::MessageButtons::OkCancel).show());
        if accepted != rfd::MessageDialogResult::Ok { return Ok(false); }
        lease.check()?;
        updater::create_stopped_stack(&ssh, &folder, &services)?;
        Ok(true)
    }).await
}

fn hex_digest(s: &str) -> bool {
    s.len() == 64
        && s.bytes()
            .all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b))
}

fn error_message(code: &str) -> &'static str {
    // SSH and the shell may print a warning before the helper's final code.
    // Only translate known codes. Remote stderr can contain private values.
    match code.trim().lines().last().unwrap_or("").trim() {
        "FOLDER_COMPOSE_CHANGED" => "This file changed on the server. Reopen the editor to load the current version.",
        "FOLDER_COMPOSE_IN_USE" => "This folder now belongs to a managed project or has containers. Recheck the project to continue.",
        "FOLDER_COMPOSE_DOCKER" => "Docker could not check for existing containers on the destination.",
        "FOLDER_COMPOSE_INVALID" => "Choose a UTF-8 Compose file of at most 64 KiB.",
        "MIGRATION_FOLDER_MISSING" => "The destination could not find the archive for this snapshot. An earlier folder copy may still exist.",
        "MIGRATION_DIRECT_CONNECTION" => "The source VPS could not complete its direct SSH connection to the destination. Check that the source can reach the destination’s SSH port and has the OpenSSH client installed.",
        "MIGRATION_DIRECT_AUTH" => "The destination rejected the direct SSH login from the source VPS.",
        "MIGRATION_MONGO_PROTECTED" => "This folder contains MongoDB database files. Copy the database with Copy MongoDB. A live data directory needs a database-aware backup.",
        "MIGRATION_FOLDER_INSTALL" => "The verified folder backup is on the destination. Check the Projects folder permissions and available storage before retrying.",
        "MIGRATION_DB_MONGO_SERVICE" | "MIGRATION_DB_MONGO_SELECTION" => "Select a running MongoDB service and application database belonging to this project.",
        "MIGRATION_DB_MONGO_CONNECT" => "Check that this MongoDB container is ready, accepts local connections, and includes mongosh. For authenticated instances, check the container's MongoDB root credentials.",
        "MIGRATION_DB_MONGO_VERSION" => "Use the same MongoDB major version on both servers.",
        "MIGRATION_DB_MONGO_DUMP" | "MIGRATION_DB_MONGO_RESTORE" => "Check mongodump and mongorestore in the selected containers, their credentials, and free space on the destination.",
        "MIGRATION_DB_MONGO_VERIFY" => "The archive, documents, or indexes failed verification. Pause writers and retry the copy.",
        "MIGRATION_DB_MONGO_SCHEMA" => "This database contains a system, encrypted, or time-series collection requiring a dedicated MongoDB backup procedure.",
        "MIGRATION_DB_MONGO_CHANGED" => "The project, database or destination changed. Pause database writers and retry with the current release.",
        "MIGRATION_DB_MONGO_CONFLICT" => "The destination database already contains different data. Choose a fresh destination database name in Copy options.",
        "MIGRATION_DB_MONGO_CONFIG" => "Prepare the project’s MongoDB container with its own /data/db volume and verify its initialization settings.",
        "MIGRATION_DB_MONGO_WAIT" => "MongoDB is initializing. Wait for the database service to finish starting, then retry.",
        "MIGRATION_HOST_UNSUPPORTED" => "The migration helper requires a Linux x86-64 server and root SSH.",
        "MIGRATION_HOST_UNSAFE" | "MIGRATION_STAGE_UNSAFE" => "The helper or staging directory has unsafe ownership, links, or permissions.",
        "MIGRATION_IDENTITY" => "The remote Dockyard identity does not match the selected enrollment.",
        "MIGRATION_ACCESS_REQUIRED" => "This enrollment needs server-wide Compose administration and permission to read environments.",
        "MIGRATION_DOWNLOAD_FAILED" => "The VPS could not download the migration helper from GitHub. Check outbound HTTPS access to GitHub Releases and retry setup.",
        "MIGRATION_INSTALL_STORAGE" => "The VPS could not stage the migration helper. Check free space and root write access under /usr/local/lib.",
        "MIGRATION_BINARY_INVALID" => "The helper checksum could not be verified.",
        "MIGRATION_HELPER_REQUIRED" => "Use Set up migrator on this server, then retry.",
        "MIGRATION_ENV_CHANGED" | "MIGRATION_RELEASE_CHANGED" => "The recorded Compose release or environment could not be verified.",
        "PROJECT_BUSY" => "A Dockyard operation is running on the source project. Check Operations for its status.",
        "MIGRATION_SOURCE_CHANGED" => "The source changed while the migrator was reading it.",
        "MIGRATION_FOLDER_CAPTURE_CHANGED" => "Dockyard tried twice to capture the folder on the source VPS. Its files, metadata, or project configuration changed during both attempts. Pause writes to this folder while Dockyard captures it.",
        "MIGRATION_FOLDER_UPLOAD_CHECKSUM" => "The destination archive checksum differs from the captured source. Dockyard stopped before opening the archive.",
        "MIGRATION_FOLDER_SOURCE_SPACE" => "The source VPS needs temporary disk space to capture the project folder. Free space on the filesystem containing the Dockyard state directory.",
        "MIGRATION_DRAFT_INVALID" | "MIGRATION_COMPOSE_INVALID" => "A saved Compose configuration or draft could not be read completely.",
        "MIGRATION_REFERENCE_MISSING" => "A required project-local Compose or environment file is missing.",
        "MIGRATION_REFERENCE_UNSUPPORTED" => "A Compose reference depends on interpolation, an external path, or an unsupported include. The complete file set could not be established.",
        "MIGRATION_FILE_UNSAFE" => "A configuration path is unsafe or points to a link or special file.",
        "MIGRATION_LIMIT" => "The configuration exceeds the migrator’s file or size limits.",
        "MIGRATION_RUNNING_COMPOSE_REQUIRED" => "Select a running managed Compose service.",
        "CONTAINER_OWNERSHIP_UNKNOWN" => "The container labels do not match the recorded Compose project. Review the project's containers before copying volumes.",
        "SERVICE_IDENTITY_UNKNOWN" | "SERVICE_IDENTITY_CHANGED" => "The running containers differ from the saved service revision. Review the active service in Projects and retry.",
        "MIGRATION_INCOMPLETE_CONTAINER_INVENTORY" => "Docker did not report every service in the active release. Check which services are running in Projects, then retry.",
        "COMPOSE_CONFIG_DIVERGED" => "The saved Compose file does not match the recorded release. Review the active configuration in Projects.",
        "ENVIRONMENT_IDENTITY_UNKNOWN" => "The saved environment files do not match the active release. Review the project's environment before copying it.",
        "COMPOSE_LIMIT" => "Docker reported more containers than Dockyard can safely verify for this project.",
        "MIGRATION_STAGE_MISSING" => "This source snapshot has no verified copy on the destination. Use Copy and verify.",
        "MIGRATION_VERIFY_FAILED" => "The staged contents failed verification. Check the destination’s private staging directory.",
        "MIGRATION_VOLUME_IDENTITY" => "Volume ownership or the selected service changed. Inspect its volumes again.",
        "MIGRATION_POSTGRES_PROTECTED" => "PostgreSQL data files were found. Open this project’s Database step to take a consistent database copy.",
        "MIGRATION_VOLUME_UNSUPPORTED" => "Dockyard could not preserve part of this file tree. Check for nested mounts, special files, hard links outside the directory, or unsupported filesystem metadata.",
        "MIGRATION_VOLUME_SPACE" => "The destination has insufficient available disk space or inodes for a safe copy.",
        "MIGRATION_VOLUME_WORKER_FAILED" => "The isolated volume worker failed. Check Docker, available resources, and access to the pinned Docker Official Image, then retry.",
        "MIGRATION_VOLUME_ATTACHED" => "The destination staging volume is attached to a container. Its contents cannot be verified as an isolated copy.",
        "MIGRATION_VOLUME_BUSY" => "Another volume operation is running on the destination. Retry after it finishes.",
        "MIGRATION_VOLUME_MISMATCH" => "The destination data differs from the source fingerprint. Copy again to a fresh staging volume.",
        "MIGRATION_TRANSFER_INCOMPLETE" => "The transfer ended before the source completed its integrity checks. Retry the copy.",
        "MIGRATION_DB_CUT_PROJECT" | "MIGRATION_DB_CUT_ROUTE" => "Dockyard could not verify the running Compose release and its managed Caddy routes on this VPS.",
        "MIGRATION_DB_CUT_HEALTH" | "MIGRATION_DB_CUT_HEALTH_PATH" => "Configure a read-only application readiness path that checks the project database and verify the running service.",
        "MIGRATION_DB_CUT_VOLUMES" => "This project has a separate writable persistent mount. Its last file writes need a coordinated transfer before DNS cutover.",
        "MIGRATION_DB_CUT_DRAIN" => "The selected database is in maintenance. Let open transactions finish, drain application connection pools and resolve prepared transactions, then continue. You can also return writes to the old server.",
        "MIGRATION_DB_CUT_IDENTITY" | "MIGRATION_DB_CUT_CONFLICT" => "The database identity or saved cutover belongs to another selection. Load the original project and server pair.",
        "MIGRATION_DB_CUT_BASELINE" => "Run Sync and verify changes on the verified restore before final database maintenance.",
        "MIGRATION_DB_CUT_PHASE" | "MIGRATION_DB_CUT_FENCE" => "The saved handoff or database gate could not be verified. Reload the cutover before continuing.",
        "MIGRATION_DB_CUT_PRIVILEGE" => "The local PostgreSQL maintenance login needs superuser access through template1 on the selected primary.",
        "MIGRATION_DB_SYNC_BASELINE" => "Dockyard could not verify the saved sequence or large-object baseline. Stage a new dump and restore it into a fresh database.",
        "MIGRATION_DB_SYNC_PLAN" => "Another sync completed or superseded this transfer. Run sync again.",
        "MIGRATION_DB_SYNC_RESTORE" => "Restore and verify this dump in the selected Compose database before syncing.",
        "MIGRATION_DB_SYNC_CLIENTS" => "The staged database is in use or locked. Close its clients and retry.",
        "MIGRATION_DB_SYNC_DRIFT" => "The destination changed since its verified checkpoint. Dockyard stopped to preserve its data.",
        "MIGRATION_DB_SYNC_SCHEMA" => "The database definitions differ. Stage a fresh dump and restore it into a new database.",
        "MIGRATION_DB_SYNC_UNSUPPORTED" => "This database has an unsupported dependency, replica trigger, or changed materialized view. Stage a fresh dump into a new database.",
        "MIGRATION_DB_SYNC_COMMITTED_VERIFY" => "The destination committed the sync. Its final readback could not be verified. Keep traffic on the source and run sync again to check the saved checkpoint.",
        "MIGRATION_DB_SYNC_EXPORT" | "MIGRATION_DB_SYNC_APPLY" => "PostgreSQL could not complete the data sync. Check the staged database and retry.",
        "MIGRATION_DB_ROW_CHANGED" => "This row changed. Refresh the page to open its current value.",
        "MIGRATION_DB_BROWSE" => "The page could not be read within the query limit. Refresh the table list and retry.",
        "MIGRATION_DB_PROJECT" | "MIGRATION_DB_IDENTITY" => "Dockyard could not establish a single Compose project for this selection.",
        "MIGRATION_DB_ENDPOINT" | "MIGRATION_DB_TARGET" => "The selected PostgreSQL service or cluster changed. Refresh the available services.",
        "MIGRATION_DB_CONNECT" => "The PostgreSQL client could not connect to the selected instance. Check its local socket and login, then retry.",
        "MIGRATION_DB_SOCKET" => "The PostgreSQL socket is unavailable or refused the connection. Refresh instances and check that this instance is accepting local connections.",
        "MIGRATION_DB_AUTH" => "PostgreSQL rejected the local login. For VPS core, check local authentication for the postgres OS user. For Docker, check the PostgreSQL credentials configured on that container.",
        "MIGRATION_DB_HOST_ACCOUNT" => "The VPS has a PostgreSQL socket, but the postgres OS account is unavailable. Check the account for this host installation.",
        "MIGRATION_DB_CLIENT_MISSING" => "The local PostgreSQL client could not start. Check that psql is installed on the VPS for a core database, or inside the selected PostgreSQL container for Docker.",
        "MIGRATION_DB_MAINTENANCE" => "Neither postgres nor template1 accepted this login for reading the database list. Check which maintenance database allows this local role to connect.",
        "MIGRATION_DB_VERSION" => "This PostgreSQL version is older than 12. Dockyard database browsing and migration require PostgreSQL 12 or later.",
        "MIGRATION_DB_CLUSTER_ID" | "MIGRATION_DB_CATALOG_ACCESS" => "Dockyard could not verify the PostgreSQL cluster or read its catalog. Check the local role's permission to read pg_control_system() and pg_database on PostgreSQL 12 or later.",
        "MIGRATION_DB_CATALOG_TIMEOUT" => "PostgreSQL took too long to return the database list. Retry when the selected instance is responding.",
        "MIGRATION_DB_CATALOG" => "Dockyard could not read a valid database list from this instance. Check the PostgreSQL log for the catalog query, then retry.",
        "MIGRATION_DB_QUERY" => "The PostgreSQL session ended before returning its query result. Check the selected instance and retry.",
        "MIGRATION_DB_SELECTION" => "Refresh the database or staged dump list and select it again.",
        "MIGRATION_DB_READ_ONLY" => "Select the source PostgreSQL primary for a consistent export.",
        "MIGRATION_DB_EXTERNAL" => "The source uses foreign tables or subscriptions. Its dependencies require a separate migration.",
        "MIGRATION_DB_DUMP" => "PostgreSQL could not complete the snapshot. Check available resources, compatible PostgreSQL tools, and conflicting schema changes.",
        "MIGRATION_DB_PERSISTENCE" => "Mount a writable named volume or persistent directory for the Compose PostgreSQL data directory before restoring.",
        "MIGRATION_DB_SETUP_NO_SERVICE" => "The active Compose file has no supported PostgreSQL service. Add the project’s PostgreSQL service and named data volume, then copy the updated app files.",
        "MIGRATION_DB_SETUP_FOLDER" => "The destination project folder already exists or has changed. Check its files and start its intended PostgreSQL service, then choose Check destination again.",
        "MIGRATION_DB_SETUP_REGISTERED" => "This project is already managed on the destination. Start its PostgreSQL service there, then choose Check destination again.",
        "MIGRATION_DB_SETUP_CONFLICT" => "A destination container, volume, or network already uses this Compose identity. Review that resource before starting the project database.",
        "MIGRATION_DB_SETUP_CHANGED" => "The database setup details changed. Review the destination setup again.",
        "MIGRATION_DB_SETUP_CONFIG" => "Dockyard could not reproduce this Compose file with the verified project-local environment files. Check App files and the project’s Compose references.",
        "MIGRATION_DB_SETUP_RELEASE" => "The saved snapshot and the verified app files do not identify the same project configuration. Copy the active release in App files, then retry this review.",
        "MIGRATION_DB_SETUP_FILE_PATH" => "An environment file points outside the verified project files or uses a reserved path. Check the project’s env_file paths, copy the app files again and retry this review.",
        "MIGRATION_DB_SETUP_ENV_FILE" => "A required env_file is missing from the project copy. Check the active Compose file under App files and copy its environment files again.",
        "MIGRATION_DB_SETUP_ENV_CONTROL" => "The project’s .env contains Docker or Compose control settings. Review those settings before starting PostgreSQL on this server.",
        "MIGRATION_DB_SETUP_COMPOSE_PARSE" => "The active Compose document could not be read. Check its services and env_file declarations in App files.",
        "MIGRATION_DB_SETUP_AUXILIARY" => "This Compose file uses an include, an extended service or another external configuration source. Automatic PostgreSQL setup requires a self-contained project configuration.",
        "MIGRATION_DB_SETUP_PROJECT_NAME" => "The Compose project name could not be resolved to a valid Docker project name. Check the name in the active Compose file.",
        "MIGRATION_DB_SETUP_INTERPOLATION" => "Docker Compose could not expand a variable with the copied environment. Check the variables referenced in the active Compose file and its .env.",
        "MIGRATION_DB_SETUP_COMPOSE_CLI" => "The Docker Compose plugin on this server does not support the configuration check. Update the plugin and retry this review.",
        "MIGRATION_DB_SETUP_RENDER" => "Docker Compose could not load the copied project on this server. Check that the destination Compose plugin supports the active configuration.",
        "MIGRATION_DB_SETUP_IMAGE" => "The PostgreSQL image in the copied Compose file differs from the active release. Verify the project’s image and environment in App files.",
        "MIGRATION_DB_SETUP_SERVICE" => "Automatic setup cannot reproduce one of this PostgreSQL service’s Compose settings. Review the database service definition, or prepare it on the destination and choose Check destination again.",
        "MIGRATION_DB_SETUP_PULL_POLICY" => "The database’s pull_policy needs a published PostgreSQL image. Check its image and pull_policy in the project’s Compose file.",
        "MIGRATION_DB_SETUP_ENV" => "The PostgreSQL credentials or initialization settings could not be matched to the active release. Check the database service’s environment in the project Compose file.",
        "MIGRATION_DB_SETUP_VOLUME" => "Automatic setup needs a project-owned local named volume mounted at the PostgreSQL data directory. Review the project’s Compose storage.",
        "MIGRATION_DB_SETUP_NETWORK" => "Automatic setup requires a private project-owned Docker network. Review the project’s Compose networks.",
        "MIGRATION_DB_SETUP_PORT" => "The Compose file publishes PostgreSQL outside loopback. Limit its host port to loopback or prepare the service on the destination.",
        "MIGRATION_DB_SETUP_BUSY" => "Another database setup is running. Check the destination again when it finishes.",
        "MIGRATION_DB_APP_FOLDER" => "This folder could not be matched to a verified Dockyard destination setup. Check App files on the source project.",
        "MIGRATION_DB_APP_INVENTORY" => "Dockyard could not match the existing containers and the database volume to this project’s destination setup.",
        "MIGRATION_DB_APP_CHANGED" => "The project changed since review. Check the destination again.",
        "MIGRATION_DB_APP_IMAGE" => "Docker could not pull or inspect the reviewed app image. Check the image name and registry access on this server.",
        "MIGRATION_DB_APP_VOLUME" => "The app image declares a data volume. Review its storage before creating the container.",
        "MIGRATION_DB_APP_CREATE_PLAN" => "Docker Compose could not preview a change limited to this app container. Check the destination networks, storage, and Compose plugin before retrying.",
        "MIGRATION_DB_APP_CREATE" => "Docker could not create the reviewed container. Check the project again before retrying.",
        "MIGRATION_DB_APP_VERIFY" => "Dockyard could not confirm the new container is stopped and the existing containers match the review. Recheck the project.",
        "MIGRATION_DB_SETUP_START" => "Docker could not start the reviewed PostgreSQL service. Check image access, available disk space and port conflicts on the destination, then retry setup.",
        "MIGRATION_DB_SETUP_WAIT" | "MIGRATION_DB_SETUP_TARGET" => "PostgreSQL started but has not passed the restore checks. Choose Check destination again for its status. Your snapshot is saved.",
        "MIGRATION_DB_SPACE" => "The destination has insufficient free space for this database operation.",
        "MIGRATION_DB_INCOMPLETE" | "MIGRATION_DB_VERIFY" => "The dump transfer or integrity check failed. Stage a fresh dump.",
        "MIGRATION_DB_STORAGE" | "MIGRATION_DB_LIMIT" => "Dockyard could not safely read or store the database migration data.",
        "MIGRATION_DB_BUSY" | "MIGRATION_DB_CONFLICT" => "Another database operation or a previous archive occupies this staging location. Refresh the saved dumps.",
        "MIGRATION_DB_NAME" => "Enter a valid destination database name of up to 63 UTF-8 bytes.",
        "MIGRATION_DB_LOCALE" | "MIGRATION_DB_CREATE" => "The target could not create or match the source encoding and locale. Check its PostgreSQL configuration and available locales.",
        "MIGRATION_DB_NOT_EMPTY" => "This database contains objects or has active clients. Choose a fresh database for the restore.",
        "MIGRATION_DB_RESTORE" => "PostgreSQL failed the restore. Check destination extensions and required policy roles before retrying.",
        "MIGRATION_DB_READBACK" | "MIGRATION_DB_RECEIPT" => "Restore verification did not finish successfully. Keep using the source and inspect the destination before retrying.",
        "DOCKER_UNAVAILABLE" => "Dockyard could not read the Docker inventory on this server.",
        "MIGRATION_CONFIG_UNAVAILABLE" => "The migrator could not read the Dockyard policy on this server.",
        _ => "The helper stopped without reporting a recognized cause.",
    }
}

#[path = "migration_app.rs"]
pub mod app_container;
#[path = "migration_cutover.rs"]
pub mod cutover;
#[path = "migration_databases.rs"]
pub mod databases;
#[path = "migration_folder_upload.rs"]
mod folder_upload;
#[path = "migration_direct.rs"]
mod direct;
#[path = "migration_folder.rs"]
mod folder;
#[path = "migration_mongo.rs"]
pub mod mongo;
#[path = "migration_stream.rs"]
mod stream;
#[path = "migration_volumes.rs"]
pub mod volumes;

// Only local operations, typed transport errors and recognized helper codes go
// into diagnostics. Remote stderr may contain paths, configuration or secrets.
fn interrupted(host: &Host, mode: &str, step: &str, reason: impl std::fmt::Display) -> String {
    let advice = match mode {
        "stage" | "verify" => "Dockyard could not confirm the destination configuration. Check its SSH connection and retry. Dockyard will verify any saved configuration first.",
        "volume-direct" => "Choose Verify existing volume to check whether the destination finished saving the copy.",
        "check" | "setup" => "Check server readiness again. If setup is still required, retry the helper installation.",
        _ => "Check the migrator and verify the operation again.",
    };
    format!("Connection to {} was interrupted. {advice}\n\nOperation: {mode}\nSSH step: {step}\nTransport: {reason}", host.name)
}

fn helper_error(host: &Host, mode: &str, diagnostic: &str, status: Option<i32>) -> String {
    let message = error_message(diagnostic);
    let code = diagnostic.trim().lines().last().unwrap_or("").trim();
    let known = message != error_message("");
    format!("{} · {message}\n\nOperation: {mode}\nHelper code: {}\nExit status: {}",
        host.name, if known { code } else { "unreported" },
        status.map_or_else(|| "unavailable".into(), |s| s.to_string()))
}

fn io_reason(session: &Session, error: &std::io::Error) -> String {
    if let Some(ssh) = ssh2::Error::last_session_error(session) {
        return format!("{:?} (libssh2 {})", error.kind(), ssh.code());
    }
    match error.raw_os_error() {
        Some(n) => format!("{:?} (OS {n})", error.kind()),
        None => format!("{:?}", error.kind()),
    }
}

#[derive(Debug)]
enum RemoteFailure {
    Disconnected(String),
    StageMissing(String),
    Other(String),
}

impl RemoteFailure {
    fn transport(message: String, code: Option<ssh2::ErrorCode>) -> Self {
        match code {
            Some(ssh2::ErrorCode::Session(-7 | -9 | -13 | -30 | -43 | -45)) => {
                Self::Disconnected(message)
            }
            _ => Self::Other(message),
        }
    }
}

impl From<String> for RemoteFailure {
    fn from(message: String) -> Self {
        Self::Other(message)
    }
}

impl From<RemoteFailure> for String {
    fn from(error: RemoteFailure) -> String {
        match error {
            RemoteFailure::Disconnected(message)
            | RemoteFailure::StageMissing(message)
            | RemoteFailure::Other(message) => message,
        }
    }
}

fn open_remote(
    session: &Session,
    host: &Host,
    mode: &str,
    args: &[&str],
    lease: &terminal::Lease,
) -> Result<ssh2::Channel, RemoteFailure> {
    // Editing an unmanaged Compose file runs entirely in the bootstrap.
    let release = if mode == "folder-compose" {
        None
    } else {
        Some(updater::migrator_release()?)
    };
    let hash = release.as_ref().map_or("unused", |(_, hash)| hash.as_str());
    let setup_commit = release
        .as_ref()
        .filter(|_| mode == "setup")
        .map(|(commit, _)| commit.as_str());
    let fields = [mode, hash, &host.id, &host.key, &host.pin];
    // Keep SSH exec requests small even as the bootstrap grows.
    fn packed(script: &str) -> String {
        use base64::{engine::general_purpose::STANDARD, Engine};
        use flate2::{write::ZlibEncoder, Compression};
        let mut z = ZlibEncoder::new(Vec::new(), Compression::fast());
        z.write_all(script.as_bytes()).expect("in-memory compression");
        format!("exec(__import__(\"zlib\").decompress(__import__(\"base64\").b64decode(\"{}\")))", STANDARD.encode(z.finish().expect("in-memory compression")))
    }
    static HELPER: std::sync::LazyLock<String> = std::sync::LazyLock::new(|| packed(BOOTSTRAP));
    static DIRECT: std::sync::LazyLock<String> = std::sync::LazyLock::new(|| packed(include_str!("../../updater/direct_folder.py")));
    let mut command = if matches!(mode, "db-folder-direct" | "db-snapshot-direct" | "volume-direct") {
        format!("python3 -c '{}' '{}'", *DIRECT, *HELPER)
    } else {
        format!("python3 -c '{}'", *HELPER)
    };
    for arg in fields
        .into_iter()
        .chain(setup_commit)
        .chain(args.iter().copied())
    {
        if arg.is_empty()
            || !arg
                .bytes()
                .all(|b| b.is_ascii_alphanumeric() || b"._-".contains(&b))
        {
            return Err(RemoteFailure::Other("Invalid migrator request.".into()));
        }
        command.push_str(&format!(" '{arg}'"));
    }
    lease.check()?;
    session.set_timeout(if mode == "setup" { 120000 } else { 60000 });
    let failure = |step, e: ssh2::Error| {
        RemoteFailure::transport(interrupted(host, mode, step, e.code()), Some(e.code()))
    };
    let mut ch = session
        .channel_session()
        .map_err(|e| failure("open channel", e))?;
    ch.exec(&command)
        .map_err(|e| failure("execute migrator", e))?;
    Ok(ch)
}

fn remote(
    session: &Session,
    host: &Host,
    mode: &str,
    args: &[&str],
    input: Option<&[u8]>,
    limit: usize,
    lease: &terminal::Lease,
) -> Result<Zeroizing<Vec<u8>>, String> {
    remote_checked(session, host, mode, args, input, limit, lease, || {}).map_err(String::from)
}

#[allow(clippy::too_many_arguments)]
fn remote_checked(
    session: &Session,
    host: &Host,
    mode: &str,
    args: &[&str],
    input: Option<&[u8]>,
    limit: usize,
    lease: &terminal::Lease,
    request_sent: impl FnOnce(),
) -> Result<Zeroizing<Vec<u8>>, RemoteFailure> {
    let io_failure = |step, e: std::io::Error| {
        let code = ssh2::Error::last_session_error(session).map(|e| e.code());
        RemoteFailure::transport(interrupted(host, mode, step, io_reason(session, &e)), code)
    };
    let ssh_failure = |step, e: ssh2::Error| {
        RemoteFailure::transport(interrupted(host, mode, step, e.code()), Some(e.code()))
    };
    let mut ch = open_remote(session, host, mode, args, lease)?;
    if let Some(bytes) = input {
        for chunk in bytes.chunks(64 * 1024) {
            lease.check()?;
            ch.write_all(chunk)
                .map_err(|e| io_failure("write input", e))?;
        }
    }
    ch.send_eof().map_err(|e| ssh_failure("send EOF", e))?;
    request_sent();
    let mut bytes = Zeroizing::new(Vec::new());
    Read::by_ref(&mut ch)
        .take((limit + 1) as u64)
        .read_to_end(&mut bytes)
        .map_err(|e| io_failure("read output", e))?;
    if bytes.len() > limit {
        return Err(RemoteFailure::Other(
            "The migrator response exceeded its size limit.".into(),
        ));
    }
    let mut diagnostic = Zeroizing::new(String::new());
    ch.stderr()
        .take(4096)
        .read_to_string(&mut diagnostic)
        .map_err(|e| io_failure("read helper status", e))?;
    ch.wait_close()
        .map_err(|e| ssh_failure("close channel", e))?;
    let status = ch
        .exit_status()
        .map_err(|e| ssh_failure("read exit status", e))?;
    if status != 0 {
        let message = helper_error(host, mode, &diagnostic, Some(status));
        if mode == "verify"
            && diagnostic.trim().lines().last().map(str::trim) == Some("MIGRATION_STAGE_MISSING")
        {
            return Err(RemoteFailure::StageMissing(message));
        }
        return Err(RemoteFailure::Other(message));
    }
    lease.check()?;
    Ok(bytes)
}

#[derive(Serialize, Deserialize, PartialEq, Eq)]
#[serde(rename_all = "snake_case")]
enum HelperState {
    Ready,
    SetupRequired,
}
#[derive(Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Helper {
    server: String,
    state: HelperState,
}

fn probe(session: &Session, h: &Host, lease: &terminal::Lease) -> Result<Helper, String> {
    let bytes = remote(session, h, "check", &[], None, 2048, lease)?;
    let result: Helper =
        serde_json::from_slice(&bytes).map_err(|_| "Invalid migrator readiness response.")?;
    if result.server != h.id {
        return Err("The migrator reported a different server identity.".into());
    }
    Ok(result)
}

#[derive(Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Side {
    Source,
    Destination,
}

#[tauri::command]
pub async fn migration_helper(
    app: AppHandle,
    c: State<'_, Control>,
    server_account: String,
    destination_id: String,
    side: Side,
    install: bool,
) -> Result<Helper, String> {
    let _gate = c.server_gate.lock().await;
    let (from, to, lease) = hosts(&c, &server_account, destination_id).await?;
    let h = match side {
        Side::Source => from,
        Side::Destination => to,
    };
    native_task(&c, move || ensure_helper(&app, &h, &lease, install)).await
}

#[tauri::command]
pub async fn database_browser_helper(
    app: AppHandle,
    c: State<'_, Control>,
    server_account: String,
    install: bool,
) -> Result<Helper, String> {
    let _gate = c.server_gate.lock().await;
    let (h, _, lease) = active_host(&c, &server_account).await?;
    native_task(&c, move || ensure_helper(&app, &h, &lease, install)).await
}
fn ensure_helper(
    app: &AppHandle,
    h: &Host,
    lease: &terminal::Lease,
    install: bool,
) -> Result<Helper, String> {
    lease.check()?;
    let ssh = h.connect(app)?;
    let current = probe(&ssh, h, lease)?;
    if !install || current.state == HelperState::Ready {
        return Ok(current);
    }
    native::authenticate_reason(&format!(
        "Install the Dockyard migration helper on {}",
        h.id
    ))?;
    remote(&ssh, h, "setup", &[], None, 2048, lease)?;
    let result = probe(&ssh, h, lease)?;
    if result.state != HelperState::Ready {
        return Err("The installed helper did not pass its readiness check.".into());
    }
    Ok(result)
}

#[derive(Serialize, Deserialize, PartialEq, Eq)]
#[serde(deny_unknown_fields)]
pub struct Receipt {
    source: String,
    destination: String,
    project: String,
    service: String,
    digest: String,
    release: String,
    files: Vec<String>,
}

fn receipt(bytes: &[u8], selection: &[&str; 4], release: &str) -> Result<Receipt, String> {
    read_receipt(bytes, selection, release, false)
}
fn read_receipt(
    bytes: &[u8],
    selection: &[&str; 4],
    release: &str,
    whole: bool,
) -> Result<Receipt, String> {
    let r: Receipt = serde_json::from_slice(bytes).map_err(|_| "Invalid verification receipt.")?;
    let folder_only = whole && r.digest == "folder" && r.files.is_empty();
    if [&r.source, &r.destination, &r.project, &r.service].map(String::as_str) != *selection
        || !(hex_digest(&r.digest) || folder_only)
        || r.release != release
        || (r.files.is_empty() && !folder_only)
        || r.files.len() > 192
        || !r.files.windows(2).all(|p| p[0] < p[1])
        || r.files.iter().any(|f| {
            f.len() > 512
                || !f.split('/').all(|n| {
                    !n.is_empty()
                        && n != "."
                        && n != ".."
                        && n.bytes()
                            .all(|b| b.is_ascii_alphanumeric() || b"._-".contains(&b))
                })
        })
    {
        return Err("The receipt does not match the selected service and release. Refresh the migration view.".into());
    }
    Ok(r)
}

// Only the destination's configuration stage supports this recovery. Verify
// reads and hashes the private digest directory. Stage atomically publishes it.
fn ensure_configuration(
    dest: &mut Session,
    host: &Host,
    expected: &Receipt,
    lease: &terminal::Lease,
    export: Option<impl FnOnce() -> Result<Zeroizing<Vec<u8>>, String>>,
    reconnect: impl FnOnce() -> Result<Session, String>,
    progress: impl Fn(&'static str),
) -> Result<(), String> {
    let selection = [
        expected.source.as_str(),
        &expected.destination,
        &expected.project,
        &expected.service,
    ];
    let args = [
        selection[0],
        selection[1],
        selection[2],
        selection[3],
        &expected.digest,
    ];
    let validate = |bytes: &[u8]| -> Result<(), RemoteFailure> {
        if receipt(bytes, &selection, &expected.release)? != *expected {
            return Err(RemoteFailure::Other(
                "The destination configuration differs from the reviewed source.".into(),
            ));
        }
        Ok(())
    };
    let mut export = export;
    let mut bundle = None;
    let mut sync = |dest: &Session| -> Result<(), RemoteFailure> {
        lease.check()?;
        let verify = || remote_checked(dest, host, "verify", &args, None, 128 << 10, lease, || {});
        progress("config_verify");
        match verify() {
            Ok(bytes) => return validate(&bytes),
            Err(RemoteFailure::StageMissing(_)) if export.is_some() || bundle.is_some() => {}
            Err(error) => return Err(error),
        }
        if let Some(export) = export.take() {
            progress("config_export");
            bundle = Some(export()?);
        }
        progress("config_stage");
        let staged = remote_checked(
            dest,
            host,
            "stage",
            &args,
            bundle.as_deref().map(Vec::as_slice),
            128 << 10,
            lease,
            || progress("config_receipt"),
        )?;
        validate(&staged)?;
        progress("config_verify");
        validate(&verify()?)
    };
    match sync(dest) {
        Err(RemoteFailure::Disconnected(first)) => {
            lease.check()?;
            progress("config_reconnect");
            let context =
                |last: String| format!("{last}\n\nFirst destination connection failure:\n{first}");
            *dest = reconnect().map_err(&context)?;
            lease.check()?;
            sync(dest).map_err(|e| context(e.into()))
        }
        result => result.map_err(String::from),
    }
}

#[derive(Serialize)]
pub struct PreparationResult {
    #[serde(flatten)]
    configuration: Receipt,
    #[serde(skip_serializing_if = "Option::is_none")]
    folder_copy: Option<folder::FolderReceipt>,
}
#[tauri::command]
pub async fn migration_prepare(
    app: AppHandle,
    c: State<'_, Control>,
    server_account: String,
    destination_id: String,
    project: String,
    service: String,
    release: String,
    verify_only: bool,
) -> Result<PreparationResult, String> {
    prepare_project(
        app,
        c,
        server_account,
        destination_id,
        project,
        service,
        release,
        verify_only,
        None,
    )
    .await
}
#[tauri::command]
pub async fn migration_folder_copy(
    app: AppHandle,
    c: State<'_, Control>,
    server_account: String,
    destination_id: String,
    project: String,
    service: String,
    release: String,
    verify_only: bool,
    on_progress: tauri::ipc::Channel<mongo::Progress>,
) -> Result<PreparationResult, String> {
    prepare_project(
        app,
        c,
        server_account,
        destination_id,
        project,
        service,
        release,
        verify_only,
        Some(on_progress),
    )
    .await
}
#[allow(clippy::too_many_arguments)]
async fn prepare_project(
    app: AppHandle,
    c: State<'_, Control>,
    server_account: String,
    destination_id: String,
    project: String,
    service: String,
    release: String,
    verify_only: bool,
    on_progress: Option<tauri::ipc::Channel<mongo::Progress>>,
) -> Result<PreparationResult, String> {
    if !protocol::id(&project) || !protocol::service_name(&service) || !protocol::token(&release) {
        return Err("Select a managed service and active release.".into());
    }
    let _gate = c.server_gate.lock().await;
    let (from, to, lease) = hosts(&c, &server_account, destination_id).await?;
    native_task(&c, move || {
        lease.check()?;
        let mut dest = to.connect(&app)?;
        if verify_only && on_progress.is_some() {
            if let Some(updates) = &on_progress {
                let _ = updates.send(mongo::Progress { phase: "verify", bytes: 0 });
            }
            let mut verification = stream::Stream::open(&dest, &to, "db-folder-saved",
                &[&from.id, &to.id, &project, &service, &release], &lease)?;
            verification.eof()?;
            let saved = verification.collect(128 << 10)?;
            drop(verification);
            if let Some(mut saved) = serde_json::from_slice::<Option<serde_json::Value>>(&saved)
                .map_err(|_| "Invalid saved folder verification response.")? {
                let folder = serde_json::from_value(saved.as_object_mut().and_then(|obj| obj.remove("folder_copy"))
                    .ok_or("Missing verified folder receipt.")?).map_err(|_| "Invalid verified folder receipt.")?;
                let saved_service = saved["service"].as_str().filter(|s| protocol::service_name(s))
                    .ok_or("Invalid saved folder service.")?;
                let config = read_receipt(&serde_json::to_vec(&saved).map_err(|_| "Invalid saved configuration.")?,
                    &[&from.id, &to.id, &project, saved_service], &release, true)?;
                folder::validate_saved(&folder, &config)?;
                return Ok(PreparationResult {configuration: config, folder_copy: Some(folder)});
            }
        }
        let source = from.connect(&app)?;
        let selection = [from.id.as_str(), to.id.as_str(), project.as_str(), service.as_str()];
        for (connection, host) in [(&source, &from), (&dest, &to)] {
            if probe(connection, host, &lease)?.state != HelperState::Ready {
                return Err(format!("{} · {}", host.name, error_message("MIGRATION_HELPER_REQUIRED")));
            }
        }

        let whole = on_progress.is_some();
        let fingerprint = || {
            let mut args=selection.to_vec();
            let op=if whole {args.push(&release);"db-folder-config"}else{"fingerprint"};
            let output = remote(&source, &from, op, &args, None, 128 << 10, &lease)?;
            read_receipt(&output, &selection, &release,whole)
        };
        let expected = fingerprint()?;
        let mut args = selection.to_vec();
        args.push(&expected.digest);
        if !verify_only {
            let description = if whole { format!("Copy the entire project folder for {project} from {} to {} ({})? This includes hidden files and credentials. An existing project folder is preserved. Docker volumes have a separate copy step.\n\n{}", from.name,to.name,to.identity()?.server_ip, direct::password_notice(&from, &to)) } else {format!(
                "Copy {} configuration files for {project} / {service} from {} to {} ({}). {}",
                expected.files.len(), from.id, to.id, to.identity()?.server_ip,
                "The copy includes shared project environments and any saved draft. Traffic stays on the source."
            )};
            let approved = native::with_prompt(|| {
                rfd::MessageDialog::new()
                    .set_title(if whole { "Copy project folder" } else { "Copy service configuration" })
                    .set_description(description)
                    .set_buttons(rfd::MessageButtons::OkCancel)
                    .show()
            }) == rfd::MessageDialogResult::Ok;
            if !approved {
                return Err("Copy cancelled.".into());
            }
            native::authenticate_reason(&format!("Copy files for {project} to {}", to.name))?;
        }

        if let Some(updates) = on_progress.as_ref().filter(|_| !verify_only) {
            let copied = folder::direct((&source, &from), (&dest, &to), &expected, &lease, updates,
                || native::direct_ssh_password(to.identity()?))?;
            return Ok(PreparationResult {configuration: expected, folder_copy: Some(copied)});
        }
        if !expected.files.is_empty() {
            ensure_configuration(
                &mut dest, &to, &expected, &lease,
                (!verify_only).then_some(|| remote(&source, &from, "export", &args, None, MAX_WIRE, &lease)),
                || to.connect(&app),
                |phase| {
                    if let Some(updates) = &on_progress {
                        let _ = updates.send(mongo::Progress { phase, bytes: 0 });
                    }
                },
            )?;
            if fingerprint()? != expected {
                return Err("The source or staged configuration changed during verification. Run verification again.".into());
            }
        }
        lease.check()?;
        let folder_copy = if let Some(updates) = on_progress.as_ref() {
            Some(folder::transfer((&source, &from), (&dest, &to), &expected, &lease, updates, verify_only,
                || to.connect(&app))?)
        } else {None};
        Ok(PreparationResult{configuration:expected,folder_copy})
    }).await
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn folder_diagnostics_preserve_codes_without_remote_output() {
        let host = Host { id: "new".into(), name: "Destination".into(), key: String::new(),
            pin: String::new(), ssh: None };
        let error = helper_error(&host, "db-folder-verify", "sensitive output\nMIGRATION_FOLDER_MISSING", Some(1));
        assert!(error.contains("Operation: db-folder-verify"));
        assert!(error.contains("Helper code: MIGRATION_FOLDER_MISSING"));
        assert!(error.contains("Exit status: 1"));
        assert!(!error.contains("sensitive"));
        let unknown = helper_error(&host, "db-folder-stage", "SECRET=example", None);
        assert!(unknown.contains("Helper code: unreported"));
        assert!(!unknown.contains("SECRET"));
        let transport = interrupted(&host, "verify", "open channel", ssh2::ErrorCode::Session(-9));
        assert!(transport.contains("open channel") && transport.contains("-9"));
    }

    #[test]
    fn discovery_and_volume_failures_explain_the_check_and_discard_remote_text() {
        assert!(
            error_message("shell warning\nCONTAINER_OWNERSHIP_UNKNOWN\n")
                .contains("container labels")
        );
        assert!(
            error_message("MIGRATION_INCOMPLETE_CONTAINER_INVENTORY").contains("active release")
        );
        assert!(error_message("MIGRATION_DB_MAINTENANCE").contains("template1"));
        assert!(error_message("MIGRATION_DB_AUTH").contains("local login"));
        assert!(!error_message("remote credentials hidden").contains("credentials"));
    }

    #[test]
    fn receipt_is_bound_to_both_hosts_service_and_release() {
        let selection = ["one", "two", "site", "worker"];
        let mut value = serde_json::json!({
            "source":"one","destination":"two","project":"site","service":"worker","release":"rel-1",
            "digest":"a".repeat(64),"files":["active/.env","working/compose.yml"]
        });
        assert!(receipt(&serde_json::to_vec(&value).unwrap(), &selection, "rel-1").is_ok());
        for (field, wrong) in [
            ("source", "two"),
            ("destination", "one"),
            ("project", "other"),
            ("service", "web"),
            ("release", "rel-2"),
            ("digest", "invalid"),
        ] {
            let mut changed = value.clone();
            changed[field] = wrong.into();
            assert!(receipt(&serde_json::to_vec(&changed).unwrap(), &selection, "rel-1").is_err());
        }
        value["env_file"] = "fixture-only".into();
        assert!(receipt(&serde_json::to_vec(&value).unwrap(), &selection, "rel-1").is_err());
    }
    // The Python fixture supplies only the pins and loopback ports of the two
    // disposable containers it created. Exercise the same SSH channels as IPC.
    pub(super) fn fixture_connection(id: &str) -> (Session, Host) {
        #[derive(Deserialize)]
        struct Peer {
            port: u16,
            ssh_pin: String,
            tls_pin: String,
            migrator_sha256: String,
        }
        let peers: std::collections::HashMap<String, Peer> = serde_json::from_str(
            &std::env::var("DOCKYARD_TEST_MIGRATION_PEERS").expect("run the two-server fixture"),
        )
        .unwrap();

        let peer = &peers[id];
        crate::updater::use_fixture_release(&peer.migrator_sha256);
        let (session, _) = crate::setup::connect("127.0.0.1", peer.port, Some(&peer.ssh_pin)).unwrap();
        session
            .userauth_password("root", "dockyard-fixture-only")
            .unwrap();
        let host = Host {
            id: id.into(),
            name: id.into(),
            key: "control-01".into(),
            pin: peer.tls_pin.clone(),
            ssh: None,
        };
        (session, host)
    }

    #[test]
    #[ignore = "run via desktop/tests/ssh/test_migrator.py"]
    fn pinned_ssh_relay() {
        let (source, from) = fixture_connection("old");
        let (mut dest, to) = fixture_connection("new");
        let lease = terminal::Lease {
            generation: Default::default(),
            expected: 0,
        };
        for (connection, host) in [(&source, &from), (&dest, &to)] {
            remote(connection, host, "setup", &[], None, 2048, &lease).unwrap();
            assert!(probe(connection, host, &lease).unwrap().state == HelperState::Ready);
        }
        let choice = ["old", "new", "site", "web"];
        let expected = receipt(
            &remote(
                &source,
                &from,
                "fingerprint",
                &choice,
                None,
                128 << 10,
                &lease,
            )
            .unwrap(),
            &choice,
            "release-a",
        )
        .unwrap();
        let mut args = choice.to_vec();
        args.push(&expected.digest);
        let missing = ensure_configuration(
            &mut dest,
            &to,
            &expected,
            &lease,
            None::<fn() -> Result<Zeroizing<Vec<u8>>, String>>,
            || panic!("missing configuration is a helper response"),
            |_| {},
        )
        .unwrap_err();
        assert!(missing.contains("MIGRATION_STAGE_MISSING"));

        // Lose the actual SSH reply after the helper publishes the digest.
        // An independent pinned session confirms publication before the cut.
        use std::{
            cell::Cell,
            os::fd::AsRawFd,
            time::{Duration, Instant},
        };
        let observer = fixture_connection("new").0;
        let socket = dest.clone();
        let stages = Cell::new(0);
        let reconnects = Cell::new(0);
        ensure_configuration(
            &mut dest,
            &to,
            &expected,
            &lease,
            Some(|| remote(&source, &from, "export", &args, None, MAX_WIRE, &lease)),
            || {
                reconnects.set(reconnects.get() + 1);
                Ok(fixture_connection("new").0)
            },
            |phase| {
                if phase != "config_receipt" {
                    return;
                }
                stages.set(stages.get() + 1);
                let deadline = Instant::now() + Duration::from_secs(5);
                loop {
                    match remote_checked(
                        &observer,
                        &to,
                        "verify",
                        &args,
                        None,
                        128 << 10,
                        &lease,
                        || {},
                    ) {
                        Ok(saved) => {
                            assert!(receipt(&saved, &choice, "release-a").unwrap() == expected);
                            break;
                        }
                        Err(RemoteFailure::StageMissing(_)) if Instant::now() < deadline => {
                            std::thread::sleep(Duration::from_millis(25))
                        }
                        Err(error) => panic!("fixture configuration was not published: {error:?}"),
                    }
                }
                let fd = socket.as_raw_fd();
                // Discard queued reply bytes before closing the fixture socket.
                let mut discarded = [0u8; 4096];
                while unsafe {
                    libc::recv(
                        fd,
                        discarded.as_mut_ptr().cast(),
                        discarded.len(),
                        libc::MSG_DONTWAIT,
                    )
                } > 0
                {}
                assert_eq!(unsafe { libc::shutdown(fd, libc::SHUT_RDWR) }, 0);
            },
        )
        .unwrap();
        assert_eq!((stages.get(), reconnects.get()), (1, 1));
        ensure_configuration(
            &mut dest,
            &to,
            &expected,
            &lease,
            Some(|| panic!("a verified configuration must not be exported again")),
            || panic!("verified configuration needs no reconnect"),
            |_| {},
        )
        .unwrap();
        let verified = remote(&dest, &to, "verify", &args, None, 128 << 10, &lease).unwrap();
        assert!(receipt(&verified, &choice, "release-a").unwrap() == expected);
    }
}
