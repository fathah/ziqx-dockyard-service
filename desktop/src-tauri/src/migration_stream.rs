use super::{helper_error, interrupted, io_reason, open_remote, Host};
use crate::terminal;
use ssh2::{Channel, Session};
use std::io::{ErrorKind, Read, Write};
use std::time::{Duration, Instant};
use zeroize::Zeroizing;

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
        let ch = open_remote(ssh, host, op, args, lease)?;
        ssh.set_keepalive(true, 20);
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
        // libssh2 also uses the next keepalive deadline as a blocking socket
        // timeout. A channel reused after a transfer must get its full timeout.
        self.ssh.set_keepalive(false, 0);
        self.ssh.set_timeout(timeout_ms);
        self.ssh.set_blocking(true);
    }
    fn idle(&self) -> Result<(), String> {
        self.lease.check()?;
        if let Err(e) = self.ssh.keepalive_send() {
            if e.code() != ssh2::ErrorCode::Session(-37) {
                return Err(interrupted(self.host, &self.operation, "keepalive", e.code()));
            }
        }
        std::thread::sleep(Duration::from_millis(15));
        Ok(())
    }
    pub(super) fn read(&mut self, b: &mut [u8]) -> Result<usize, String> {
        loop {
            self.lease.check()?;
            match self.ch.read(b) {
                Ok(n) => return Ok(n),
                Err(e) if e.kind() == ErrorKind::WouldBlock => self.idle()?,
                Err(e) => return Err(interrupted(self.host, &self.operation, "read stream", io_reason(self.ssh, &e))),
            }
        }
    }
    pub(super) fn write(&mut self, mut b: &[u8]) -> Result<(), String> {
        while !b.is_empty() {
            self.lease.check()?;
            match self.ch.write(b) {
                Ok(0) => return Err(self.failure("write stream", "zero-byte write".into())),
                Ok(n) => b = &b[n..],
                Err(e) if e.kind() == ErrorKind::WouldBlock && !self.ch.eof() => self.idle()?,
                Err(e) => return Err(self.failure("write stream", io_reason(self.ssh, &e))),
            }
        }
        Ok(())
    }
    fn failure(&mut self, step: &str, cause: String) -> String {
        self.blocking(3000);
        let mut code = Zeroizing::new(String::new());
        let _ = self.ch.stderr().take(4096).read_to_string(&mut code);
        if code.is_empty() {
            interrupted(self.host, &self.operation, step, cause)
        } else {
            helper_error(self.host, &self.operation, &code, self.ch.exit_status().ok())
        }
    }
    pub(super) fn eof(&mut self) -> Result<(), String> {
        loop {
            match self.ch.send_eof() {
                Ok(()) => return Ok(()),
                Err(e) if e.code() == ssh2::ErrorCode::Session(-37) => self.idle()?,
                Err(e) => return Err(self.failure("send EOF", e.code().to_string())),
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
            .map_err(|e| interrupted(self.host, &self.operation, "read helper status", io_reason(self.ssh, &e)))?;
        self.ch.wait_close().map_err(|e| interrupted(self.host, &self.operation, "close channel", e.code()))?;
        let status = self.ch.exit_status().map_err(|e| interrupted(self.host, &self.operation, "read exit status", e.code()))?;
        if status != 0 {
            return Err(helper_error(self.host, &self.operation, &code, Some(status)));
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
    ) -> Result<u64, String> {
        let mut sent = 0;
        let mut last = Instant::now();
        let mut buffer = Zeroizing::new(vec![0u8; 64 << 10]);
        loop {
            let mut size = [0; 4];
            self.exact(&mut size)?;
            let n = u32::from_be_bytes(size) as usize;
            if n > buffer.len() {
                return Err("Invalid migration archive frame.".into());
            }
            dest.write(&size)?;
            if n == 0 {
                break;
            }
            self.exact(&mut buffer[..n])?;
            dest.write(&buffer[..n])?;
            inspect(&buffer[..n]);
            sent += n as u64;
            if last.elapsed() >= Duration::from_millis(500) {
                progress(sent);
                last = Instant::now();
            }
        }
        Ok(sent)
    }
}
