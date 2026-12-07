use super::{exec, File, Receipt};
use crate::setup_error;
use base64::{engine::general_purpose::STANDARD, Engine};
use serde::Serialize;
use sha2::{Digest, Sha256};
use ssh2::{Channel, ErrorCode, OpenFlags, OpenType, RenameFlags, Session, Sftp};
use std::{
    io::{self, BufRead, BufReader, Read, Seek, SeekFrom, Write},
    path::Path,
    time::{Duration, Instant},
};
use zeroize::Zeroizing;

const CHUNK: usize = 128 * 1024;
const STALL: Duration = Duration::from_secs(60);
const RETRY: &str = "Check the connection to the destination VPS and resume this saved setup.";
const STORAGE: &str =
    "Check free space and the disk quota on the destination VPS, then resume this saved setup.";

#[derive(Clone, Copy, Serialize)]
pub(super) struct Progress<'a> {
    file: &'a str,
    state: &'static str,
    bytes: usize,
    total: usize,
}

impl Progress<'_> {
    fn failure(&self, operation: &str, reason: &str, action: &str) -> String {
        setup_error::advice(
            "Setup file transfer stopped",
            format!(
                "Could not {operation} {}. File position {} of {} bytes. {reason}",
                self.file, self.bytes, self.total
            ),
            action,
            None,
            "verify",
        )
    }

    fn ssh_error(&self, operation: &str, code: ErrorCode) -> String {
        let (reason, action) = sftp_problem(code);
        self.failure(operation, &reason, action)
    }

    fn io_error(&self, operation: &str, error: io::Error, session: &Session) -> String {
        let (reason, action) = upload_io_problem(&error, session);
        self.failure(operation, &reason, action)
    }
}

fn sftp_problem(code: ErrorCode) -> (String, &'static str) {
    let (reason, action) = match code {
        ErrorCode::SFTP(3 | 12) => (
            "The destination denied access to its staging folder.",
            "Check root write access to the destination setup folder, then resume.",
        ),
        ErrorCode::SFTP(14) => ("The destination disk is full.", STORAGE),
        ErrorCode::SFTP(15) => ("The destination disk quota was exceeded.", STORAGE),
        ErrorCode::SFTP(4) => (
            "The SFTP server reported a write or filesystem failure without further detail.",
            STORAGE,
        ),
        ErrorCode::SFTP(8) => (
            "The SFTP server does not support this operation.",
            "Check that the destination uses the standard OpenSSH SFTP service, then resume.",
        ),
        ErrorCode::Session(-9 | -30) => ("The SSH operation timed out.", RETRY),
        ErrorCode::SFTP(6 | 7) | ErrorCode::Session(-7 | -13 | -26 | -43 | -45) => {
            ("The SSH connection closed during the transfer.", RETRY)
        }
        _ => (
            "The SSH server or transport returned an error.",
            "Review the setup log and the destination SSH service, then resume this saved setup.",
        ),
    };
    (format!("{reason} ({code})"), action)
}

pub(crate) fn upload_io_problem(error: &io::Error, session: &Session) -> (String, &'static str) {
    if error.kind() == io::ErrorKind::TimedOut {
        return (
            "SSH made no further progress before the transfer timeout.".into(),
            RETRY,
        );
    }
    // ssh2's Write implementation drops the status number but retains its fixed
    // SFTP status text. Keep remote responses out of user-facing error messages.
    let message = error.to_string();
    if let Some(code) = (1..=21)
        .map(ErrorCode::SFTP)
        .find(|&code| ssh2::Error::from_errno(code).message() == message)
    {
        return sftp_problem(code);
    }
    if let Some(e) = ssh2::Error::last_session_error(session) {
        return sftp_problem(e.code());
    }
    (
        format!("The local SSH transport reported {:?}.", error.kind()),
        RETRY,
    )
}

// One saved installation can be resumed from another app instance. Hold a
// remote directory lock until the verified manifest has been published.
struct StageLock(Channel);
impl StageLock {
    fn acquire(session: &Session, stage: &str) -> Result<Self, String> {
        let problem = "Could not lock the private setup directory on the destination. Check SSH and the Ubuntu flock utility, then resume.";
        let mut channel = session.channel_session().map_err(|_| problem)?;
        channel.exec(&format!("flock -n -E 73 {stage} sh -c 'printf \"\\nDOCKYARD_UPLOAD_LOCKED\\n\"; cat >/dev/null' || {{ test \"$?\" != 73 || echo DOCKYARD_UPLOAD_BUSY; }}")).map_err(|_| problem)?;
        for line in BufReader::new(channel.stream(0).take(4096)).lines() {
            match line.map_err(|_| problem)?.as_str() {
                "DOCKYARD_UPLOAD_LOCKED" => return Ok(Self(channel)),
                "DOCKYARD_UPLOAD_BUSY" => return Err("This saved setup is already uploading to the destination. Wait for that upload to finish, then resume.".into()),
                _ => {}
            }
        }
        Err(problem.into())
    }
}
impl Drop for StageLock {
    fn drop(&mut self) {
        let _ = self.0.send_eof();
    }
}

enum Existing {
    Missing,
    Match(usize),
    Different,
}

struct Stage<'a> {
    session: &'a Session,
    sftp: Sftp,
}

impl Stage<'_> {
    fn inspect(&self, path: &Path, data: &[u8], progress: &Progress) -> Result<Existing, String> {
        let stat = match self.sftp.lstat(path) {
            Ok(stat) => stat,
            Err(e) if matches!(e.code(), ErrorCode::SFTP(2 | 10)) => return Ok(Existing::Missing),
            Err(e) => return Err(progress.ssh_error("inspect", e.code())),
        };
        let path = path.to_str().unwrap();
        setup_error::check_stat(path, &stat, false)?;
        if stat.perm.is_none_or(|mode| mode & 0o077 != 0) {
            return Err(setup_error::path_error("path_private", path, "verify"));
        }
        let len = stat
            .size
            .and_then(|n| usize::try_from(n).ok())
            .ok_or_else(|| {
                progress.failure(
                    "read the length of",
                    "The VPS did not report a file size.",
                    RETRY,
                )
            })?;
        if len > data.len() {
            return Err(progress.failure(
                "verify",
                "The staged file is larger than the saved installation file.",
                "Review this receipt’s private staging directory before resuming.",
            ));
        }
        // Both the receipt directory and filenames have been allowlisted. The
        // digest stays on SSH, so resuming a binary does not download it again.
        let command = format!("set -eu; links=$(stat -c %h -- {path}); sum=$(sha256sum -- {path}); printf '\\nDOCKYARD_DIGEST %s %s\\n' \"$links\" \"${{sum%% *}}\"");
        let result = exec(self.session, &command)
            .map_err(|e| progress.failure("check the checksum of", &e, RETRY))?;
        let mut records = result
            .lines()
            .filter_map(|l| l.strip_prefix("DOCKYARD_DIGEST "));
        let (links, digest) = records
            .next()
            .and_then(|s| s.split_once(' '))
            .filter(|(_, hash)| {
                hash.len() == 64
                    && hash.bytes().all(|c| c.is_ascii_hexdigit())
                    && records.next().is_none()
            })
            .ok_or_else(|| {
                progress.failure(
                    "check the checksum of",
                    "The destination returned an incomplete checksum.",
                    RETRY,
                )
            })?;
        if links != "1" {
            return Err(progress.failure(
                "verify",
                "The staged file has multiple filesystem links.",
                "Review the private staging directory on the destination before resuming.",
            ));
        }
        Ok(if hex::encode(Sha256::digest(&data[..len])) == digest {
            Existing::Match(len)
        } else {
            Existing::Different
        })
    }

    fn file(
        &self,
        path: &Path,
        data: &[u8],
        committed: bool,
        mut p: Progress,
        report: &mut impl FnMut(Progress),
    ) -> Result<(), String> {
        report(p);
        let existing = self.inspect(path, data, &p)?;
        match existing {
            Existing::Match(len) if len == data.len() => {
                // A lost reply from the preceding attempt could have been a
                // failed fsync. Confirm durability before committing the kit.
                if !committed {
                    p.bytes = len;
                    let mut file = self
                        .sftp
                        .open_mode(path, OpenFlags::WRITE, 0, OpenType::File)
                        .map_err(|e| p.ssh_error("reopen", e.code()))?;
                    file.fsync().map_err(|e| p.ssh_error("sync", e.code()))?;
                    file.close().map_err(|e| p.ssh_error("close", e.code()))?;
                }
                report(Progress {
                    state: "verified",
                    bytes: len,
                    ..p
                });
                return Ok(());
            }
            _ if committed => return Err(p.failure(
                "verify",
                "The published setup manifest and the staged files disagree.",
                "Keep the saved setup and inspect its private staging directory before resuming.",
            )),
            _ => {}
        }
        let flags = match existing {
            Existing::Match(len) => {
                p.bytes = len;
                OpenFlags::WRITE
            }
            other => {
                if matches!(other, Existing::Different) {
                    // Only repair this receipt's uncommitted, private regular file.
                    self.sftp
                        .unlink(path)
                        .map_err(|e| p.ssh_error("replace the incomplete copy of", e.code()))?;
                }
                OpenFlags::WRITE | OpenFlags::CREATE | OpenFlags::EXCLUSIVE
            }
        };
        let mut file = self
            .sftp
            .open_mode(path, flags, 0o600, OpenType::File)
            .map_err(|e| p.ssh_error("open", e.code()))?;
        if p.bytes > 0 {
            file.seek(SeekFrom::Start(p.bytes as u64))
                .map_err(|e| p.io_error("resume", e, self.session))?;
        }
        if let Ok(space) = file.statvfs() {
            let free = space.f_bfree.saturating_mul(space.f_frsize);
            if free < (data.len() - p.bytes) as u64 {
                return Err(p.failure(
                    "upload",
                    &format!("The destination filesystem has {free} bytes free."),
                    STORAGE,
                ));
            }
        }
        p.state = "uploading";
        report(p);
        let mut last_report = Instant::now();
        write_chunks(&mut file, data, p.bytes, STALL, |sent| {
            p.bytes = sent;
            if last_report.elapsed() >= Duration::from_millis(350) {
                report(p);
                last_report = Instant::now();
            }
        })
        .map_err(|e| p.io_error("upload", e, self.session))?;
        file.fsync().map_err(|e| p.ssh_error("sync", e.code()))?;
        file.close().map_err(|e| p.ssh_error("close", e.code()))?;
        if !matches!(self.inspect(path, data, &p)?, Existing::Match(n) if n == data.len()) {
            return Err(p.failure(
                "verify",
                "The uploaded size or SHA-256 checksum differs from the saved installation.",
                "Resume this saved setup to repair the staged file.",
            ));
        }
        report(Progress {
            state: "verified",
            ..p
        });
        Ok(())
    }
}

// libssh2 can acknowledge part of a request or return zero while awaiting an
// acknowledgement. Reoffer the same remaining bytes and bound stalls separately.
pub(crate) fn write_chunks(
    writer: &mut impl Write,
    data: &[u8],
    mut offset: usize,
    stall: Duration,
    mut acknowledged: impl FnMut(usize),
) -> io::Result<()> {
    let mut last = Instant::now();
    while offset < data.len() {
        let end = (offset + CHUNK).min(data.len());
        while offset < end {
            match writer.write(&data[offset..end]) {
                Ok(0) => {}
                Ok(n) => {
                    offset += n;
                    acknowledged(offset);
                    last = Instant::now();
                    continue;
                }
                Err(e)
                    if matches!(
                        e.kind(),
                        io::ErrorKind::Interrupted | io::ErrorKind::WouldBlock
                    ) => {}
                Err(e) => return Err(e),
            }
            if last.elapsed() >= stall {
                return Err(io::ErrorKind::TimedOut.into());
            }
            std::thread::sleep(Duration::from_millis(20));
        }
    }
    Ok(())
}

fn material(
    f: &File,
    binary: &impl Fn(&str) -> Result<Vec<u8>, String>,
) -> Result<Zeroizing<Vec<u8>>, String> {
    let bytes = Zeroizing::new(match &f.data {
        Some(data) => STANDARD
            .decode(data)
            .map_err(|_| "Invalid saved setup material")?,
        None => binary(&f.name)?,
    });
    if hex::encode(Sha256::digest(&*bytes)) != f.hash {
        return Err(format!("The packaged {} checksum differs from this saved setup. Resume with a desktop build containing the original server binaries.", f.name));
    }
    Ok(bytes)
}

pub(super) fn upload(
    session: &Session,
    receipt: &Receipt,
    binary: impl Fn(&str) -> Result<Vec<u8>, String>,
    mut report: impl FnMut(Progress),
) -> Result<(), String> {
    receipt.validate()?;
    let dir = receipt.stage();
    let _lock = StageLock::acquire(session, &dir)?;
    let stage = Stage {
        session,
        sftp: session.sftp().map_err(|e| {
            format!(
                "Could not open the setup SFTP channel ({}). Resume this saved setup.",
                e.code()
            )
        })?,
    };
    let dir = Path::new(&dir);
    let manifest = receipt
        .files
        .iter()
        .find(|f| f.name == "manifest.json")
        .ok_or("Missing setup manifest")?;
    let bytes = material(manifest, &binary)?;
    let p = Progress {
        file: "manifest.json",
        state: "checking",
        bytes: 0,
        total: bytes.len(),
    };
    let path = dir.join(p.file);
    let committed =
        match stage.inspect(&path, &bytes, &p)? {
            Existing::Match(n) if n == bytes.len() => true,
            Existing::Match(_) => {
                // Older builds wrote the manifest directly. An exact short prefix
                // is an interrupted upload and can be recovered with this receipt.
                stage
                    .sftp
                    .unlink(&path)
                    .map_err(|e| p.ssh_error("recover the incomplete", e.code()))?;
                false
            }
            Existing::Missing => false,
            Existing::Different => return Err(p.failure(
                "verify",
                "The destination manifest conflicts with this saved setup.",
                "Keep the saved setup and inspect its private staging directory before resuming.",
            )),
        };
    for f in receipt.files.iter().filter(|f| f.name != manifest.name) {
        let data = material(f, &binary)?;
        let p = Progress {
            file: &f.name,
            state: "checking",
            bytes: 0,
            total: data.len(),
        };
        stage.file(&dir.join(&f.name), &data, committed, p, &mut report)?;
    }
    if !committed {
        let temp = dir.join("manifest.json.part");
        stage.file(&temp, &bytes, false, p, &mut report)?;
        stage
            .sftp
            .rename(&temp, &path, Some(RenameFlags::empty()))
            .map_err(|e| p.ssh_error("publish", e.code()))?;
    } else {
        report(Progress {
            state: "verified",
            bytes: bytes.len(),
            ..p
        });
    }
    Ok(())
}

#[cfg(test)]
pub(super) mod tests {
    use super::*;

    #[test]
    fn partial_and_zero_acks_retry_the_exact_remaining_bytes() {
        struct SlowLink {
            data: Vec<u8>,
            calls: usize,
        }
        impl Write for SlowLink {
            fn write(&mut self, bytes: &[u8]) -> io::Result<usize> {
                assert!(bytes.len() <= CHUNK);
                self.calls += 1;
                match self.calls {
                    1 => Ok(0),
                    3 => Err(io::ErrorKind::WouldBlock.into()),
                    4 => Err(io::ErrorKind::Interrupted.into()),
                    _ => {
                        let n = bytes.len().min(8191);
                        self.data.extend_from_slice(&bytes[..n]);
                        Ok(n)
                    }
                }
            }
            fn flush(&mut self) -> io::Result<()> {
                Ok(())
            }
        }
        let data: Vec<_> = (0..CHUNK * 3).map(|n| (n % 251) as u8).collect();
        let mut writer = SlowLink {
            data: data[..937].to_vec(),
            calls: 0,
        };
        let mut last = 937;
        write_chunks(&mut writer, &data, last, Duration::from_secs(2), |n| {
            assert!(n > last);
            last = n;
        })
        .unwrap();
        assert_eq!(writer.data, data);
        assert_eq!(last, data.len());
        assert_eq!(
            write_chunks(&mut &mut [][..], b"data", 0, Duration::ZERO, |_| panic!())
                .unwrap_err()
                .kind(),
            io::ErrorKind::TimedOut
        );
    }

    #[test]
    fn diagnostics_identify_the_file_position_and_transport_without_payloads() {
        let p = Progress {
            file: "dockyard",
            state: "uploading",
            bytes: 65536,
            total: 9876543,
        };
        let session = Session::new().unwrap();
        for (error, hint) in [
            (
                io::Error::from(ssh2::Error::from_errno(ErrorCode::SFTP(3))),
                "denied access",
            ),
            (
                io::Error::from(ssh2::Error::from_errno(ErrorCode::SFTP(14))),
                "disk is full",
            ),
            (
                io::Error::from(ssh2::Error::from_errno(ErrorCode::SFTP(15))),
                "quota",
            ),
            (
                io::Error::new(io::ErrorKind::TimedOut, "private server text"),
                "timeout",
            ),
            (io::Error::other("private server text"), "SSH transport"),
        ] {
            let error = p.io_error("upload", error, &session);
            assert!(
                error.contains(hint)
                    && error.contains("dockyard")
                    && error.contains("65536 of 9876543")
            );
            assert!(!error.contains("private server text"));
        }
    }

    // Invoked by the disposable OpenSSH test with the real packaged binaries.
    pub(in crate::setup) fn verify_recovery(
        session: &Session,
        receipt: &Receipt,
        agent: &[u8],
        ctl: &[u8],
    ) {
        let root = receipt.stage();
        exec(session, &format!("install -d -m 0700 {root}")).unwrap();
        let dir = Path::new(&root);
        let sftp = session.sftp().unwrap();
        let seed = |name: &str, prefix: &[u8]| {
            let mut file = sftp
                .open_mode(
                    &dir.join(name),
                    OpenFlags::WRITE | OpenFlags::CREATE | OpenFlags::EXCLUSIVE,
                    0o600,
                    OpenType::File,
                )
                .unwrap();
            file.write_all(prefix).unwrap();
            file.close().unwrap();
        };
        let binary = |name: &str| Ok(if name == "dockyard" { agent } else { ctl }.to_vec());
        let manifest = material(
            receipt
                .files
                .iter()
                .find(|f| f.name == "manifest.json")
                .unwrap(),
            &binary,
        )
        .unwrap();
        let lock = StageLock::acquire(session, &root).unwrap();
        assert!(upload(session, receipt, &binary, |_| {})
            .unwrap_err()
            .contains("already uploading"));
        drop(lock);

        seed("dockyard", &agent[..CHUNK / 2]);
        seed("dockyardctl", b"damaged partial transfer");
        seed("manifest.json", &manifest[..17]); // pre-0.1.24 interrupted commit
        seed("manifest.json.part", &manifest[..9]); // interrupted new-style commit
        let (interrupted, _) = super::super::connect(
            &receipt.server_ip,
            receipt.ssh_port,
            Some(&receipt.host_sha256),
        )
        .unwrap();
        interrupted
            .userauth_password("root", "dockyard-fixture-only")
            .unwrap();
        let failed = upload(&interrupted, receipt, &binary, |p| {
            if p.file == "dockyard" && p.state == "uploading" && p.bytes == CHUNK / 2 {
                interrupted
                    .disconnect(None, "fixture disconnect", None)
                    .unwrap();
            }
        })
        .unwrap_err();
        assert!(
            failed.contains("dockyard") && failed.contains("65536 of"),
            "{failed}"
        );
        drop(interrupted);
        assert!(sftp.lstat(&dir.join("manifest.json")).is_err());
        let mut starts = std::collections::BTreeMap::new();
        upload(session, receipt, &binary, |p| {
            if p.state == "uploading" {
                starts.entry(p.file.to_owned()).or_insert(p.bytes);
            }
        })
        .unwrap();
        assert_eq!(starts["dockyard"], CHUNK / 2);
        assert_eq!(starts["dockyardctl"], 0);
        assert_eq!(starts["manifest.json"], 9);
        assert!(matches!(
            sftp.lstat(&dir.join("manifest.json.part"))
                .unwrap_err()
                .code(),
            ErrorCode::SFTP(2)
        ));
        upload(session, receipt, &binary, |p| {
            assert_ne!(p.state, "uploading")
        })
        .unwrap();
        sftp.unlink(&dir.join("dockyardctl")).unwrap();
        let error = upload(session, receipt, &binary, |_| {}).unwrap_err();
        assert!(error.contains("dockyardctl") && error.contains("published setup manifest"));
        assert!(sftp.lstat(&dir.join("dockyardctl")).is_err());
    }
}
