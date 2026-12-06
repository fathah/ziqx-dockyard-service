// A source-side journal serializes each handoff across desktop restarts and
// different enrolled Macs. A promotion, including a retry, always requires the
// other database to be fenced. DNS requires a separate native confirmation.
use super::{hex_digest, hosts, stream::Stream, Host};
use crate::{
    domain_https::migration_origin, native, native_task, protocol, providers::migration_dns as dns,
    terminal::Lease, Control,
};
use serde::{de::DeserializeOwned, Deserialize, Serialize};
use serde_json::{json, Value};
use sha2::{Digest, Sha256};
use ssh2::Session;
use std::net::Ipv4Addr;
use tauri::{AppHandle, State};

#[derive(Deserialize, Serialize, Clone, PartialEq, Eq)]
#[serde(rename_all = "PascalCase")]
struct Target {
    dump: String,
    endpoint: String,
    cluster: String,
    database: String,
}
#[derive(Deserialize, Serialize, Clone, PartialEq, Eq)]
struct Binding {
    id: String,
    archive: Value,
    target: Target,
    target_oid: u32,
}
#[derive(Deserialize, Serialize, Clone, PartialEq, Eq)]
struct Project {
    project: String,
    release: String,
    domains: Vec<String>,
    path: String,
}
#[derive(Deserialize, Serialize, Clone, PartialEq, Eq)]
struct Record {
    binding: Binding,
    phase: String,
    cycle: u32,
    from: Project,
    to: Project,
    review: dns::Review,
    state: String,
}
#[derive(Serialize)]
pub struct Status {
    phase: String,
    source_database: String,
    database: String,
    source: Ipv4Addr,
    destination: Ipv4Addr,
    domains: Vec<String>,
    state: String,
}
impl Record {
    fn status(&self) -> Status {
        Status {
            phase: self.phase.clone(),
            source_database: self.binding.archive["database"]
                .as_str()
                .unwrap_or_default()
                .into(),
            database: self.binding.target.database.clone(),
            source: self.review.source,
            destination: self.review.destination,
            domains: self.from.domains.clone(),
            state: self.state.clone(),
        }
    }
}
#[derive(Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Action {
    Status,
    Prepare,
    Continue,
    Switch,
    Rollback,
    RollbackDns,
}
#[derive(Deserialize)]
pub struct Input {
    dump: String,
    endpoint: String,
    cluster: String,
    database: String,
    provider: String,
}
fn decode<T: DeserializeOwned>(b: &[u8]) -> Result<T, String> {
    serde_json::from_slice(b).map_err(|_| "The VPS returned an invalid cutover receipt.".into())
}
fn line(v: &impl Serialize) -> Result<Vec<u8>, String> {
    let mut b = serde_json::to_vec(v).map_err(|_| "Invalid cutover request.")?;
    b.push(b'\n');
    Ok(b)
}
fn confirm(title: &str, description: &str) -> Result<(), String> {
    if native::with_prompt(|| {
        rfd::MessageDialog::new()
            .set_title(title)
            .set_description(description)
            .set_buttons(rfd::MessageButtons::OkCancel)
            .show()
    }) != rfd::MessageDialogResult::Ok
    {
        return Err("Confirmation cancelled.".into());
    }
    native::authenticate_reason(title)
}
struct Side<'a> {
    ssh: Session,
    host: &'a Host,
    args: [&'a str; 3],
    lease: &'a Lease,
    ip: Ipv4Addr,
}
impl Side<'_> {
    fn request<T: DeserializeOwned>(
        &self,
        op: &str,
        input: &[u8],
        args: &[&str],
    ) -> Result<T, String> {
        let mut ch = Stream::open(&self.ssh, self.host, op, args, self.lease)?;
        ch.write(input)?;
        ch.eof()?;
        decode(&ch.collect(8 << 20)?)
    }
    fn call<T: DeserializeOwned>(&self, op: &str, r: &Record) -> Result<T, String> {
        self.request(
            op,
            &line(&json!({"binding":r.binding,"cycle":r.cycle}))?,
            &self.args,
        )
    }
    fn gate(&self, op: &str, r: &Record) -> Result<(), String> {
        if self.call::<bool>(op, r)? {
            Ok(())
        } else {
            Err("The database gate could not be verified.".into())
        }
    }
    fn project(&self, b: &Binding, healthy: bool) -> Result<Project, String> {
        let p: Project = self.request(
            if healthy {
                "db-cut-health"
            } else {
                "db-cut-project"
            },
            &line(&json!({"binding":b,"cycle":1}))?,
            &self.args,
        )?;
        if p.project.is_empty() || p.release.is_empty() || p.domains.is_empty() {
            return Err("The running project and its routes could not be verified.".into());
        }
        if healthy {
            for domain in &p.domains {
                self.lease.check()?;
                migration_origin(self.ip, domain, &p.path)?;
            }
        }
        Ok(p)
    }
    fn same_project(&self, r: &Record, p: &Project, health: bool) -> Result<(), String> {
        if self.project(&r.binding, health)? != *p {
            return Err("The project release, readiness path or domain assignments changed. Review the deployment before continuing.".into());
        }
        Ok(())
    }
}
struct Journal<'a> {
    control: Stream<'a>,
    current: Option<Record>,
}
impl Journal<'_> {
    fn store(&mut self, record: Record) -> Result<(), String> {
        let expected = self
            .current
            .as_ref()
            .map(|r| r.phase.as_str())
            .unwrap_or("");
        self.control
            .write(&line(&json!({"expected":expected,"record":record}))?)?;
        let confirmed: Record = decode(&self.control.line_limit(65536)?)?;
        if confirmed != record {
            return Err("The cutover journal changed. Reload its status.".into());
        }
        self.current = Some(confirmed);
        Ok(())
    }
    fn record(&self) -> Result<&Record, String> {
        self.current
            .as_ref()
            .ok_or("Prepare a cutover first.".into())
    }
    fn phase(&mut self, next: &str, state: Option<String>) -> Result<(), String> {
        let mut r = self.record()?.clone();
        r.phase = next.into();
        if let Some(v) = state {
            r.state = v;
        }
        self.store(r)
    }
}
fn sync(sender: &Side, receiver: &Side, r: &Record) -> Result<String, String> {
    let req = line(&json!({"binding":r.binding,"cycle":r.cycle}))?;
    let plan: Value = receiver.call("db-cut-plan", r)?;
    let mut src = Stream::open(
        &sender.ssh,
        sender.host,
        "db-cut-export",
        &sender.args,
        sender.lease,
    )?;
    src.write(&req)?;
    src.write(&line(&plan)?)?;
    src.eof()?;
    let header = src.line()?;
    let checkpoint: Value = decode(&header)?;
    let state = checkpoint["state"]
        .as_str()
        .filter(|s| hex_digest(s))
        .ok_or("Invalid frozen source checkpoint.")?
        .to_owned();
    let mut dst = Stream::open(
        &receiver.ssh,
        receiver.host,
        "db-cut-apply",
        &receiver.args,
        receiver.lease,
    )?;
    dst.write(&req)?;
    dst.write(&header)?;
    let mut sha = Sha256::new();
    let bytes = src.copy_frames(&mut dst, |b| sha.update(b), |_| {})?;
    let footer = src.line()?;
    let seal: Value = decode(&footer)?;
    src.end()?;
    if seal["bytes"].as_u64() != Some(bytes) || seal["sha256"] != hex::encode(sha.finalize()) {
        return Err("Final sync transfer checksum failed.".into());
    }
    dst.write(&footer)?;
    dst.eof()?;
    let applied: Value = decode(&dst.line()?)?;
    dst.end()?;
    let target = &plan["Target"];
    if applied["state"] != state
        || applied["snapshot"] != checkpoint["snapshot"]
        || applied["dump"] != target["Dump"]
        || applied["cluster"] != target["Cluster"]
        || applied["endpoint"] != target["Endpoint"]
        || applied["database"] != target["Database"]
        || applied["oid"] != plan["OID"]
    {
        return Err("The frozen database and restore receipts disagree.".into());
    }
    drop(dst);
    drop(src);
    verify_checkpoint(sender, r, &state)?;
    Ok(state)
}
fn verify_checkpoint(side: &Side, r: &Record, state: &str) -> Result<(), String> {
    let check: Value = side.call("db-cut-check", r)?;
    if !hex_digest(state) || check["state"] != state {
        return Err("The frozen database differs from the verified checkpoint.".into());
    }
    Ok(())
}
fn promote(old: &Side, new: &Side, r: &Record, reverse: bool) -> Result<(), String> {
    old.gate("db-cut-frozen", r)?;
    let step = if reverse { 5 } else { 3 };
    let local: Value = new.call("db-cut-state", r)?;
    if local["public"] == true {
        if local["step"].as_u64() != Some(u64::from(r.cycle) * 10 + step) {
            return Err("The receiving database opened outside this handoff.".into());
        }
    } else {
        verify_checkpoint(old, r, &r.state)?;
        verify_checkpoint(new, r, &r.state)?;
        new.gate(
            if reverse {
                "db-cut-reopen"
            } else {
                "db-cut-promote"
            },
            r,
        )?;
    }
    Ok(())
}
fn dns_check(
    r: &Record,
    reverse: bool,
    partial: bool,
    initial: bool,
    apply: bool,
    lease: &Lease,
) -> Result<bool, String> {
    tauri::async_runtime::block_on(dns::check(
        &r.review, reverse, partial, initial, apply, lease,
    ))
}
fn begin(j: &mut Journal, from: &Side, to: &Side, input: Input) -> Result<(), String> {
    if input.dump.len() != 32
        || !input.dump.bytes().all(|b| b.is_ascii_hexdigit())
        || !input
            .endpoint
            .strip_prefix("docker-")
            .is_some_and(hex_digest)
        || input.cluster.is_empty()
        || input.cluster.len() > 20
        || !input.cluster.bytes().all(|b| b.is_ascii_digit())
        || input.database.is_empty()
        || input.database.len() > 63
        || input.database.contains('\0')
    {
        return Err("Choose a verified project database restore.".into());
    }
    let args = [
        to.args[0],
        to.args[1],
        to.args[2],
        &input.dump,
        &input.endpoint,
        &input.cluster,
        &hex::encode(input.database.as_bytes()),
    ];
    let b: Binding = to.request("db-cut-target", &[], &args)?;
    if b.target.dump != input.dump
        || b.target.endpoint != input.endpoint
        || b.target.cluster != input.cluster
        || b.target.database != input.database
        || b.target_oid == 0
        || b.archive["source"] != from.host.id
        || b.archive["destination"] != to.host.id
        || b.archive["project"] != from.args[2]
    {
        return Err("The restore belongs to another selection.".into());
    }
    let source = from.project(&b, true)?;
    let dest = to.project(&b, true)?;
    if source.domains != dest.domains {
        return Err("Assign the same project hostnames to the new server before cutover.".into());
    }
    let review = tauri::async_runtime::block_on(dns::review(
        input.provider,
        from.ip,
        to.ip,
        &source.domains,
        from.lease,
    ))?;
    let r = Record {
        binding: b,
        phase: "binding".into(),
        cycle: 1,
        from: source,
        to: dest,
        review,
        state: String::new(),
    };
    maintenance_confirm(&r)?;
    from.lease.check()?;
    j.store(r)
}
fn maintenance_confirm(r: &Record) -> Result<(), String> {
    confirm("Start project database maintenance",&format!("Project {}\n{} on {} → {} on {}\n\nConfirm this database is dedicated to this project, its destination app uses the Compose database, and new requests, scheduled work and external writers can pause. Existing transactions must finish and connection pools must drain. Dockyard will verify the final copy and keep the old database closed to writers. A separate confirmation is required for DNS.",r.from.project,r.binding.archive["database"],r.review.source,r.binding.target.database,r.review.destination))
}
fn advance(j: &mut Journal, from: &Side, to: &Side) -> Result<(), String> {
    loop {
        let r = j.record()?.clone();
        match r.phase.as_str() {
            "binding" => {
                to.gate("db-cut-bind", &r)?;
                from.gate("db-cut-bind", &r)?;
                j.phase("freeze_destination", None)?;
            }
            "freeze_destination" => {
                to.gate("db-cut-freeze", &r)?;
                let _: Value = to.call("db-cut-plan", &r)?;
                j.phase("freeze_source", None)?;
            }
            "freeze_source" => {
                from.gate("db-cut-freeze", &r)?;
                j.phase("sync", None)?;
            }
            "sync" => {
                from.same_project(&r, &r.from, false)?;
                to.same_project(&r, &r.to, false)?;
                let state = sync(from, to, &r)?;
                j.phase("promote", Some(state))?;
            }
            "promote" => {
                promote(from, to, &r, false)?;
                to.same_project(&r, &r.to, true)?;
                j.phase("review_dns", None)?;
            }
            "rollback_freeze" => {
                to.gate("db-cut-refreeze", &r)?;
                from.gate("db-cut-reverse-target", &r)?;
                j.phase("reverse_sync", None)?;
            }
            "reverse_sync" => {
                let state = sync(to, from, &r)?;
                j.phase("open_source", Some(state))?;
            }
            "open_source" => {
                promote(to, from, &r, true)?;
                from.same_project(&r, &r.from, true)?;
                j.phase("review_rollback", None)?;
            }
            "cancelling" => {
                to.gate("db-cut-refreeze", &r)?;
                from.gate("db-cut-reopen", &r)?;
                j.phase("rolled_back", None)?;
            }
            _ => return Ok(()),
        }
    }
}
fn routing(j: &mut Journal, from: &Side, to: &Side, reverse: bool) -> Result<(), String> {
    let r = j.record()?.clone();
    let (review, pending, completed, old, new, project) = if reverse {
        (
            "review_rollback",
            "rollback_dns",
            "rolled_back",
            to,
            from,
            &r.from,
        )
    } else {
        ("review_dns", "switch_dns", "live", from, to, &r.to)
    };
    if r.phase != review && r.phase != pending {
        return Err("Complete the database handoff and app verification first.".into());
    }
    old.gate("db-cut-frozen", &r)?;
    new.same_project(&r, project, true)?;
    let partial = reverse || r.phase == pending;
    let initial = !reverse && r.cycle == 1;
    if dns_check(&r, reverse, partial, initial, false, from.lease)? && reverse {
        if r.phase == review || r.phase == pending {
            j.phase(completed, None)?;
        }
        return Ok(());
    }
    confirm(if reverse{"Confirm rollback DNS"}else{"Confirm Cloudflare cutover"},&format!("Update these Cloudflare A records from {} to {}?\n\n{}\n\nThe receiving app passed its direct HTTPS check for this project. The previous database remains closed to application writes.",old.ip,new.ip,r.from.domains.join("\n")))?;
    old.gate("db-cut-frozen", &r)?;
    new.same_project(&r, project, true)?;
    dns_check(&r, reverse, partial, initial, false, from.lease)?;
    if r.phase != pending {
        j.phase(pending, None)?;
    }
    dns_check(&r, reverse, true, initial, true, from.lease)?;
    j.phase(completed, None)
}
#[tauri::command]
pub async fn migration_project_cutover(
    app: AppHandle,
    c: State<'_, Control>,
    server_account: String,
    destination_id: String,
    project: String,
    action: Action,
    input: Option<Input>,
) -> Result<Option<Status>, String> {
    if !protocol::id(&project) {
        return Err("Select a managed project.".into());
    }
    let _gate = c.server_gate.lock().await;
    let _provider = c.provider_gate.lock().await;
    let (src, dst, lease) = hosts(&c, &server_account, destination_id).await?;
    native_task(&c,move||{
        let ip=|h:&Host|->Result<Ipv4Addr,String>{h.identity()?.server_ip.parse().map_err(|_|"A project A record needs an enrolled IPv4 address.".into())};
        let args=[src.id.as_str(),dst.id.as_str(),&project];
        let control=src.connect(&app)?;
        if matches!(action,Action::Status){
            let mut ch=Stream::open(&control,&src,"db-cut-status",&args,&lease)?;ch.eof()?;
            let r:Option<Record>=decode(&ch.collect(65536)?)?;return Ok(r.map(|r|r.status()));
        }
        let mut channel=Stream::open(&control,&src,"db-cut-control",&args,&lease)?;
        let current:Option<Record>=decode(&channel.line_limit(65536)?)?;
        let mut j=Journal{control:channel,current};
        let from=Side{ssh:src.connect(&app)?,host:&src,args,lease:&lease,ip:ip(&src)?};
        let to=Side{ssh:dst.connect(&app)?,host:&dst,args,lease:&lease,ip:ip(&dst)?};
        if let Some(r)=&j.current{if (from.ip,to.ip)!=(r.review.source,r.review.destination)||r.binding.archive["project"]!=project||r.review.records.iter().map(|d|&d.host).ne(r.from.domains.iter()){return Err("The saved cutover does not match these enrollments and routes.".into());}}
        match action{
            Action::Prepare=>{if j.current.is_some(){return Err("A cutover already exists. Load its saved status.".into());}begin(&mut j,&from,&to,input.ok_or("Choose a saved restore and Cloudflare account.")?)?;advance(&mut j,&from,&to)?;}
            Action::Continue=>{
                let mut r=j.record()?.clone();
                if r.phase=="rolled_back"{maintenance_confirm(&r)?;dns_check(&r,false,false,false,false,&lease)?;from.same_project(&r,&r.from,true)?;to.same_project(&r,&r.to,false)?;r.cycle=r.cycle.checked_add(1).ok_or("Cutover generation limit reached.")?;r.state.clear();r.phase="binding".into();j.store(r)?;}
                else{native::authenticate_reason("Resume project database maintenance")?;}
                advance(&mut j,&from,&to)?;
            }
            Action::Rollback=>{
                let r=j.record()?.clone();
                let next=match r.phase.as_str(){"binding"=>"rolled_back","freeze_destination"|"freeze_source"|"sync"=>"cancelling","promote"|"review_dns"|"switch_dns"|"live"=>"rollback_freeze",_=>return Err("Load the saved rollback state and continue.".into())};
                confirm("Return database writes to the old server",&format!("Project {}\n\nDockyard will pause the new database. If it was promoted, Dockyard will copy and verify its latest writes back into {} before reopening the original. A DNS change requires a separate review.",project,r.binding.archive["database"]))?;
                j.phase(next,None)?;advance(&mut j,&from,&to)?;
            }
            Action::Switch=>routing(&mut j,&from,&to,false)?,
            Action::RollbackDns=>routing(&mut j,&from,&to,true)?,
            Action::Status=>unreachable!(),
        }
        Ok(j.current.as_ref().map(|r|r.status()))
    }).await
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::migration_prepare::tests::fixture_connection;

    // Invoked twice by the private two-VPS fixture. It closes every SSH session
    // between phases and commits new destination writes before the second run.
    #[test]
    #[ignore = "requires the paired PostgreSQL and pinned SSH fixtures"]
    fn pinned_database_handoff_and_failback() {
        let (src, from) = fixture_connection("old");
        let (dst, to) = fixture_connection("new");
        let (lock_connection, control_host) = fixture_connection("old");
        let lease = Lease {
            generation: Default::default(),
            expected: 0,
        };
        let args = ["old", "new", "site"];
        let old = Side {
            ssh: src,
            host: &from,
            args,
            lease: &lease,
            ip: Ipv4Addr::new(192, 0, 2, 1),
        };
        let new = Side {
            ssh: dst,
            host: &to,
            args,
            lease: &lease,
            ip: Ipv4Addr::new(192, 0, 2, 2),
        };
        let mut ch = Stream::open(
            &lock_connection,
            &control_host,
            "db-cut-control",
            &args,
            &lease,
        )
        .unwrap();
        let current: Option<Record> = decode(&ch.line_limit(65536).unwrap()).unwrap();
        let mut j = Journal {
            control: ch,
            current,
        };
        match std::env::var("DOCKYARD_TEST_HANDOFF").unwrap().as_str() {
            "forward" => {
                assert!(j.current.is_none());
                let dumps: Vec<Value> = new.request("db-dumps", &[], &args).unwrap();
                let a = dumps
                    .iter()
                    .find(|d| d["database"] == "legacy_app")
                    .unwrap();
                let dump = a["id"].as_str().unwrap();
                let candidates: Vec<Value> = new
                    .request("db-targets", &[], &["old", "new", "site", dump])
                    .unwrap();
                let t = &candidates[0];
                let b: Binding = new
                    .request(
                        "db-cut-target",
                        &[],
                        &[
                            "old",
                            "new",
                            "site",
                            dump,
                            t["id"].as_str().unwrap(),
                            t["cluster_id"].as_str().unwrap(),
                            &hex::encode("project_db"),
                        ],
                    )
                    .unwrap();
                let p = Project {
                    project: "site".into(),
                    release: "release-a".into(),
                    domains: vec!["app.example.test".into()],
                    path: "/ready".into(),
                };
                let review=serde_json::from_value(json!({"provider":"fixture","source":old.ip,"destination":new.ip,"records":[{"host":"app.example.test","zone":"a".repeat(32),"record":"b".repeat(32),"settings":"0".repeat(64),"modified":"fixture"}]})).unwrap();
                let r = Record {
                    binding: b,
                    phase: "binding".into(),
                    cycle: 1,
                    from: p.clone(),
                    to: p,
                    review,
                    state: String::new(),
                };
                j.store(r.clone()).unwrap();
                old.gate("db-cut-bind", &r).unwrap();
                new.gate("db-cut-bind", &r).unwrap();
                j.phase("freeze_destination", None).unwrap();
                new.gate("db-cut-freeze", &r).unwrap();
                j.phase("freeze_source", None).unwrap();
                old.gate("db-cut-freeze", &r).unwrap();
                j.phase("sync", None).unwrap();
                let state = sync(&old, &new, &r).unwrap();
                j.phase("promote", Some(state)).unwrap();
                promote(&old, &new, j.record().unwrap(), false).unwrap();
                // Simulate losing the reply after promotion and keep the journal
                // at "promote". Reopening Desktop must recognize the writer.
            }
            "rollback" => {
                let r = j.record().unwrap().clone();
                assert_eq!(r.phase, "promote");
                promote(&old, &new, &r, false).unwrap();
                j.phase("review_dns", None).unwrap();
                assert_eq!(j.record().unwrap().phase, "review_dns");
                j.phase("rollback_freeze", None).unwrap();
                new.gate("db-cut-refreeze", &r).unwrap();
                old.gate("db-cut-reverse-target", &r).unwrap();
                j.phase("reverse_sync", None).unwrap();
                let state = sync(&new, &old, &r).unwrap();
                j.phase("open_source", Some(state)).unwrap();
                promote(&new, &old, j.record().unwrap(), true).unwrap();
                j.phase("review_rollback", None).unwrap();
                new.gate("db-cut-frozen", &r).unwrap();
                j.phase("rolled_back", None).unwrap();
            }
            _ => panic!("use the disposable database test harness"),
        }
        j.control.eof().unwrap();
        j.control.end().unwrap();
    }
}
