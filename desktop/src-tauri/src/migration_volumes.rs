// Relay only framed archive bytes over the two pinned SSH channels. The webview
// receives inventory, counters and verified receipts.
use super::{hex_digest, hosts, remote, stream::Stream, Host};
use crate::{native, native_task, protocol, terminal, Control};
use serde::{Deserialize, Serialize};
use ssh2::Session;
use tauri::{AppHandle, State};

#[derive(Clone, PartialEq, Eq, Deserialize, Serialize)]
struct Choice {
    source: String,
    destination: String,
    project: String,
    service: String,
    release: String,
}
impl Choice {
    fn args(&self) -> Vec<&str> {
        vec![
            &self.source,
            &self.destination,
            &self.project,
            &self.service,
            &self.release,
        ]
    }
}
fn check_selection(project: &str, service: &str, release: &str) -> Result<(), String> {
    if protocol::id(project) && protocol::service_name(service) && protocol::token(release) {
        Ok(())
    } else {
        Err("Select a managed service and its current release.".into())
    }
}

#[derive(Deserialize, Serialize)]
pub struct Volume {
    name: String,
    targets: Vec<String>,
    reason: Option<String>,
    token: Option<String>,
}
#[derive(Deserialize, Serialize)]
pub struct VolumePlan {
    #[serde(flatten)]
    choice: Choice,
    volumes: Vec<Volume>,
}
fn inventory(
    ssh: &Session,
    host: &Host,
    choice: &Choice,
    lease: &terminal::Lease,
) -> Result<VolumePlan, String> {
    let bytes = remote(
        ssh,
        host,
        "volume-plan",
        &choice.args(),
        None,
        512 << 10,
        lease,
    )?;
    let plan: VolumePlan =
        serde_json::from_slice(&bytes).map_err(|_| "Invalid source volume inventory.")?;
    if plan.choice != *choice
        || plan.volumes.iter().any(|v| {
            v.targets.is_empty()
                || v.token.as_ref().is_some_and(|t| !hex_digest(t))
                || v.token.is_some() == v.reason.is_some()
        })
    {
        return Err("The inventory does not match the selected service.".into());
    }
    Ok(plan)
}

#[tauri::command]
pub async fn migration_volume_plan(
    app: AppHandle,
    c: State<'_, Control>,
    server_account: String,
    destination_id: String,
    project: String,
    service: String,
    release: String,
) -> Result<VolumePlan, String> {
    check_selection(&project, &service, &release)?;
    let _gate = c.server_gate.lock().await;
    let (from, to, lease) = hosts(&c, &server_account, destination_id).await?;
    native_task(&c, move || {
        let ssh = from.connect(&app)?;
        let choice = Choice {
            source: from.id.clone(),
            destination: to.id,
            project,
            service,
            release,
        };
        inventory(&ssh, &from, &choice, &lease)
    })
    .await
}

#[derive(Deserialize, Serialize, PartialEq, Eq)]
struct Snapshot {
    #[serde(flatten)]
    choice: Choice,
    token: String,
    name: String,
    digest: String,
    witness: String,
    bytes: u64,
    entries: u64,
}
#[derive(Deserialize, Serialize)]
pub struct VolumeReceipt {
    #[serde(flatten)]
    snapshot: Snapshot,
    staged: String,
}
#[derive(Clone, Serialize)]
pub struct Progress {
    phase: &'static str,
    bytes: u64,
}

struct Peer<'a>(&'a Session, &'a Host);

fn relay(
    from: Peer,
    to: Peer,
    choice: &Choice,
    token: &str,
    name: &str,
    copy: bool,
    lease: &terminal::Lease,
    progress: impl Fn(&'static str, u64),
) -> Result<VolumeReceipt, String> {
    let mut args = choice.args();
    args.push(token);
    progress("scan", 0);
    let mut source = Stream::open(
        from.0,
        from.1,
        if copy { "volume-export" } else { "volume-scan" },
        &args,
        lease,
    )?;
    source.eof()?;
    let header = source.line()?;
    let snap: Snapshot =
        serde_json::from_slice(&header).map_err(|_| "Invalid source volume fingerprint.")?;
    if snap.choice != *choice
        || snap.token != token
        || snap.name != name
        || !hex_digest(&snap.digest)
        || !hex_digest(&snap.witness)
        || snap.entries == 0
    {
        return Err("The source fingerprint does not match the selected volume.".into());
    }
    let mut dest = Stream::open(
        to.0,
        to.1,
        if copy {
            "volume-stage"
        } else {
            "volume-verify"
        },
        &args,
        lease,
    )?;
    dest.write(&header)?;
    let mut sent = 0;
    if copy {
        progress("transfer", 0);
        sent = source.copy_frames(&mut dest, |_| {}, |bytes| progress("transfer", bytes))?;
        progress("source_verify", sent);
        let mut seal = [0; 64];
        source.exact(&mut seal)?;
        source.end()?;
        dest.write(&seal)?;
    } else {
        source.end()?
    }
    dest.eof()?;
    progress("destination_verify", sent);
    let res: VolumeReceipt =
        serde_json::from_slice(&dest.line()?).map_err(|_| "Invalid destination volume receipt.")?;
    dest.end()?;
    if res.snapshot != snap
        || !res
            .staged
            .strip_prefix("dockyard-stage-")
            .is_some_and(|n| n.len() == 32 && n.bytes().all(|b| b.is_ascii_hexdigit()))
    {
        return Err("The destination volume did not match the selected source.".into());
    }
    if !copy {
        drop(source);
        progress("source_verify", sent);
        let mut current = Stream::open(from.0, from.1, "volume-scan", &args, lease)?;
        current.eof()?;
        let observed: Snapshot = serde_json::from_slice(&current.line()?)
            .map_err(|_| "Invalid source volume fingerprint.")?;
        current.end()?;
        if observed != snap {
            return Err(
                "Source files changed during verification. Inspect the volume and copy again."
                    .into(),
            );
        }
    }
    lease.check()?;
    Ok(res)
}

#[tauri::command]
#[allow(clippy::too_many_arguments)]
pub async fn migration_volume_copy(
    app: AppHandle,
    c: State<'_, Control>,
    server_account: String,
    destination_id: String,
    project: String,
    service: String,
    release: String,
    token: String,
    verify_only: bool,
    on_progress: tauri::ipc::Channel<Progress>,
) -> Result<VolumeReceipt, String> {
    check_selection(&project, &service, &release)?;
    if !hex_digest(&token) {
        return Err("Inspect the source volumes again.".into());
    }
    let _gate = c.server_gate.lock().await;
    let (from, to, lease) = hosts(&c, &server_account, destination_id).await?;
    native_task(&c, move || {
        let source = from.connect(&app)?;
        let dest = to.connect(&app)?;
        let choice = Choice {
            source: from.id.clone(),
            destination: to.id.clone(),
            project,
            service,
            release,
        };
        let plan = inventory(&source, &from, &choice, &lease)?;
        let item = plan
            .volumes
            .iter()
            .find(|v| v.token.as_deref() == Some(&token) && v.reason.is_none())
            .ok_or("Volume ownership changed. Inspect again.")?;
        if !verify_only {
            native::authenticate_reason(&format!(
                "Copy volume {} from {} to a detached volume on {}",
                item.name, from.id, to.id
            ))?;
        }
        relay(
            Peer(&source, &from),
            Peer(&dest, &to),
            &choice,
            &token,
            &item.name,
            !verify_only,
            &lease,
            |phase, bytes| {
                let _ = on_progress.send(Progress { phase, bytes });
            },
        )
    })
    .await
}

#[cfg(test)]
mod tests {
    use super::*;
    #[test]
    #[ignore = "run via desktop/tests/ssh/test_migrator.py"]
    fn pinned_volume_relay() {
        let (source, from) = super::super::tests::fixture_connection("old");
        let (dest, to) = super::super::tests::fixture_connection("new");
        let lease = terminal::Lease {
            generation: Default::default(),
            expected: 0,
        };
        let choice = Choice {
            source: from.id.clone(),
            destination: to.id.clone(),
            project: "site".into(),
            service: "web".into(),
            release: "release-a".into(),
        };
        let plan = inventory(&source, &from, &choice, &lease).unwrap();
        let item = &plan.volumes[0];
        let token = item.token.as_deref().unwrap();
        let check = |copy: bool| {
            relay(
                Peer(&source, &from),
                Peer(&dest, &to),
                &choice,
                token,
                &item.name,
                copy,
                &lease,
                |_, _| {},
            )
        };
        let copied = check(true).unwrap();
        assert_eq!(copied.snapshot.bytes, 16 << 20);
        assert_eq!(check(false).unwrap().staged, copied.staged);
        let mut ch = dest.channel_session().unwrap();
        ch.exec(&format!(
            "truncate -s 7 /fixture-data/volume-fixture/{}/contents/test.bin",
            copied.staged
        ))
        .unwrap();
        ch.send_eof().unwrap();
        std::io::copy(&mut ch, &mut std::io::sink()).unwrap();
        ch.wait_close().unwrap();
        assert_eq!(ch.exit_status().unwrap(), 0);
        assert!(check(false)
            .err()
            .unwrap()
            .contains("differs from the source fingerprint"));
    }
}
