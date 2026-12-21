use std::sync::atomic::{AtomicU64, AtomicUsize, Ordering};
// Serialize actual native dialogs, never the SSH/HTTP work around them.
static PROMPT_GATE: std::sync::Mutex<()> = std::sync::Mutex::new(());
static PROMPT_DEPTH: AtomicUsize = AtomicUsize::new(0);
static PROMPT_EPOCH: AtomicU64 = AtomicU64::new(0);
struct PromptScope {
    _gate: std::sync::MutexGuard<'static, ()>,
}
impl PromptScope {
    fn new() -> Self {
        let gate = PROMPT_GATE.lock().unwrap_or_else(|e| e.into_inner());
        PROMPT_DEPTH.fetch_add(1, Ordering::SeqCst);
        Self { _gate: gate }
    }
}
impl Drop for PromptScope {
    fn drop(&mut self) {
        PROMPT_EPOCH.fetch_add(1, Ordering::SeqCst);
        PROMPT_DEPTH.fetch_sub(1, Ordering::SeqCst);
    }
}
pub fn prompt_state() -> (bool, u64) {
    (
        PROMPT_DEPTH.load(Ordering::SeqCst) > 0,
        PROMPT_EPOCH.load(Ordering::SeqCst),
    )
}
pub fn with_prompt<T>(task: impl FnOnce() -> T) -> T {
    let _scope = PromptScope::new();
    task()
}

use zeroize::Zeroizing;
const SERVICE: &str = "com.ziqx.dockyard.enrollment.v1";
const ACCOUNT: &str = "primary";

static CREDENTIALS: std::sync::OnceLock<std::sync::Mutex<crate::credential_cache::CredentialCache>> = std::sync::OnceLock::new();
fn cache() -> &'static std::sync::Mutex<crate::credential_cache::CredentialCache> {
    CREDENTIALS.get_or_init(Default::default)
}

use sha2::{Digest, Sha256};
use std::{ptr::{null, null_mut}, sync::atomic::AtomicIsize};
use windows_sys::Win32::{
    Foundation::{ERROR_FILE_NOT_FOUND, ERROR_SUCCESS, LocalFree},
    Security::{Credentials::CREDUI_INFOW, Cryptography::{CryptProtectData, CryptUnprotectData, CRYPT_INTEGER_BLOB, CRYPTPROTECT_UI_FORBIDDEN}},
    System::Registry::*,
    UI::WindowsAndMessaging::{GetForegroundWindow, GetWindowThreadProcessId},
};
const STORE: &str = "Software\\Ziqx\\Dockyard\\Credentials.v1";
const MAX_CREDENTIAL: usize = 16 * 1024 * 1024;
static MAIN_WINDOW: AtomicIsize = AtomicIsize::new(0);
pub fn set_main_window(window: isize) { MAIN_WINDOW.store(window, Ordering::SeqCst); }

fn wide(value: &str) -> Vec<u16> { value.encode_utf16().chain(Some(0)).collect() }
fn credential_id(service: &str, account: &str) -> [u8; 32] {
    let mut h = Sha256::new();
    h.update((service.len() as u64).to_le_bytes());
    h.update(service.as_bytes());
    h.update(account.as_bytes());
    h.finalize().into()
}
fn value_name(id: &[u8; 32]) -> Vec<u16> { wide(&hex::encode(id)) }
fn registry_size(id: &[u8; 32]) -> Result<Option<u32>, String> {
    let mut size = 0;
    let status = unsafe { RegGetValueW(HKEY_CURRENT_USER, wide(STORE).as_ptr(), value_name(id).as_ptr(), RRF_RT_REG_BINARY, null_mut(), null_mut(), &mut size) };
    match status {
        ERROR_FILE_NOT_FOUND => Ok(None),
        ERROR_SUCCESS if size > 0 && size as usize <= MAX_CREDENTIAL => Ok(Some(size)),
        _ => Err("Cannot inspect saved Windows credential".into()),
    }
}
// DPAPI uses the current Windows user, never LocalMachine. Entropy binds a
// ciphertext to its precise service/account so records cannot be swapped.
fn crypt(data: &[u8], id: &[u8; 32], protect: bool) -> Result<Zeroizing<Vec<u8>>, String> {
    if data.len() > MAX_CREDENTIAL { return Err("Credential is too large".into()); }
    let input = CRYPT_INTEGER_BLOB { cbData: data.len() as u32, pbData: data.as_ptr() as *mut u8 };
    let entropy = CRYPT_INTEGER_BLOB { cbData: id.len() as u32, pbData: id.as_ptr() as *mut u8 };
    let mut output = CRYPT_INTEGER_BLOB { cbData: 0, pbData: null_mut() };
    unsafe {
        let ok = if protect {
            CryptProtectData(&input, null(), &entropy, null(), null(), CRYPTPROTECT_UI_FORBIDDEN, &mut output)
        } else {
            CryptUnprotectData(&input, null_mut(), &entropy, null(), null(), CRYPTPROTECT_UI_FORBIDDEN, &mut output)
        };
        if ok == 0 || output.pbData.is_null() { return Err("Windows credential encryption failed".into()); }
        let slice = std::slice::from_raw_parts_mut(output.pbData, output.cbData as usize);
        let result = Zeroizing::new(slice.to_vec());
        use zeroize::Zeroize;
        slice.zeroize();
        LocalFree(output.pbData.cast());
        if result.len() > MAX_CREDENTIAL { return Err("Credential is too large".into()); }
        Ok(result)
    }
}
pub fn credential_load(service: &str, account: &str) -> Result<Option<Zeroizing<Vec<u8>>>, String> {
    cache().lock().map_err(|_| "Credential cache unavailable")?.read(service, account, || {
        let id = credential_id(service, account);
        let Some(mut size) = registry_size(&id)? else { return Ok(None); };
        let mut data = Zeroizing::new(vec![0; size as usize]);
        let status = unsafe { RegGetValueW(HKEY_CURRENT_USER, wide(STORE).as_ptr(), value_name(&id).as_ptr(), RRF_RT_REG_BINARY, null_mut(), data.as_mut_ptr().cast(), &mut size) };
        if status != ERROR_SUCCESS { return Err("Cannot read saved Windows credential".into()); }
        data.truncate(size as usize);
        crypt(&data, &id, false).map(Some)
    })
}
pub fn credential_save(service: &str, account: &str, data: &[u8]) -> Result<(), String> {
    let mut values = cache().lock().map_err(|_| "Credential cache unavailable")?;
    let id = credential_id(service, account);
    let ciphertext = crypt(data, &id, true)?;
    let mut key = null_mut();
    let status = unsafe { RegCreateKeyExW(HKEY_CURRENT_USER, wide(STORE).as_ptr(), 0, null(), REG_OPTION_NON_VOLATILE, KEY_SET_VALUE, null(), &mut key, null_mut()) };
    if status != ERROR_SUCCESS { return Err("Cannot open Windows credential storage".into()); }
    let status = unsafe {
        let status = RegSetValueExW(key, value_name(&id).as_ptr(), 0, REG_BINARY, ciphertext.as_ptr(), ciphertext.len() as u32);
        let flush = if status == ERROR_SUCCESS { RegFlushKey(key) } else { status };
        RegCloseKey(key);
        flush
    };
    if status != ERROR_SUCCESS { return Err("Cannot persist Windows credential".into()); }
    values.set(service, account, Some(Zeroizing::new(data.to_vec())));
    Ok(())
}
fn credential_delete(service: &str, account: &str) -> Result<(), String> {
    let mut values = cache().lock().map_err(|_| "Credential cache unavailable")?;
    let id = credential_id(service, account);
    let status = unsafe { RegDeleteKeyValueW(HKEY_CURRENT_USER, wide(STORE).as_ptr(), value_name(&id).as_ptr()) };
    if status != ERROR_SUCCESS && status != ERROR_FILE_NOT_FOUND { return Err("Cannot remove saved Windows credential".into()); }
    values.set(service, account, None);
    Ok(())
}
pub fn clear_credential_cache() {
    clear_authentication();
    if let Ok(mut values) = cache().try_lock() { values.clear(); }
}
pub fn enrollment_exists() -> Result<bool, String> {
    registry_size(&credential_id(SERVICE, ACCOUNT)).map(|value| value.is_some())
}
pub fn load() -> Result<Zeroizing<Vec<u8>>, String> { load_optional()?.ok_or("No saved enrollment".into()) }
pub fn load_optional() -> Result<Option<Zeroizing<Vec<u8>>>, String> { credential_load(SERVICE, ACCOUNT) }
pub fn save(data: &[u8]) -> Result<(), String> { credential_save(SERVICE, ACCOUNT, data) }
pub fn delete() -> Result<(), String> { credential_delete(SERVICE, ACCOUNT) }
pub fn authenticate() -> Result<(), String> {
    authenticate_reason("Unlock Dockyard to manage your VPS")
}
static AUTHENTICATION: std::sync::OnceLock<std::sync::Mutex<crate::auth_window::AuthWindow>> = std::sync::OnceLock::new();
fn authentication() -> &'static std::sync::Mutex<crate::auth_window::AuthWindow> {
    AUTHENTICATION.get_or_init(Default::default)
}
pub fn clear_authentication() {
    authentication().lock().unwrap_or_else(|e| e.into_inner()).clear();
}
pub fn authenticate_reason(reason_text: &str) -> Result<(), String> {
    use std::time::{Instant, SystemTime};
    // Check reuse after waiting: a preceding authentication may have just
    // approved this action, so concurrent requests need only one Windows Hello.
    let _prompt = PromptScope::new();
    let epoch = authentication().lock().map_err(|_| "Authentication unavailable")?
        .begin(Instant::now(), SystemTime::now());
    let Some(epoch) = epoch else { return Ok(()); };
    let result = authenticate_fresh(reason_text);
    let current = authentication().lock().map_err(|_| "Authentication unavailable")?
        .complete(epoch, result.is_ok(), Instant::now(), SystemTime::now());
    if !current { return Err("SESSION_LOCKED".into()); }
    result
}

fn authenticate_fresh(reason_text: &str) -> Result<(), String> {
    use windows::{core::{factory, HSTRING}, Security::Credentials::UI::{UserConsentVerifier, UserConsentVerificationResult, UserConsentVerifierAvailability}, Win32::{Foundation::HWND, System::WinRT::{RoInitialize, RoUninitialize, RO_INIT_MULTITHREADED, IUserConsentVerifierInterop}}};
    use windows_future::IAsyncOperation;
    let hwnd = MAIN_WINDOW.load(Ordering::SeqCst);
    if hwnd == 0 { return Err("Dockyard window unavailable".into()); }
    // A dedicated MTA thread avoids blocking the native UI/STA while prompting.
    let reason = reason_text.to_owned();
    std::thread::spawn(move || {
        unsafe { RoInitialize(RO_INIT_MULTITHREADED) }.map_err(|_| "Windows Hello initialization failed")?;
        struct Apartment;
        impl Drop for Apartment { fn drop(&mut self) { unsafe { RoUninitialize() } } }
        let _apartment = Apartment;
        let available = UserConsentVerifier::CheckAvailabilityAsync().and_then(|op| op.join()).map_err(|_| "Cannot check Windows Hello")?;
        if available != UserConsentVerifierAvailability::Available {
            return Err("Windows Hello is unavailable. Set up a PIN, fingerprint or face in Windows Settings → Accounts → Sign-in options.".into());
        }
        let interop = factory::<UserConsentVerifier, IUserConsentVerifierInterop>().map_err(|_| "Windows Hello requires a supported Windows 11 desktop")?;
        let op: IAsyncOperation<UserConsentVerificationResult> = unsafe { interop.RequestVerificationForWindowAsync(HWND(hwnd as *mut _), &HSTRING::from(reason.as_str())) }.map_err(|_| "Cannot open Windows Hello")?;
        let (tx, rx) = std::sync::mpsc::channel();
        op.when(move |result| { let _ = tx.send(result); }).map_err(|_| "Cannot wait for Windows Hello")?;
        let result = match rx.recv_timeout(std::time::Duration::from_secs(120)) {
            Ok(result) => result.map_err(|_| "Windows Hello verification failed")?,
            Err(_) => { let _ = op.Cancel(); return Err("Windows Hello timed out. Dockyard remains locked.".into()); }
        };
        if result != UserConsentVerificationResult::Verified {
            return Err("Windows Hello was denied or cancelled. Dockyard remains locked.".into());
        }
        Ok(())
    }).join().map_err(|_| "Windows Hello worker failed")?
}
pub fn terminal_password(app: &tauri::AppHandle, server: String, remember: bool) -> Result<Zeroizing<String>, String> {
    let purpose = if remember { "Saved only after successful SSH authentication in Windows encrypted credential storage." } else { "Kept only in memory during this run." };
    secure_prompt(app, "Connect to your Ubuntu server", format!("Root SSH password for {server}. {purpose} This grants full server access."), "root")
}
pub fn cloudflare_token(app: &tauri::AppHandle) -> Result<Zeroizing<String>, String> {
    secure_prompt(app, "Connect Cloudflare", "Enter the Cloudflare user API token with Zone Read and DNS Edit permissions in the password field.".into(), "Cloudflare API token")
}
// Legacy generic CredUI is deliberately used for the remote password/token,
// not Windows Hello: it must return text from a masked native field and never save it.
#[link(name = "credui")]
extern "system" {
    fn CredUIPromptForCredentialsW(info: *const CREDUI_INFOW, target: *const u16, context: *mut std::ffi::c_void, auth_error: u32, username: *mut u16, username_len: u32, password: *mut u16, password_len: u32, save: *mut i32, flags: u32) -> u32;
}
const CREDUI_GENERIC_NO_SAVE: u32 = 0x40000 | 0x80 | 0x2 | 0x100000;
fn secure_prompt(app: &tauri::AppHandle, title: &'static str, detail: String, username: &'static str) -> Result<Zeroizing<String>, String> {
    let _prompt = PromptScope::new();
    let (tx, rx) = std::sync::mpsc::channel();
    app.run_on_main_thread(move || {
        let title = wide(title);
        let detail = wide(&detail);
        let target = wide("Dockyard (not a Windows account password)");
        let mut name = vec![0u16; 514];
        let u = wide(username);
        name[..u.len()].copy_from_slice(&u);
        let mut password = Zeroizing::new(vec![0u16; 257]);
        let mut save = 0;
        let info = CREDUI_INFOW { cbSize: std::mem::size_of::<CREDUI_INFOW>() as u32, hwndParent: MAIN_WINDOW.load(Ordering::SeqCst) as *mut _, pszMessageText: detail.as_ptr(), pszCaptionText: title.as_ptr(), hbmBanner: null_mut() };
        let status = unsafe { CredUIPromptForCredentialsW(&info, target.as_ptr(), null_mut(), 0, name.as_mut_ptr(), name.len() as u32, password.as_mut_ptr(), password.len() as u32, &mut save, CREDUI_GENERIC_NO_SAVE) };
        let result = if status != ERROR_SUCCESS { Err("Connection cancelled or native prompt unavailable".into()) } else {
            let end = password.iter().position(|&x| x == 0).unwrap_or(password.len());
            String::from_utf16(&password[..end]).map(Zeroizing::new).map_err(|_| "Invalid password")
                .and_then(|secret| if secret.is_empty() || secret.len() > 1024 { Err("Enter a value accepted by the Windows credential prompt (up to 256 characters)") } else { Ok(secret) }).map_err(str::to_owned)
        };
        let _ = tx.send(result);
    }).map_err(|_| "Cannot open native credential prompt")?;
    rx.recv().map_err(|_| "Native credential prompt failed")?
}
// Separate from enrollment: scoped to the pinned endpoint, encrypted for the current Windows user.
const ROOT_SERVICE: &str = "com.ziqx.dockyard.root-ssh.v1";
pub fn terminal_load(account: &str) -> Result<Option<Zeroizing<Vec<u8>>>, String> {
    credential_load(ROOT_SERVICE, account)
}
pub fn terminal_save(account: &str, password: &[u8]) -> Result<(), String> {
    credential_save(ROOT_SERVICE, account, password)
}
pub fn terminal_remember_for_run(account: &str, password: &[u8]) -> Result<(), String> {
    cache().lock().map_err(|_| "Credential cache unavailable")?.set(ROOT_SERVICE, account, Some(Zeroizing::new(password.to_vec())));
    Ok(())
}
pub fn terminal_invalidate(account: &str) {
    if let Ok(mut values) = cache().lock() { values.set(ROOT_SERVICE, account, None); }
}
pub fn terminal_delete(account: &str) -> Result<(), String> { credential_delete(ROOT_SERVICE, account) }
pub fn root_credential(app: &tauri::AppHandle, server: String, account: &str, remember: bool) -> Result<Zeroizing<String>, String> {
    if let Some(bytes) = terminal_load(account)? {
        if bytes.is_empty() || bytes.len() > 1024 { return Err("Saved root password is invalid; forget it in Terminal".into()); }
        return Ok(Zeroizing::new(std::str::from_utf8(&bytes).map_err(|_| "Saved root password is invalid")?.to_owned()));
    }
    terminal_password(app, server, remember)
}


pub fn app_is_active() -> bool {
    let mut pid = 0;
    unsafe { GetWindowThreadProcessId(GetForegroundWindow(), &mut pid); }
    pid == std::process::id()
}

#[cfg(test)]
mod tests {
    use super::*;
    #[test]
    fn credential_ids_are_scoped() {
        assert_ne!(credential_id("ab", "c"), credential_id("a", "bc"));
        assert_ne!(credential_id("ssh", "host-a"), credential_id("ssh", "host-b"));
    }
    #[test]
    fn dpapi_roundtrip_and_rejects_wrong_account() {
        let id = credential_id("test", "a");
        let plaintext = b"test-only credential";
        let encrypted = crypt(plaintext, &id, true).unwrap();
        assert_ne!(&**encrypted, plaintext);
        assert_eq!(&**crypt(&encrypted, &id, false).unwrap(), plaintext);
        assert!(crypt(&encrypted, &credential_id("test", "b"), false).is_err());
    }
}
