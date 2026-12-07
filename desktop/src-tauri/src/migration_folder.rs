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
#[allow(clippy::too_many_arguments)]
pub(super) fn transfer(
    src: &Session,
    from: &Host,
    dst: &Session,
    to: &Host,
    config: &Receipt,
    lease: &terminal::Lease,
    updates: &Channel<Progress>,
    verify_only: bool,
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
    dest.write(&head)?;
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
        let updates = Channel::new(|_| Ok(()));
        for verify_only in [false, true] {
            let r = transfer(
                &src,
                &from,
                &dst,
                &to,
                &config,
                &lease,
                &updates,
                verify_only,
            )
            .unwrap();
            assert!(r.installed);
            assert_eq!(r.project_path, "/docker/site");
            assert!(r.snapshot.entries > 5);
        }
    }
}
