use super::{helper_error, interrupted, io_reason, open_remote, Host, RemoteFailure};
use crate::terminal;
use ssh2::{Channel, Session};
use std::io::{ErrorKind, Read, Write};
use std::time::{Duration, Instant};
use zeroize::Zeroizing;

#[derive(Debug)]
pub(super) enum RelayError {
    DestinationDisconnected(String),
    SourceOpenDisconnected(String),
    Other(String),
}

impl From<String> for RelayError {
    fn from(error: String) -> Self {
        Self::Other(error)
    }
}

impl From<&str> for RelayError {
    fn from(error: &str) -> Self {
        Self::Other(error.into())
    }
}

impl From<RelayError> for String {
    fn from(error: RelayError) -> Self {
        match error {
            RelayError::DestinationDisconnected(message)
            | RelayError::SourceOpenDisconnected(message)
            | RelayError::Other(message) => message,
        }
    }
}

// Large scans can legitimately produce no stdout for minutes. Poll the session
// lease while waiting for network I/O, including while the destination is slow.
pub(super) struct Stream<'a> {
    ssh: &'a Session,
    host: &'a Host,
    lease: &'a terminal::Lease,
    ch: Channel,
    operation: String,
}
impl<'a> Stream<'a> {
    pub(super) fn open(
        ssh: &'a Session,
        host: &'a Host,
        op: &str,
        args: &[&str],
        lease: &'a terminal::Lease,
    ) -> Result<Self, String> {
        Self::open_checked(ssh, host, op, args, lease).map_err(String::from)
    }

    pub(super) fn open_checked(
        ssh: &'a Session,
        host: &'a Host,
        op: &str,
        args: &[&str],
        lease: &'a terminal::Lease,
    ) -> Result<Self, RemoteFailure> {
        let ch = open_remote(ssh, host, op, args, lease)?;
        ssh.set_blocking(false);
        Ok(Self {
            ssh,
            host,
            lease,
            ch,
            operation: op.to_owned(),
        })
    }
    fn blocking(&self, timeout_ms: u32) {
        self.ssh.set_timeout(timeout_ms);
        self.ssh.set_blocking(true);
    }
    fn idle(&self) -> Result<(), String> {
        self.lease.check()?;
        // libssh2 requires the same pending operation after EAGAIN. Sending
        // an SSH keepalive here can leave a different packet pending. The
        // underlying TCP socket handles idle peer detection independently.
        std::thread::sleep(Duration::from_millis(15));
        Ok(())
    }
    pub(super) fn read(&mut self, b: &mut [u8]) -> Result<usize, String> {
        loop {
            self.lease.check()?;
            match self.ch.read(b) {
                Ok(n) => return Ok(n),
                Err(e) if e.kind() == ErrorKind::WouldBlock => self.idle()?,
                Err(e) => {
                    return Err(interrupted(
                        self.host,
                        &self.operation,
                        "read stream",
                        io_reason(self.ssh, &e),
                    ))
                }
            }
        }
    }
    pub(super) fn write(&mut self, b: &[u8]) -> Result<(), String> {
        self.write_payload(b).map_err(String::from)
    }
    pub(super) fn write_payload(&mut self, mut b: &[u8]) -> Result<(), RelayError> {
        let mut last_progress = Instant::now();
        while !b.is_empty() {
            self.lease.check()?;
            match self.ch.write(b) {
                Ok(n) if n > 0 => {
                    b = &b[n..];
                    last_progress = Instant::now();
                    continue;
                }
                // A full channel window can report zero or WouldBlock.
                Ok(_) => {}
                Err(e) if e.kind() == ErrorKind::WouldBlock => {}
                Err(e) => {
                    let code = ssh2::Error::last_session_error(self.ssh).map(|e| e.code());
                    let disconnected = matches!(
                        code,
                        Some(ssh2::ErrorCode::Session(-7 | -9 | -13 | -30 | -43 | -45))
                    );
                    let cause = io_reason(self.ssh, &e);
                    return Err(self.failure("write stream", cause, disconnected));
                }
            }
            if self.ch.eof() {
                return Err(self.failure("write stream", "channel closed".into(), false));
            }
            if last_progress.elapsed() >= Duration::from_secs(120) {
                return Err(self.failure(
                    "write stream",
                    "no write progress for 120 seconds".into(),
                    true,
                ));
            }
            self.idle()?;
        }
        Ok(())
    }
    fn failure(&mut self, step: &str, cause: String, disconnected: bool) -> RelayError {
        self.blocking(3000);
        let mut code = Zeroizing::new(String::new());
        let _ = self.ch.stderr().take(4096).read_to_string(&mut code);
        if !code.is_empty() {
            return helper_error(
                self.host,
                &self.operation,
                &code,
                self.ch.exit_status().ok(),
            )
            .into();
        }
        let message = interrupted(self.host, &self.operation, step, cause);
        if disconnected {
            RelayError::DestinationDisconnected(message)
        } else {
            RelayError::Other(message)
        }
    }
    pub(super) fn eof(&mut self) -> Result<(), String> {
        loop {
            match self.ch.send_eof() {
                Ok(()) => return Ok(()),
                Err(e) if e.code() == ssh2::ErrorCode::Session(-37) => self.idle()?,
                Err(e) => return Err(self.failure("send EOF", e.code().to_string(), false).into()),
            }
        }
    }
    pub(super) fn finish(&mut self) -> Result<(), String> {
        self.blocking(15000);
        let mut code = Zeroizing::new(String::new());
        self.ch
            .stderr()
            .take(4096)
            .read_to_string(&mut code)
            .map_err(|e| {
                interrupted(
                    self.host,
                    &self.operation,
                    "read helper status",
                    io_reason(self.ssh, &e),
                )
            })?;
        self.ch
            .wait_close()
            .map_err(|e| interrupted(self.host, &self.operation, "close channel", e.code()))?;
        let status = self
            .ch
            .exit_status()
            .map_err(|e| interrupted(self.host, &self.operation, "read exit status", e.code()))?;
        if status != 0 {
            return Err(helper_error(
                self.host,
                &self.operation,
                &code,
                Some(status),
            ));
        }
        self.lease.check()
    }
    pub(super) fn exact(&mut self, mut buf: &mut [u8]) -> Result<(), String> {
        while !buf.is_empty() {
            let n = self.read(buf)?;
            if n == 0 {
                self.finish()?;
                return Err(format!("The migration transfer ended early on {}.\n\nOperation: {}\nSSH step: read frame\nTransport: unexpected EOF", self.host.name, self.operation));
            }
            buf = &mut buf[n..];
        }
        Ok(())
    }
    pub(super) fn line(&mut self) -> Result<Vec<u8>, String> {
        self.line_limit(16384)
    }
    pub(super) fn line_limit(&mut self, limit: usize) -> Result<Vec<u8>, String> {
        let mut line = Vec::new();
        while line.len() < limit {
            let mut b = [0];
            self.exact(&mut b)?;
            line.push(b[0]);
            if b[0] == b'\n' {
                return Ok(line);
            }
        }
        Err("Invalid migration verification response.".into())
    }
    pub(super) fn collect(&mut self, limit: usize) -> Result<Zeroizing<Vec<u8>>, String> {
        let mut result = Zeroizing::new(Vec::new());
        let mut buf = Zeroizing::new(vec![0; 65536]);
        loop {
            let n = self.read(&mut buf)?;
            if n == 0 {
                self.finish()?;
                return Ok(result);
            }
            if result.len() + n > limit {
                return Err("Database metadata exceeds the supported size.".into());
            }
            result.extend_from_slice(&buf[..n]);
        }
    }
    pub(super) fn end(&mut self) -> Result<(), String> {
        if self.read(&mut [0])? != 0 {
            return Err("Unexpected trailing migration data.".into());
        }
        self.finish()
    }
}
impl Drop for Stream<'_> {
    fn drop(&mut self) {
        self.blocking(3000);
        let _ = self.ch.close();
    }
}

impl Stream<'_> {
    pub(super) fn copy_frames(
        &mut self,
        dest: &mut Stream<'_>,
        mut inspect: impl FnMut(&[u8]),
        mut progress: impl FnMut(u64),
    ) -> Result<u64, RelayError> {
        let mut sent = 0;
        let mut last = Instant::now();
        let mut buffer = Zeroizing::new(vec![0u8; 4 + (64 << 10)]);
        loop {
            let mut size = [0; 4];
            self.exact(&mut size)?;
            let n = u32::from_be_bytes(size) as usize;
            if n > buffer.len() - 4 {
                return Err("Invalid migration archive frame.".into());
            }
            buffer[..4].copy_from_slice(&size);
            self.exact(&mut buffer[4..4 + n])?;
            dest.write_payload(&buffer[..4 + n])?;
            if n == 0 {
                break;
            }
            inspect(&buffer[4..4 + n]);
            sent += n as u64;
            if sent == n as u64 || last.elapsed() >= Duration::from_millis(500) {
                progress(sent);
                last = Instant::now();
            }
        }
        Ok(sent)
    }
}
