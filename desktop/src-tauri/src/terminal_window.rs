use crate::{session, terminal::Handle, Control};
use serde::{Deserialize, Serialize};
use std::sync::atomic::Ordering;
use tauri::{
    AppHandle, Emitter, EventTarget, Manager, State, WebviewUrl, WebviewWindow,
    WebviewWindowBuilder,
};

#[derive(Clone, Deserialize, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct ShellRequest {
    compose_project: String,
    compose_service: Option<String>,
    service: String,
    nonce: u64,
}

#[derive(Clone, Serialize)]
pub struct Context {
    #[serde(skip)]
    label: String,
    #[serde(skip)]
    generation: u64,
    server: Option<String>,
    request: Option<ShellRequest>,
}

#[derive(Default)]
pub struct Workspace {
    window: Option<Context>,
    pub handle: Option<Handle>,
}

impl Workspace {
    fn open(
        &mut self,
        generation: u64,
        server: Option<String>,
        request: Option<ShellRequest>,
    ) -> String {
        let ctx = self.window.get_or_insert_with(|| Context {
            label: format!("terminal-{}", uuid::Uuid::new_v4()),
            generation,
            server,
            request: None,
        });
        if let Some(request) = request {
            ctx.request = Some(request);
        }
        ctx.label.clone()
    }

    pub fn context(&self, label: &str, generation: u64) -> Result<&Context, String> {
        self.window
            .as_ref()
            .filter(|ctx| ctx.label == label && ctx.generation == generation)
            .ok_or_else(|| {
                "This terminal window is closed. Open Terminal from the workspace.".into()
            })
    }

    pub fn closed(&mut self, label: &str) {
        if self.window.as_ref().is_some_and(|ctx| ctx.label == label) {
            self.window = None;
            self.handle.take();
        }
    }
}

pub fn retire_stale(c: &Control, app: &AppHandle) {
    let stale = {
        let mut terminal = c.terminal.lock().expect("terminal poisoned");
        let generation = c.generation.load(Ordering::SeqCst);
        let stale = terminal
            .window
            .as_ref()
            .filter(|ctx| ctx.generation != generation)
            .map(|ctx| ctx.label.clone());
        if let Some(label) = &stale {
            terminal.closed(label);
        }
        stale
    };
    if let Some(window) = stale.and_then(|label| app.get_webview_window(&label)) {
        // Drop scrollback as well as the native connection on lock or switch.
        if window.destroy().is_err() {
            let _ = window.hide();
        }
    }
}

#[tauri::command]
pub async fn open_terminal_window(
    app: AppHandle,
    c: State<'_, Control>,
    account: String,
    request: Option<ShellRequest>,
) -> Result<(), String> {
    // Serialize launcher clicks independently of long-running migration jobs.
    let _gate = c.terminal_open_gate.lock().await;
    let (generation, address, name) = {
        let mut inner = c.inner.lock().await;
        let active = session(&mut inner)?;
        active.check_account(&account)?;
        let enrollment = &active.saved.enrollment;
        (
            active.generation,
            enrollment.ssh.as_ref().map(|ssh| ssh.server_ip.clone()),
            enrollment.name.clone(),
        )
    };
    retire_stale(&c, &app);
    let changed = request.is_some();
    let label = {
        let mut terminal = c.terminal.lock().expect("terminal poisoned");
        c.check_generation(generation)?;
        terminal.open(generation, address, request)
    };
    let existing = app.get_webview_window(&label);
    let window = if let Some(window) = existing {
        window.unminimize().map_err(|e| e.to_string())?;
        window.show().map_err(|e| e.to_string())?;
        window.set_focus().map_err(|e| e.to_string())?;
        if changed {
            app.emit_to(
                EventTarget::webview_window(&label),
                "terminal-target-changed",
                (),
            )
            .map_err(|e| e.to_string())?;
        }
        window
    } else {
        WebviewWindowBuilder::new(&app, &label, WebviewUrl::App("index.html".into()))
            .title(format!("Terminal — {name}"))
            .inner_size(960., 620.)
            .min_inner_size(540., 320.)
            .focused(true)
            .on_navigation(crate::local_navigation)
            .on_new_window(|_, _| tauri::webview::NewWindowResponse::Deny)
            .build()
            .map_err(|error| {
                c.terminal.lock().expect("terminal poisoned").closed(&label);
                format!("Could not open the terminal window: {error}")
            })?
    };
    if c.check_generation(generation).is_err() {
        let _ = window.destroy();
        return Err("SESSION_LOCKED".into());
    }
    Ok(())
}

#[tauri::command]
pub fn terminal_window_context(
    window: WebviewWindow,
    c: State<'_, Control>,
) -> Result<Context, String> {
    c.terminal
        .lock()
        .expect("terminal poisoned")
        .context(window.label(), c.generation.load(Ordering::SeqCst))
        .cloned()
}

#[cfg(test)]
mod tests {
    use super::*;
    #[test]
    fn refocus_preserves_target_and_closed_windows_cannot_attach_again() {
        let mut state = Workspace::default();
        let target = ShellRequest {
            compose_project: "shop".into(),
            compose_service: Some("web-green".into()),
            service: "web".into(),
            nonce: 1,
        };
        let first = state.open(3, Some("192.0.2.1".into()), Some(target));
        assert_eq!(state.open(3, None, None), first);
        let context = state.context(&first, 3).unwrap();
        assert_eq!(context.request.as_ref().unwrap().service, "web");
        assert_eq!(context.server.as_deref(), Some("192.0.2.1"));
        assert!(state.context(&first, 4).is_err());
        state.closed(&first);
        let next = state.open(4, Some("192.0.2.2".into()), None);
        assert_ne!(first, next);
        state.closed(&first);
        assert!(state.context(&first, 4).is_err());
        assert!(state.context(&next, 4).unwrap().request.is_none());
    }
}
