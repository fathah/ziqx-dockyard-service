use crate::{
    make_session, native, native_task, profile, read_op, select_enrollment, send, session,
    validate_saved, Control, Enrollment, Inner, Profile, Read, Saved, Session,
};
use serde::{Deserialize, Serialize};
use serde_json::{json, Value};
use std::sync::atomic::Ordering;
use tauri::State;
use zeroize::Zeroizing;

pub const PRIMARY: &str = "primary";
use crate::credential_cache::SERVERS_SERVICE as SERVICE;
const DIRECTORY: &str = "directory";
const LEGACY_DESTINATION: &str = "com.ziqx.dockyard.migration-destination.v1";

#[derive(Deserialize, Serialize)]
#[serde(deny_unknown_fields)]
struct Directory {
    active: String,
    additional: Vec<String>,
    reviewed_destinations: Vec<String>,
}

impl Default for Directory {
    fn default() -> Self {
        Self {
            active: PRIMARY.into(),
            additional: Vec::new(),
            reviewed_destinations: Vec::new(),
        }
    }
}

#[derive(Serialize)]
pub struct Entry {
    id: String,
    profile: Profile,
    #[serde(skip_serializing_if = "Option::is_none")]
    setup_id: Option<String>,
}

pub(super) fn valid_pin(pin: &str) -> bool {
    pin.len() == 64
        && pin
            .bytes()
            .all(|b| b.is_ascii_digit() || (b'a'..=b'f').contains(&b))
}

impl Directory {
    fn contains(&self, id: &str) -> bool {
        id == PRIMARY || self.additional.iter().any(|saved| saved == id)
    }

    fn select(&mut self, id: &str) -> Result<(), String> {
        if !self.contains(id) {
            return Err("Server is not saved.".into());
        }
        self.active = id.into();
        Ok(())
    }

    fn load() -> Result<Self, String> {
        let Some(bytes) = native::credential_load(SERVICE, DIRECTORY)? else {
            return Ok(Self::default());
        };
        let directory: Self =
            serde_json::from_slice(&bytes).map_err(|_| "The saved server list is invalid.")?;
        if !directory.contains(&directory.active)
            || directory.additional.iter().any(|id| !valid_pin(id))
        {
            return Err("The saved server list is invalid.".into());
        }
        Ok(directory)
    }

    fn save(&self) -> Result<(), String> {
        let bytes = serde_json::to_vec(self).map_err(|_| "Could not save the server list.")?;
        native::credential_save(SERVICE, DIRECTORY, &bytes)
    }

    fn entries(&self) -> Result<Vec<Entry>, String> {
        let mut entries = Vec::new();
        for id in std::iter::once(PRIMARY).chain(self.additional.iter().map(String::as_str)) {
            if let Some(saved) = load_optional(id)? {
                entries.push(Entry {
                    id: id.into(),
                    profile: profile(&saved.enrollment),
                    setup_id: saved.setup.as_ref().map(|r| r.id.clone()),
                });
            }
        }
        Ok(entries)
    }

    fn register(&mut self, saved: &Saved) -> Result<(), String> {
        let enrollment = &saved.enrollment;
        let id = &enrollment.server_certificate_sha256;
        if !valid_pin(id) {
            return Err("Invalid server certificate pin.".into());
        }
        let candidate = profile(enrollment);
        if self
            .entries()?
            .iter()
            .any(|entry| same_server(&entry.profile, &candidate))
        {
            return Err("This server is already saved.".into());
        }
        save(id, saved)?;
        self.additional.push(id.clone());
        self.save()
    }

    // Previously, a destination was saved under the source's certificate pin.
    // Retain that entry so older desktop builds can still read it.
    fn import_destination(&mut self, source: &Profile) -> Result<(), String> {
        let pin = &source.server_certificate_sha256;
        if self.reviewed_destinations.contains(pin) {
            return Ok(());
        }
        let Some(bytes) = native::credential_load(LEGACY_DESTINATION, pin)? else {
            return Ok(());
        };
        let enrollment: Enrollment = serde_json::from_slice(&bytes)
            .map_err(|_| "The saved migration destination is invalid.")?;
        let _secret = Zeroizing::new(enrollment.validate()?);
        let target = profile(&enrollment);
        if !self
            .entries()?
            .iter()
            .any(|entry| same_server(&entry.profile, &target))
        {
            let id = enrollment.server_certificate_sha256.clone();
            save(&id, &fresh(enrollment))?;
            self.additional.push(id);
        }
        self.reviewed_destinations.push(pin.clone());
        self.save()
    }
}

pub fn same_server(a: &Profile, b: &Profile) -> bool {
    a.server_id == b.server_id
        || a.server_certificate_sha256 == b.server_certificate_sha256
        || (a.server_ip.is_some() && a.server_ip == b.server_ip && a.ssh_port == b.ssh_port)
}

pub(super) fn check_setup_address(ip: std::net::IpAddr, port: u16) -> Result<(), String> {
    if Directory::load()?.entries()?.iter().any(|e| {
        e.profile.ssh_port == Some(port)
            && e.profile
                .server_ip
                .as_deref()
                .and_then(|s| s.parse::<std::net::IpAddr>().ok())
                .is_some_and(|saved| saved.to_canonical() == ip.to_canonical())
    }) {
        return Err("This SSH address is already saved. Open its entry in Manage Servers.".into());
    }
    Ok(())
}

pub(super) fn register(saved: &Saved) -> Result<(), String> {
    Directory::load()?.register(saved)
}

pub(super) fn load_additional_setup(receipt: &str) -> Result<Saved, String> {
    let directory = Directory::load()?;
    // Only an additional enrollment can be resumed from Manage Servers.
    for account in &directory.additional {
        if let Some(saved) = load_optional(account)? {
            if saved.setup.as_ref().is_some_and(|r| r.id == receipt) {
                return Ok(saved);
            }
        }
    }
    Err("No unfinished installation matches this server. Reload Manage Servers.".into())
}

pub fn fresh(enrollment: Enrollment) -> Saved {
    Saved {
        enrollment,
        pending: None,
        jobs: vec![],
        setup: None,
    }
}

pub fn active() -> Result<String, String> {
    Ok(Directory::load()?.active)
}

pub fn enrolled() -> Result<bool, String> {
    crate::mac_keychain::enrolled()
}

fn load_optional(id: &str) -> Result<Option<Saved>, String> {
    let bytes = if id == PRIMARY {
        native::load_optional()?
    } else if valid_pin(id) {
        native::credential_load(SERVICE, id)?
    } else {
        return Err("Invalid server selection.".into());
    };
    bytes
        .map(|bytes| {
            let saved: Saved =
                serde_json::from_slice(&bytes).map_err(|_| "Saved enrollment is invalid")?;
            if id != PRIMARY && saved.enrollment.server_certificate_sha256 != id {
                return Err("The saved enrollment does not match this server.".into());
            }
            Ok(saved)
        })
        .transpose()
}

pub fn load(id: &str) -> Result<Saved, String> {
    if !Directory::load()?.contains(id) {
        return Err("Server is not saved.".into());
    }
    load_optional(id)?.ok_or("No saved enrollment".into())
}

pub fn save(id: &str, saved: &Saved) -> Result<(), String> {
    let bytes =
        Zeroizing::new(serde_json::to_vec(saved).map_err(|_| "Could not serialize secure state")?);
    if id == PRIMARY {
        native::save(&bytes)
    } else if valid_pin(id) && saved.enrollment.server_certificate_sha256 == id {
        native::credential_save(SERVICE, id, &bytes)
    } else {
        Err("The saved enrollment does not match this server.".into())
    }
}

fn remove(id: &str, active_allowed: bool) -> Result<(), String> {
    let mut directory = Directory::load()?;
    let saved = load(id)?;
    if directory.active == id && (!active_allowed || directory.entries()?.len() > 1) {
        return Err("Switch to another server before removing this enrollment.".into());
    }
    if crate::unresolved(&saved.pending) || saved.setup.is_some() {
        return Err("Resolve the saved operation before removing enrollment".into());
    }
    if id == PRIMARY {
        native::delete()?;
    } else {
        let previous_active = directory.active.clone();
        if directory.active == id {
            directory.active = PRIMARY.into();
        }
        directory.additional.retain(|entry| entry != id);
        directory.save()?;
        if let Err(error) = native::credential_delete(SERVICE, id) {
            directory.active = previous_active;
            directory.additional.push(id.into());
            directory.save()?;
            return Err(error);
        }
    }
    if let Some(ssh) = &saved.enrollment.ssh {
        native::terminal_delete(&crate::terminal::account(
            &ssh.server_ip,
            ssh.port,
            &ssh.host_sha256,
        ))?;
    }
    Ok(())
}

pub fn remove_last() -> Result<(), String> {
    remove(&active()?, true)
}

#[tauri::command]
pub async fn server_list(c: State<'_, Control>, reveal_locked: bool) -> Result<Vec<Entry>, String> {
    let _gate = c.server_gate.lock().await;
    let generation = c.generation.load(Ordering::SeqCst);
    let source = {
        let mut inner = c.inner.lock().await;
        session(&mut inner)
            .ok()
            .map(|s| profile(&s.saved.enrollment))
    };
    if source.is_none() && !reveal_locked {
        return Err("SESSION_LOCKED".into());
    }
    let entries = native_task(&c, move || {
        if source.is_none() {
            native::authenticate_reason("Show your saved Dockyard servers")?;
        }
        let mut directory = Directory::load()?;
        if let Some(source) = source {
            directory.import_destination(&source)?;
        }
        directory.entries()
    })
    .await?;
    c.check_generation(generation)?;
    Ok(entries)
}

#[tauri::command]
pub async fn server_add(c: State<'_, Control>) -> Result<(), String> {
    let _gate = c.server_gate.lock().await;
    let generation = {
        let mut inner = c.inner.lock().await;
        session(&mut inner)?.generation
    };
    let enrollment = native_task(&c, || {
        native::authenticate_reason("Add a server to Dockyard")?;
        select_enrollment("Select a Dockyard server enrollment")
    })
    .await?;
    c.check_generation(generation)?;
    let account = enrollment.server_certificate_sha256.clone();
    let connection = make_session(fresh(enrollment), generation, account).await?;
    send(&connection, &read_op(&Read::Projects {})?).await?;
    c.check_generation(generation)?;
    let current = c.generation.clone();
    native_task(&c, move || {
        if current.load(Ordering::SeqCst) != generation {
            return Err("SESSION_LOCKED".into());
        }
        register(&connection.saved)
    })
    .await
}

#[tauri::command]
pub async fn server_remove(c: State<'_, Control>, id: String) -> Result<(), String> {
    let _gate = c.server_gate.lock().await;
    let generation = {
        let mut inner = c.inner.lock().await;
        session(&mut inner)?.generation
    };
    let current = c.generation.clone();
    native_task(&c, move || {
        let saved = load(&id)?;
        native::authenticate_reason(&format!("Remove {} from this Mac", saved.enrollment.name))?;
        if current.load(Ordering::SeqCst) != generation {
            return Err("SESSION_LOCKED".into());
        }
        remove(&id, false)
    })
    .await
}

#[tauri::command]
pub async fn server_switch(app: tauri::AppHandle, c: State<'_, Control>, id: String) -> Result<Value, String> {
    let _gate = c.server_gate.lock().await;
    let generation = c.generation.load(Ordering::SeqCst);
    {
        let mut inner = c.inner.lock().await;
        c.check_generation(generation)?;
        if let Ok(active) = session(&mut inner) {
            if active.account == id {
                return Ok(session_view(active));
            }
        }
    }
    let target = id.clone();
    let saved = native_task(&c, move || {
        native::authenticate_reason("Switch to a saved Dockyard server")?;
        let saved = load(&target)?;
        validate_saved(&saved)?;
        Ok(saved)
    })
    .await?;
    c.check_generation(generation)?;
    let next = make_session(saved, generation, id).await?;
    send(&next, &read_op(&Read::Projects {})?).await?;
    let mut inner = c.inner.lock().await;
    c.check_generation(generation)?;
    let mut directory = Directory::load()?;
    directory.select(&next.account)?;
    directory.save()?;
    let result = publish_switch(&c, &mut inner, next)?;
    drop(inner);
    crate::terminal_window::retire_stale(&c, &app);
    Ok(result)
}

fn session_view(session: &Session) -> Value {
    json!({
        "unlocked": true,
        "profile": profile(&session.saved.enrollment),
        "jobs": session.saved.jobs,
        "server_account": session.account,
    })
}

fn publish_switch(c: &Control, inner: &mut Inner, mut next: Session) -> Result<Value, String> {
    let generation = next.generation;
    let next_generation = generation.wrapping_add(1);
    c.generation
        .compare_exchange(
            generation,
            next_generation,
            Ordering::SeqCst,
            Ordering::SeqCst,
        )
        .map_err(|_| "SESSION_LOCKED")?;
    c.terminal.lock().expect("terminal poisoned").handle.take();
    c.away.lock().expect("focus timer poisoned").hold = None;
    next.generation = next_generation;
    let result = session_view(&next);
    inner.profile = Some(profile(&next.saved.enrollment));
    inner.session = Some(next);
    Ok(result)
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::{protocol::Operation, Pending};

    fn fixture(server_id: &str, pin: char) -> Saved {
        fresh(Enrollment {
            name: server_id.into(),
            origin: "https://127.0.0.1:9123".into(),
            server_id: server_id.into(),
            key_id: "desktop".into(),
            actor_id: "operator".into(),
            server_ca_pem: String::new(),
            server_certificate_sha256: pin.to_string().repeat(64),
            client_identity_pem: String::new(),
            hmac_base64: String::new(),
            ssh: None,
        })
    }

    #[test]
    fn selecting_a_saved_server_preserves_the_primary_account() {
        let mut directory = Directory::default();
        let secondary = "b".repeat(64);
        assert_eq!(directory.active, PRIMARY);
        assert!(directory.select(&secondary).is_err());
        directory.additional.push(secondary.clone());
        directory.select(&secondary).unwrap();
        let bytes = serde_json::to_vec(&directory).unwrap();
        let mut restored: Directory = serde_json::from_slice(&bytes).unwrap();
        assert_eq!(restored.active, secondary);
        restored.select(PRIMARY).unwrap();
        assert!(restored.contains(&secondary));
    }

    #[test]
    fn an_account_cannot_write_a_different_enrollment() {
        let saved = fixture("second", 'b');
        assert!(save(&"a".repeat(64), &saved).is_err());
        assert!(same_server(
            &profile(&saved.enrollment),
            &profile(&fixture("second", 'c').enrollment)
        ));
        assert!(!same_server(
            &profile(&saved.enrollment),
            &profile(&fixture("third", 'c').enrollment)
        ));
    }

    #[test]
    fn switching_revokes_the_old_session_and_returns_only_target_jobs() {
        let c = Control::new();
        let mut old = fixture("first", 'a');
        old.pending = Some(Pending {
            attempted: true,
            operation: Operation {
                method: "POST".into(),
                target: "/v1/projects/demo/stop".into(),
                scopes: "deploy.stop".into(),
                project: "demo".into(),
                action: "stop".into(),
                body: "{}".into(),
                idempotency: "old-request".into(),
                request_id: "req-old".into(),
            },
            job_id: None,
            sent_at: Some(1),
        });
        old.jobs.push("job-old".into());
        let session_for = |saved: Saved, account: &str| Session {
            generation: 0,
            account: account.into(),
            api_origin: saved.enrollment.origin.clone(),
            saved,
            client: reqwest::Client::new(),
            secret: Zeroizing::new(vec![]),
            _tunnel: None,
        };
        let mut inner = c.inner.try_lock().unwrap();
        inner.session = Some(session_for(old, PRIMARY));
        let target = "b".repeat(64);
        let mut next = fixture("second", 'b');
        next.jobs.push("job-target".into());
        let result = publish_switch(&c, &mut inner, session_for(next, &target)).unwrap();
        assert_eq!(result["jobs"], json!(["job-target"]));
        assert!(c.check_generation(0).is_err());
        let active = session(&mut inner).unwrap();
        assert_eq!(active.account, target);
        assert!(active.check_account(PRIMARY).is_err());
        assert!(active.saved.pending.is_none());
    }
}
