use crate::{
    blocking_task, make_session, profile, read_api_with, read_op, send, send_request, servers,
    session, Control, Read,
};
use serde_json::{json, Value};
use std::time::Duration;
use tauri::State;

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
pub async fn migration_preflight(
    c: State<'_, Control>,
    project: String,
    destination_id: String,
) -> Result<Value, String> {
    tokio::time::timeout(Duration::from_secs(55), async {
        let (generation, source, source_id) = {
            let mut inner = c.inner.lock().await;
            let active = session(&mut inner)?;
            (
                active.generation,
                profile(&active.saved.enrollment),
                active.account.clone(),
            )
        };
        if destination_id == source_id {
            return Err("Choose a different saved server for migration.".into());
        }
        let target = destination_id.clone();
        let saved = blocking_task(move || servers::load(&target)).await?;
        if servers::same_server(&source, &profile(&saved.enrollment)) {
            return Err("Choose a different saved server for migration.".into());
        }
        if saved.setup.is_some() {
            return Err("Finish setting up the destination server before migration.".into());
        }
        c.check_generation(generation)?;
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
        c.check_generation(generation)?;
        let read = Read::MigrationDestination {
            folder: folder.into(),
        };
        let operation = read_op(&read)?;
        let destination = make_session(saved, generation, destination_id).await?;
        c.check_generation(generation)?;
        let destination_report = send(&destination, &operation)
            .await
            .map_err(|error| endpoint_error("Destination", error))?;
        verify_server(&destination_report, &destination.saved.enrollment.server_id)?;
        c.check_generation(generation)?;
        Ok(json!({"source": source_report, "destination": destination_report}))
    })
    .await
    .map_err(|_| {
        "Migration preflight timed out. Try again after checking both servers.".to_string()
    })?
}
