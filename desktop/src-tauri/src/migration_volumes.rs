// The source streams the archive to the destination. Desktop handles inventory,
// progress, and read-only checks of a previously staged volume.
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
impl Snapshot {
    fn validate(&self, choice: &Choice, token: &str, name: &str) -> Result<(), String> {
        if &self.choice != choice
            || self.token != token
            || self.name != name
            || !hex_digest(&self.digest)
            || !hex_digest(&self.witness)
            || self.entries == 0
        {
            return Err("The source fingerprint does not match the selected volume.".into());
        }
        Ok(())
    }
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

type Peer<'a> = (&'a Session, &'a Host);

fn copy_direct(
    from: Peer,
    to: Peer,
    choice: &Choice,
    token: &str,
    name: &str,
    lease: &terminal::Lease,
    progress: impl Fn(&'static str, u64),
    password: impl FnOnce() -> Result<zeroize::Zeroizing<Vec<u8>>, String>,
) -> Result<VolumeReceipt, String> {
    let mut args = choice.args();
    args.extend([token, name]);
    let receipt: VolumeReceipt =
        super::direct::run(from, to, "volume-direct", &args, lease, progress, password)?;
    receipt.snapshot.validate(choice, token, name)?;
    validate_staged(&receipt)?;
    Ok(receipt)
}

fn validate_staged(receipt: &VolumeReceipt) -> Result<(), String> {
    if receipt
        .staged
        .strip_prefix("dockyard-stage-")
        .is_some_and(|n| n.len() == 32 && n.bytes().all(|b| b.is_ascii_hexdigit()))
    {
        return Ok(());
    }
    Err("The destination returned an invalid staged volume name.".into())
}

fn verify_existing(
    from: Peer,
    to: Peer,
    choice: &Choice,
    token: &str,
    name: &str,
    lease: &terminal::Lease,
    progress: impl Fn(&'static str, u64),
) -> Result<VolumeReceipt, String> {
    let mut args = choice.args();
    args.push(token);
    let scan = || -> Result<_, String> {
        let mut source = Stream::open(from.0, from.1, "volume-scan", &args, lease)?;
        source.eof()?;
        let header = source.line()?;
        source.end()?;
        let snapshot: Snapshot =
            serde_json::from_slice(&header).map_err(|_| "Invalid source volume fingerprint.")?;
        snapshot.validate(choice, token, name)?;
        Ok((header, snapshot))
    };
    progress("scan", 0);
    let (header, snapshot) = scan()?;
    progress("destination_verify", 0);
    let mut dest = Stream::open(to.0, to.1, "volume-verify", &args, lease)?;
    dest.write(&header)?;
    dest.eof()?;
    let receipt: VolumeReceipt =
        serde_json::from_slice(&dest.line()?).map_err(|_| "Invalid destination volume receipt.")?;
    dest.end()?;
    validate_staged(&receipt)?;
    if receipt.snapshot != snapshot {
        return Err("The destination volume did not match the selected source.".into());
    }
    progress("source_verify", 0);
    if scan()?.1 != snapshot {
        return Err(
            "Source files changed during verification. Inspect the volume and copy again.".into(),
        );
    }
    lease.check()?;
    Ok(receipt)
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
        let progress = |phase, bytes| {
            let _ = on_progress.send(Progress { phase, bytes });
        };
        if verify_only {
            return verify_existing(
                (&source, &from),
                (&dest, &to),
                &choice,
                &token,
                &item.name,
                &lease,
                progress,
            );
        }
        native::authenticate_reason(&format!(
            "Copy volume {} directly from {} to a detached volume on {}",
            item.name, from.name, to.name
        ))?;
        copy_direct(
            (&source, &from),
            (&dest, &to),
            &choice,
            &token,
            &item.name,
            &lease,
            progress,
            || super::direct::request_password("Copy Docker volume", &from, &to, &lease),
        )
    })
    .await
}

#[cfg(test)]
mod tests {
    use super::*;
    #[test]
    #[ignore = "run via desktop/tests/ssh/test_migrator.py"]
    fn pinned_direct_volume_copy() {
        let (source, from) = super::super::tests::fixture_connection("old");
        let (dest, to) = super::super::tests::fixture_connection("new");
        let to = Host {
            ssh: Some(protocol::SshIdentity {
                server_ip: std::env::var("DOCKYARD_TEST_DIRECT_DEST").unwrap(),
                port: 22,
                host_sha256: String::new(),
                private_key: String::new(),
            }),
            ..to
        };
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
        let phases = std::cell::RefCell::new(Vec::new());
        let sent = std::cell::Cell::new(0);
        let copied = copy_direct(
            (&source, &from),
            (&dest, &to),
            &choice,
            token,
            &item.name,
            &lease,
            |phase, bytes| {
                if phase == "direct_transfer" {
                    // Losing the Mac's SSH connection to the destination must
                    // not interrupt an archive flowing between the servers.
                    dest.disconnect(None, "fixture", None).unwrap();
                }
                if phase == "direct_bytes" {
                    assert!(bytes >= sent.get());
                    sent.set(bytes);
                } else {
                    phases.borrow_mut().push(phase);
                }
            },
            || Ok(zeroize::Zeroizing::new("dockyard-fixture-only".into())),
        )
        .unwrap();
        assert_eq!(copied.snapshot.bytes, 16 << 20);
        assert!(sent.get() >= copied.snapshot.bytes);
        assert_eq!(
            phases.into_inner(),
            [
                "direct_connect",
                "capture",
                "direct_transfer",
                "source_verify",
                "destination_verify"
            ]
        );
        let (dest, _) = super::super::tests::fixture_connection("new");
        let check = || {
            verify_existing(
                (&source, &from),
                (&dest, &to),
                &choice,
                token,
                &item.name,
                &lease,
                |_, _| {},
            )
        };
        assert_eq!(check().unwrap().staged, copied.staged);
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
        assert!(check()
            .err()
            .unwrap()
            .contains("differs from the source fingerprint"));
    }
}
