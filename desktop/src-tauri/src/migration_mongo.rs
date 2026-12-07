use super::{hex_digest, hosts, remote, stream::Stream, Host};
use crate::{native, native_task, protocol, terminal, Control};
use serde::{Deserialize, Serialize};
use sha2::{Digest, Sha256};
use ssh2::Session;
use tauri::{ipc::Channel, AppHandle, State};

#[derive(Deserialize, Serialize, PartialEq, Eq)]
struct Origin {
    source: String,
    destination: String,
    project: String,
    folder: String,
    compose_file: String,
    app: String,
    environment: String,
    service: String,
    container: String,
    major: u32,
}
#[derive(Deserialize, Serialize)]
pub struct Catalog {
    #[serde(flatten)]
    origin: Origin,
    databases: Vec<String>,
}
fn name(s: &str) -> bool {
    !s.is_empty()
        && s.len() <= 63
        && s.bytes()
            .all(|b| b.is_ascii_alphanumeric() || b"_-".contains(&b))
        && !["admin", "local", "config"].contains(&s.to_ascii_lowercase().as_str())
        && !s.to_ascii_lowercase().starts_with("dockyard_tmp_")
}
fn catalog(
    ssh: &Session,
    from: &Host,
    to: &Host,
    project: &str,
    mongo: &str,
    lease: &terminal::Lease,
) -> Result<Catalog, String> {
    let bytes = remote(
        ssh,
        from,
        "db-mongo-catalog",
        &[&from.id, &to.id, project, mongo],
        None,
        1 << 20,
        lease,
    )?;
    let c: Catalog = serde_json::from_slice(&bytes).map_err(|_| "Invalid MongoDB catalog.")?;
    let o = &c.origin;
    if o.source != from.id
        || o.destination != to.id
        || o.project != project
        || o.service != mongo
        || !hex_digest(&o.container)
        || !protocol::id(&o.folder)
        || o.major == 0
        || c.databases.iter().any(|s| !name(s))
    {
        return Err("Refresh this project’s MongoDB catalog.".into());
    }
    Ok(c)
}
#[tauri::command]
pub async fn migration_mongo_catalog(
    app: AppHandle,
    c: State<'_, Control>,
    server_account: String,
    destination_id: String,
    project: String,
    mongo: String,
) -> Result<Catalog, String> {
    if !protocol::id(&project) || !protocol::service_name(&mongo) {
        return Err("Select the project’s MongoDB service.".into());
    }
    let _gate = c.server_gate.lock().await;
    let (from, to, lease) = hosts(&c, &server_account, destination_id).await?;
    native_task(&c, move || {
        catalog(&from.connect(&app)?, &from, &to, &project, &mongo, &lease)
    })
    .await
}
#[derive(Deserialize)]
struct Plan {
    service: String,
    folder: String,
    create: bool,
    token: String,
    #[serde(default)]
    volume: String,
}
#[derive(Serialize, Deserialize, PartialEq, Eq)]
pub struct Contents {
    collections: u64,
    documents: u64,
    indexes: u64,
    digest: String,
}
#[derive(Deserialize)]
struct Seal {
    #[serde(flatten)]
    contents: Contents,
    bytes: u64,
    sha256: String,
}
#[derive(Deserialize, Serialize)]
pub struct Restored {
    #[serde(flatten)]
    contents: Contents,
    database: String,
    service: String,
}
#[derive(Serialize, Clone)]
pub struct Progress {
    pub phase: &'static str,
    pub bytes: u64,
}
#[tauri::command]
#[allow(clippy::too_many_arguments)]
pub async fn migration_mongo_copy(
    app: AppHandle,
    c: State<'_, Control>,
    server_account: String,
    destination_id: String,
    project: String,
    service: String,
    digest: String,
    mongo: String,
    source_db: String,
    target_db: String,
    on_progress: Channel<Progress>,
) -> Result<Restored, String> {
    if !protocol::id(&project)
        || !protocol::service_name(&mongo)
        || !protocol::service_name(&service)
        || !hex_digest(&digest)
        || !name(&source_db)
        || !name(&target_db)
    {
        return Err("Select the project and an application database.".into());
    }
    let _gate = c.server_gate.lock().await;
    let (from, to, lease) = hosts(&c, &server_account, destination_id).await?;
    native_task(&c,move||{
        let src=from.connect(&app)?;let dst=to.connect(&app)?;
        let cat=catalog(&src,&from,&to,&project,&mongo,&lease)?;
        if !cat.databases.contains(&source_db){return Err("The source database changed. Refresh the list.".into())}
        let source_hex=hex::encode(&source_db);let target_hex=hex::encode(&target_db);
        let mut args=vec![from.id.as_str(),to.id.as_str(),&project,&service,&digest,&mongo,&source_hex,&target_hex];
        let origin=serde_json::to_vec(&cat.origin).map_err(|_|"Invalid source identity.")?;
        let raw=remote(&dst,&to,"db-mongo-plan",&args,Some(&origin),16384,&lease)?;
        let plan:Plan=serde_json::from_slice(&raw).map_err(|_|"Invalid MongoDB setup plan.")?;
        if plan.service!=mongo || !hex_digest(&plan.token){return Err("Refresh the destination plan.".into())}
        let setup=if plan.create{format!("Start {mongo} in {} using {}.",plan.folder,plan.volume)}else{format!("Use the project's running {mongo} service.")};
        let text=format!("Copy {source_db} on {} to {target_db} on {}?\n\n{setup}\n\nPause source writes and keep destination workers stopped for the final transfer. Dockyard preserves existing collections.",from.name,to.name);
        if native::with_prompt(||rfd::MessageDialog::new().set_title("Copy MongoDB").set_description(text).set_buttons(rfd::MessageButtons::OkCancel).show())!=rfd::MessageDialogResult::Ok{return Err("MongoDB copy cancelled.".into())}
        native::authenticate_reason(&format!("Copy {source_db} to {}",to.name))?;
        let progress=|phase,bytes|{let _=on_progress.send(Progress{phase,bytes});};
        args.push(&cat.origin.container);
        let mut source=Stream::open(&src,&from,"db-mongo-export",&args,&lease)?;
        source.eof()?;progress("dump",0);
        let header=source.line()?;
        let actual:Origin=serde_json::from_slice(&header).map_err(|_|"Invalid MongoDB archive header.")?;
        if actual!=cat.origin{return Err("The MongoDB source changed. Refresh the project.".into())}
        args.pop();args.push(&plan.token);
        let mut dest=Stream::open(&dst,&to,"db-mongo-import",&args,&lease)?;
        dest.write(&header)?;
        let mut hash=Sha256::new();
        let transferred=source.copy_frames(&mut dest,|b| hash.update(b),|n|progress("transfer",n))?;
        let footer=source.line()?;source.end()?;
        let seal:Seal=serde_json::from_slice(&footer).map_err(|_|"Invalid MongoDB archive checksum.")?;
        if transferred==0 || seal.bytes!=transferred || seal.sha256!=hex::encode(hash.finalize()) || !hex_digest(&seal.contents.digest){return Err("MongoDB archive verification failed.".into())}
        dest.write(&footer)?;dest.eof()?;progress("restore",transferred);
        let receipt:Restored=serde_json::from_slice(&dest.line()?).map_err(|_|"Invalid MongoDB restore receipt.")?;dest.end()?;
        if receipt.database!=target_db || receipt.service!=mongo || receipt.contents!=seal.contents{return Err("The destination differed from the source MongoDB snapshot.".into())}
        Ok(receipt)
    }).await
}
