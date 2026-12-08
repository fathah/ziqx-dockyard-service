use super::{stream::Stream, Host};
use crate::terminal;
use serde::de::DeserializeOwned;
use ssh2::Session;

pub(super) fn password_notice(from: &Host, to: &Host) -> String {
    format!("If SSH needs a password, Dockyard saves the verified root password for {} in this Mac’s Keychain and sends it to {} to connect to {}.", to.name, from.name, to.name)
}

pub(super) fn request_password(
    title: &str,
    from: &Host,
    to: &Host,
    lease: &terminal::Lease,
) -> Result<zeroize::Zeroizing<Vec<u8>>, String> {
    let approved = crate::native::with_prompt(|| rfd::MessageDialog::new()
        .set_title(title)
        .set_description(password_notice(from, to))
        .set_buttons(rfd::MessageButtons::OkCancel)
        .show());
    if approved != rfd::MessageDialogResult::Ok {
        return Err("Copy cancelled.".into());
    }
    lease.check()?;
    crate::native::direct_ssh_password(to.identity()?)
}

pub(super) fn run<T: DeserializeOwned>(
    (src, from): (&Session, &Host),
    (dst, to): (&Session, &Host),
    operation: &str,
    args: &[&str],
    lease: &terminal::Lease,
    progress: impl Fn(&'static str, u64),
    password: impl FnOnce() -> Result<zeroize::Zeroizing<Vec<u8>>, String>,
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
                lease.check()?;
                let mut input = ask()?;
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

