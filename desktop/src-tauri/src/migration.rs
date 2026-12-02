use crate::{
    make_session, native, native_task, profile, read_api_with, read_op, select_enrollment, send,
    send_request, session, Control, Enrollment, Profile, Read, Saved, Session,
};
use serde_json::{json, Value};
use std::{sync::atomic::Ordering, time::Duration};
use tauri::State;
use zeroize::Zeroizing;

const SERVICE: &str = "com.ziqx.dockyard.migration-destination.v1";

async fn source(c: &Control) -> Result<(u64, Profile), String> {
    let mut inner = c.inner.lock().await;
    let source = session(&mut inner)?;
    Ok((source.generation, profile(&source.saved.enrollment)))
}

fn check_generation(c: &Control, expected: u64) -> Result<(), String> {
    if c.generation.load(Ordering::SeqCst) != expected {
        return Err("SESSION_LOCKED".into());
    }
    Ok(())
}

fn distinct_destination(source: &Profile, destination: &Profile) -> Result<(), String> {
    if source.server_id == destination.server_id
        || source.server_certificate_sha256 == destination.server_certificate_sha256
        || (source.server_ip.is_some()
            && source.server_ip == destination.server_ip
            && source.ssh_port == destination.ssh_port)
    {
        return Err("Select a different Dockyard server with its own unique server ID.".into());
    }
    Ok(())
}

async fn load(source: &Profile) -> Result<Option<Enrollment>, String> {
    let account = source.server_certificate_sha256.clone();
    let enrollment = crate::blocking_task(move || {
        native::credential_load(SERVICE, &account)?
            .map(|bytes| {
                serde_json::from_slice::<Enrollment>(&bytes)
                    .map_err(|_| "The saved migration destination is invalid.".into())
            })
            .transpose()
    })
    .await?;
    if let Some(enrollment) = &enrollment {
        distinct_destination(source, &profile(enrollment))?;
    }
    Ok(enrollment)
}

async fn connect(enrollment: Enrollment, generation: u64) -> Result<Session, String> {
    make_session(
        Saved {
            enrollment,
            pending: None,
            jobs: vec![],
            setup: None,
        },
        generation,
    )
    .await
}

fn verify_server(value: &Value, expected: &str) -> Result<(), String> {
    if value.get("server_id").and_then(Value::as_str) != Some(expected) {
        return Err("The migration report does not match the enrolled server.".into());
    }
    Ok(())
}

fn endpoint_error(server: &str, error: String) -> String {
    if error.starts_with("HTTP_404") && !error.contains("PROJECT_NOT_FOUND") {
        format!("The {server} needs a Dockyard build with migration preflight support.")
    } else {
        format!("{server}: {error}")
    }
}

#[tauri::command]
pub async fn migration_destination(c: State<'_, Control>) -> Result<Option<Profile>, String> {
    let (generation, source) = source(&c).await?;
    let destination = load(&source).await?.as_ref().map(profile);
    check_generation(&c, generation)?;
    Ok(destination)
}

#[tauri::command]
pub async fn migration_connect(c: State<'_, Control>) -> Result<Profile, String> {
    let (generation, source) = source(&c).await?;
    let enrollment = native_task(&c, || {
        native::authenticate_reason("Connect a destination server for migration preflight")?;
        select_enrollment("Select the destination Dockyard enrollment")
    })
    .await?;
    check_generation(&c, generation)?;
    let destination = profile(&enrollment);
    distinct_destination(&source, &destination)?;
    let connection = connect(enrollment, generation).await?;
    check_generation(&c, generation)?;
    let read = Read::MigrationDestination {
        folder: "migration-preflight".into(),
    };
    let report = send(&connection, &read_op(&read)?)
        .await
        .map_err(|error| endpoint_error("Destination", error))?;
    verify_server(&report, &destination.server_id)?;
    check_generation(&c, generation)?;
    let account = source.server_certificate_sha256;
    let bytes = Zeroizing::new(
        serde_json::to_vec(&connection.saved.enrollment)
            .map_err(|_| "Could not save the destination enrollment")?,
    );
    let current = c.generation.clone();
    native_task(&c, move || {
        if current.load(Ordering::SeqCst) != generation {
            return Err("SESSION_LOCKED".into());
        }
        native::credential_save(SERVICE, &account, &bytes)
    })
    .await?;
    check_generation(&c, generation)?;
    Ok(destination)
}

#[tauri::command]
pub async fn migration_preflight(
    c: State<'_, Control>,
    project: String,
    destination_pin: String,
) -> Result<Value, String> {
    tokio::time::timeout(Duration::from_secs(55), async {
        let (generation, source) = source(&c).await?;
        let enrollment = load(&source)
            .await?
            .ok_or("Connect a migration destination first.")?;
        if enrollment.server_certificate_sha256 != destination_pin {
            return Err(
                "The migration destination changed. Review the server and try again.".into(),
            );
        }
        check_generation(&c, generation)?;
        let source_report = read_api_with(
            &c,
            Read::MigrationSource { project },
            |request, op| async move { send_request(request, &op).await },
        )
        .await
        .map_err(|error| endpoint_error("Source", error))?;
        verify_server(&source_report, &source.server_id)?;
        let folder = source_report
            .get("folder")
            .and_then(Value::as_str)
            .ok_or("The source did not return the project folder.")?;
        check_generation(&c, generation)?;
        let read = Read::MigrationDestination {
            folder: folder.into(),
        };
        let operation = read_op(&read)?;
        let destination = connect(enrollment, generation).await?;
        check_generation(&c, generation)?;
        let destination_report = send(&destination, &operation)
            .await
            .map_err(|error| endpoint_error("Destination", error))?;
        verify_server(&destination_report, &destination.saved.enrollment.server_id)?;
        check_generation(&c, generation)?;
        Ok(json!({"source": source_report, "destination": destination_report}))
    })
    .await
    .map_err(|_| {
        "Migration preflight timed out. Try again after checking both servers.".to_string()
    })?
}
