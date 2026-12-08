use super::{stream::Stream, Host};
use crate::terminal;
use serde::de::DeserializeOwned;
use ssh2::Session;

pub(super) fn run<T: DeserializeOwned>(
    (src, from): (&Session, &Host),
    (dst, to): (&Session, &Host),
    operation: &str,
    args: &[&str],
    lease: &terminal::Lease,
    progress: impl Fn(&'static str, u64),
    password: impl FnOnce() -> Result<zeroize::Zeroizing<String>, String>,
) -> Result<T, String> {
    use base64::{engine::general_purpose::STANDARD, Engine};
    let identity = to.identity()?;
    let (host_key, _) = dst
        .host_key()
        .ok_or("The destination SSH host key is unavailable.")?;
    let peer = serde_json::json!({
        "ip": identity.server_ip, "port": identity.port, "host_key": STANDARD.encode(host_key),
        "key": to.key, "pin": to.pin,
    });
    progress("direct_connect", 0);
    let mut stream = Stream::open(src, from, operation, args, lease)?;
    stream.write(format!("{peer}\n").as_bytes())?;
    let mut prompt = Some(password);
    loop {
        let line = stream.line()?;
        match line.as_slice() {
            b"auth\n" => {
                let ask = prompt
                    .take()
                    .ok_or("Unexpected second destination login request.")?;
                let login = ask()?;
                if login.is_empty() || login.len() > 1024 || login.contains(['\r', '\n', '\0']) {
                    return Err("Invalid destination SSH password.".into());
                }
                let mut input = zeroize::Zeroizing::new(login.as_bytes().to_vec());
                input.push(b'\n');
                stream.write(&input)?;
            }
            b"config_verify\n" => progress("config_verify", 0),
            b"capture\n" => progress("capture", 0),
            b"direct_transfer\n" => progress("direct_transfer", 0),
            bytes if bytes.starts_with(b"sent ") => {
                let total = std::str::from_utf8(&bytes[5..])
                    .ok()
                    .and_then(|v| v.trim_end().parse::<u64>().ok())
                    .ok_or("Invalid direct transfer progress.")?;
                progress("direct_bytes", total);
            }
            b"source_verify\n" => progress("source_verify", 0),
            b"destination_verify\n" => progress("destination_verify", 0),
            b"verify\n" => progress("verify", 0),
            _ => {
                stream.end()?;
                return serde_json::from_slice(&line).map_err(|_| "Invalid direct transfer receipt.".into());
            }
        }
    }
}

