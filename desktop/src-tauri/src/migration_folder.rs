use super::{hex_digest, mongo::Progress, stream::Stream, Host, Receipt};
use crate::terminal;
use serde::{Deserialize, Serialize};
use ssh2::Session;
use tauri::ipc::Channel;

#[derive(Deserialize, Serialize, PartialEq, Eq)]
pub struct Snapshot {
    source: String,
    destination: String,
    project: String,
    service: String,
    release: String,
    config_digest: String,
    folder: String,
    compose_file: String,
    app: String,
    environment: String,
    bytes: u64,
    entries: u64,
    digest: String,
    witness: String,
}
#[derive(Deserialize, Serialize)]
pub struct FolderReceipt {
    #[serde(flatten)]
    snapshot: Snapshot,
    backup: String,
    project_path: String,
    installed: bool,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    reason: Option<String>,
}
pub(super) fn direct(
    (src, from): (&Session, &Host),
    (dst, to): (&Session, &Host),
    config: &Receipt,
    lease: &terminal::Lease,
    updates: &Channel<Progress>,
    password: impl FnOnce() -> Result<zeroize::Zeroizing<Vec<u8>>, String>,
) -> Result<FolderReceipt, String> {
    let args = [
        &*from.id,
        &*to.id,
        &config.project,
        &config.service,
        &config.release,
        &config.digest,
    ];
    let receipt = super::direct::run((src, from), (dst, to), "db-folder-direct", &args, lease,
        |phase, bytes| { let _ = updates.send(Progress { phase, bytes }); }, password)?;
    validate_saved(&receipt, config)?;
    Ok(receipt)
}

pub(super) fn validate_saved(receipt: &FolderReceipt, config: &Receipt) -> Result<(), String> {
    let s = &receipt.snapshot;
    if s.source != config.source
        || s.destination != config.destination
        || s.project != config.project
        || s.release != config.release
        || s.service != config.service
        || s.config_digest != config.digest
        || !crate::protocol::id(&s.folder)
        || s.entries == 0
        || !hex_digest(&s.digest)
        || !hex_digest(&s.witness)
        || !receipt.backup.starts_with('/')
        || !receipt.project_path.ends_with(&format!("/{}", s.folder))
    {
        return Err("The verified backup does not match this project and server pair.".into());
    }
    Ok(())
}

pub(super) fn transfer(
    (src, from): (&Session, &Host),
    (dst, to): (&Session, &Host),
    config: &Receipt,
    lease: &terminal::Lease,
    updates: &Channel<Progress>,
    verify_only: bool,
    reconnect: impl FnMut() -> Result<Session, String>,
) -> Result<FolderReceipt, String> {
    let args = [
        from.id.as_str(),
        to.id.as_str(),
        &config.project,
        &config.service,
        &config.release,
        &config.digest,
    ];
    let progress = |phase, bytes| {
        let _ = updates.send(Progress { phase, bytes });
    };
    progress(if verify_only { "scan" } else { "capture" }, 0);
    let mut source = Stream::open(
        src,
        from,
        if verify_only {
            "db-folder-scan"
        } else {
            "db-folder-export"
        },
        &args,
        lease,
    )?;
    source.eof()?;
    let head = source.line()?;
    let snapshot: Snapshot =
        serde_json::from_slice(&head).map_err(|_| "Invalid project folder inventory.")?;
    if [
        &snapshot.source,
        &snapshot.destination,
        &snapshot.project,
        &snapshot.service,
        &snapshot.release,
        &snapshot.config_digest,
    ] != [
        &from.id,
        &to.id,
        &config.project,
        &config.service,
        &config.release,
        &config.digest,
    ] || !crate::protocol::id(&snapshot.folder)
        || snapshot.entries == 0
        || !hex_digest(&snapshot.digest)
        || !hex_digest(&snapshot.witness)
    {
        return Err("The project folder changed. Refresh the migration.".into());
    }
    let response = if verify_only {
        source.end()?;
        let mut dest = Stream::open(dst, to, "db-folder-verify", &args, lease)?;
        dest.write(&head)?;
        dest.eof()?;
        progress("verify", 0);
        let response = dest.line()?;
        dest.end()?;
        response
    } else {
        super::folder_upload::deliver(
            &mut source,
            &head,
            (dst, to),
            &args,
            lease,
            progress,
            reconnect,
        )?
    };
    let receipt: FolderReceipt =
        serde_json::from_slice(&response).map_err(|_| "Invalid destination folder receipt.")?;
    if snapshot != receipt.snapshot
        || !receipt.backup.starts_with('/')
        || !receipt
            .project_path
            .ends_with(&format!("/{}", snapshot.folder))
    {
        return Err("The destination folder failed verification.".into());
    }
    Ok(receipt)
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::migration_prepare::{receipt, remote, tests::fixture_connection};

    #[test]
    #[ignore = "run via the two-server migration fixture"]
    fn pinned_folder_relay() {
        let (src, from) = fixture_connection("old");
        let (dst, to) = fixture_connection("new");
        let lease = terminal::Lease {
            generation: Default::default(),
            expected: 0,
        };
        let selection = ["old", "new", "site", "web"];
        let result = remote(
            &src,
            &from,
            "fingerprint",
            &selection,
            None,
            128 << 10,
            &lease,
        )
        .unwrap();
        let config = receipt(&result, &selection, "release-a").unwrap();
        // Disconnect two successive destination sessions at different acknowledged
        // offsets. Keep the same source export open throughout.
        use std::{
            os::fd::AsRawFd,
            sync::{Arc, Mutex},
        };
        let socket = Arc::new(Mutex::new(dst.clone()));
        let watch = Arc::clone(&socket);
        let cuts = std::sync::atomic::AtomicU64::new(0);
        let updates = Channel::new(move |body| {
            use std::sync::atomic::Ordering;
            let e = body.deserialize::<serde_json::Value>().unwrap();
            let index = cuts.load(Ordering::SeqCst);
            if e["phase"] == "transfer"
                && index < 2
                && e["bytes"].as_u64().unwrap() >= (index + 1) * 262144
            {
                let peer = watch.lock().unwrap();
                assert_eq!(
                    unsafe { libc::shutdown(peer.as_raw_fd(), libc::SHUT_RDWR) },
                    0
                );
                cuts.fetch_add(1, Ordering::SeqCst);
            }
            Ok(())
        });
        let mut resumed = 0;
        let copied = transfer(
            (&src, &from),
            (&dst, &to),
            &config,
            &lease,
            &updates,
            false,
            || {
                resumed += 1;
                let replacement = fixture_connection("new").0;
                *socket.lock().unwrap() = replacement.clone();
                Ok(replacement)
            },
        )
        .unwrap();
        assert_eq!(resumed, 2);
        assert!(copied.installed);
        assert!(copied.snapshot.bytes > 608256);
        let healthy = fixture_connection("new").0;
        let verified = transfer(
            (&src, &from),
            (&healthy, &to),
            &config,
            &lease,
            &Channel::new(|_| Ok(())),
            true,
            || panic!("verification must not replay a copy"),
        )
        .unwrap();
        assert!(verified.installed && verified.snapshot == copied.snapshot);
        assert_eq!(verified.project_path, "/docker/site");

        // Authenticate between the containers and independently verify the direct copy.
        let peer = Host {
            ssh: Some(crate::protocol::SshIdentity {
                server_ip: std::env::var("DOCKYARD_TEST_DIRECT_DEST").unwrap(),
                port: 22,
                host_sha256: String::new(),
                private_key: String::new(),
            }),
            ..to
        };
        let stages = Arc::new(Mutex::new(Vec::new()));
        let seen = Arc::clone(&stages);
        let direct_updates = Channel::new(move |message| {
            let event = message.deserialize::<serde_json::Value>().unwrap();
            seen.lock()
                .unwrap()
                .push(event["phase"].as_str().unwrap().to_owned());
            Ok(())
        });
        let copied_direct = direct(
            (&src, &from),
            (&healthy, &peer),
            &config,
            &lease,
            &direct_updates,
            || Ok(zeroize::Zeroizing::new("dockyard-fixture-only".into())),
        )
        .unwrap();
        assert_eq!(copied_direct.backup, copied.backup);
        assert!(stages
            .lock()
            .unwrap()
            .iter()
            .any(|phase| phase == "direct_transfer"));
        let to = peer;

        // A damaged or truncated upload never reaches the actual folder helper.
        let ticket = uuid::Uuid::new_v4().simple().to_string();
        let mut args = vec![
            "old",
            "new",
            "site",
            "web",
            "release-a",
            &config.digest,
            &ticket,
        ];
        let response = remote(
            &healthy,
            &to,
            "db-folder-upload-start",
            &args,
            None,
            4096,
            &lease,
        )
        .unwrap();
        let path: std::path::PathBuf = serde_json::from_slice(&response).unwrap();
        let sftp = healthy.sftp().unwrap();
        let mut partial = sftp
            .open_mode(&path, ssh2::OpenFlags::WRITE, 0, ssh2::OpenType::File)
            .unwrap();
        std::io::Write::write_all(&mut partial, b"incomplete").unwrap();
        partial.close().unwrap();
        let different = "0".repeat(64);
        args.push(&different);
        let failure = remote(
            &healthy,
            &to,
            "db-folder-upload-apply",
            &args,
            None,
            16384,
            &lease,
        )
        .unwrap_err();
        assert!(
            failure.contains("MIGRATION_FOLDER_UPLOAD_CHECKSUM"),
            "{failure}"
        );
        assert_eq!(
            sftp.lstat(&path).unwrap_err().code(),
            ssh2::ErrorCode::SFTP(2)
        );
    }
}
