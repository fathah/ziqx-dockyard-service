use super::{
    hex_digest,
    mongo::Progress,
    stream::{RelayError, Stream},
    Host, Receipt,
};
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
pub(super) fn transfer(
    source: (&Session, &Host),
    destination: (&Session, &Host),
    config: &Receipt,
    lease: &terminal::Lease,
    updates: &Channel<Progress>,
    verify_only: bool,
    reconnect: impl FnOnce() -> Result<(Session, Session), String>,
) -> Result<FolderReceipt, String> {
    let mut snapshot = None;
    match transfer_once(
        source,
        destination,
        config,
        lease,
        updates,
        verify_only,
        &mut snapshot,
    ) {
        Err(RelayError::DestinationDisconnected(_)) if !verify_only => {
            // The source completion seal has not been sent. The receiver
            // discards its incomplete tree; never append to a broken stream.
            lease.check()?;
            let _ = updates.send(Progress {
                phase: "reconnect",
                bytes: 0,
            });
            let (src, dst) = reconnect()?;
            lease.check()?;
            transfer_once((&src, source.1), (&dst, destination.1), config, lease, updates, false, &mut snapshot)
                .map_err(|e| format!("{}\n\nThe folder copy was restarted once after a destination write interruption.", String::from(e)))
        }
        result => result.map_err(String::from),
    }
}

fn transfer_once(
    (src, from): (&Session, &Host),
    (dst, to): (&Session, &Host),
    config: &Receipt,
    lease: &terminal::Lease,
    updates: &Channel<Progress>,
    verify_only: bool,
    first_snapshot: &mut Option<Snapshot>,
) -> Result<FolderReceipt, RelayError> {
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
    progress("scan", 0);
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
    if first_snapshot
        .as_ref()
        .is_some_and(|first| first != &snapshot)
    {
        return Err("The source folder changed before the connection was restored. Review it and start a new copy.".into());
    }
    let snapshot = first_snapshot.insert(snapshot);
    let mut dest = Stream::open(
        dst,
        to,
        if verify_only {
            "db-folder-verify"
        } else {
            "db-folder-stage"
        },
        &args,
        lease,
    )?;
    dest.write_payload(&head)?;
    let mut bytes = 0;
    if verify_only {
        source.end()?;
    } else {
        bytes = source.copy_frames(&mut dest, |_| {}, |n| progress("transfer", n))?;
        let footer = source.line()?;
        source.end()?;
        let seal: String =
            serde_json::from_slice(&footer).map_err(|_| "Invalid folder verification.")?;
        if !hex_digest(&seal) {
            return Err("The source folder changed during transfer.".into());
        }
        dest.write(&footer)?;
    }
    dest.eof()?;
    progress("verify", bytes);
    let receipt: FolderReceipt =
        serde_json::from_slice(&dest.line()?).map_err(|_| "Invalid destination folder receipt.")?;
    dest.end()?;
    if *snapshot != receipt.snapshot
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
        // Interrupt an actual TCP connection after a complete payload frame.
        // Keep a Session clone alive so the fd cannot be reused by a retry.
        let destination = dst.clone();
        let interrupted = std::sync::atomic::AtomicBool::new(false);
        let updates = Channel::new(move |body| {
            use std::os::fd::AsRawFd;
            let event = body.deserialize::<serde_json::Value>().unwrap();
            if event["phase"] == "transfer"
                && event["bytes"].as_u64().unwrap() > 0
                && !interrupted.swap(true, std::sync::atomic::Ordering::SeqCst)
            {
                assert_eq!(
                    unsafe { libc::shutdown(destination.as_raw_fd(), libc::SHUT_RDWR) },
                    0
                );
            }
            Ok(())
        });
        let mut reconnected = false;
        let copied = transfer(
            (&src, &from),
            (&dst, &to),
            &config,
            &lease,
            &updates,
            false,
            || {
                reconnected = true;
                Ok((fixture_connection("old").0, fixture_connection("new").0))
            },
        )
        .unwrap();
        assert!(reconnected && copied.installed);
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

        // A reconnect must never accept a different source tree, even when
        // the project, release and configuration digest still match.
        let mut previous = Some(copied.snapshot);
        previous.as_mut().unwrap().witness = "0".repeat(64);
        let changed = transfer_once(
            (&src, &from),
            (&healthy, &to),
            &config,
            &lease,
            &Channel::new(|_| Ok(())),
            false,
            &mut previous,
        );
        assert!(
            matches!(changed, Err(RelayError::Other(message)) if message.contains("source folder changed"))
        );
    }
}
