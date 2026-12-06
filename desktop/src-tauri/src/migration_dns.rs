// Cloudflare credentials stay with the native desktop process. The journal
// contains identifiers, addresses and hashes of the reviewed record settings.
use super::{client, credential, id, request, request_url, API};
use crate::{domain_https::valid_hostname, terminal::Lease};
use reqwest::{Client, Method};
use serde::{Deserialize, Serialize};
use serde_json::{json, Value};
use sha2::{Digest, Sha256};
use std::net::Ipv4Addr;

#[derive(Clone, Deserialize, Serialize, PartialEq, Eq)]
pub(crate) struct Record {
    pub host: String,
    zone: String,
    record: String,
    settings: String,
    modified: String,
}
#[derive(Clone, Deserialize, Serialize, PartialEq, Eq)]
pub(crate) struct Review {
    pub provider: String,
    pub source: Ipv4Addr,
    pub destination: Ipv4Addr,
    pub records: Vec<Record>,
}
fn unique_a(name: &str, response: Value) -> Result<Value, String> {
    let list = response["result"]
        .as_array()
        .ok_or("Invalid Cloudflare record list.")?;
    if response["result_info"]["total_count"].as_u64() != Some(list.len() as u64)
        || list.iter().any(|r| r["name"] != name)
    {
        return Err("Cloudflare could not verify every record for this hostname.".into());
    }
    let mut addresses = list.iter().filter(|r| {
        matches!(
            r["type"].as_str(),
            Some("A" | "AAAA" | "CNAME" | "NS" | "HTTPS" | "SVCB")
        )
    });
    let a = addresses
        .next()
        .ok_or("The project needs an existing Cloudflare A record.")?;
    if a["type"] != "A" || addresses.next().is_some() {
        return Err(format!(
            "{name} has conflicting address records. Review its DNS before cutover."
        ));
    }
    id(a["id"].as_str().ok_or("Invalid Cloudflare A record.")?)?;
    Ok(a.clone())
}
fn settings(row: &Value) -> Result<String, String> {
    let mut v = row.clone();
    let obj = v.as_object_mut().ok_or("Invalid DNS record.")?;
    for field in ["content", "modified_on"] {
        obj.remove(field);
    }
    Ok(hex::encode(Sha256::digest(
        serde_json::to_vec(&v).map_err(|_| "Invalid DNS record.")?,
    )))
}
struct RecordApi<'a> {
    http: &'a Client,
    token: &'a str,
    base: &'a str,
    lease: &'a Lease,
}
impl RecordApi<'_> {
    async fn read(&self, zone: &str, name: &str) -> Result<Value, String> {
        id(zone)?;
        if !valid_hostname(name) {
            return Err("Invalid project hostname.".into());
        }
        let url = format!(
            "{}/zones/{zone}/dns_records?name={name}&match=all&per_page=100",
            self.base
        );
        unique_a(
            name,
            request_url(self.http, self.token, Method::GET, &url, None, self.lease).await?,
        )
    }
    async fn point_to(&self, rec: &Record, ip: Ipv4Addr) -> Result<Value, String> {
        id(&rec.zone)?;
        id(&rec.record)?;
        let url = format!(
            "{}/zones/{}/dns_records/{}",
            self.base, rec.zone, rec.record
        );
        request_url(
            self.http,
            self.token,
            Method::PATCH,
            &url,
            Some(&json!({"content":ip})),
            self.lease,
        )
        .await
    }
}
async fn zone(http: &Client, token: &str, name: &str, lease: &Lease) -> Result<String, String> {
    let mut suffix = name;
    while suffix.contains('.') {
        let v = request(
            http,
            token,
            Method::GET,
            &format!("/zones?name={suffix}&status=active&per_page=50"),
            None,
            lease,
        )
        .await?;
        let zones = v["result"]
            .as_array()
            .ok_or("Invalid Cloudflare zone list.")?;
        if !zones.is_empty() {
            if zones.len() != 1 || zones[0]["name"] != suffix || zones[0]["status"] != "active" {
                return Err(
                    "Choose a Cloudflare account with one active zone for the domain.".into(),
                );
            }
            let zone = zones[0]["id"].as_str().ok_or("Invalid Cloudflare zone.")?;
            id(zone)?;
            return Ok(zone.into());
        }
        suffix = suffix.split_once('.').unwrap().1;
    }
    Err(format!(
        "This Cloudflare connection cannot see the active zone for {name}."
    ))
}
pub(crate) async fn review(
    provider: String,
    source: Ipv4Addr,
    destination: Ipv4Addr,
    domains: &[String],
    lease: &Lease,
) -> Result<Review, String> {
    if source == destination || domains.is_empty() || domains.len() > 32 {
        return Err("Choose two different enrolled IPv4 servers and a routed project.".into());
    }
    let p = credential(&provider)?;
    let http = client()?;
    let api = RecordApi {
        http: &http,
        token: &p.token,
        base: API,
        lease,
    };
    let mut records = vec![];
    for host in domains {
        if !valid_hostname(host) {
            return Err("The project has an unsupported hostname.".into());
        }
        let z = zone(&http, &p.token, host, lease).await?;
        let a = api.read(&z, host).await?;
        if a["content"] != source.to_string() {
            return Err(format!(
                "The A record for {host} does not point to the enrolled source."
            ));
        }
        records.push(Record {
            host: host.clone(),
            zone: z,
            record: a["id"].as_str().unwrap().into(),
            settings: settings(&a)?,
            modified: a["modified_on"]
                .as_str()
                .ok_or("Cloudflare returned no revision for the record.")?
                .into(),
        })
    }
    Ok(Review {
        provider,
        source,
        destination,
        records,
    })
}
fn observed(record: &Record, raw: &Value) -> Result<Ipv4Addr, String> {
    if raw["id"] != record.record || raw["name"] != record.host || settings(raw)? != record.settings
    {
        return Err(format!(
            "The reviewed A record or its settings changed for {}.",
            record.host
        ));
    }
    raw["content"]
        .as_str()
        .and_then(|s| s.parse().ok())
        .ok_or("Invalid A record address.".into())
}
// Reconcile an interrupted request by reading the actual record. A fresh
// switch checks the original revision as well as the shape before any PATCH.
pub(crate) async fn check(
    r: &Review,
    reverse: bool,
    allow_partial: bool,
    initial: bool,
    apply: bool,
    lease: &Lease,
) -> Result<bool, String> {
    let p = credential(&r.provider)?;
    let http = client()?;
    let api = RecordApi {
        http: &http,
        token: &p.token,
        base: API,
        lease,
    };
    reconcile(&api, r, reverse, allow_partial, initial, apply).await
}

async fn reconcile(
    api: &RecordApi<'_>,
    r: &Review,
    reverse: bool,
    allow_partial: bool,
    initial: bool,
    apply: bool,
) -> Result<bool, String> {
    let (from, to) = if reverse {
        (r.destination, r.source)
    } else {
        (r.source, r.destination)
    };
    let mut all = true;
    for rec in &r.records {
        let v = api.read(&rec.zone, &rec.host).await?;
        let ip = observed(rec, &v)?;
        if ip != from && !(allow_partial && ip == to)
            || initial && ip == r.source && v["modified_on"] != rec.modified
        {
            return Err(format!(
                "The A record for {} changed. Review it before continuing.",
                rec.host
            ));
        }
        all &= ip == to;
    }
    if !apply || all {
        return Ok(all);
    }
    for rec in &r.records {
        let v = api.read(&rec.zone, &rec.host).await?;
        let ip = observed(rec, &v)?;
        if ip == to {
            continue;
        }
        if ip != from || initial && ip == r.source && v["modified_on"] != rec.modified {
            return Err(format!("DNS changed for {} during confirmation.", rec.host));
        }
        let response = api.point_to(rec, to).await;
        let after = api.read(&rec.zone, &rec.host).await?;
        if observed(rec, &after)? != to {
            response?;
            return Err(format!(
                "The DNS change for {} could not be verified. Recheck before retrying.",
                rec.host
            ));
        }
    }
    // Check the entire group again, including records updated by a prior run.
    for rec in &r.records {
        if observed(rec, &api.read(&rec.zone, &rec.host).await?)? != to {
            return Err("Cloudflare did not confirm every project A record.".into());
        }
    }
    Ok(true)
}
#[cfg(test)]
mod tests {
    use super::*;
    fn records(types: &[&str]) -> Value {
        json!({"result_info":{"total_count":types.len()},"result":types.iter().map(|t|json!({"id":"a".repeat(32),"name":"app.example.com","type":t,"content":"192.0.2.1","ttl":60,"proxied":true})).collect::<Vec<_>>()})
    }
    #[test]
    fn bound_record_requires_one_address() {
        for kinds in [
            &["A", "AAAA"][..],
            &["A", "A"],
            &["CNAME"],
            &["A", "HTTPS"],
            &[],
        ] {
            assert!(unique_a("app.example.com", records(kinds)).is_err());
        }
        let a = unique_a("app.example.com", records(&["A", "TXT"])).unwrap();
        let saved = settings(&a).unwrap();
        let mut next = a.clone();
        next["content"] = json!("192.0.2.2");
        next["modified_on"] = json!("new");
        assert_eq!(settings(&next).unwrap(), saved);
        next["proxied"] = json!(false);
        assert_ne!(settings(&next).unwrap(), saved);
    }
}

#[cfg(test)]
mod handoff_tests {
    use super::*;
    use std::io::{BufRead, BufReader, Read, Write};
    use std::net::TcpListener;
    use std::time::{Duration, Instant};

    // A lost PATCH acknowledgement must be reconciled by reading the record.
    // The simulated server receives no credentials from the user's Keychain.
    #[test]
    fn review_apply_uncertain_reply_retry_and_reverse() {
        let name = "app.example.test";
        let row = json!({"id":"a".repeat(32),"name":name,"type":"A","content":"192.0.2.1","ttl":3600,"proxied":true,"tags":["owner:billing"],"comment":"preserve","modified_on":"before"});
        let mut updated = row.clone();
        updated["content"] = json!("192.0.2.2");
        updated["modified_on"] = json!("after");
        let mut outside = updated.clone();
        outside["ttl"] = json!(1);
        let list = |record: &Value| {
            Some(json!({"success":true,"result":[record],"result_info":{"total_count":1}}))
        };
        let expected = vec![
            list(&row), // preview only
            list(&row),
            list(&row),
            None, // forward PATCH reply lost
            list(&updated),
            list(&updated), // readback and final verification
            list(&updated), // retry sees the new IP
            list(&outside), // external change blocks a rollback
            list(&updated),
            list(&updated),
            Some(json!({"success":true,"result":row})),
            list(&row),
            list(&row), // rollback verification
        ];
        let socket = TcpListener::bind("127.0.0.1:0").unwrap();
        socket.set_nonblocking(true).unwrap();
        let base = format!("http://{}", socket.local_addr().unwrap());
        let server = std::thread::spawn(move || {
            let deadline = Instant::now() + Duration::from_secs(20);
            let mut captured = vec![];
            for reply in expected {
                let (mut stream, _) = loop {
                    match socket.accept() {
                        Ok(pair) => break pair,
                        Err(e)
                            if e.kind() == std::io::ErrorKind::WouldBlock
                                && Instant::now() < deadline =>
                        {
                            std::thread::sleep(Duration::from_millis(5))
                        }
                        Err(e) => panic!("fixture connection failed: {e}"),
                    }
                };
                stream
                    .set_read_timeout(Some(Duration::from_secs(3)))
                    .unwrap();
                let mut read = BufReader::new(&mut stream);
                let mut request = String::new();
                read.read_line(&mut request).unwrap();
                let mut length = 0;
                loop {
                    let mut header = String::new();
                    read.read_line(&mut header).unwrap();
                    if header.trim().is_empty() {
                        break;
                    }
                    if let Some(n) = header.to_ascii_lowercase().strip_prefix("content-length:") {
                        length = n.trim().parse().unwrap()
                    }
                }
                let mut body = vec![0; length];
                read.read_exact(&mut body).unwrap();
                captured.push((request, body));
                if let Some(reply) = reply {
                    let data = serde_json::to_vec(&reply).unwrap();
                    write!(stream,"HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: {}\r\nConnection: close\r\n\r\n",data.len()).unwrap();
                    stream.write_all(&data).unwrap();
                }
            }
            captured
        });
        let r = Review {
            provider: "fixture".into(),
            source: "192.0.2.1".parse().unwrap(),
            destination: "192.0.2.2".parse().unwrap(),
            records: vec![Record {
                host: name.into(),
                zone: "b".repeat(32),
                record: "a".repeat(32),
                settings: settings(&row).unwrap(),
                modified: "before".into(),
            }],
        };
        let lease = Lease {
            generation: Default::default(),
            expected: 0,
        };
        let http = Client::builder()
            .no_proxy()
            .redirect(reqwest::redirect::Policy::none())
            .timeout(Duration::from_secs(3))
            .build()
            .unwrap();
        let api = RecordApi {
            http: &http,
            token: "fixture",
            base: &base,
            lease: &lease,
        };
        tokio::runtime::Builder::new_current_thread()
            .enable_all()
            .build()
            .unwrap()
            .block_on(async {
                assert!(!reconcile(&api, &r, false, false, true, false)
                    .await
                    .unwrap());
                assert!(reconcile(&api, &r, false, true, true, true).await.unwrap());
                assert!(reconcile(&api, &r, false, true, true, true).await.unwrap());
                assert!(reconcile(&api, &r, true, true, false, true).await.is_err());
                assert!(reconcile(&api, &r, true, true, false, true).await.unwrap());
            });
        let captured = server.join().unwrap();
        let patch = format!(
            "PATCH /zones/{}/dns_records/{} HTTP/1.1\r\n",
            "b".repeat(32),
            "a".repeat(32)
        );
        let mut writes = vec![];
        for (method, body) in captured {
            if method.starts_with("GET ") {
                assert!(body.is_empty());
                continue;
            }
            assert_eq!(method, patch);
            writes.push(serde_json::from_slice::<Value>(&body).unwrap());
        }
        assert_eq!(
            writes,
            vec![
                json!({"content":r.destination}),
                json!({"content":r.source})
            ]
        );
    }
}
