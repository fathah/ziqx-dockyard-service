use crate::{native, protocol::SshIdentity, setup, terminal};
use serde::{Deserialize, Serialize};
use serde_json::json;
use sha2::{Digest, Sha256};
use ssh2::{OpenFlags, OpenType, Session};
use std::{
    io::{self, Read, Write},
    path::Path,
    sync::Mutex,
    time::{Duration, Instant},
};
use tauri::AppHandle;

const MANIFEST: &str = include_str!("../resources/ubuntu/manifest.json");
const SCRIPT: &[u8] = include_bytes!("../../updater/update.py");
const JOB_CHECK: &str = include_str!("../../updater/update_jobs.py");
// The service unit ships with updates so hardening changes reach existing servers.
const UNIT: &[u8] = include_bytes!("../../../deploy/dockyard.service");
const INSPECT: &str = "set -eu; . /etc/os-release; test \"$ID\" = ubuntu; test \"$(uname -m)\" = x86_64; test \"$(id -u)\" = 0; test -f /usr/local/bin/dockyard; test -f /usr/local/bin/dockyardctl; sha256sum /usr/local/bin/dockyard /usr/local/bin/dockyardctl; systemctl is-active dockyard; /usr/local/bin/dockyard -version-json 2>/dev/null || echo legacy";
const ACCESS_CHECK: &str = include_str!("../../updater/access_check.py");
const REPAIR: &str = include_str!("../../updater/repair.py");
const ACCESS_PREPARE: &str = "set -eu; test \"$(id -u)\" = 0; test \"$(stat -c %u /var/lib)\" = 0; test ! -L /var/lib/dockyard-desktop-updates; if test -e /var/lib/dockyard-desktop-updates; then test -d /var/lib/dockyard-desktop-updates; test \"$(stat -c %u /var/lib/dockyard-desktop-updates)\" = 0; fi; install -d -o root -g root -m 0700 /var/lib/dockyard-desktop-updates";
const BINARY_UPLOAD_MODE: i32 = 0o700;
const DATA_UPLOAD_MODE: i32 = 0o600;
const UPLOAD_STALL: Duration = Duration::from_secs(30);

#[derive(Clone, Deserialize)]
struct PathInfo {
    exists: bool,
    kind: String,
    uid: i64,
    mode: u32,
}
#[derive(Clone, Deserialize)]
struct RawAccess {
    root: bool,
    parent: PathInfo,
    stage: PathInfo,
    bin_dir: PathInfo,
    daemon: PathInfo,
    ctl: PathInfo,
    database: PathInfo,
    service_active: bool,
    #[serde(default)]
    checks: Vec<AccessCheck>,
    #[serde(default)]
    recent_jobs: Vec<AccessJob>,
}
#[derive(Clone, Serialize, Deserialize)]
pub struct AccessCheck {
    pub id: String,
    pub label: String,
    pub status: String,
    pub detail: String,
    pub repair: Option<String>,
}
#[derive(Clone, Serialize, Deserialize)]
pub struct AccessJob {
    pub job_id: String,
    pub project_id: String,
    pub action: String,
    pub status: String,
    pub phase: String,
    pub error_code: String,
    pub finished_at: String,
}
#[derive(Clone, Serialize)]
pub struct AccessReport {
    pub root_ssh: bool,
    pub update_directory: String,
    pub installed_binaries: bool,
    pub database: bool,
    pub service_active: bool,
    pub checks: Vec<AccessCheck>,
    pub recent_jobs: Vec<AccessJob>,
}
fn secure_directory(p: &PathInfo) -> bool {
    p.exists
        && p.kind == "directory"
        && p.uid == 0
        && p.mode & 0o022 == 0
        && p.mode & 0o700 == 0o700
}
fn secure_file(p: &PathInfo, executable: bool) -> bool {
    p.exists
        && p.kind == "regular"
        && p.uid == 0
        && p.mode & 0o022 == 0
        && (!executable || p.mode & 0o100 != 0)
}
fn access_report(raw: RawAccess) -> AccessReport {
    let parent_ready = secure_directory(&raw.parent);
    let update_directory =
        if parent_ready && secure_directory(&raw.stage) && raw.stage.mode & 0o700 == 0o700 {
            "ready"
        } else if parent_ready
            && (!raw.stage.exists || (raw.stage.kind == "directory" && raw.stage.uid == 0))
        {
            "can_prepare"
        } else {
            "manual_review"
        };
    AccessReport {
        root_ssh: raw.root,
        update_directory: update_directory.into(),
        installed_binaries: secure_directory(&raw.bin_dir)
            && secure_file(&raw.daemon, true)
            && secure_file(&raw.ctl, true),
        database: secure_file(&raw.database, false),
        service_active: raw.service_active,
        checks: raw.checks,
        recent_jobs: raw.recent_jobs,
    }
}

#[derive(Clone, Deserialize)]
#[serde(deny_unknown_fields)]
struct Manifest {
    source_commit: String,
    version: String,
    dockyard_sha256: String,
    dockyardctl_sha256: String,
    #[serde(default)]
    dockyard_migrator_sha256: String,
}

#[derive(Clone, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Preview {
    pub source_commit: String,
    pub candidate_version: String,
    #[serde(default)]
    pub candidate_source: String,
    #[serde(default)]
    pub release_check_error: Option<String>,
    pub installed_version: Option<String>,
    pub installed_commit: Option<String>,
    pub version_status: String,
    pub candidate_dockyard: String,
    pub candidate_dockyardctl: String,
    pub installed_dockyard: String,
    pub installed_dockyardctl: String,
    pub update_available: bool,
    pub jobs: UpdateJobs,
}

#[derive(Clone, Serialize, Deserialize, PartialEq, Eq)]
#[serde(deny_unknown_fields)]
pub struct UpdateJob {
    pub job_id: String,
    pub project_id: String,
    pub status: String,
    pub action: String,
    pub phase: String,
    pub error_code: String,
}
#[derive(Clone, Serialize, Deserialize, PartialEq, Eq)]
#[serde(deny_unknown_fields)]
pub struct UpdateJobs {
    pub sha256: String,
    pub active_count: usize,
    pub recovery_count: usize,
    pub active_jobs: Vec<UpdateJob>,
    pub recovery_jobs: Vec<UpdateJob>,
}
impl UpdateJobs {
    fn valid(&self) -> bool {
        let token = |s: &str| {
            s.len() <= 128
                && s.bytes()
                    .all(|b| b.is_ascii_alphanumeric() || b == b'-' || b == b'_')
        };
        valid_hash(&self.sha256)
            && self.active_count <= 1000
            && self.recovery_count <= 1000
            && self.active_count + self.recovery_count <= 1000
            && self.active_jobs.len() == self.active_count.min(10)
            && self.recovery_jobs.len() == self.recovery_count.min(10)
            && self
                .active_jobs
                .iter()
                .all(|j| j.status == "queued" || j.status == "running")
            && self
                .recovery_jobs
                .iter()
                .all(|j| j.status == "recovery_required")
            && self.active_jobs.iter().chain(&self.recovery_jobs).all(|j| {
                [&j.job_id, &j.project_id, &j.action, &j.phase, &j.error_code]
                    .iter()
                    .all(|s| token(s))
            })
    }
}

fn hash(bytes: &[u8]) -> String {
    hex::encode(Sha256::digest(bytes))
}
fn valid_hex(s: &str, len: usize) -> bool {
    s.len() == len
        && s.bytes()
            .all(|c| c.is_ascii_hexdigit() && !c.is_ascii_uppercase())
}
fn valid_hash(s: &str) -> bool {
    valid_hex(s, 64)
}
fn version_parts(s: &str) -> Option<(u32, u32, u32)> {
    let parts: Vec<_> = s.split('.').collect();
    if parts.len() != 3 {
        return None;
    }
    Some((
        parts[0].parse().ok()?,
        parts[1].parse().ok()?,
        parts[2].parse().ok()?,
    ))
}
#[derive(Deserialize)]
struct InstalledBuild {
    version: String,
    commit: String,
    target: String,
}
fn installed_build(line: &str) -> Result<Option<InstalledBuild>, String> {
    if line == "legacy" {
        return Ok(None);
    }
    let build: InstalledBuild =
        serde_json::from_str(line).map_err(|_| "VPS returned invalid version information")?;
    if version_parts(&build.version).is_none()
        || !(valid_hex(&build.commit, 40) || build.commit == "local")
        || build.target != "linux/amd64"
    {
        return Err("VPS returned invalid version information".into());
    }
    Ok(Some(build))
}
fn update_status(different: bool, candidate: &str, installed: Option<&str>) -> &'static str {
    if !different {
        return "current";
    }
    if candidate == "unversioned" {
        return if installed.is_none() {
            "legacy_bundle"
        } else {
            "bundle_unversioned"
        };
    }
    if let Some(version) = installed {
        if version_parts(version) > version_parts(candidate) {
            "server_newer"
        } else if version == candidate {
            "same_version_different_build"
        } else {
            "update_available"
        }
    } else {
        "legacy"
    }
}
fn manifest() -> Result<Manifest, String> {
    let m: Manifest =
        serde_json::from_str(MANIFEST).map_err(|_| "Bundled update manifest is invalid")?;
    if !(valid_hex(&m.source_commit, 40) || m.source_commit == "local")
        || (m.version != "unversioned" && version_parts(&m.version).is_none())
        || !valid_hash(&m.dockyard_sha256)
        || !valid_hash(&m.dockyardctl_sha256)
    {
        return Err("Bundled update manifest has invalid version or checksums".into());
    }
    Ok(m)
}
// Cache verified release metadata between explicit refreshes. Status checks do not transfer binaries.
const RELEASES: &str = "https://api.github.com/repos/fathah/ziqx-dockyard-service/releases/latest";
const DOWNLOADS: &str = "https://github.com/fathah/ziqx-dockyard-service/releases/download";
static RELEASE_CACHE: Mutex<Option<Manifest>> = Mutex::new(None);

// Keep both migration peers on the same helper even after a server update check.
static MIGRATOR_CACHE: Mutex<Option<Manifest>> = Mutex::new(None);

struct Candidate {
    manifest: Manifest,
    source: &'static str,
    release_check_error: Option<String>,
}

pub(crate) fn migrator_release() -> Result<(String, String), String> {
    let release = cached_release(&MIGRATOR_CACHE, false, latest_release)?;
    if !valid_hash(&release.dockyard_migrator_sha256) {
        return Err("The published Dockyard release has no verified migration helper.".into());
    }
    Ok((release.source_commit, release.dockyard_migrator_sha256))
}

#[cfg(test)]
pub(crate) fn use_fixture_release(digest: &str) {
    let mut fixture = manifest().unwrap();
    fixture.source_commit = "a".repeat(40);
    fixture.dockyard_migrator_sha256 = digest.into();
    *MIGRATOR_CACHE.lock().unwrap() = Some(fixture);
}

fn cached_release(
    cache: &Mutex<Option<Manifest>>,
    refresh: bool,
    fetch: impl FnOnce() -> Result<Manifest, String>,
) -> Result<Manifest, String> {
    // Keep initialization serialized across simultaneous profile checks. Failed
    // checks are not cached, allowing a deliberate retry when GitHub is back.
    let mut cached = cache.lock().map_err(|_| "Release cache unavailable")?;
    if let Some(build) = cached.as_ref().filter(|_| !refresh) {
        return Ok(build.clone());
    }
    let build = fetch()?;
    *cached = Some(build.clone());
    Ok(build)
}

fn http(timeout_secs: u64) -> Result<reqwest::blocking::Client, String> {
    reqwest::blocking::Client::builder()
        .user_agent("dockyard-desktop")
        .connect_timeout(std::time::Duration::from_secs(10))
        .timeout(std::time::Duration::from_secs(timeout_secs))
        .build()
        .map_err(|_| "Cannot start the download client".into())
}

/// Reuse the most recently verified GitHub release for reviews and installs.
fn latest_release() -> Result<Manifest, String> {
    cached_release(&RELEASE_CACHE, false, download_latest_release)
}

fn download_latest_release() -> Result<Manifest, String> {
    #[derive(Deserialize)]
    struct Asset {
        name: String,
    }
    #[derive(Deserialize)]
    struct Release {
        tag_name: String,
        assets: Vec<Asset>,
    }
    let client = http(15)?;
    let release: Release = client
        .get(RELEASES)
        .header("Accept", "application/vnd.github+json")
        .send()
        .and_then(|r| r.error_for_status())
        .and_then(|r| r.json())
        .map_err(|_| "Cannot read the latest release from GitHub")?;
    let commit = release.tag_name.strip_prefix("release-").filter(|s| valid_hex(s, 40))
        .ok_or("GitHub returned an invalid Dockyard release tag")?;
    let has_asset = |name: &str| release.assets.iter().any(|a| a.name == name);
    let fetch = |name: &str| -> Result<Vec<u8>, String> {
        if !has_asset(name) { return Err(format!("The release has no {name}")); }
        let url = format!("{DOWNLOADS}/release-{commit}/{name}");
        client
            .get(url)
            .send()
            .and_then(|r| r.error_for_status())
            .and_then(|r| r.bytes())
            .map(|b| b.to_vec())
            .map_err(|_| format!("Download of {name} failed"))
    };
    let sums = String::from_utf8(fetch("SHA256SUMS")?).map_err(|_| "Invalid SHA256SUMS")?;
    let info = String::from_utf8(fetch("BUILD-INFO.txt")?).map_err(|_| "Invalid BUILD-INFO.txt")?;
    let field = |key: &str| {
        info.lines()
            .find_map(|l| l.strip_prefix(key).map(|v| v.trim().to_string()))
            .unwrap_or_default()
    };
    let expected = |name: &str| {
        sums.lines().find_map(|l| {
            let (sum, file) = l.split_once(char::is_whitespace)?;
            (file.trim().trim_start_matches('*') == name).then(|| sum.to_string())
        })
    };
    if expected("BUILD-INFO.txt").as_deref() != Some(hash(info.as_bytes()).as_str()) {
        return Err("The GitHub release build information failed its checksum.".into());
    }
    let m = Manifest {
        source_commit: field("Source commit:"),
        version: field("Version:"),
        dockyard_sha256: expected("dockyard-linux-amd64").ok_or("SHA256SUMS has no dockyard")?,
        dockyardctl_sha256: expected("dockyardctl-linux-amd64")
            .ok_or("SHA256SUMS has no dockyardctl")?,
        dockyard_migrator_sha256: expected("dockyard-migrator-linux-amd64").filter(|_| has_asset("dockyard-migrator-linux-amd64")).unwrap_or_default(),
    };
    if m.source_commit != commit || !has_asset("dockyard-linux-amd64") || !has_asset("dockyardctl-linux-amd64")
        || version_parts(&m.version).is_none()
        || !valid_hash(&m.dockyard_sha256)
        || !valid_hash(&m.dockyardctl_sha256)
    {
        return Err("The latest release has invalid build information".into());
    }
    Ok(m)
}

fn select_candidate(
    remote: Result<Manifest, String>,
    bundled: Result<Manifest, String>,
) -> Result<Candidate, String> {
    match (remote, bundled) {
        (Ok(remote), Ok(local)) => {
            let newer = version_parts(&remote.version) > version_parts(&local.version)
                || (remote.version == local.version && (local.source_commit == "local" || remote.source_commit == local.source_commit));
            Ok(Candidate {
                manifest: if newer { remote } else { local },
                source: if newer { "github" } else { "bundled" },
                release_check_error: None,
            })
        }
        (Ok(remote), Err(_)) => Ok(Candidate {
            manifest: remote,
            source: "github",
            release_check_error: None,
        }),
        (Err(error), Ok(local)) => Ok(Candidate {
            manifest: local,
            source: "bundled",
            release_check_error: Some(error),
        }),
        (Err(remote), Err(local)) => Err(format!("{remote}. {local}")),
    }
}
pub(crate) fn ssh(
    app: &AppHandle,
    identity: &SshIdentity,
    reason: Option<&str>,
) -> Result<Session, String> {
    if let Some(reason) = reason {
        native::authenticate_reason(reason)?;
    }
    let (session, _) = setup::connect(
        &identity.server_ip,
        identity.port,
        Some(&identity.host_sha256),
    )?;
    let account = terminal::account(&identity.server_ip, identity.port, &identity.host_sha256);
    native::root_login(app, &session, format!("{}:{}", identity.server_ip, identity.port), &account, false, || Ok(()))?;
    Ok(session)
}
pub fn stopped_stack_services(session: &Session, folder: &str) -> Result<Vec<String>, String> {
    let report = python_script(session, include_str!("../../updater/create_stopped.py"),
                               &[folder, "services"], 90000, 32768)?;
    let mut names: Vec<String> = serde_json::from_str(&report)
        .map_err(|_| "Compose could not list services. Check the project file and its required environment values.")?;
    if names.is_empty() || !names.iter().all(|name| crate::protocol::service_name(name)) {
        return Err("Compose did not return a supported service list.".into());
    }
    names.sort();
    Ok(names)
}

pub fn create_stopped_stack(session: &Session, folder: &str, services: &[String]) -> Result<(), String> {
    let expected = hash(services.join("\n").as_bytes());
    let report = python_script(session, include_str!("../../updater/create_stopped.py"),
                               &[folder, &expected], 780000, 256)
        .map_err(|_| "The server connection ended before container creation could be verified.")?;
    for kind in ["network", "volume"] {
        if let Some(name) = report.trim().strip_prefix(&format!("external-{kind}:")) {
            if !name.is_empty() && name.len() <= 128 && name.bytes().all(|b| b.is_ascii_alphanumeric() || b"._-".contains(&b)) {
                return Err(format!("Docker could not find or inspect the external {kind} {name} on this server. Check its destination name in Edit Compose or provision the external {kind}."));
            }
        }
    }
    let error = match report.trim() {
        "created" => return Ok(()),
        "busy" => "Another migration operation is running on this server.",
        "files" => "Check the project folder, Compose file and .env ownership and permissions.",
        "config" => "Compose could not resolve the project configuration. Check its required environment values.",
        "conflict" => "Docker found existing containers with a different state or project identity. Check the project again.",
        "changed" => "The project changed during review. Refresh its inventory and try again.",
        "mount" => "A bind mount source is missing on the destination. Copy its files first.",
        "unsupported" => "This stack has services or storage that need individual preparation.",
        "pull" => "Docker could not pull the service images. Check the VPS registry access.",
        "preview-exit" => "Docker Compose returned an error during the dry run. Review the destination Compose configuration.",
        "preview" => "Compose could not preview a change limited to creating this stack’s resources.",
        "create" => "Docker could not create the containers. Check destination names and storage, then retry.",
        _ => "Docker could not verify the stopped containers. Check the destination again.",
    };
    Err(error.into())
}
pub fn clean_dangling_images(session: &Session) -> Result<String, String> {
    // Docker's default image prune removes only unreferenced dangling images.
    let report = command(session, r#"set -eu; result=$(docker image prune --force); printf '%s\n' "$result" | tail -n 1"#, 120000)
        .map_err(|_| "Cleanup could not be confirmed. Check Docker disk usage on the VPS.".to_string())?;
    Ok(report.trim().to_string())
}
fn command(session: &Session, cmd: &str, timeout: u32) -> Result<String, String> {
    command_limited(session, cmd, timeout, 8192)
}
fn command_limited(
    session: &Session,
    cmd: &str,
    timeout: u32,
    limit: usize,
) -> Result<String, String> {
    command_limited_input(session, cmd, None, timeout, limit)
}
fn command_limited_input(
    session: &Session,
    cmd: &str,
    input: Option<&[u8]>,
    timeout: u32,
    limit: usize,
) -> Result<String, String> {
    session.set_timeout(timeout);
    let mut channel = session
        .channel_session()
        .map_err(|_| "Cannot open update command channel")?;
    channel
        .exec(cmd)
        .map_err(|error| format!("Cannot start server command over SSH: {error}"))?;
    if let Some(input) = input {
        channel.write_all(input).map_err(|_| {
            "Sending the server command was interrupted. Run server checks before retrying."
        })?;
        channel.send_eof().map_err(|_| {
            "Finishing the server command was interrupted. Run server checks before retrying."
        })?;
    }
    let mut output = String::new();
    Read::by_ref(&mut channel)
        .take((limit + 1) as u64)
        .read_to_string(&mut output)
        .map_err(|_| {
            "Server update response was interrupted; inspect the service before retrying"
        })?;
    if output.len() > limit {
        return Err("Server update response exceeded its limit".into());
    }
    channel
        .wait_close()
        .map_err(|_| "Server update outcome is uncertain; inspect the service before retrying")?;
    if channel
        .exit_status()
        .map_err(|_| "Server update status unavailable")?
        != 0
    {
        return Err("Server update check failed. Confirm Ubuntu x86-64, root SSH, installed binaries, and an active Dockyard service".into());
    }
    Ok(output)
}
fn python_command(args: &[&str]) -> Result<String, String> {
    // Only fixed operation names and previously validated tokens reach the shell.
    if args.iter().any(|arg| {
        !arg.bytes()
            .all(|c| c.is_ascii_alphanumeric() || c == b'_' || c == b'-')
    }) {
        return Err("Invalid server script arguments".into());
    }
    Ok(format!(
        "python3 - {}",
        args.iter()
            .map(|arg| format!("'{arg}'"))
            .collect::<Vec<_>>()
            .join(" ")
    ))
}
pub(crate) fn python_script(
    session: &Session,
    source: &str,
    args: &[&str],
    timeout: u32,
    limit: usize,
) -> Result<String, String> {
    // SSH exec requests have a much smaller practical size limit than channel
    // data. Stream source via stdin, then EOF; never put it in the exec request.
    command_limited_input(
        session,
        &python_command(args)?,
        Some(source.as_bytes()),
        timeout,
        limit,
    )
}
fn inspect_access(session: &Session, key_id: &str) -> Result<AccessReport, String> {
    if key_id.is_empty()
        || key_id.len() > 48
        || !key_id
            .bytes()
            .all(|c| c.is_ascii_lowercase() || c.is_ascii_digit() || c == b'-')
    {
        return Err("Invalid enrolled credential".into());
    }
    let output = python_script(session, ACCESS_CHECK, &[key_id], 90000, 32768).map_err(|_| {
        "Could not check updater access. Confirm Python 3 and root SSH are available on the VPS"
            .to_owned()
    })?;
    let raw: RawAccess =
        serde_json::from_str(output.trim()).map_err(|_| "VPS returned an invalid access check")?;
    Ok(access_report(raw))
}
pub fn check_access(
    app: &AppHandle,
    identity: &SshIdentity,
    key_id: &str,
) -> Result<AccessReport, String> {
    let session = ssh(app, identity, None)?;
    inspect_access(&session, key_id)
}

#[derive(Clone, Serialize, Deserialize)]
pub struct RepairPreview {
    pub action: String,
    pub review_sha256: String,
    pub changes: Vec<String>,
    pub saved_domains: Vec<String>,
    pub live_domains: Vec<String>,
    #[serde(default)]
    pub preserved_domains: Vec<String>,
    pub changed_sections: Vec<String>,
    pub reloads_caddy: bool,
    pub saved_available: bool,
    pub live_available: bool,
}
fn repair_command(
    session: &Session,
    action: &str,
    expected: &str,
) -> Result<serde_json::Value, String> {
    if !matches!(
        action,
        "caddy_admin"
            | "caddy_import"
            | "caddy_sites"
            | "caddy_coherence"
            | "caddy_write"
            | "caddy_capability"
            | "caddy_service"
            | "docker"
            | "docker_compose"
    ) || (!expected.is_empty() && !valid_hash(expected))
    {
        return Err("Invalid server repair".into());
    }
    let output = python_script(session, REPAIR, &[action, expected], 240000, 32768)?;
    let result: serde_json::Value = serde_json::from_str(output.trim())
        .map_err(|_| "Server returned an invalid repair result")?;
    if let Some(error) = result["error"].as_str() {
        return Err(error.to_owned());
    }
    Ok(result)
}
fn repair_worker(
    session: &Session,
    mode: &str,
    action: &str,
    expected: &str,
) -> Result<serde_json::Value, String> {
    if !matches!(mode, "launch" | "status") || !valid_hash(expected) {
        return Err("Invalid repair worker".into());
    }
    if mode == "launch"
        && !matches!(
            action,
            "caddy_admin"
                | "caddy_import"
                | "caddy_sites"
                | "caddy_coherence"
                | "caddy_write"
                | "caddy_capability"
                | "caddy_service"
                | "docker"
                | "docker_compose"
        )
    {
        return Err("Invalid server repair".into());
    }
    let source = format!(
        "SOURCE = {}\n{}",
        serde_json::to_string(REPAIR).map_err(|_| "Invalid repair script")?,
        REPAIR
    );
    let args = if mode == "launch" {
        vec!["launch", action, expected]
    } else {
        vec!["status", expected]
    };
    let output = python_script(session, &source, &args, 90000, 32768)?;
    let result: serde_json::Value = serde_json::from_str(output.trim())
        .map_err(|_| "Server returned an invalid repair result")?;
    if let Some(error) = result["error"].as_str() {
        return Err(error.into());
    }
    Ok(result)
}
pub fn preview_repair(
    app: &AppHandle,
    identity: &SshIdentity,
    action: &str,
) -> Result<RepairPreview, String> {
    let session = ssh(app, identity, None)?;
    serde_json::from_value(repair_command(&session, action, "")?)
        .map_err(|_| "Server returned an invalid repair review".into())
}
pub fn repair_access(
    app: &AppHandle,
    identity: &SshIdentity,
    key_id: &str,
    action: &str,
    expected: &str,
    check: impl Fn() -> Result<(), String>,
) -> Result<AccessReport, String> {
    let session = ssh(app, identity, None)?;
    let review: RepairPreview = serde_json::from_value(repair_command(&session, action, "")?)
        .map_err(|_| "Server returned an invalid repair review")?;
    if review.review_sha256 != expected {
        return Err("Server settings changed. Review the repair again.".into());
    }
    check()?;
    native::authenticate_reason(&format!(
        "Repair {} on {}. {}",
        action.replace('_', " "),
        identity.server_ip,
        review.changes.join(" ")
    ))?;
    check()?;
    repair_worker(&session, "launch", action, expected)?;
    let mut complete = false;
    for _ in 0..120 {
        check()?;
        std::thread::sleep(std::time::Duration::from_secs(2));
        let result = repair_worker(&session, "status", action, expected)?;
        if result["repaired"] == true {
            complete = true;
            break;
        }
    }
    if !complete {
        return Err("The repair is still running on the server. Run checks again shortly.".into());
    }
    check()?;
    inspect_access(&session, key_id)
}
pub fn prepare_access(
    app: &AppHandle,
    identity: &SshIdentity,
    key_id: &str,
) -> Result<AccessReport, String> {
    let session = ssh(
        app,
        identity,
        Some("Prepare Dockyard's private updater directory on your VPS"),
    )?;
    if inspect_access(&session, key_id)?.update_directory != "can_prepare" {
        return Err("Updater directory cannot be prepared automatically. Review its owner and path on the VPS".into());
    }
    command(&session, ACCESS_PREPARE, 15000).map_err(|_| {
        "Could not prepare the private updater directory. Review /var/lib/dockyard-desktop-updates on the VPS".to_owned()
    })?;
    let report = inspect_access(&session, key_id)?;
    if report.update_directory != "ready" {
        return Err("Updater directory still needs VPS review after preparation".into());
    }
    Ok(report)
}
fn inspect(session: &Session, candidate: &Candidate) -> Result<Preview, String> {
    let m = &candidate.manifest;
    let output = command(session, INSPECT, 15000)?;
    let lines: Vec<&str> = output.lines().collect();
    if lines.len() != 4 || lines[2].trim() != "active" {
        return Err("Dockyard service is not active on this VPS".into());
    }
    let installed: Vec<&str> = lines[..2]
        .iter()
        .map(|line| line.split_whitespace().next().unwrap_or(""))
        .collect();
    if installed.iter().any(|s| !valid_hash(s)) {
        return Err("VPS returned invalid binary checksums".into());
    }
    let build = installed_build(lines[3].trim())?;
    let different = installed[0] != m.dockyard_sha256 || installed[1] != m.dockyardctl_sha256;
    let status = update_status(
        different,
        &m.version,
        build.as_ref().map(|b| b.version.as_str()),
    );
    let raw_jobs = python_script(session, JOB_CHECK, &[], 30000, 32768)
        .map_err(|e| format!("The read-only job check over SSH did not complete. {e}"))?;
    let report: serde_json::Value = serde_json::from_str(raw_jobs.trim())
        .map_err(|_| "The job check returned an unreadable response.")?;
    if let Some(code) = report.get("error").and_then(|v| v.as_str()) {
        return Err(match code {
            "missing" => "The Dockyard job database is missing at /var/lib/dockyard/state.db.",
            "access" => "The updater could not open the Dockyard job database for reading.",
            "mode" => "Check state.db ownership and permissions. The updater requires a root-owned regular file without group or other write access.",
            "busy" => "The Dockyard job database was locked during inspection. Check again after the current operation.",
            "query" => "SQLite could not read the Dockyard jobs table. Check the state.db path and schema.",
            "database" => "SQLite reported a database error while reading Dockyard jobs.",
            _ => "The updater could not validate the unfinished job records. Review Deployments before updating.",
        }.into());
    }
    let jobs: UpdateJobs = serde_json::from_value(report)
        .map_err(|_| "VPS returned an invalid update job check")?;
    if !jobs.valid() {
        return Err("VPS returned an invalid update job check".into());
    }
    Ok(Preview {
        source_commit: m.source_commit.clone(),
        candidate_version: m.version.clone(),
        candidate_source: candidate.source.into(),
        release_check_error: candidate.release_check_error.clone(),
        installed_version: build.as_ref().map(|b| b.version.clone()),
        installed_commit: build.as_ref().map(|b| b.commit.clone()),
        version_status: status.into(),
        candidate_dockyard: m.dockyard_sha256.clone(),
        candidate_dockyardctl: m.dockyardctl_sha256.clone(),
        installed_dockyard: installed[0].into(),
        installed_dockyardctl: installed[1].into(),
        update_available: status == "update_available"
            || status == "legacy"
            || status == "legacy_bundle",
        jobs,
    })
}
pub fn check(
    app: &AppHandle,
    identity: &SshIdentity,
    refresh_release: bool,
) -> Result<Preview, String> {
    let remote = cached_release(&RELEASE_CACHE, refresh_release, download_latest_release);
    let selected = select_candidate(remote.clone(), manifest())?;
    let candidate = if selected.source == "bundled" {
        let m = &selected.manifest;
        let checked = [("dockyard", &m.dockyard_sha256), ("dockyardctl", &m.dockyardctl_sha256)]
            .into_iter().try_for_each(|(name, digest)| {
                if hash(&setup::binary(app, name)?) != *digest {
                    return Err(format!("Bundled {name} failed its checksum. Reinstall a verified Mac build."));
                }
                Ok(())
            });
        match checked {
            Ok(()) => selected,
            Err(error) => select_candidate(remote, Err(error))?,
        }
    } else {
        selected
    };
    let session = ssh(app, identity, None)?;
    inspect(&session, &candidate)
}
fn upload(
    session: &Session,
    sftp: &ssh2::Sftp,
    path: &str,
    bytes: &[u8],
    executable: bool,
    mut sent: impl FnMut(usize),
) -> Result<(), String> {
    session.set_timeout(UPLOAD_STALL.as_millis() as u32);
    let path = Path::new(path);
    let name = path.file_name().and_then(|name| name.to_str()).unwrap_or("update file");
    let failure = |action: &str, offset: usize, error: io::Error| {
        let (reason, _) = setup::upload_io_problem(&error, session);
        format!("Could not {action} {name} on the VPS ({offset} of {} bytes acknowledged). {reason}", bytes.len())
    };
    let mut file = sftp
        .open_mode(
            path,
            OpenFlags::WRITE | OpenFlags::CREATE | OpenFlags::EXCLUSIVE,
            if executable {
                BINARY_UPLOAD_MODE
            } else {
                DATA_UPLOAD_MODE
            },
            OpenType::File,
        )
        .map_err(|error| failure("create", 0, error.into()))?;
    let mut acknowledged = 0;
    setup::write_upload_chunks(&mut file, bytes, 0, UPLOAD_STALL, |offset| {
        acknowledged = offset;
        sent(offset);
    })
    .map_err(|error| failure("send", acknowledged, error))?;
    file.fsync().map_err(|error| failure("sync", acknowledged, error.into()))?;
    file.close().map_err(|error| failure("close", acknowledged, error.into()))
}
// A checksum mismatch stops installation. Only a download failure falls back
// to sending the same reviewed GitHub asset from the Mac.
fn fetch_on_vps(session: &Session, attempt: &str, commit: &str, name: &str, digest: &str) -> Result<bool, String> {
    let script = concat!(include_str!("../../updater/release_asset.py"), "\nprint(stage_update(*sys.argv[1:]))");
    let result = python_script(session, script, &[attempt, commit, name, digest], 120000, 64)?;
    match result.trim() {
        "ready" => Ok(true),
        "unavailable" => Ok(false),
        "mismatch" => Err("The VPS download did not match the reviewed GitHub checksum.".into()),
        _ => Err("The VPS returned an invalid download result.".into()),
    }
}

pub fn apply(
    app: &AppHandle,
    identity: &SshIdentity,
    expected: &Preview,
    progress: impl Fn(String),
) -> Result<String, String> {
    progress("Checking the update package…".into());
    // A bundled review may have been selected while GitHub was unreachable.
    // Applying it should not wait for a second GitHub timeout.
    let candidate = if expected.candidate_source == "bundled" {
        Candidate { manifest: manifest()?, source: "bundled", release_check_error: None }
    } else {
        Candidate { manifest: latest_release()?, source: "github", release_check_error: None }
    };
    let m = &candidate.manifest;
    if expected.source_commit != m.source_commit
        || expected.candidate_version != m.version
        || expected.candidate_dockyard != m.dockyard_sha256
        || expected.candidate_dockyardctl != m.dockyardctl_sha256
        || !expected.update_available
        || !expected.jobs.valid()
    {
        return Err("The Mac app build changed. Check the server version again".into());
    }
    if expected.jobs.active_count > 0 {
        return Err("A Dockyard job is queued or running. Wait for it to finish, then check the server again".into());
    }
    progress("Connecting to the VPS and checking unfinished jobs…".into());
    let session = ssh(app, identity, None)?;
    let current = inspect(&session, &candidate)?;
    if current.installed_dockyard != expected.installed_dockyard
        || current.installed_dockyardctl != expected.installed_dockyardctl
        || current.installed_version != expected.installed_version
        || current.installed_commit != expected.installed_commit
        || !current.update_available
    {
        return Err(
            "The VPS binaries changed since your update check. Check again before updating".into(),
        );
    }
    if current.jobs != expected.jobs {
        return Err("Dockyard jobs changed since your update review. Check the server again before updating".into());
    }
    progress("Waiting for approval on this Mac…".into());
    native::authenticate_reason(if current.jobs.recovery_count > 0 {
        "Update Dockyard while preserving recovery jobs for the affected projects. This does not repair the failed deployment."
    } else {
        "Update and restart the Dockyard control service on your VPS"
    })?;
    let attempt = uuid::Uuid::new_v4().simple().to_string();
    let stage = format!("/var/lib/dockyard-desktop-updates/{attempt}");
    command(&session, &format!("set -eu; test ! -L /var/lib/dockyard-desktop-updates; install -d -o root -g root -m 0700 /var/lib/dockyard-desktop-updates; install -d -o root -g root -m 0700 {stage}"), 15000)?;
    session.set_timeout(UPLOAD_STALL.as_millis() as u32);
    let sftp = session.sftp().map_err(|error| format!("Could not open the update transfer on the VPS ({}).", error.code()))?;
    let mut try_vps_download = candidate.source == "github";
    for (name, digest) in [("dockyard", &m.dockyard_sha256), ("dockyardctl", &m.dockyardctl_sha256)] {
        let path = format!("{stage}/{name}");
        let bytes = if candidate.source == "github" {
            let url = format!("{DOWNLOADS}/release-{}/{name}-linux-amd64", m.source_commit);
            if try_vps_download {
                progress(format!("Downloading {name} from GitHub on the VPS…"));
                if fetch_on_vps(&session, &attempt, &m.source_commit, name, digest)? { continue; }
                try_vps_download = false;
            }
            progress(format!("VPS download unavailable. Downloading {name} on this Mac…"));
            http(180)?.get(url).send().and_then(|r| r.error_for_status())
                .and_then(|r| r.bytes()).map_err(|_| format!("Neither the VPS nor the Mac could download {name} from GitHub."))?.to_vec()
        } else {
            setup::binary(app, name)?
        };
        if hash(&bytes) != *digest {
            return Err(format!("{name} did not match the reviewed checksum."));
        }
        let total_kib = bytes.len().div_ceil(1024);
        progress(format!("Starting transfer of {name} from this Mac to the VPS ({total_kib} KiB)…"));
        let mut last_report: Option<Instant> = None;
        upload(&session, &sftp, &path, &bytes, true, |sent| {
            if sent == bytes.len() || last_report.is_none_or(|last| last.elapsed() >= Duration::from_millis(350)) {
                progress(format!("Sending {name} from this Mac to the VPS · {} of {total_kib} KiB ({}%)", sent.div_ceil(1024), sent * 100 / bytes.len()));
                last_report = Some(Instant::now());
            }
        })?;
    }
    progress("Preparing the installer on the VPS…".into());
    command(&session, &format!("set -eu; for name in dockyard dockyardctl; do path={stage}/$name; test -f \"$path\"; test ! -L \"$path\"; test \"$(stat -c %u \"$path\")\" = 0; chmod 0700 \"$path\"; test -x \"$path\"; done"), 15000)
        .map_err(|_| "Could not make the private updater binaries executable on the VPS".to_owned())?;
    upload(&session, &sftp, &format!("{stage}/update.py"), SCRIPT, false, |_| {})?;
    upload(
        &session,
        &sftp,
        &format!("{stage}/update_jobs.py"),
        JOB_CHECK.as_bytes(),
        false, |_| {},
    )?;
    upload(&session, &sftp, &format!("{stage}/dockyard.service"), UNIT, false, |_| {})?;
    let request = serde_json::to_vec(&json!({"candidate":{"dockyard":m.dockyard_sha256,"dockyardctl":m.dockyardctl_sha256},"expected":{"dockyard":expected.installed_dockyard,"dockyardctl":expected.installed_dockyardctl},"jobs_sha256":expected.jobs.sha256})).map_err(|_| "Cannot prepare update request")?;
    upload(&session, &sftp, &format!("{stage}/request.json"), &request, false, |_| {})?;
    drop(sftp);
    progress("Installing on the VPS. Dockyard will back up its state, restart, and check its health.".into());
    // Once started, this command must finish even if the UI session expires.
    let response =
        command(&session, &format!("python3 {stage}/update.py"), 180000).map_err(|e| {
            format!(
                "{e}. If the update was interrupted, inspect {stage} on the VPS before retrying"
            )
        })?;
    let value: serde_json::Value = serde_json::from_str(response.trim())
        .map_err(|_| format!("Update result was unclear. Inspect {stage} on the VPS"))?;
    match value.get("status").and_then(|s| s.as_str()) {
        Some("updated") => {
            progress("Verifying the installed binaries…".into());
            let now = inspect(&session, &candidate)?;
            if now.installed_dockyard != m.dockyard_sha256
                || now.installed_dockyardctl != m.dockyardctl_sha256
                || (m.version != "unversioned"
                    && now.installed_version.as_deref() != Some(&m.version))
                || (m.version == "unversioned" && now.installed_version.is_some())
            {
                return Err(format!("The service restarted, but its binaries do not match the expected checksums. Inspect {stage}"));
            }
            Ok(m.version.clone())
        }
        Some("current") => Ok(m.version.clone()),
        Some("error") => Err(value
            .get("message")
            .and_then(|s| s.as_str())
            .unwrap_or("Server update failed")
            .to_string()),
        _ => Err(format!(
            "Update result was unclear. Inspect {stage} on the VPS"
        )),
    }
}

#[cfg(test)]
mod tests {
    #[test]
    fn python_scripts_use_short_validated_exec_arguments() {
        let expected = "a".repeat(64);
        assert_eq!(
            python_command(&["caddy_coherence", ""]).unwrap(),
            "python3 - 'caddy_coherence' ''"
        );
        assert!(
            python_command(&["launch", "caddy_coherence", &expected])
                .unwrap()
                .len()
                < 128
        );
        for invalid in ["name;whoami", "$(id)", "a'b", "a\nb", "../file"] {
            assert!(python_command(&[invalid]).is_err());
        }
    }

    #[test]
    #[ignore = "starts a disposable local OpenSSH container; no VPS or Keychain"]
    fn large_repair_scripts_stream_over_real_ssh() {
        use std::{process::Command, time::Duration};
        struct Container(String);
        impl Drop for Container {
            fn drop(&mut self) {
                let _ = Command::new("docker").args(["rm", "-f", &self.0]).output();
            }
        }
        let name = format!("dockyard-repair-ssh-{}", uuid::Uuid::new_v4().simple());
        let _guard = Container(name.clone());
        let started = Command::new("docker")
            .args([
                "run",
                "--platform",
                "linux/amd64",
                "-d",
                "--name",
                &name,
                "-p",
                "127.0.0.1::22",
                "dockyard-ssh-fixture:local",
            ])
            .output()
            .unwrap();
        assert!(
            started.status.success(),
            "build the local SSH fixture first"
        );
        let output = Command::new("docker")
            .args(["port", &name, "22/tcp"])
            .output()
            .unwrap();
        let port: u16 = String::from_utf8(output.stdout)
            .unwrap()
            .trim()
            .rsplit(':')
            .next()
            .unwrap()
            .parse()
            .unwrap();
        let mut connected = None;
        for _ in 0..50 {
            if let Ok(value) = setup::connect("127.0.0.1", port, None) {
                connected = Some(value);
                break;
            }
            std::thread::sleep(Duration::from_millis(100));
        }
        let (session, _) = connected.expect("fixture must accept SSH");
        session
            .userauth_password("root", "dockyard-fixture-only")
            .unwrap();
        // Reproduce the former oversized exec request on a separate session,
        // since OpenSSH can close that connection when it rejects the packet.
        let (old, _) = setup::connect("127.0.0.1", port, None).unwrap();
        old.userauth_password("root", "dockyard-fixture-only")
            .unwrap();
        old.set_timeout(5000);
        let mut old_channel = old.channel_session().unwrap();
        let former = format!(
            "python3 -c '{}' 'caddy_coherence' ''",
            REPAIR.replace('\'', "'\"'\"'")
        );
        assert!(former.len() > 32768);
        let former_result = old_channel.exec(&former);
        println!("Former oversized exec result: {:?}", former_result);
        drop(old_channel);
        drop(old);

        let fixture = r#"
import json, pathlib, sqlite3
root=pathlib.Path('/etc/dockyard'); root.mkdir(mode=0o700, exist_ok=True)
state=pathlib.Path('/var/lib/dockyard'); state.mkdir(mode=0o700, exist_ok=True)
caddy=pathlib.Path('/etc/caddy'); caddy.mkdir(mode=0o755, exist_ok=True)
(caddy/'Caddyfile').write_text('{\n admin off\n}\napp.example.com {\n reverse_proxy localhost:3000\n}\n')
(root/'config.json').write_text(json.dumps({'state_dir': str(state)}))
db=sqlite3.connect(state/'state.db')
db.executescript('CREATE TABLE projects(id TEXT, data BLOB); CREATE TABLE jobs(id TEXT,project_id TEXT,status TEXT,data BLOB);'); db.close()
pathlib.Path('/usr/bin/systemctl').write_text('#!/bin/sh\nif [ "$1" = is-active ]; then exit 1; fi\nexit 0\n')
pathlib.Path('/usr/bin/systemctl').chmod(0o755)
pathlib.Path('/usr/bin/systemd-run').write_text('#!/usr/bin/python3\nimport sys,subprocess\ni=sys.argv.index("/usr/bin/python3")\nsubprocess.Popen(sys.argv[i:], stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, start_new_session=True)\n')
pathlib.Path('/usr/bin/systemd-run').chmod(0o755)
print('ready')
"#;
        assert_eq!(
            python_script(&session, fixture, &[], 10000, 1024)
                .unwrap()
                .trim(),
            "ready"
        );
        let response = python_script(&session, JOB_CHECK, &[], 30000, 32768).unwrap();
        let jobs: UpdateJobs = serde_json::from_str(&response).unwrap();
        assert!(jobs.valid());
        assert_eq!(jobs.active_count, 0);

        let package = std::fs::read(
            Path::new(env!("CARGO_MANIFEST_DIR")).join("resources/ubuntu/dockyard"),
        )
        .expect("packaged daemon for the SFTP test");
        let sftp = session.sftp().unwrap();
        let mut milestones = Vec::new();
        upload(&session, &sftp, "/root/update-fixture", &package, true, |sent| milestones.push(sent)).unwrap();
        assert!(milestones.first().is_some_and(|n| (1..=128 * 1024).contains(n)));
        assert!(milestones.windows(2).all(|step| step[0] < step[1]));
        assert_eq!(milestones.last(), Some(&package.len()));
        let error = upload(&session, &sftp, "/root/update-fixture", b"second write", true, |_| {}).unwrap_err();
        assert!(error.contains("create update-fixture") && error.contains("0 of 12 bytes acknowledged"));
        let installed = command(&session, "sha256sum /root/update-fixture", 10000).unwrap();
        assert_eq!(installed.split_whitespace().next(), Some(hash(&package).as_str()));
        drop(sftp);

        // The full shipped script reaches its Caddy check, rather than failing
        // to send the command. No Caddy daemon runs in this fixture.
        assert!(repair_command(&session, "caddy_coherence", "")
            .unwrap_err()
            .contains("Private Caddy connection"));
        let review = repair_command(&session, "docker", "").unwrap();
        let expected = review["review_sha256"].as_str().unwrap();
        assert!(valid_hash(expected));
        assert_eq!(
            repair_worker(&session, "launch", "docker", expected).unwrap()["running"],
            true
        );
        let mut repaired = false;
        for _ in 0..50 {
            if repair_worker(&session, "status", "docker", expected).unwrap()["repaired"] == true {
                repaired = true;
                break;
            }
            std::thread::sleep(Duration::from_millis(100));
        }
        assert!(
            repaired,
            "the detached worker must finish and expose its result"
        );
        // Exercise a source larger than both exec and packet limits; its quotes,
        // Unicode and exact stdin length survive without shell interpretation.
        let big = format!(
            "# {}\nimport json,sys\nprint(json.dumps(sys.argv[1:]))\n",
            "\"'☁".repeat(50000)
        );
        let output = python_script(&session, &big, &["quoted_token", ""], 10000, 1024).unwrap();
        assert_eq!(
            serde_json::from_str::<Vec<String>>(&output).unwrap(),
            vec!["quoted_token", ""]
        );
        assert!(
            python_script(&session, "print('x'*2048)\n", &[], 10000, 1024)
                .unwrap_err()
                .contains("exceeded its limit")
        );
    }

    #[test]
    #[ignore = "network: checks the latest GitHub release metadata"]
    fn latest_release_resolves_published_metadata() {
        let m = latest_release().expect("release");
        assert!(version_parts(&m.version).is_some());
        assert!(valid_hash(&m.dockyard_migrator_sha256));
        println!("latest release {} ({})", m.version, m.source_commit);
    }

    use super::*;

    fn release_fixture(version: &str, commit: &str) -> Manifest {
        let agent = format!("dockyard-{version}").into_bytes();
        let ctl = format!("dockyardctl-{version}").into_bytes();
        Manifest {
            source_commit: commit.into(),
            version: version.into(),
            dockyard_sha256: hash(&agent),
            dockyardctl_sha256: hash(&ctl),
            dockyard_migrator_sha256: hash(b"migrator"),
        }
    }

    #[test]
    fn release_check_is_shared_for_the_app_run_and_failures_can_retry() {
        let cache = Mutex::new(None);
        assert_eq!(
            cached_release(&cache, false, || Err("GitHub is offline".into())).err(),
            Some("GitHub is offline".into())
        );
        let first =
            cached_release(&cache, false, || Ok(release_fixture("0.7.33", &"a".repeat(40)))).unwrap();
        let subsequent =
            cached_release(&cache, false, || panic!("must not request GitHub again")).unwrap();
        assert_eq!(first.source_commit, subsequent.source_commit);
        assert_eq!(first.dockyard_sha256, subsequent.dockyard_sha256);
        let refreshed = cached_release(&cache, true, || {
            Ok(release_fixture("0.7.34", &"b".repeat(40)))
        })
        .unwrap();
        assert_eq!(refreshed.version, "0.7.34");
        let reviewed = cached_release(&cache, false, || panic!("reuse the reviewed release")).unwrap();
        assert_eq!(reviewed.source_commit, refreshed.source_commit);
    }

    #[test]
    fn simultaneous_server_checks_download_one_verified_release() {
        use std::sync::{
            atomic::{AtomicUsize, Ordering},
            Arc, Barrier,
        };

        let cache = Arc::new(Mutex::new(None));
        let requests = Arc::new(AtomicUsize::new(0));
        let start = Arc::new(Barrier::new(4));
        let checks: Vec<_> = (0..4)
            .map(|_| {
                let cache = Arc::clone(&cache);
                let requests = Arc::clone(&requests);
                let start = Arc::clone(&start);
                std::thread::spawn(move || {
                    start.wait();
                    cached_release(&cache, false, || {
                        requests.fetch_add(1, Ordering::SeqCst);
                        Ok(release_fixture("0.7.33", &"a".repeat(40)))
                    })
                    .unwrap()
                    .version
                })
            })
            .collect();
        for check in checks {
            assert_eq!(check.join().unwrap(), "0.7.33");
        }
        assert_eq!(requests.load(Ordering::SeqCst), 1);
    }

    #[test]
    fn bundled_fallback_exposes_failed_github_check_and_build_source() {
        let fallback = select_candidate(
            Err("Cannot read the latest release from GitHub".into()),
            Ok(release_fixture("0.7.33", &"b".repeat(40))),
        )
        .unwrap();
        assert_eq!(fallback.source, "bundled");
        assert_eq!(fallback.manifest.version, "0.7.33");
        assert_eq!(
            fallback.release_check_error.as_deref(),
            Some("Cannot read the latest release from GitHub")
        );

        let newer_remote = select_candidate(
            Ok(release_fixture("0.7.34", &"a".repeat(40))),
            Ok(release_fixture("0.7.33", &"b".repeat(40))),
        )
        .unwrap();
        assert_eq!(newer_remote.source, "github");
        assert_eq!(newer_remote.manifest.version, "0.7.34");
        assert!(newer_remote.release_check_error.is_none());

        let published = release_fixture("0.7.34", &"a".repeat(40));
        let same_release = select_candidate(Ok(published.clone()), Ok(published)).unwrap();
        assert_eq!(same_release.source, "github");

        let newer_bundle = select_candidate(
            Ok(release_fixture("0.7.32", &"a".repeat(40))),
            Ok(release_fixture("0.7.33", &"b".repeat(40))),
        )
        .unwrap();
        assert_eq!(newer_bundle.source, "bundled");
        assert_eq!(newer_bundle.manifest.version, "0.7.33");
        assert!(newer_bundle.release_check_error.is_none());
    }

    #[test]
    fn job_review_accepts_recovery_but_rejects_untrusted_metadata() {
        let raw = json!({"sha256":"a".repeat(64),"active_count":0,"recovery_count":1,"active_jobs":[],"recovery_jobs":[{
            "job_id":"job-example","project_id":"tasks","status":"recovery_required","action":"start","phase":"draining","error_code":"CONTAINER_STOP_FAILED"
        }]});
        let jobs: UpdateJobs = serde_json::from_value(raw.clone()).unwrap();
        assert!(jobs.valid());
        let mut wrong = jobs.clone();
        wrong.recovery_count = 0;
        assert!(!wrong.valid());
        wrong = jobs.clone();
        wrong.recovery_jobs[0].status = "running".into();
        assert!(!wrong.valid());
        wrong = jobs;
        wrong.recovery_jobs[0].error_code = "untrusted prose\nsecret".into();
        assert!(!wrong.valid());
        let mut extra = raw;
        extra["recovery_jobs"][0]["input"] = json!({"environment":"private"});
        assert!(serde_json::from_value::<UpdateJobs>(extra).is_err());
    }

    #[test]
    fn packaged_update_manifest_has_valid_version_and_checksums() {
        let m = manifest().expect("release manifest must parse");
        assert_eq!(
            m.version,
            include_str!("../../../VERSION").trim(),
            "Rebuild the Ubuntu server bundle before packaging Dockyard Desktop"
        );
        assert!(version_parts(&m.version).is_some() || m.version == "unversioned");
        assert!(valid_hex(&m.source_commit, 40) || m.source_commit == "local");
        assert!(valid_hash(&m.dockyard_sha256));
        assert!(valid_hash(&m.dockyardctl_sha256));
    }
    #[test]
    fn version_order_and_legacy_detection() {
        assert!(version_parts("0.2.0") > version_parts("0.1.9"));
        assert_eq!(version_parts("0.2.0-preview"), None);
        assert!(installed_build("legacy").unwrap().is_none());
        assert_eq!(update_status(true, "0.2.0", Some("0.3.0")), "server_newer");
        assert_eq!(
            update_status(true, "0.2.0", Some("0.2.0")),
            "same_version_different_build"
        );
        assert_eq!(
            update_status(true, "unversioned", Some("0.2.0")),
            "bundle_unversioned"
        );
        assert_eq!(update_status(true, "unversioned", None), "legacy_bundle");
    }
    #[test]
    fn updater_uploads_binaries_executable_and_limits_repairs() {
        assert_eq!(BINARY_UPLOAD_MODE, 0o700);
        assert_eq!(DATA_UPLOAD_MODE, 0o600);
        let dir = PathInfo {
            exists: true,
            kind: "directory".into(),
            uid: 0,
            mode: 0o755,
        };
        let file = PathInfo {
            exists: true,
            kind: "regular".into(),
            uid: 0,
            mode: 0o755,
        };
        let mut raw = RawAccess {
            root: true,
            parent: dir.clone(),
            stage: PathInfo {
                mode: 0o700,
                ..dir.clone()
            },
            bin_dir: dir,
            daemon: file.clone(),
            ctl: file.clone(),
            database: PathInfo {
                mode: 0o600,
                ..file
            },
            service_active: true,
            checks: vec![],
            recent_jobs: vec![],
        };
        assert_eq!(access_report(raw.clone()).update_directory, "ready");
        raw.stage.mode = 0o777;
        assert_eq!(access_report(raw.clone()).update_directory, "can_prepare");
        raw.stage.kind = "other".into();
        assert_eq!(access_report(raw).update_directory, "manual_review");
    }
}

pub fn enable_compose(app: &AppHandle, identity: &SshIdentity, key_id: &str) -> Result<(), String> {
    if key_id.is_empty()
        || key_id.len() > 48
        || !key_id
            .bytes()
            .all(|c| c.is_ascii_lowercase() || c.is_ascii_digit() || c == b'-')
    {
        return Err("Invalid enrolled credential".into());
    }
    let session = ssh(app, identity, Some("Allow this Mac to deploy Docker Compose stacks with full server privileges. Dockyard will restart briefly."))?;
    let script = include_str!("../../updater/compose_access.py").replace('\'', "'\"'\"'");
    let output = command(
        &session,
        &format!("python3 -c '{}' '{}'", script, key_id),
        180000,
    )?;
    let value: serde_json::Value =
        serde_json::from_str(output.trim()).map_err(|_| "Invalid Compose access response")?;
    if value["enabled"] == true {
        return Ok(());
    }
    Err(value["error"]
        .as_str()
        .unwrap_or("Could not enable Compose management")
        .to_owned())
}
