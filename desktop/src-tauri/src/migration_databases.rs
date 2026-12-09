// The webview receives catalog entries and verification receipts. Archive bytes
// travel directly between the enrolled servers during the initial PostgreSQL copy.
use super::{hex_digest, hosts, remote, stream::Stream, Host};
use crate::{native, native_task, protocol, terminal, Control};
use serde::{de::DeserializeOwned, Deserialize, Serialize};
use sha2::{Digest, Sha256};
use ssh2::Session;
use tauri::{AppHandle, State};

#[path = "migration_sources.rs"]
pub mod sources;

#[derive(Deserialize, Serialize)]
pub struct Endpoint {
    id: String,
    name: String,
    kind: String,
    #[serde(default)]
    compose: String,
    #[serde(default)]
    service: String,
    #[serde(default)]
    default_db: String,
}
#[derive(Deserialize, Serialize)]
pub struct Database {
    name: String,
    token: String,
}
#[derive(Deserialize, Serialize)]
pub struct Catalog {
    databases: Vec<Database>,
    recovery: bool,
}
#[derive(Deserialize, Serialize)]
pub struct Target {
    #[serde(flatten)]
    endpoint: Endpoint,
    cluster_id: String,
    #[serde(default)]
    problem: String,
}
#[derive(Deserialize, Serialize, PartialEq, Eq)]
struct Header {
    source: String,
    destination: String,
    project: String,
    endpoint: String,
    token: String,
    id: String,
    database: String,
    origin: String,
    captured: String,
    cluster_id: String,
}
#[derive(Deserialize, Serialize, PartialEq, Eq)]
struct Contents {
    tables: u64,
    rows: u64,
    large_objects: u64,
    large_bytes: u64,
    data_hash: String,
}
#[derive(Deserialize, Serialize, PartialEq, Eq)]
struct Seal {
    #[serde(flatten)]
    contents: Contents,
    bytes: u64,
    sha256: String,
    binding: String,
}
#[derive(Deserialize, Serialize, PartialEq, Eq)]
pub struct Dump {
    #[serde(flatten)]
    header: Header,
    #[serde(flatten)]
    seal: Seal,
}
#[derive(Deserialize, Serialize)]
pub struct Restored {
    dump: String,
    digest: String,
    database: String,
    endpoint: String,
    cluster_id: String,
    oid: u32,
    #[serde(flatten)]
    contents: Contents,
}

fn parse<T: DeserializeOwned>(data: &[u8]) -> Result<T, String> {
    serde_json::from_slice(data)
        .map_err(|_| "The migrator returned invalid database metadata.".into())
}
fn metadata<T: DeserializeOwned>(
    ssh: &Session,
    host: &Host,
    op: &str,
    args: &[&str],
    lease: &terminal::Lease,
) -> Result<T, String> {
    parse(&remote(ssh, host, op, args, None, 4 << 20, lease)?)
}
fn archive_id(id: &str) -> bool {
    id.len() == 32
        && id
            .bytes()
            .all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b))
}
fn valid_endpoint(id: &str) -> bool {
    id.strip_prefix("docker-").is_some_and(hex_digest)
        || id
            .strip_prefix("host-")
            .and_then(|n| n.parse::<u16>().ok())
            .is_some_and(|n| n > 0)
}
fn selected(project: &str) -> Result<(), String> {
    if protocol::id(project) {
        Ok(())
    } else {
        Err("Select a Compose project.".into())
    }
}
fn matches(h: &Header, selection: &[&str; 3]) -> bool {
    [
        h.source.as_str(),
        h.destination.as_str(),
        h.project.as_str(),
    ] == *selection
        && archive_id(&h.id)
        && valid_endpoint(&h.endpoint)
        && hex_digest(&h.token)
        && !h.database.is_empty()
        && h.database.len() <= 63
}
fn archives(
    ssh: &Session,
    to: &Host,
    selection: &[&str; 3],
    lease: &terminal::Lease,
) -> Result<Vec<Dump>, String> {
    let list: Vec<Dump> = metadata(ssh, to, "db-dumps", selection, lease)?;
    if list.iter().any(|a| {
        !matches(&a.header, selection)
            || !hex_digest(&a.seal.sha256)
            || !hex_digest(&a.seal.contents.data_hash)
    }) {
        return Err(
            "The saved dump belongs to a different selection or has invalid metadata.".into(),
        );
    }
    Ok(list)
}
#[derive(Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum View {
    Sources,
    Catalog,
    Dumps,
    Targets,
}
#[derive(Serialize)]
#[serde(untagged)]
pub enum Data {
    Sources(Vec<Endpoint>),
    Catalog(Catalog),
    Dumps(Vec<Dump>),
    Targets(Vec<Target>),
}

#[derive(Serialize, Deserialize)]
pub struct SetupOption {
    service: String,
    image: String,
    volume: String,
    mount: String,
    token: String,
}
#[derive(Serialize, Deserialize)]
pub struct SetupPlan {
    folder: String,
    options: Vec<SetupOption>,
}
#[derive(Serialize)]
#[serde(untagged)]
pub enum SetupResult {
    Plan(SetupPlan),
    Started(Target),
}

#[tauri::command]
#[allow(clippy::too_many_arguments)]
pub async fn migration_database_setup(
    app: AppHandle,
    c: State<'_, Control>,
    server_account: String,
    destination_id: String,
    project: String,
    dump: String,
    service: String,
    digest: String,
    approval: Option<String>,
) -> Result<SetupResult, String> {
    selected(&project)?;
    if !archive_id(&dump)
        || !protocol::service_name(&service)
        || !hex_digest(&digest)
        || approval.as_ref().is_some_and(|a| !hex_digest(a))
    {
        return Err("Review the project’s saved snapshot and app files again.".into());
    }
    let _gate = c.server_gate.lock().await;
    let (from, to, lease) = hosts(&c, &server_account, destination_id).await?;
    native_task(&c, move || {
        let ssh = to.connect(&app)?;
        let mut args = vec![from.id.as_str(), to.id.as_str(), &project, &dump, &service, &digest];
        let plan: SetupPlan = metadata(&ssh, &to, "db-setup-plan", &args, &lease)?;
        if plan.options.is_empty() || plan.options.iter().any(|o| !protocol::service_name(&o.service) || !hex_digest(&o.token)) {
            return Err("The destination returned an invalid PostgreSQL setup plan.".into());
        }
        let Some(approval) = approval else { return Ok(SetupResult::Plan(plan)); };
        let option = plan.options.iter().find(|o| o.token == approval)
            .ok_or("The project’s PostgreSQL settings changed. Review setup again.")?;
        let message = format!("Start {} on {} ({})?\n\nImage: {}\nProject folder: {}\nData volume: {} at {}\n\nDockyard will install the verified project files and start this PostgreSQL service. Importing the saved snapshot has its own confirmation.",
            option.service, to.id, to.identity()?.server_ip, option.image, plan.folder, option.volume, option.mount);
        if native::with_prompt(|| rfd::MessageDialog::new().set_title("Set up destination database")
            .set_description(message).set_buttons(rfd::MessageButtons::OkCancel).show()) != rfd::MessageDialogResult::Ok {
            return Err("Database setup cancelled. Your snapshot is saved.".into());
        }
        native::authenticate_reason(&format!("Set up PostgreSQL on {}", to.id))?;
        args.extend([option.service.as_str(), option.token.as_str()]);
        let mut stream = Stream::open(&ssh, &to, "db-setup-apply", &args, &lease)?;
        stream.eof()?;
        let target: Target = parse(&stream.line()?)?;
        stream.end()?;
        if target.endpoint.service != option.service || !target.endpoint.id.strip_prefix("docker-").is_some_and(hex_digest)
            || target.cluster_id.is_empty() || !target.problem.is_empty() {
            return Err("Check the destination again to verify its PostgreSQL service.".into());
        }
        Ok(SetupResult::Started(target))
    }).await
}

#[tauri::command]
pub async fn migration_database_inspect(
    app: AppHandle,
    c: State<'_, Control>,
    server_account: String,
    destination_id: String,
    project: String,
    view: View,
    selector: String,
) -> Result<Data, String> {
    selected(&project)?;
    let _gate = c.server_gate.lock().await;
    let (from, to, lease) = hosts(&c, &server_account, destination_id).await?;
    let scope = match view {
        View::Sources | View::Catalog => {
            Some(sources::ProjectScope::load(&c, &from, &project, &lease).await?)
        }
        _ => None,
    };
    native_task(&c, move || {
        let s = [from.id.as_str(), to.id.as_str(), project.as_str()];
        match view {
            View::Sources | View::Catalog => {
                let ssh = from.connect(&app)?;
                let list = scope.ok_or("Refresh the source project.")?
                    .endpoints(&ssh, &from, &s, &lease)?;
                if matches!(view, View::Sources) {
                    return Ok(Data::Sources(list));
                }
                sources::require_endpoint(&list, &selector)?;
                Ok(Data::Catalog(metadata(
                    &ssh, &from, "db-catalog", &[s[0], s[1], s[2], &selector], &lease,
                )?))
            }
            View::Dumps => Ok(Data::Dumps(archives(&to.connect(&app)?, &to, &s, &lease)?)),
            View::Targets if archive_id(&selector) => Ok(Data::Targets(metadata(
                &to.connect(&app)?,
                &to,
                "db-targets",
                &[s[0], s[1], s[2], &selector],
                &lease,
            )?)),
            _ => Err("Refresh the database selection.".into()),
        }
    })
    .await
}

#[derive(Clone, Serialize)]
pub struct Progress {
    phase: &'static str,
    bytes: u64,
}

fn direct_snapshot(
    source: &Session, from: &Host, dest: &Session, to: &Host, project: &str,
    endpoint: &str, database: &Database, lease: &terminal::Lease,
    progress: impl Fn(&'static str, u64),
    password: impl FnOnce() -> Result<zeroize::Zeroizing<Vec<u8>>, String>,
) -> Result<Dump, String> {
    let args = [&*from.id, &*to.id, project, endpoint, &database.token, &hex::encode(database.name.as_bytes())];
    let dump: Dump = super::direct::run((source, from), (dest, to), "db-snapshot-direct",
        &args, lease, progress, password)?;
    if !matches(&dump.header, &[&from.id, &to.id, project]) || dump.header.endpoint != endpoint
        || dump.header.token != database.token || dump.header.database != database.name
        || dump.seal.bytes == 0 || !hex_digest(&dump.seal.sha256)
        || !hex_digest(&dump.seal.contents.data_hash) || !hex_digest(&dump.seal.binding) {
        return Err("The verified snapshot does not match the selected database.".into());
    }
    Ok(dump)
}

#[tauri::command]
#[allow(clippy::too_many_arguments)]
pub async fn migration_database_dump(
    app: AppHandle,
    c: State<'_, Control>,
    server_account: String,
    destination_id: String,
    project: String,
    endpoint: String,
    token: String,
    on_progress: tauri::ipc::Channel<Progress>,
) -> Result<Dump, String> {
    selected(&project)?;
    if !valid_endpoint(&endpoint) || !hex_digest(&token) {
        return Err("Select a database from the source catalog.".into());
    }
    let _gate = c.server_gate.lock().await;
    let (from, to, lease) = hosts(&c, &server_account, destination_id).await?;
    let scope = sources::ProjectScope::load(&c, &from, &project, &lease).await?;
    native_task(&c, move || {
        let source = from.connect(&app)?;
        let list = scope.endpoints(&source, &from, &[&from.id, &to.id, &project], &lease)?;
        sources::require_endpoint(&list, &endpoint)?;
        let cat: Catalog = metadata(
            &source,
            &from,
            "db-catalog",
            &[&from.id, &to.id, &project, &endpoint],
            &lease,
        )?;
        let db = cat
            .databases
            .iter()
            .find(|d| d.token == token)
            .ok_or("The source database changed. Refresh the catalog.")?;
        native::authenticate_reason(&format!(
            "Copy database {} from {} to {} for {project}",
            db.name, from.id, to.id
        ))?;
        let dest = to.connect(&app)?;
        direct_snapshot(
            &source,
            &from,
            &dest,
            &to,
            &project,
            &endpoint,
            db,
            &lease,
            |phase, bytes| {
                let _ = on_progress.send(Progress { phase, bytes });
            },
            || super::direct::request_password("Copy database", &from, &to, &lease),
        )
    })
    .await
}

#[tauri::command]
#[allow(clippy::too_many_arguments)]
pub async fn migration_database_restore(
    app: AppHandle,
    c: State<'_, Control>,
    server_account: String,
    destination_id: String,
    project: String,
    dump: String,
    endpoint: String,
    cluster: String,
    database: String,
) -> Result<Restored, String> {
    selected(&project)?;
    if !archive_id(&dump)
        || !endpoint.strip_prefix("docker-").is_some_and(hex_digest)
        || cluster.is_empty()
        || cluster.len() > 20
        || !cluster.bytes().all(|b| b.is_ascii_digit())
        || database.is_empty()
        || database.len() > 63
        || database.contains('\0')
        || ["template0", "template1"].contains(&database.as_str())
    {
        return Err(
            "Select a saved dump, a project PostgreSQL service, and a valid database name.".into(),
        );
    }
    let _gate = c.server_gate.lock().await;
    let (from, to, lease) = hosts(&c, &server_account, destination_id).await?;
    native_task(&c,move||{
        let dest=to.connect(&app)?;
        let s=[from.id.as_str(),to.id.as_str(),project.as_str()];
        let a=archives(&dest,&to,&s,&lease)?.into_iter().find(|a|a.header.id==dump).ok_or("Refresh the saved dump list.")?;
        let candidates:Vec<Target>=metadata(&dest,&to,"db-targets",&[s[0],s[1],s[2],&dump],&lease)?;
        let target=candidates.iter().find(|t|t.endpoint.id==endpoint && t.cluster_id==cluster && t.problem.is_empty()).ok_or("The Compose database changed. Refresh the destination services.")?;
        let description=format!("Restore the snapshot of {:?} from {} at {} into {:?} on {}?\n\nProject {} · Compose service {} / {}\n\nDockyard creates the database if needed and checks for existing objects and clients before restoring.",a.header.database,from.id,a.header.captured,database,to.id,project,target.endpoint.compose,target.endpoint.service);
        if native::with_prompt(||rfd::MessageDialog::new().set_title("Restore project database").set_description(description).set_buttons(rfd::MessageButtons::OkCancel).show())!=rfd::MessageDialogResult::Ok{return Err("Restore cancelled.".into());}
        native::authenticate_reason(&format!("Restore a database for {project} on {}",to.id))?;
        let encoded=hex::encode(database.as_bytes());
        let mut dst=Stream::open(&dest,&to,"db-restore",&[s[0],s[1],s[2],&dump,&endpoint,&cluster,&encoded],&lease)?;
        dst.eof()?;
        let r:Restored=parse(&dst.line()?)?;
        dst.end()?;
        if r.dump!=dump || r.digest!=a.seal.sha256 || r.contents!=a.seal.contents || r.database!=database || r.endpoint!=endpoint || r.cluster_id!=cluster || r.oid==0{
            return Err("The restore receipt does not match the selected dump and destination.".into());
        }
        Ok(r)
    }).await
}

#[derive(Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum BrowseView {
    Instances,
    Catalog,
    Tables,
    Rows,
    Cell,
}
#[tauri::command]
#[allow(clippy::too_many_arguments)]
pub async fn database_browse(
    app: AppHandle,
    c: State<'_, Control>,
    server_account: String,
    project: String,
    view: BrowseView,
    endpoint: String,
    token: String,
    relation: u32,
    offset: u32,
    column_offset: u16,
    row_version: String,
) -> Result<serde_json::Value, String> {
    if !protocol::id(&project) {
        return Err("Choose a project to browse its databases.".into());
    }
    let _gate = c.server_gate.lock().await;
    let (host, _, lease) = super::active_host(&c, &server_account).await?;
    native_task(&c, move || {
        let oid = relation.to_string();
        let page = offset.to_string();
        let column = column_offset.to_string();
        let (mode, args): (&str, Vec<&str>) = match view {
            BrowseView::Instances => ("browse-project-instances", vec![&project]),
            BrowseView::Catalog if valid_endpoint(&endpoint) => {
                ("browse-project-catalog", vec![&project, &endpoint])
            }
            BrowseView::Tables if valid_endpoint(&endpoint) && hex_digest(&token) => {
                ("browse-project-tables", vec![&project, &endpoint, &token])
            }
            BrowseView::Rows
                if valid_endpoint(&endpoint)
                    && hex_digest(&token)
                    && relation > 0
                    && offset <= 2147483597
                    && offset % 50 == 0
                    && column_offset <= 1600
                    && column_offset % 32 == 0 =>
            {
                (
                    "browse-project-rows",
                    vec![&project, &endpoint, &token, &oid, &page, &column],
                )
            }
            BrowseView::Cell
                if valid_endpoint(&endpoint)
                    && hex_digest(&token)
                    && relation > 0
                    && column_offset < 1600
                    && offset <= 2147479550
                    && offset % 4096 == 0
                    && row_version.len() <= 40
                    && row_version.split('.').count() == 4
                    && row_version
                        .split('.')
                        .all(|part| part.parse::<u32>().is_ok()) =>
            {
                (
                    "browse-project-cell",
                    vec![
                        &project,
                        &endpoint,
                        &token,
                        &oid,
                        &page,
                        &column,
                        &row_version,
                    ],
                )
            }
            _ => return Err("Refresh the database and select a table.".into()),
        };
        parse(&remote(
            &host.connect(&app)?,
            &host,
            mode,
            &args,
            None,
            8 << 20,
            &lease,
        )?)
    })
    .await
}

#[tauri::command]
pub async fn database_backup(
    app: AppHandle,
    c: State<'_, Control>,
    server_account: String,
    project: String,
    endpoint: String,
    token: String,
    destination: crate::r2::Destination,
    on_progress: tauri::ipc::Channel<u64>,
) -> Result<String, String> {
    if !protocol::id(&project) || !valid_endpoint(&endpoint) || !hex_digest(&token) {
        return Err("Select a project database before backing up.".into());
    }
    let gate = c
        .backup_gate
        .clone()
        .try_lock_owned()
        .map_err(|_| "A database backup is already running.")?;
    let (host, _, lease) = super::active_host(&c, &server_account).await?;
    crate::blocking_task(move || {
        let _gate = gate;
        lease.check()?;
        let store = crate::r2::store(&destination)?;
        let ssh = host.connect(&app)?;
        let mut dump = Stream::open(
            &ssh,
            &host,
            "browse-project-backup",
            &[&project, &endpoint, &token],
            &lease,
        )?;
        dump.eof()?;
        let name: String = parse(&dump.line_limit(512)?)?;
        let now = time::OffsetDateTime::now_utc();
        let file = format!(
            "{}-{:02}{:02}{:02}Z-{}.dump",
            now.date(),
            now.hour(),
            now.minute(),
            now.second(),
            uuid::Uuid::new_v4()
        );
        let object =
            object_store::path::Path::from_iter(["dockyard", &host.id, &project, &name, &file]);
        crate::r2::upload(
            &store,
            &object,
            |buf| {
                let count = dump.read(buf)?;
                if count == 0 { dump.finish()?; }
                Ok(count)
            },
            || lease.check(),
            |bytes| {
                let _ = on_progress.send(bytes);
            },
        )?;
        Ok(format!("r2://{}/{}", destination.bucket, object))
    })
    .await
}

#[derive(Deserialize, Serialize)]
pub struct Checkpoint {
    state: String,
    snapshot: String,
    captured: String,
}
#[derive(Deserialize, Serialize)]
pub struct Applied {
    #[serde(flatten)]
    point: Checkpoint,
    dump: String,
    endpoint: String,
    cluster: String,
    database: String,
    oid: u32,
    changed: u32,
    #[serde(flatten)]
    contents: Contents,
}
#[derive(Serialize)]
pub struct CatchUp {
    applied: Applied,
    checked: Checkpoint,
    caught_up: bool,
    rounds: u8,
}
#[derive(Deserialize)]
struct SyncSeal {
    bytes: u64,
    sha256: String,
}

fn sync_round(
    source: &Session,
    from: &Host,
    dest: &Session,
    to: &Host,
    args: &[&str; 7],
    lease: &terminal::Lease,
    progress: &impl Fn(&'static str, u64),
) -> Result<(Applied, Checkpoint), String> {
    progress("compare", 0);
    let plan = {
        let mut cmd = Stream::open(dest, to, "db-sync-plan", args, lease)?;
        cmd.eof()?;
        cmd.collect(8 << 20)?
    };
    let mut src = Stream::open(source, from, "db-sync-export", &args[..3], lease)?;
    src.write(&plan)?;
    src.eof()?;
    let header = src.line()?;
    let checkpoint: Checkpoint = parse(&header)?;
    if !hex_digest(&checkpoint.state) {
        return Err("Invalid source checkpoint.".into());
    }
    let mut dst = Stream::open(dest, to, "db-sync-apply", args, lease)?;
    dst.write(&header)?;
    let mut hash = Sha256::new();
    progress("transfer", 0);
    let bytes = src.copy_frames(&mut dst, |b| hash.update(b), |n| progress("transfer", n))?;
    let footer = src.line()?;
    let seal: SyncSeal = parse(&footer)?;
    src.end()?;
    if seal.bytes != bytes || seal.sha256 != hex::encode(hash.finalize()) {
        return Err("The database sync transfer failed verification.".into());
    }
    progress("verify", bytes);
    dst.write(&footer)?;
    dst.eof()?;
    let applied: Applied = parse(&dst.line()?)?;
    dst.end()?;
    if applied.dump != args[3]
        || applied.endpoint != args[4]
        || applied.cluster != args[5]
        || hex::encode(applied.database.as_bytes()) != args[6]
        || applied.oid == 0
        || applied.point.state != checkpoint.state
        || applied.point.snapshot != checkpoint.snapshot
        || applied.point.captured != checkpoint.captured
        || !hex_digest(&applied.contents.data_hash)
    {
        return Err("The checkpoint did not match the selected database.".into());
    }
    drop(dst);
    drop(src);
    progress("recheck", bytes);
    let checked = (|| -> Result<Checkpoint, String> {
        let mut cmd = Stream::open(source, from, "db-sync-check", &args[..3], lease)?;
        cmd.write(&plan)?;
        cmd.eof()?;
        let checked: Checkpoint = parse(&cmd.line()?)?;
        cmd.end()?;
        if !hex_digest(&checked.state) {
            return Err("Invalid source fingerprint.".into());
        }
        Ok(checked)
    })()
    .map_err(|e| {
        format!(
            "Destination verified through {}. The source recheck could not finish. {e}",
            applied.point.captured
        )
    })?;
    Ok((applied, checked))
}
#[tauri::command]
#[allow(clippy::too_many_arguments)]
pub async fn migration_database_sync(
    app: AppHandle,
    c: State<'_, Control>,
    server_account: String,
    destination_id: String,
    project: String,
    dump: String,
    endpoint: String,
    cluster: String,
    database: String,
    on_progress: tauri::ipc::Channel<Progress>,
) -> Result<CatchUp, String> {
    selected(&project)?;
    if !archive_id(&dump)
        || !endpoint.strip_prefix("docker-").is_some_and(hex_digest)
        || cluster.is_empty()
        || cluster.len() > 20
        || !cluster.bytes().all(|b| b.is_ascii_digit())
        || database.is_empty()
        || database.len() > 63
        || database.contains('\0')
        || ["template0", "template1"].contains(&database.as_str())
    {
        return Err("Choose a verified restore on the destination.".into());
    }
    let _gate = c.server_gate.lock().await;
    let (from, to, lease) = hosts(&c, &server_account, destination_id).await?;
    native_task(&c, move || {
        let source = from.connect(&app)?;
        let dest = to.connect(&app)?;
        let a = archives(&dest, &to, &[&from.id, &to.id, &project], &lease)?
            .into_iter()
            .find(|d| d.header.id == dump)
            .ok_or("Refresh the saved dump list.")?;
        native::authenticate_reason(&format!(
            "Sync {} on {} into {} on {} for {project}",
            a.header.database, from.id, database, to.id
        ))?;
        let encoded = hex::encode(database.as_bytes());
        let args = [
            from.id.as_str(),
            to.id.as_str(),
            &project,
            &dump,
            &endpoint,
            &cluster,
            &encoded,
        ];
        let progress = |phase, bytes| {
            let _ = on_progress.send(Progress { phase, bytes });
        };
        for rounds in 1..=2 {
            let (applied, checked) =
                sync_round(&source, &from, &dest, &to, &args, &lease, &progress)?;
            let caught_up = applied.point.state == checked.state;
            if caught_up || rounds == 2 {
                return Ok(CatchUp {
                    applied,
                    checked,
                    caught_up,
                    rounds,
                });
            }
        }
        unreachable!()
    })
    .await
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    #[ignore = "requires the two disposable SSH/PostgreSQL fixtures"]
    fn pinned_legacy_database_relay() {
        let (src, from) = super::super::tests::fixture_connection("old");
        let (dst, to) = super::super::tests::fixture_connection("new");
        let lease = terminal::Lease {
            generation: Default::default(),
            expected: 0,
        };
        let s = ["old", "new", "site"];
        let eps: Vec<Endpoint> = metadata(&src, &from, "db-sources", &s, &lease).unwrap();
        let ep = eps
            .iter()
            .find(|e| e.kind == "host" && e.id == "host-55434")
            .unwrap();
        let cat: Catalog = metadata(
            &src,
            &from,
            "db-catalog",
            &[s[0], s[1], s[2], &ep.id],
            &lease,
        )
        .unwrap();
        assert!(cat.databases.iter().all(|d| d.name != "separate_db"));
        let db = cat
            .databases
            .iter()
            .find(|d| d.name == "legacy_app")
            .unwrap();
        let to = Host { ssh: Some(protocol::SshIdentity {
            server_ip: std::env::var("DOCKYARD_TEST_DIRECT_DEST").unwrap(), port: 22,
            host_sha256: String::new(), private_key: String::new(),
        }), ..to };
        let a = direct_snapshot(&src, &from, &dst, &to, s[2], &ep.id, db, &lease, |_, _| {},
            || Ok(zeroize::Zeroizing::new(b"dockyard-fixture-only".to_vec()))).unwrap();
        assert_eq!(a.seal.contents.rows, 2);
        let saved = archives(&dst, &to, &s, &lease).unwrap();
        assert_eq!(saved[0].header.id, a.header.id);
        let candidates: Vec<Target> = metadata(
            &dst,
            &to,
            "db-targets",
            &[s[0], s[1], s[2], &a.header.id],
            &lease,
        )
        .unwrap();
        assert_eq!(candidates.len(), 1);
        let t = &candidates[0];
        assert!(t.problem.is_empty());
        let mut channel = Stream::open(
            &dst,
            &to,
            "db-restore",
            &[
                s[0],
                s[1],
                s[2],
                &a.header.id,
                &t.endpoint.id,
                &t.cluster_id,
                &hex::encode("project_db"),
            ],
            &lease,
        )
        .unwrap();
        channel.eof().unwrap();
        let r: Restored = parse(&channel.line().unwrap()).unwrap();
        channel.end().unwrap();
        assert!(
            r.contents == a.seal.contents && r.digest == a.seal.sha256 && r.dump == a.header.id
        );
    }
    #[test]
    #[ignore = "requires two isolated SSH fixtures with a verified project_db restore"]
    fn pinned_database_sync_and_browse() {
        let (src, from) = super::super::tests::fixture_connection("old");
        let (dst, to) = super::super::tests::fixture_connection("new");
        let lease = terminal::Lease {
            generation: Default::default(),
            expected: 0,
        };
        let s = ["old", "new", "site"];
        let a = archives(&dst, &to, &s, &lease).unwrap().remove(0);
        let targets: Vec<Target> = metadata(
            &dst,
            &to,
            "db-targets",
            &[s[0], s[1], s[2], &a.header.id],
            &lease,
        )
        .unwrap();
        let t = &targets[0];
        let encoded = hex::encode("project_db");
        let args = [
            s[0],
            s[1],
            s[2],
            &a.header.id,
            &t.endpoint.id,
            &t.cluster_id,
            &encoded,
        ];
        let (applied, checked) =
            sync_round(&src, &from, &dst, &to, &args, &lease, &|_, _| {}).unwrap();
        assert_eq!(applied.point.state, checked.state);
        assert_eq!(applied.changed, 1);
        assert_eq!(applied.contents.rows, 3);
        for session in [&src, &dst] {
            assert!(session.is_blocking());
            assert_eq!(session.keepalive_send().unwrap(), 0);
        }
        for (session, host, endpoint, name) in [
            (&src, &from, a.header.endpoint.as_str(), "legacy_app"),
            (&dst, &to, t.endpoint.id.as_str(), "project_db"),
        ] {
            let catalog: Catalog =
                metadata(session, host, "browse-catalog", &[endpoint], &lease).unwrap();
            let token = &catalog
                .databases
                .iter()
                .find(|d| d.name == name)
                .unwrap()
                .token;
            let tables: Vec<serde_json::Value> =
                metadata(session, host, "browse-tables", &[endpoint, token], &lease).unwrap();
            let table = tables.iter().find(|r| r["name"] == "orders").unwrap()["oid"].to_string();
            let page: serde_json::Value = metadata(
                session,
                host,
                "browse-rows",
                &[endpoint, token, &table, "0", "0"],
                &lease,
            )
            .unwrap();
            assert_eq!(page["rows"].as_array().unwrap().len(), 3);
            let version = page["rows"][0]["version"].as_str().unwrap();
            let cell: serde_json::Value = metadata(
                session,
                host,
                "browse-cell",
                &[endpoint, token, &table, "0", "0", version],
                &lease,
            )
            .unwrap();
            assert_eq!(cell["value"], "22");
        }
    }
}
