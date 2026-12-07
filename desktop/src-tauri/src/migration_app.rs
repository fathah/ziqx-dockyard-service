use super::{active_host, hex_digest, remote, stream::Stream};
use crate::{native, native_task, protocol, Control};
use serde::{Deserialize, Serialize};
use tauri::{AppHandle, State};

#[derive(Deserialize, Serialize)]
pub struct OptionReview {
    service: String,
    image: String,
    token: String,
    #[serde(default)]
    project_env: bool,
}

#[derive(Deserialize, Serialize)]
pub struct Review {
    folder: String,
    present: Vec<String>,
    missing: Vec<String>,
    options: Vec<OptionReview>,
    #[serde(default)]
    blocked: std::collections::BTreeMap<String, String>,
    #[serde(default)]
    prepared: String,
}

fn parse(data: &[u8]) -> Result<Review, String> {
    let plan: Review = serde_json::from_slice(data).map_err(|_| "Invalid container review.")?;
    if !std::path::Path::new(&plan.folder).is_absolute()
        || plan.folder.chars().any(char::is_control)
        || plan
            .present
            .iter()
            .chain(&plan.missing)
            .any(|s| !protocol::service_name(s))
        || plan.blocked.iter().any(|(name, reason)| {
            !plan.missing.contains(name)
                || !matches!(
                    reason.as_str(),
                    "image" | "environment" | "compose" | "storage"
                )
        })
        || plan.options.iter().any(|o| {
            !plan.missing.contains(&o.service)
                || !hex_digest(&o.token)
                || o.image.is_empty()
                || o.image.len() > 512
                || o.image.chars().any(char::is_control)
        })
    {
        return Err("Invalid container review.".into());
    }
    Ok(plan)
}

#[tauri::command]
pub async fn migration_prepare_app(
    app: AppHandle,
    c: State<'_, Control>,
    server_account: String,
    project: String,
    approval: Option<String>,
) -> Result<Review, String> {
    if !protocol::id(&project)
        || !project.starts_with("existing-")
        || approval.as_ref().is_some_and(|v| !hex_digest(v))
    {
        return Err("Choose an existing destination project.".into());
    }
    let _gate = c.server_gate.lock().await;
    let (host, _, lease) = active_host(&c, &server_account).await?;
    native_task(&c, move || {
        let ssh = host.connect(&app)?;
        let plan = parse(&remote(
            &ssh, &host, "app-plan", &[&project], None, 128 << 10, &lease,
        )?)?;
        let Some(token) = approval else {
            return Ok(plan);
        };
        let opt = plan.options.iter().find(|o| o.token == token)
            .ok_or("The project changed. Review the missing service again.")?;
        let message = format!(
            "Create {} on {} ({})?\n\n{}\n{}\n\nDocker will pull the image if needed and create the app container stopped.{}",
            opt.service, host.name, host.identity()?.server_ip, plan.folder, opt.image,
            if opt.project_env { "\nThe Compose service will use the project’s verified .env, as it did in the source release." } else { "" },
        );
        let accepted = native::with_prompt(|| {
            rfd::MessageDialog::new()
                .set_title("Prepare app container")
                .set_description(message)
                .set_buttons(rfd::MessageButtons::OkCancel)
                .show()
        });
        if accepted != rfd::MessageDialogResult::Ok {
            return Err("Preparation cancelled.".into());
        }
        native::authenticate_reason(&format!("Prepare a stopped app container on {}", host.name))?;
        lease.check()?;
        let mut stream = Stream::open(&ssh, &host, "app-prepare", &[&project, &token], &lease)?;
        stream.eof()?;
        let result = parse(&stream.collect(128 << 10)?)?;
        if result.prepared != opt.service || result.folder != plan.folder || !result.present.contains(&opt.service) {
            return Err("Could not verify the prepared app container.".into());
        }
        Ok(result)
    })
    .await
}
