// R2 credentials stay in the native process. The webview receives only the destination.
use crate::{blocking_task, jev::KeyAction, native, session, terminal::Lease, Control};
use object_store::{aws::AmazonS3Builder, path::Path, ObjectStore};
use serde::{Deserialize, Serialize};
use tauri::{AppHandle, State};
use zeroize::Zeroizing;

const SERVICE: &str = "com.ziqx.dockyard.r2.v1";
const ACCOUNT: &str = "backups";
const PART_BYTES: usize = 16 << 20;

#[derive(Clone, Deserialize, Serialize, PartialEq)]
pub struct Destination {
    pub account_id: String,
    pub bucket: String,
}

impl Destination {
    fn valid(&self) -> bool {
        let bucket = self.bucket.as_bytes();
        self.account_id.len() == 32
            && self.account_id.bytes().all(|b| b.is_ascii_hexdigit())
            && (3..=63).contains(&bucket.len())
            && bucket
                .iter()
                .all(|b| b.is_ascii_lowercase() || b.is_ascii_digit() || *b == b'-')
            && bucket[0] != b'-'
            && bucket[bucket.len() - 1] != b'-'
    }
}

#[derive(Deserialize, Serialize)]
struct Credentials {
    destination: Destination,
    access_key: Zeroizing<String>,
    secret: Zeroizing<String>,
}

fn load() -> Result<Option<Credentials>, String> {
    native::credential_load(SERVICE, ACCOUNT)?
        .map(|bytes| {
            serde_json::from_slice(&bytes)
                .map_err(|_| "Could not read the R2 configuration in Keychain.".into())
        })
        .transpose()
}

#[tauri::command]
pub async fn r2_settings(
    app: AppHandle,
    c: State<'_, Control>,
    action: KeyAction,
    destination: Option<Destination>,
    access_key: Option<String>,
) -> Result<Option<Destination>, String> {
    let lease = Lease {
        generation: c.generation.clone(),
        expected: session(&mut *c.inner.lock().await)?.generation,
    };
    let gate = c.provider_gate.clone().lock_owned().await;
    blocking_task(move || {
        let _gate = gate;
        lease.check()?;
        let result = match action {
            KeyAction::Status => load()?.map(|c| c.destination),
            KeyAction::Remove => {
                native::credential_delete(SERVICE, ACCOUNT)?;
                None
            }
            KeyAction::Save => {
                let destination = destination.filter(Destination::valid).ok_or(
                    "Enter a 32-character Cloudflare account ID and a valid R2 bucket name.",
                )?;
                let access_key = Zeroizing::new(access_key.unwrap_or_default());
                if access_key.len() != 32 || !access_key.bytes().all(|b| b.is_ascii_hexdigit()) {
                    return Err("Enter the R2 access key ID from Cloudflare.".into());
                }
                let secret = native::r2_secret(&app)?;
                let secret = Zeroizing::new(secret.trim().to_owned());
                if secret.is_empty()
                    || secret.len() > 256
                    || !secret.bytes().all(|b| b.is_ascii_graphic())
                {
                    return Err("Enter the R2 secret access key.".into());
                }
                let record = Credentials {
                    destination: destination.clone(),
                    access_key,
                    secret,
                };
                let bytes = Zeroizing::new(
                    serde_json::to_vec(&record)
                        .map_err(|_| "Could not encode the R2 configuration.")?,
                );
                lease.check()?;
                native::credential_save(SERVICE, ACCOUNT, &bytes)?;
                Some(destination)
            }
        };
        lease.check()?;
        Ok(result)
    })
    .await
}

pub fn store(expected: &Destination) -> Result<impl ObjectStore, String> {
    let creds = load()?.ok_or("Set up Cloudflare R2 in Settings to back up a database.")?;
    if !expected.valid() || creds.destination != *expected {
        return Err("The backup destination changed. Select Back up again.".into());
    }
    AmazonS3Builder::new()
        .with_endpoint(format!(
            "https://{}.r2.cloudflarestorage.com",
            expected.account_id
        ))
        .with_bucket_name(&expected.bucket)
        .with_region("auto")
        .with_access_key_id(creds.access_key.as_str())
        .with_secret_access_key(creds.secret.as_str())
        .build()
        .map_err(|_| "Check the R2 destination in Settings.".into())
}

#[derive(Serialize)]
pub struct ConnectionTest {
    remaining_object: Option<String>,
}

fn probe_error(error: object_store::Error) -> String {
    use object_store::Error;
    match error {
        Error::PermissionDenied { .. } | Error::Unauthenticated { .. } =>
            "R2 rejected the upload. Check the access keys and grant Object Read & Write on this bucket.",
        Error::NotFound { .. } => "R2 could not find the bucket. Check the account ID and bucket name.",
        _ => "Could not verify the upload. Check the network connection, R2 bucket and credentials, then retry.",
    }.into()
}

async fn probe_upload(
    store: &dyn ObjectStore,
    object: &Path,
    lease: &Lease,
) -> Result<ConnectionTest, String> {
    lease.check()?;
    let mut upload = store.put_multipart(object).await.map_err(probe_error)?;
    let outcome = async {
        lease.check()?;
        upload
            .put_part(b"Dockyard R2 connection test\n".as_slice().into())
            .await
            .map_err(probe_error)?;
        lease.check()?;
        upload.complete().await.map_err(probe_error)?;
        Ok::<(), String>(())
    }
    .await;
    if let Err(error) = outcome {
        let _ = upload.abort().await;
        return Err(error);
    }
    // Always attempt cleanup once the probe is published, even if the app just locked.
    let remaining_object = store.delete(object).await.err().map(|_| object.to_string());
    lease.check()?;
    Ok(ConnectionTest { remaining_object })
}

#[tauri::command]
pub async fn test_r2_connection(
    c: State<'_, Control>,
    destination: Destination,
) -> Result<ConnectionTest, String> {
    let lease = Lease {
        generation: c.generation.clone(),
        expected: session(&mut *c.inner.lock().await)?.generation,
    };
    let verify = lease.clone();
    let store = blocking_task(move || {
        verify.check()?;
        store(&destination)
    })
    .await?;
    let object = Path::from(format!(
        "dockyard/connection-tests/{}.txt",
        uuid::Uuid::new_v4()
    ));
    probe_upload(&store, &object, &lease).await
}

// Only complete the multipart upload after pg_dump has exited successfully.
pub fn upload(
    store: &dyn ObjectStore,
    object: &Path,
    mut read: impl FnMut(&mut [u8]) -> Result<usize, String>,
    check: impl Fn() -> Result<(), String>,
    progress: impl Fn(u64),
) -> Result<u64, String> {
    use tauri::async_runtime::block_on;
    let failure = |_| {
        "R2 upload failed. Check the connection, bucket name and Object Read & Write credentials."
            .to_owned()
    };
    check()?;
    let mut upload = block_on(store.put_multipart(object)).map_err(failure)?;
    let result = (|| {
        let mut total = 0;
        loop {
            let mut part = vec![0; PART_BYTES];
            let mut used = 0;
            while used < part.len() {
                let count = read(&mut part[used..])?;
                if count == 0 {
                    break;
                }
                used += count;
            }
            if total == 0 && !part[..used].starts_with(b"PGDMP") {
                return Err(
                    "The database helper returned an incomplete PostgreSQL archive.".into(),
                );
            }
            if used > 0 {
                check()?;
                part.truncate(used);
                block_on(upload.put_part(part.into())).map_err(failure)?;
                total += used as u64;
                progress(total);
            }
            if used < PART_BYTES {
                break;
            }
        }
        check()?;
        block_on(upload.complete()).map_err(failure)?;
        Ok(total)
    })();
    if result.is_err() {
        let _ = block_on(upload.abort());
    }
    result
}

#[cfg(test)]
mod tests {
    use super::*;
    use object_store::memory::InMemory;
    use std::io::Read;
    use tauri::async_runtime::block_on;

    #[test]
    fn connection_test_uploads_and_removes_its_object() {
        let store = InMemory::new();
        let object = Path::from("dockyard/connection-tests/probe.txt");
        let lease = Lease {
            generation: Default::default(),
            expected: 0,
        };
        let result = block_on(probe_upload(&store, &object, &lease)).unwrap();
        assert!(result.remaining_object.is_none());
        assert!(matches!(
            block_on(store.head(&object)),
            Err(object_store::Error::NotFound { .. })
        ));
    }

    #[test]
    fn multipart_publishes_exact_dump_only_after_successful_exit() {
        let store = InMemory::new();
        let mut archive = vec![0x6a; PART_BYTES + 127];
        archive[..5].copy_from_slice(b"PGDMP");
        for success in [false, true] {
            let object = Path::from(if success {
                "complete.dump"
            } else {
                "failed.dump"
            });
            let mut input = archive.as_slice();
            let result = upload(
                &store,
                &object,
                |buf| {
                    let count = input.read(buf).map_err(|e| e.to_string())?;
                    if count == 0 && !success {
                        return Err("pg_dump failed".into());
                    }
                    Ok(count)
                },
                || Ok(()),
                |_| {},
            );
            if success {
                assert_eq!(result.unwrap(), archive.len() as u64);
                let saved = block_on(store.get(&object)).unwrap();
                assert_eq!(block_on(saved.bytes()).unwrap().as_ref(), archive);
            } else {
                assert!(result.is_err());
                assert!(matches!(
                    block_on(store.head(&object)),
                    Err(object_store::Error::NotFound { .. })
                ));
            }
        }
    }

    #[test]
    fn destination_accepts_only_account_ids_and_bucket_names() {
        let mut dest = Destination {
            account_id: "a".repeat(32),
            bucket: "prod-backups".into(),
        };
        assert!(dest.valid());
        for bad in ["", "-bucket", "bucket-", "bad/name", "a.b", "UPPER"] {
            dest.bucket = bad.into();
            assert!(!dest.valid());
        }
        dest.bucket = "prod-backups".into();
        dest.account_id = "untrusted.example.org".into();
        assert!(!dest.valid());
    }
}
