use crate::{
    make_session, native, native_task, profile, read_op, send, servers, session, setup,
    terminal::Lease, Control, Inner, Read, Saved, Session,
};
use serde_json::{json, Value};
use std::{sync::atomic::Ordering, time::Duration};
use tauri::{AppHandle, Manager, State};

pub(super) struct Review {
    plan: setup::Plan,
    source_account: Option<String>,
    generation: u64,
}
impl Review {
    pub(super) fn expired(&self) -> bool {
        self.plan.created.elapsed() > Duration::from_secs(600)
    }
}

fn authorize(inner: &mut Inner, source: Option<&str>) -> Result<Lease, String> {
    let expected = match source {
        Some(account) => {
            let active = session(inner)?;
            active.check_account(account)?;
            active.generation
        }
        None => {
            if session(inner).is_ok() {
                return Err("Use Add server in Manage Servers to set up another VPS.".into());
            }
            inner.generation.load(Ordering::SeqCst)
        }
    };
    Ok(Lease {
        generation: inner.generation.clone(),
        expected,
    })
}

fn focused(app: &AppHandle) -> bool {
    app.get_webview_window("main")
        .is_some_and(|window| window.is_focused().unwrap_or(false))
}

#[tauri::command]
pub(super) async fn setup_inspect(
    app: AppHandle,
    c: State<'_, Control>,
    mut request: setup::Request,
    server_account: Option<String>,
) -> Result<setup::Preview, String> {
    let ip = request.validate()?.to_canonical();
    request.server_ip = ip.to_string();
    let _gate = c.server_gate.lock().await;
    let lease = authorize(&mut *c.inner.lock().await, server_account.as_deref())?;
    let additional = server_account.is_some();
    let handle = app.clone();
    let inspect_lease = lease.clone();
    let plan = native_task(&c, move || {
        native::authenticate()?;
        if additional {
            servers::check_setup_address(ip, request.ssh_port)?;
        } else if servers::enrolled()? {
            return Err(
                "A saved enrollment already exists. Unlock it or resume its installation.".into(),
            );
        }
        inspect_lease.check()?;
        setup::inspect(&handle, request)
    })
    .await?;
    let preview = plan.preview(&setup::binary(&app, "dockyard")?);
    let mut review = c.setup.lock().await;
    lease.check()?;
    if !focused(&app) {
        return Err("Return to Dockyard and inspect the server again.".into());
    }
    *review = Some(Review {
        plan,
        source_account: server_account,
        generation: lease.expected,
    });
    Ok(preview)
}

fn server_id(additional: bool, installation_id: &str) -> String {
    if additional {
        format!("vps-{installation_id}")
    } else {
        "vps-01".into()
    }
}

#[tauri::command]
pub(super) async fn setup_install(
    app: AppHandle,
    c: State<'_, Control>,
    id: String,
    server_account: Option<String>,
) -> Result<Value, String> {
    let _gate = c.server_gate.lock().await;
    let lease = authorize(&mut *c.inner.lock().await, server_account.as_deref())?;
    let review = c
        .setup
        .lock()
        .await
        .take_if(|r| {
            r.plan.id == id && r.source_account == server_account && r.generation == lease.expected
        })
        .ok_or("Setup inspection expired. Connect and inspect again.")?;
    if review.expired() {
        return Err("Setup review expired. Connect and inspect again.".into());
    }
    let plan = review.plan;
    let additional = server_account.is_some();
    let handle = app.clone();
    let install_lease = lease.clone();
    let saved = native_task(&c, move || {
        native::authenticate()?;
        if !additional && servers::enrolled()? {
            return Err("A saved enrollment exists. Resume it instead.".into());
        }
        let review = format!(
            "{}\nUbuntu {} at {}:{}\nSSH fingerprint {}\n\nEnable Compose management with full server privileges. Install Dockyard as a system service and configure its restricted SSH connector. Setup installs missing Docker, Compose and Caddy dependencies and backs up and validates Caddy's configuration. The installation credentials are saved in Keychain before setup begins.",
            plan.request.name, plan.version, plan.request.server_ip, plan.request.ssh_port, plan.host,
        );
        let approved = native::with_prompt(|| {
            rfd::MessageDialog::new()
                .set_title("Review Ubuntu server installation")
                .set_description(review)
                .set_buttons(rfd::MessageButtons::OkCancel)
                .show()
        });
        if approved != rfd::MessageDialogResult::Ok {
            return Err("Installation cancelled.".into());
        }
        let (enrollment, receipt) = setup::material(&handle, &plan, &server_id(additional, &plan.id))?;
        let saved = Saved {
            setup: Some(receipt),
            ..servers::fresh(enrollment)
        };
        install_lease.check()?;
        if additional {
            servers::register(&saved)?;
        } else {
            servers::save(servers::PRIMARY, &saved)?;
        }
        install_lease.check()?;
        let receipt = saved.setup.as_ref().ok_or("Missing installation receipt.")?;
        setup::apply(&handle, &plan.session, receipt, plan.python)?;
        Ok(saved)
    }).await?;
    finish(&app, &c, saved, lease, additional).await
}

#[tauri::command]
pub(super) async fn setup_resume(
    app: AppHandle,
    c: State<'_, Control>,
    server_account: Option<String>,
    setup_id: Option<String>,
) -> Result<Value, String> {
    let _gate = c.server_gate.lock().await;
    let lease = authorize(&mut *c.inner.lock().await, server_account.as_deref())?;
    let additional = server_account.is_some();
    if additional != setup_id.is_some() {
        return Err("Choose the unfinished installation in Manage Servers.".into());
    }
    let handle = app.clone();
    let resume_lease = lease.clone();
    let saved = native_task(&c, move || {
        native::authenticate()?;
        let saved = match setup_id {
            Some(id) => servers::load_additional_setup(&id)?,
            None => servers::load(servers::PRIMARY)?,
        };
        let receipt = saved
            .setup
            .as_ref()
            .ok_or("No unfinished installation is saved.")?;
        if !saved.enrollment.ssh.as_ref().is_some_and(|ssh| {
            ssh.server_ip == receipt.server_ip
                && ssh.port == receipt.ssh_port
                && ssh.host_sha256 == receipt.host_sha256
        }) {
            return Err("The installation receipt belongs to a different SSH server.".into());
        }
        resume_lease.check()?;
        let connection = setup::resume_connection(&handle, receipt)?;
        resume_lease.check()?;
        setup::apply(&handle, &connection, receipt, false)?;
        Ok(saved)
    })
    .await?;
    finish(&app, &c, saved, lease, additional).await
}

async fn finish(
    app: &AppHandle,
    c: &Control,
    saved: Saved,
    lease: Lease,
    additional: bool,
) -> Result<Value, String> {
    let account = if additional {
        saved.enrollment.server_certificate_sha256.clone()
    } else {
        servers::PRIMARY.into()
    };
    let mut installed = make_session(saved, lease.expected, account).await?;
    send(&installed, &read_op(&Read::Projects {})?).await?;
    installed.saved.setup = None;
    installed.persist()?;
    let mut inner = c.inner.lock().await;
    if !lease.valid() || (!additional && !focused(app)) {
        return Err(
            "Setup completed and was saved. Return to Dockyard to view your servers.".into(),
        );
    }
    Ok(publish(&mut inner, installed, additional))
}

fn publish(inner: &mut Inner, installed: Session, additional: bool) -> Value {
    if additional {
        return json!({ "added_server": installed.account });
    }
    let p = profile(&installed.saved.enrollment);
    let result = json!({"unlocked":true,"profile":p,"jobs":installed.saved.jobs,"server_account":installed.account});
    inner.profile = Some(p);
    inner.session = Some(installed);
    result
}

#[tauri::command]
pub(super) async fn setup_cancel(c: State<'_, Control>, id: Option<String>) -> Result<(), String> {
    c.setup.lock().await.take_if(|r| match id {
        Some(ref id) => r.plan.id == *id,
        None => r.source_account.is_none(),
    });
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::transport_tests::read_test_control;

    #[test]
    fn adding_a_verified_server_preserves_the_unlocked_workspace_and_its_jobs() {
        tauri::async_runtime::block_on(async {
            for account in [servers::PRIMARY.to_owned(), "c".repeat(64)] {
                let c = read_test_control().await;
                let mut inner = c.inner.lock().await;
                let active = session(&mut inner).unwrap();
                active.account = account.clone();
                active.saved.jobs.push("source-job".into());
                inner.profile = Some(profile(&active.saved.enrollment));
                assert!(authorize(&mut inner, None).is_err());
                assert!(authorize(&mut inner, Some("another-account")).is_err());
                let lease = authorize(&mut inner, Some(&account)).unwrap();
                let target = read_test_control().await;
                let mut installed = target.inner.lock().await.session.take().unwrap();
                installed.account = "b".repeat(64);
                installed.saved.enrollment.server_certificate_sha256 = installed.account.clone();
                installed.saved.enrollment.server_id =
                    server_id(true, &uuid::Uuid::new_v4().simple().to_string());
                assert!(!servers::same_server(
                    inner.profile.as_ref().unwrap(),
                    &profile(&installed.saved.enrollment)
                ));
                let receipt = publish(&mut inner, installed, true);
                assert_eq!(receipt, json!({ "added_server": "b".repeat(64) }));
                assert_eq!(inner.profile.as_ref().unwrap().server_id, "vps-01");
                let active = session(&mut inner).unwrap();
                assert_eq!(active.account, account);
                assert_eq!(active.saved.jobs, ["source-job"]);
                assert!(lease.valid());
                c.generation.fetch_add(1, Ordering::SeqCst);
                assert!(authorize(&mut inner, Some(&account)).is_err());
            }
        });
    }
}
