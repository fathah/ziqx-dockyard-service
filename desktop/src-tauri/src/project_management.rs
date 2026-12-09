use crate::{blocking_task, native_task, protocol, session, terminal, updater, Control};
use base64::{engine::general_purpose::STANDARD, Engine};
use serde::{Deserialize, Serialize};
use serde_json::{json, Value};
use std::collections::BTreeMap;
use std::fs;
use std::io::Write;
use std::os::unix::fs::OpenOptionsExt;
use std::path::Path;
use tauri::{AppHandle, Manager, State};

#[derive(Clone, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
struct DisplayName {
    folder: String,
    name: String,
}
type Names = BTreeMap<String, DisplayName>;
#[derive(Serialize, Deserialize)]
struct NameFile {
    version: u8,
    servers: BTreeMap<String, Names>,
}
impl NameFile {
    fn read(path: &Path) -> Result<Self, String> {
        match fs::metadata(path) {
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => {
                return Ok(Self {
                    version: 1,
                    servers: BTreeMap::new(),
                });
            }
            Ok(meta) if meta.is_file() && meta.len() <= 8_000_000 => (),
            _ => return Err("Cannot read the local project-names.json file.".into()),
        }
        let contents = fs::read(path).map_err(|e| e.to_string())?;
        let data: Self = serde_json::from_slice(&contents)
            .map_err(|_| "The local project-names.json file is invalid.")?;
        if data.version != 1 || !data.servers.values().all(valid_names) {
            return Err(
                "The local project name file has invalid entries or an unsupported version.".into(),
            );
        }
        Ok(data)
    }
    fn save(&self, path: &Path) -> Result<(), String> {
        let dir = path.parent().ok_or("Missing application data directory")?;
        fs::create_dir_all(dir).map_err(|e| e.to_string())?;
        let temp = dir.join(format!(".names-{}", uuid::Uuid::new_v4()));
        let mut bytes = serde_json::to_vec_pretty(self).map_err(|e| e.to_string())?;
        bytes.push(b'\n');
        if bytes.len() > 8_000_000 {
            return Err("The project name file exceeds 8 MB.".into());
        }
        let result = (|| -> std::io::Result<()> {
            let mut f = fs::OpenOptions::new()
                .write(true)
                .create_new(true)
                .mode(0o600)
                .open(&temp)?;
            f.write_all(&bytes)?;
            f.sync_all()?;
            fs::rename(&temp, path)?;
            fs::File::open(dir)?.sync_all()
        })();
        if result.is_err() {
            let _ = fs::remove_file(temp);
        }
        result.map_err(|e| e.to_string())
    }
}
fn valid_names(entries: &Names) -> bool {
    entries.len() <= 2000
        && entries.iter().all(|(id, value)| {
            protocol::id(id)
                && value.name.chars().count() <= 100
                && !value.name.chars().any(char::is_control)
                && !value.folder.is_empty()
                && value.folder.chars().count() <= 255
                && !value.folder.chars().any(char::is_control)
        })
}

struct Target {
    server: String,
    key: String,
    actor: String,
    pin: String,
    ssh: Option<protocol::SshIdentity>,
    lease: terminal::Lease,
}
impl Target {
    async fn active(c: &Control, account: &str) -> Result<Self, String> {
        let mut inner = c.inner.lock().await;
        let s = session(&mut inner)?;
        s.check_account(account)?;
        let e = &s.saved.enrollment;
        Ok(Self {
            server: e.server_id.clone(),
            key: e.key_id.clone(),
            actor: e.actor_id.clone(),
            pin: e.server_certificate_sha256.clone(),
            ssh: e.ssh.clone(),
            lease: terminal::Lease {
                generation: c.generation.clone(),
                expected: s.generation,
            },
        })
    }
    fn scope(&self) -> String {
        let host = self
            .ssh
            .as_ref()
            .map(|s| s.host_sha256.as_str())
            .unwrap_or(&self.pin);
        format!("{}@{}", self.server, host)
    }
    fn remote(&self, app: &AppHandle, mut request: Value, delete: bool) -> Result<Value, String> {
        self.lease.check()?;
        let ssh = self
            .ssh
            .as_ref()
            .ok_or("Connect this server with pinned SSH to manage its project files.")?;
        let prompt = if request["action"] == "delete" {
            Some(format!(
                "Permanently delete {} on {}",
                request["confirmation"].as_str().unwrap_or_default(),
                ssh.server_ip
            ))
        } else {
            None
        };
        let connection = updater::ssh(app, ssh, prompt.as_deref())?;
        self.lease.check()?;
        request["server"] = json!(self.server);
        request["key"] = json!(self.key);
        request["actor"] = json!(self.actor);
        request["pin"] = json!(self.pin);
        let payload = STANDARD.encode(serde_json::to_vec(&request).map_err(|e| e.to_string())?);
        let removal = if delete {
            include_str!("../../updater/project_removal.py")
        } else {
            ""
        };
        let script = format!(
            "{}\n{}\nproject_command('{payload}')\n",
            include_str!("../../updater/project_admin.py"),
            removal
        );
        let raw = updater::python_script(
            &connection,
            &script,
            &[],
            if delete { 300_000 } else { 30_000 },
            2_000_000,
        )?;
        let response: Value = serde_json::from_str(&raw)
            .map_err(|_| "Incomplete project response. Check the project on the server.")?;
        if let Some(error) = response.get("error").and_then(Value::as_str) {
            return Err(error.to_owned());
        }
        response
            .get("value")
            .cloned()
            .ok_or_else(|| "The server did not return a project result.".into())
    }
}

#[tauri::command]
pub(super) async fn project_names(
    app: AppHandle,
    c: State<'_, Control>,
    server_account: String,
    action: String,
    project: Option<String>,
    folder: Option<String>,
    name: Option<String>,
) -> Result<Value, String> {
    let _gate = c.server_gate.lock().await;
    let target = Target::active(&c, &server_account).await?;
    let path = app
        .path()
        .app_data_dir()
        .map_err(|e| e.to_string())?
        .join("project-names.json");
    blocking_task(move || {
        target.lease.check()?;
        let mut file = NameFile::read(&path)?;
        let scope = target.scope();
        let entries = file.servers.entry(scope.clone()).or_default();
        match action.as_str() {
            "list" => (),
            "save" => {
                entries.insert(
                    project.ok_or("Missing project ID")?,
                    DisplayName {
                        folder: folder.ok_or("Missing folder")?,
                        name: name.ok_or("Missing friendly name")?.trim().to_string(),
                    },
                );
                if !valid_names(entries) {
                    return Err("Choose a friendly name of at most 100 characters.".into());
                }
                file.save(&path)?;
            }
            "backup" => {
                let selected = if let Some(id) = project {
                    let entry = entries
                        .get(&id)
                        .ok_or("Save the project's name before backing it up")?;
                    json!({(id): entry})
                } else {
                    json!(entries)
                };
                target.remote(&app, json!({"action":"backup", "entries": selected}), false)?;
            }
            "restore" => {
                let value = target.remote(&app, json!({"action":"restore"}), false)?;
                let restored: Names =
                    serde_json::from_value(value).map_err(|_| "Invalid project name backup")?;
                if !valid_names(&restored) {
                    return Err("The server returned invalid names.".into());
                }
                entries.extend(restored);
                if !valid_names(entries) {
                    return Err("Too many names in the restored list.".into());
                }
                target.lease.check()?;
                file.save(&path)?;
            }
            _ => return Err("Unknown project naming action".into()),
        }
        target.lease.check()?;
        Ok(json!(file.servers.get(&scope)))
    })
    .await
}

#[tauri::command]
pub(super) async fn project_remove(
    app: AppHandle,
    c: State<'_, Control>,
    server_account: String,
    project: String,
    review: Option<String>,
    confirmation: Option<String>,
    remove_volumes: bool,
) -> Result<Value, String> {
    if !protocol::id(&project) {
        return Err("Invalid project ID".into());
    }
    let _gate = c.server_gate.lock().await;
    let target = Target::active(&c, &server_account).await?;
    let delete = review.is_some();
    if delete {
        if !review
            .as_ref()
            .is_some_and(|v| v.len() == 64 && v.bytes().all(|b| b.is_ascii_hexdigit()))
            || !confirmation.as_ref().is_some_and(|v| {
                !v.is_empty() && v.len() <= 255 && !v.chars().any(char::is_control)
            })
        {
            return Err("Review the project and type its folder name before deleting.".into());
        }
        let mut inner = c.inner.lock().await;
        let s = session(&mut inner)?;
        if crate::unresolved(&s.saved.pending) {
            return Err("Resolve the pending operation before deleting a project.".into());
        }
    }
    let action = if delete { "delete" } else { "delete-preview" };
    let logo_scope = if server_account == "primary" {
        format!(
            "server:{}",
            target
                .ssh
                .as_ref()
                .map(|s| s.server_ip.as_str())
                .unwrap_or_default()
        )
    } else {
        format!("saved-server:{server_account}")
    };
    let mut result = native_task(&c, move || {
        let mut result = target.remote(
            &app,
            json!({"action":action, "project":project,
            "review":review, "confirmation":confirmation, "remove_volumes":remove_volumes}),
            true,
        )?;
        if result.get("removed").and_then(Value::as_str) == Some(&project) {
            let observed = result["observed_id"]
                .as_str()
                .ok_or("Incomplete project removal receipt")?;
            let clean = || -> Result<(), String> {
                let path = app
                    .path()
                    .app_data_dir()
                    .map_err(|e| e.to_string())?
                    .join("project-names.json");
                let mut file = NameFile::read(&path)?;
                if let Some(names) = file.servers.get_mut(&target.scope()) {
                    let count = names.len();
                    names.retain(|key, _| key != &project && key != observed);
                    if names.len() != count {
                        file.save(&path)?;
                    }
                }
                for key in [&project, &format!("observed:{observed}")] {
                    crate::project_logos::project_logo_save(
                        app.clone(),
                        logo_scope.clone(),
                        key.clone(),
                        None,
                    )?;
                }
                Ok(())
            };
            if clean().is_err() {
                result["warning"] =
                    json!("Dockyard could not clear all local project preferences.");
            }
        }
        Ok(result)
    })
    .await?;
    if result.get("removed").is_some() {
        let mut inner = c.inner.lock().await;
        let s = session(&mut inner)?;
        s.check_account(&server_account)?;
        let ids: Vec<String> = serde_json::from_value(result["removed_jobs"].clone())
            .map_err(|_| "Unexpected deletion receipt")?;
        s.saved.jobs.retain(|id| !ids.contains(id));
        if s.saved
            .pending
            .as_ref()
            .and_then(|p| p.job_id.as_ref())
            .is_some_and(|id| ids.contains(id))
        {
            s.saved.pending = None;
        }
        if s.persist().is_err() {
            result["warning"] =
                json!("The project was deleted. Its local deployment history could not be saved.");
        }
    }
    Ok(result)
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::os::unix::fs::PermissionsExt;

    #[test]
    fn names_round_trip_in_one_private_file_with_separate_server_maps() {
        let dir =
            std::env::temp_dir().join(format!("dockyard-names-test-{}", uuid::Uuid::new_v4()));
        let path = dir.join("project-names.json");
        let mut file = NameFile::read(&path).unwrap();
        for (server, name) in [("server-one", "My shop"), ("server-two", "Other shop")] {
            let entries = file.servers.entry(server.into()).or_default();
            entries.insert(
                "shop-site".into(),
                DisplayName {
                    folder: "shop-site".into(),
                    name: name.into(),
                },
            );
        }
        file.save(&path).unwrap();
        let saved = NameFile::read(&path).unwrap();
        assert_eq!(saved.servers["server-one"]["shop-site"].name, "My shop");
        assert_eq!(saved.servers["server-two"]["shop-site"].name, "Other shop");
        assert_eq!(
            fs::metadata(&path).unwrap().permissions().mode() & 0o777,
            0o600
        );
        assert_eq!(fs::read_dir(&dir).unwrap().count(), 1);
        fs::remove_dir_all(dir).unwrap();
    }

    #[test]
    fn invalid_names_cannot_replace_existing_preferences() {
        let dir =
            std::env::temp_dir().join(format!("dockyard-names-test-{}", uuid::Uuid::new_v4()));
        fs::create_dir(&dir).unwrap();
        let path = dir.join("project-names.json");
        fs::write(&path, b"bad JSON").unwrap();
        assert!(NameFile::read(&path).is_err());
        assert_eq!(fs::read(&path).unwrap(), b"bad JSON");
        assert!(!valid_names(&BTreeMap::from([(
            "shop".into(),
            DisplayName {
                folder: "shop".into(),
                name: "bad\nlabel".into()
            }
        )])));
        fs::remove_dir_all(dir).unwrap();
    }
}
