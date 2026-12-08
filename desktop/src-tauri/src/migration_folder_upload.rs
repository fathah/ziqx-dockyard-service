use super::{remote, stream::Stream, Host};
use crate::terminal::Lease;
use sha2::{Digest, Sha256};
use ssh2::{ErrorCode, File, OpenFlags, OpenType, Session};
use std::{
    io::{Seek, SeekFrom, Write},
    path::{Path, PathBuf},
};
use zeroize::Zeroizing;

struct Upload<'a> {
    session: Session,
    path: PathBuf,
    file: Option<File>,
    acknowledged: u64,
    next_space_check: u64,
    recoveries: usize,
    lease: &'a Lease,
}

enum Failure {
    Connection(String),
    Stop(String),
}

fn sftp_error(step: &str, code: ErrorCode) -> Failure {
    let message = format!("Destination SFTP {step} failed ({code}).");
    match code {
        ErrorCode::Session(-7 | -9 | -13 | -26 | -30 | -43 | -45) | ErrorCode::SFTP(6 | 7) => {
            Failure::Connection(message)
        }
        _ => Failure::Stop(message),
    }
}

impl Upload<'_> {
    fn write(&mut self, data: &[u8]) -> Result<usize, Failure> {
        if self.file.is_none() {
            let sftp = self
                .session
                .sftp()
                .map_err(|e| sftp_error("connection", e.code()))?;
            let mut file = sftp
                .open_mode(&self.path, OpenFlags::WRITE, 0, OpenType::File)
                .map_err(|e| sftp_error("open", e.code()))?;
            let stat = file.stat().map_err(|e| sftp_error("stat", e.code()))?;
            // A lost acknowledgment can leave part of this buffer on disk. Overwrite
            // from the last acknowledged offset, including that uncertain suffix.
            let limit = self.acknowledged + data.len() as u64;
            if !stat.is_file()
                || stat.uid != Some(0)
                || stat.perm.is_none_or(|m| m & 0o077 != 0)
                || stat
                    .size
                    .is_none_or(|s| !(self.acknowledged..=limit).contains(&s))
            {
                return Err(Failure::Stop(
                    "The destination staging file changed during the upload.".into(),
                ));
            }
            file.seek(SeekFrom::Start(self.acknowledged)).map_err(|_| {
                Failure::Stop("Could not seek to the saved upload position.".into())
            })?;
            self.file = Some(file);
        }
        let file = self.file.as_mut().unwrap();
        if self.acknowledged >= self.next_space_check {
            let fs = file
                .statvfs()
                .map_err(|e| sftp_error("free-space check", e.code()))?;
            let reserve = (fs.f_blocks.saturating_mul(fs.f_frsize) / 20).max(256 << 20);
            if fs.f_bavail.saturating_mul(fs.f_frsize) < reserve.saturating_add(4 << 20) {
                return Err(Failure::Stop(
                    "The folder upload needs more free space on the destination state filesystem."
                        .into(),
                ));
            }
            self.next_space_check = self.acknowledged + (4 << 20);
        }
        if data.is_empty() {
            return file
                .close()
                .map(|_| 0)
                .map_err(|e| sftp_error("close", e.code()));
        }
        match file.write(data) {
            Ok(0) => Err(Failure::Connection(
                "The destination stopped acknowledging SFTP writes.".into(),
            )),
            Ok(n) => Ok(n),
            Err(e) => {
                let message = e.to_string();
                // ssh2 converts File::write errors to io::Error, preserving SFTP's
                // static error text. Prefer that over an unrelated session status.
                let code = (1..=21)
                    .map(ErrorCode::SFTP)
                    .find(|&c| ssh2::Error::from_errno(c).message() == message)
                    .or_else(|| ssh2::Error::last_session_error(&self.session).map(|e| e.code()));
                Err(match code {
                    Some(c) => sftp_error("write", c),
                    None => {
                        Failure::Stop(format!("Destination SFTP write failed ({:?}).", e.kind()))
                    }
                })
            }
        }
    }

    fn send(
        &mut self,
        mut data: &[u8],
        reconnect: &mut impl FnMut() -> Result<Session, String>,
        progress: &impl Fn(&'static str, u64),
    ) -> Result<(), String> {
        loop {
            self.lease.check()?;
            match self.write(data) {
                Ok(n) => {
                    self.acknowledged += n as u64;
                    data = &data[n..];
                    if data.is_empty() {
                        return Ok(());
                    }
                }
                Err(Failure::Connection(error)) if self.recoveries < 6 => {
                    self.file.take();
                    self.recoveries += 1;
                    progress("reconnect", self.acknowledged);
                    self.lease.check()?;
                    self.session = reconnect().map_err(|last| {
                        format!(
                            "{last}\n\n{error} At {} acknowledged bytes.",
                            self.acknowledged
                        )
                    })?;
                    self.session.set_timeout(20000);
                }
                Err(Failure::Stop(error) | Failure::Connection(error)) => {
                    return Err(format!(
                        "{error}\n\nAcknowledged archive bytes: {}",
                        self.acknowledged
                    ))
                }
            }
        }
    }
}

pub(super) fn deliver(
    source: &mut Stream<'_>,
    head: &[u8],
    destination: (&Session, &Host),
    args: &[&str],
    lease: &Lease,
    progress: impl Fn(&'static str, u64),
    mut reconnect: impl FnMut() -> Result<Session, String>,
) -> Result<Vec<u8>, String> {
    let (dst, host) = destination;
    let ticket = uuid::Uuid::new_v4().simple().to_string();
    let mut request = args.to_vec();
    request.push(&ticket);
    let reply = remote(
        dst,
        host,
        "db-folder-upload-start",
        &request,
        None,
        4096,
        lease,
    )?;
    let path: PathBuf =
        serde_json::from_slice(&reply).map_err(|_| "Invalid destination upload path.")?;
    if !path.is_absolute()
        || !path.ends_with(Path::new("migration-folder-uploads").join(&ticket))
        || path
            .components()
            .any(|p| matches!(p, std::path::Component::ParentDir))
    {
        return Err("Invalid destination staging directory.".into());
    }
    let mut upload = Upload {
        session: dst.clone(),
        path,
        file: None,
        acknowledged: 0,
        next_space_check: 0,
        recoveries: 0,
        lease,
    };
    upload.session.set_timeout(20000);
    let result = (|| {
        let mut digest = Sha256::new();
        let mut buf = Zeroizing::new(vec![0; 256 << 10]);
        buf[..head.len()].copy_from_slice(head);
        let mut filled = head.len();
        loop {
            let n = source.read(&mut buf[filled..])?;
            filled += n;
            if filled == buf.len() || n == 0 {
                if filled > 0 {
                    let chunk = &buf[..filled];
                    upload.send(chunk, &mut reconnect, &progress)?;
                    digest.update(chunk);
                    progress("transfer", upload.acknowledged);
                    filled = 0;
                }
                if n == 0 {
                    break;
                }
            }
        }
        source.finish()?;
        upload.send(&[], &mut reconnect, &progress)?;
        upload.file.take();
        lease.check()?;
        let checksum = hex::encode(digest.finalize());
        let mut apply_args = request.clone();
        apply_args.push(&checksum);
        progress("verify", upload.acknowledged);
        let mut apply = Stream::open(
            &upload.session,
            host,
            "db-folder-upload-apply",
            &apply_args,
            lease,
        )?;
        apply.eof()?;
        let receipt = apply.line()?;
        apply.end()?;
        Ok(receipt)
    })();
    if result.is_err() && lease.check().is_ok() {
        upload.file.take();
        // The server also prunes abandoned uploads if the connection is gone.
        if let Ok(sftp) = upload.session.sftp() {
            let _ = sftp.unlink(&upload.path);
        }
    }
    result
}
