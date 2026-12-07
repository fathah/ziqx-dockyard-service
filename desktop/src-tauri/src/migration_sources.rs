// The desktop intersects the migrator's inventory with the active project's
// services. The server-wide database browser keeps its separate inventory.
use super::{hex_digest, metadata, selected, valid_endpoint, Catalog, Database, Endpoint, Host};
use crate::{
    jev, native, native_task, protocol, read_api_with, send_request, terminal::Lease, Control,
    Read, SecretConfiguration,
};
use base64::Engine;
use serde::{Deserialize, Serialize};
use serde_json::Value;
use ssh2::Session;
use std::collections::HashSet;
use tauri::{AppHandle, State};
use zeroize::Zeroizing;

pub(super) struct ProjectScope {
    app: String,
    environment: String,
    namespace: String,
    release: String,
    services: Vec<Service>,
}

#[derive(Deserialize)]
struct Service {
    name: String,
    slot: String,
    containers: Option<Vec<Container>>,
    host_ports: Option<Vec<u16>>,
}
#[derive(Deserialize)]
struct Container {
    id: String,
}

async fn read(c: &Control, read: Read, lease: &Lease) -> Result<Value, String> {
    lease.check()?;
    let result = read_api_with(c, read, |request, op| async move {
        send_request(request, &op).await
    })
    .await?;
    lease.check()?;
    Ok(result)
}

impl ProjectScope {
    pub(super) async fn load(
        c: &Control,
        from: &Host,
        project: &str,
        lease: &Lease,
    ) -> Result<Self, String> {
        let projects = read(c, Read::Projects {}, lease).await?;
        let p = projects["projects"]
            .as_array()
            .and_then(|ps| ps.iter().find(|p| p["id"] == project))
            .filter(|p| p["mode"] == "compose" && p["state"] == "running")
            .ok_or("Choose a running Compose project.")?;
        let slot = p["active_slot"]
            .as_str()
            .filter(|s| matches!(*s, "blue" | "green"))
            .ok_or("Refresh the active project release.")?;
        let release = p["slots"][slot]["id"]
            .as_str()
            .filter(|s| protocol::token(s))
            .ok_or("Refresh the active project release.")?;
        let ns = match p.get("adoption").filter(|value| !value.is_null()) {
            Some(a) => a["compose_project"]
                .as_str()
                .filter(|s| !s.is_empty())
                .ok_or("Refresh the adopted Compose project.")?
                .to_owned(),
            None => format!("dy-{}-{project}-{slot}", from.id),
        };
        let mut data = read(
            c,
            Read::Project {
                project: project.into(),
                view: "services".into(),
            },
            lease,
        )
        .await?;
        let mut services: Vec<Service> = serde_json::from_value(data["services"].take())
            .map_err(|_| "Could not read this project's services.")?;
        services.retain(|s| s.slot == slot);
        Ok(Self {
            app: p["app_id"].as_str().unwrap_or(project).to_owned(),
            environment: p["environment"].as_str().unwrap_or("").to_owned(),
            namespace: ns,
            release: release.into(),
            services,
        })
    }
    fn logical_service(&self, ep: &Endpoint) -> Option<&str> {
        let id = ep.id.strip_prefix("docker-").filter(|id| hex_digest(id))?;
        if ep.kind != "docker" || ep.compose != self.namespace {
            return None;
        }
        // Service-only deployments can assign a new physical Compose name.
        // A reported container ID is the binding to its logical service.
        self.services
            .iter()
            .find(|s| match &s.containers {
                Some(list) => list.iter().any(|c| c.id == id),
                None => s.name == ep.service,
            })
            .map(|s| s.name.as_str())
    }
    pub(super) fn endpoints(
        &self,
        ssh: &Session,
        from: &Host,
        args: &[&str; 3],
        lease: &Lease,
    ) -> Result<Vec<Endpoint>, String> {
        let mut items: Vec<Endpoint> = metadata(ssh, from, "db-sources", args, lease)?;
        items.retain_mut(|ep| {
            if ep.kind == "host" {
                return ep.id.starts_with("host-") && valid_endpoint(&ep.id);
            }
            if let Some(service) = self.logical_service(ep) {
                ep.service = service.to_owned();
                true
            } else {
                false
            }
        });
        Ok(items)
    }
}
pub(super) fn require_endpoint(items: &[Endpoint], id: &str) -> Result<(), String> {
    if items.iter().any(|item| item.id == id) {
        Ok(())
    } else {
        Err("This PostgreSQL instance is outside the current project selection. Refresh the source databases.".into())
    }
}

#[derive(Default, PartialEq, Eq, Hash)]
struct Connection {
    host: String,
    database: String,
    port: u16,
    host_network: bool,
}

fn connections(doc: &Value, service: &str) -> HashSet<Connection> {
    let svc = &doc["services"][service];
    let env = &svc["environment"];
    let host_network = svc["network_mode"] == "host";
    let get = |k: &str| {
        env[k]
            .as_str()
            .filter(|s| !s.is_empty() && !s.contains('$'))
    };
    let mut result = HashSet::new();
    for key in [
        "DATABASE_URL",
        "DATABASE_URI",
        "POSTGRES_URL",
        "POSTGRESQL_URL",
        "DB_URL",
        "SQLALCHEMY_DATABASE_URI",
        "SPRING_DATASOURCE_URL",
    ] {
        let Some(raw) = env[key].as_str() else {
            continue;
        };
        let Ok(u) = url::Url::parse(raw.strip_prefix("jdbc:").unwrap_or(raw)) else {
            continue;
        };
        if !matches!(
            u.scheme().split('+').next(),
            Some("postgres" | "postgresql")
        ) {
            continue;
        }
        // libpq query options can override the host or database in the URL.
        let option = |k: &str| {
            u.query_pairs()
                .find(|(name, _)| name == k)
                .map(|(_, v)| v.into_owned())
        };
        let host = option("hostaddr")
            .or_else(|| option("host"))
            .unwrap_or_else(|| u.host_str().unwrap_or("").into());
        let path = u.path().trim_start_matches('/');
        let database = option("dbname").unwrap_or_else(|| {
            percent_encoding::percent_decode_str(path)
                .decode_utf8_lossy()
                .into_owned()
        });
        let port = match option("port") {
            Some(v) => v.parse::<u16>().ok(),
            None => Some(u.port().unwrap_or(5432)),
        };
        if let Some(port) = port.filter(|_| !database.is_empty() && !database.contains('$')) {
            result.insert(Connection {
                host,
                database,
                port,
                host_network,
            });
        }
    }
    if let Some(database) = ["PGDATABASE", "DB_DATABASE", "DB_NAME", "DATABASE_NAME"]
        .into_iter()
        .find_map(get)
    {
        let host = ["PGHOST", "DB_HOST", "DATABASE_HOST"]
            .into_iter()
            .find_map(get)
            .unwrap_or("");
        let port = ["PGPORT", "DB_PORT", "DATABASE_PORT"]
            .into_iter()
            .find_map(get)
            .unwrap_or("5432");
        if let Ok(port) = port.parse() {
            result.insert(Connection {
                host: host.into(),
                database: database.into(),
                port,
                host_network,
            });
        }
    }
    result
}

// Use the active resolved service revision rather than editor drafts or database
// initialization defaults. Only database/host comparisons leave this function.
fn source_connections(
    ssh: &Session,
    from: &Host,
    scope: &ProjectScope,
    args: &[&str; 3],
    service: &str,
    lease: &Lease,
) -> Result<HashSet<Connection>, String> {
    use crate::migration_prepare::{receipt, remote, MAX_WIRE};
    use std::collections::HashMap;
    if service.is_empty() || !scope.services.iter().any(|s| s.name == service) {
        return Ok(HashSet::new());
    }
    let selection = [args[0], args[1], args[2], service];
    let fingerprint = remote(ssh, from, "fingerprint", &selection, None, 128 << 10, lease)?;
    let r = receipt(&fingerprint, &selection, &scope.release)?;
    let body = remote(
        ssh,
        from,
        "export",
        &[args[0], args[1], args[2], service, &r.digest],
        None,
        MAX_WIRE,
        lease,
    )?;
    #[derive(Deserialize)]
    struct Pack<'a> {
        #[serde(borrow)]
        files: HashMap<&'a str, &'a str>,
        manifest: Manifest<'a>,
        digest: &'a str,
    }
    #[derive(Deserialize)]
    struct Manifest<'a> {
        instance: &'a str,
    }
    let pack: Pack =
        serde_json::from_slice(&body).map_err(|_| "Could not read the active configuration.")?;
    if pack.digest != r.digest {
        return Err("The active project configuration changed.".into());
    }
    let (file, name) = if let Some(f) = pack.files.get("instance/resolved.json") {
        (*f, pack.manifest.instance)
    } else {
        (
            *pack
                .files
                .get("active/resolved.json")
                .ok_or("The active configuration is missing.")?,
            service,
        )
    };
    let decoded = Zeroizing::new(
        base64::engine::general_purpose::STANDARD
            .decode(file)
            .map_err(|_| "Invalid active configuration.")?,
    );
    let doc = SecretConfiguration(
        serde_json::from_slice(&decoded).map_err(|_| "Invalid active configuration.")?,
    );
    Ok(connections(&doc.0, name))
}
impl Connection {
    fn vps_host(&self, source_ip: &str) -> bool {
        self.host == source_ip
            || matches!(
                self.host.as_str(),
                "host.docker.internal" | "host.containers.internal"
            )
            || (self.host_network
                && matches!(
                    self.host.as_str(),
                    "localhost" | "127.0.0.1" | "::1" | "[::1]"
                ))
    }
    fn matches_host(&self, e: &Endpoint, source_ip: &str) -> bool {
        match e.kind.as_str() {
            "docker" => {
                !self.host.is_empty()
                    && (self.host.eq_ignore_ascii_case(&e.service)
                        || self.host.eq_ignore_ascii_case(&e.name))
            }
            "host" => self.vps_host(source_ip) && e.id == format!("host-{}", self.port),
            _ => false,
        }
    }
}

#[derive(Clone, Serialize)]
pub struct Choice {
    pub endpoint: String,
    pub instance: String,
    pub database: String,
    pub token: String,
}
#[derive(Serialize)]
pub struct Detection {
    choice: Option<Choice>,
    basis: &'static str,
}

#[derive(Deserialize, PartialEq, Eq, Clone, Copy)]
#[serde(rename_all = "snake_case")]
pub enum SourceGroup {
    Project,
    Shared,
}
struct Candidate {
    choice: Choice,
    evidence: jev::Candidate,
}

#[tauri::command]
pub async fn migration_database_detect(
    app: AppHandle,
    c: State<'_, Control>,
    server_account: String,
    destination_id: String,
    project: String,
    service: String,
    group: SourceGroup,
) -> Result<Detection, String> {
    selected(&project)?;
    if !service.is_empty() && !protocol::service_name(&service) {
        return Err("Choose an application service.".into());
    }
    let _gate = c.server_gate.lock().await;
    let (from, to, lease) = super::hosts(&c, &server_account, destination_id).await?;
    let scope = ProjectScope::load(&c, &from, &project, &lease).await?;
    let app_name = scope.app.clone();
    let environment = scope.environment.clone();
    let check = lease.clone();
    let (items, has_settings, multiple_connections) = native_task(&c, move || {
        let args = [from.id.as_str(), to.id.as_str(), project.as_str()];
        let ssh = from.connect(&app)?;
        let endpoints = scope.endpoints(&ssh, &from, &args, &check)?;
        let mut hints = HashSet::new();
        if !service.is_empty()
            && !endpoints
                .iter()
                .any(|ep| ep.kind == "docker" && ep.service == service)
        {
            native::authenticate_reason(
                "Find the database in this app’s active connection settings",
            )?;
            check.check()?;
            // A legacy release may lack a verifiable resolved environment. Its
            // project-scoped catalog can still support a name-based suggestion.
            if let Ok(found) = source_connections(&ssh, &from, &scope, &args, &service, &check) {
                hints = found;
            }
            check.check()?;
        }
        let source_ip = from.identity()?.server_ip.as_str();
        let connects = |h: &Connection, ep: &Endpoint| {
            h.matches_host(ep, source_ip)
                || (ep.kind == "docker"
                    && h.vps_host(source_ip)
                    && scope.services.iter().any(|s| {
                        s.name == ep.service
                            && s.host_ports.as_ref().is_some_and(|p| p.contains(&h.port))
                    }))
        };
        let app_points_to_project = endpoints
            .iter()
            .any(|ep| ep.kind == "docker" && hints.iter().any(|h| connects(h, ep)));
        let mut candidates = Vec::new();
        for ep in endpoints {
            let bound = hints.iter().any(|h| connects(h, &ep));
            let selected_core =
                group == SourceGroup::Shared && ep.kind == "host" && !app_points_to_project;
            // Host databases are opt-in unless the app's live connection identifies one.
            if group == SourceGroup::Shared && ep.kind != "host"
                || group == SourceGroup::Project && ep.kind == "host" && !bound
            {
                continue;
            }
            if !hints.is_empty()
                && !bound
                && !selected_core
                && hints.iter().all(|h| !h.host.is_empty())
            {
                continue;
            }
            let catalog: Catalog = metadata(
                &ssh,
                &from,
                "db-catalog",
                &[args[0], args[1], args[2], &ep.id],
                &check,
            )?;
            if catalog.recovery {
                continue;
            }
            for Database { name, token } in catalog.databases {
                let matched = hints.iter().any(|h| {
                    h.database == name
                        && (h.host.is_empty()
                            || connects(h, &ep)
                            || (selected_core && ep.id == format!("host-{}", h.port)))
                });
                if !hex_digest(&token)
                    || (!hints.is_empty() && !matched)
                    || (name == "postgres" && !(bound && matched))
                {
                    continue;
                }
                if candidates.len() >= 256 {
                    return Err(
                        "Too many databases to suggest one reliably. Search the source list."
                            .into(),
                    );
                }
                candidates.push(Candidate {
                    evidence: jev::Candidate {
                        database: name.clone(),
                        instance: ep.name.clone(),
                        service: ep.service.clone(),
                        default_database: ep.default_db == name,
                        configured: matched && bound,
                    },
                    choice: Choice {
                        endpoint: ep.id.clone(),
                        instance: ep.name.clone(),
                        database: name,
                        token,
                    },
                });
            }
        }
        let explicit: HashSet<_> = hints.iter().filter(|h| !h.host.is_empty()).collect();
        let db_names: HashSet<_> = hints.iter().map(|h| &h.database).collect();
        Ok((
            candidates,
            !hints.is_empty(),
            explicit.len() > 1 || db_names.len() > 1,
        ))
    })
    .await?;
    lease.check()?;
    let result = |index: Option<usize>, basis| Detection {
        choice: index.map(|i| items[i].choice.clone()),
        basis,
    };
    if multiple_connections || items.iter().filter(|i| i.evidence.configured).count() > 1 {
        return Ok(result(None, "uncertain"));
    }
    if items.is_empty() {
        return Ok(result(
            None,
            if has_settings {
                "settings_unmatched"
            } else {
                "no_candidates"
            },
        ));
    }
    if items.len() == 1 && items[0].evidence.configured {
        return Ok(result(Some(0), "settings"));
    }
    let evidence = items.iter().map(|i| &i.evidence).collect::<Vec<_>>();
    let suggestion = jev::suggest(&c, &lease, &app_name, &environment, &evidence).await?;
    lease.check()?;
    Ok(match suggestion {
        jev::Suggestion::Database(index) => result(Some(index), "jev"),
        jev::Suggestion::Uncertain => result(None, "uncertain"),
        jev::Suggestion::MissingKey => result(None, "jev_key_missing"),
    })
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;
    fn ep(namespace: &str, service: &str) -> Endpoint {
        Endpoint {
            id: format!("docker-{}", "a".repeat(64)),
            name: format!("{namespace}-{service}-1"),
            kind: "docker".into(),
            compose: namespace.into(),
            service: service.into(),
            default_db: "postgres".into(),
        }
    }
    #[test]
    fn project_scope_accepts_only_active_project_databases() {
        let mut scope = ProjectScope {
            app: "cartex-demo".into(),
            environment: "production".into(),
            release: "rel".into(),
            namespace: "cartex-demo".into(),
            services: vec![Service {
                name: "postgres".into(),
                slot: "blue".into(),
                containers: Some(vec![Container { id: "a".repeat(64) }]),
                host_ports: None,
            }],
        };
        let db = ep("cartex-demo", "postgres");
        assert_eq!(scope.logical_service(&db), Some("postgres"));
        assert_eq!(
            scope.logical_service(&ep("cartex-demo", "physical-replacement")),
            Some("postgres")
        );
        assert!(scope
            .logical_service(&ep("cartex-demo-backup", "postgres"))
            .is_none());
        assert!(scope
            .logical_service(&ep("another-project", "postgres"))
            .is_none());
        let mut orphan = ep("cartex-demo", "orphan");
        orphan.id = format!("docker-{}", "c".repeat(64));
        assert!(scope.logical_service(&orphan).is_none());
        let mut stale = ep("cartex-demo", "postgres");
        stale.id = format!("docker-{}", "b".repeat(64));
        assert!(scope.logical_service(&stale).is_none());
        assert!(require_endpoint(&[db], &stale.id).is_err());
        scope.namespace = "dy-vps-01-cartex-blue".into();
        scope.services[0].containers = None;
        assert_eq!(
            scope.logical_service(&ep("dy-vps-01-cartex-blue", "postgres")),
            Some("postgres")
        );
        assert!(scope
            .logical_service(&ep("dy-vps-01-cartex-green", "postgres"))
            .is_none());
    }
    #[test]
    fn matches_only_the_application_service_and_discards_connection_secrets() {
        let doc = json!({"services":{"web":{"environment":{"DATABASE_URL":"postgresql://app:secret@db:5432/cartex%2Ddemo?sslmode=require","DB_PASSWORD":"private","S3_TOKEN":"outside"}},"db":{"environment":{"POSTGRES_DB":"postgres","POSTGRES_PASSWORD":"private"}}}});
        let hints = connections(&doc, "web");
        assert_eq!(hints.len(), 1);
        let h = hints.iter().next().unwrap();
        assert_eq!(
            (&h.host, &h.database),
            (&"db".to_string(), &"cartex-demo".to_string())
        );
        assert!(h.matches_host(&ep("cartex", "db"), "192.0.2.4"));
        assert!(!h.matches_host(&ep("other", "postgres"), "192.0.2.4"));
        assert!(connections(&doc, "db").is_empty());
        let core = Endpoint {
            id: "host-5432".into(),
            name: "VPS core PostgreSQL".into(),
            kind: "host".into(),
            compose: String::new(),
            service: String::new(),
            default_db: String::new(),
        };
        let doc = json!({"services":{"web":{"environment":{"DATABASE_URL":"postgresql://app:private@unused/unused?host=192.0.2.4&dbname=cartex"}}}});
        let hs = connections(&doc, "web");
        assert!(hs
            .iter()
            .any(|c| c.database == "cartex" && c.matches_host(&core, "192.0.2.4")));
        let doc =
            json!({"services":{"web":{"environment":{"DB_HOST":"localhost","DB_NAME":"cartex"}}}});
        assert!(connections(&doc, "web")
            .iter()
            .all(|c| !c.matches_host(&core, "192.0.2.4")));
    }
}
