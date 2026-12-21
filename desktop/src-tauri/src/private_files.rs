//! Read selected input through one checked handle. Secrets never go through the webview.
use std::{fs::{File, OpenOptions}, path::Path};

#[cfg(unix)]
pub fn open(path: &Path, private: bool, limit: u64) -> Result<File, String> {
    use std::os::unix::fs::{MetadataExt, OpenOptionsExt};
    let file = OpenOptions::new().read(true).custom_flags(libc::O_NOFOLLOW | libc::O_NONBLOCK)
        .open(path).map_err(|_| "Cannot open selected file")?;
    let meta = file.metadata().map_err(|_| "Cannot inspect selected file")?;
    if !meta.is_file() || meta.len() > limit ||
        (private && (meta.uid() != unsafe { libc::geteuid() } || meta.mode() & 0o077 != 0)) {
        return Err("Choose a regular file within the size limit; private files must be owned by you and chmod 600".into());
    }
    Ok(file)
}

#[cfg(windows)]
pub fn open(path: &Path, private: bool, limit: u64) -> Result<File, String> {
    use std::os::windows::fs::{MetadataExt, OpenOptionsExt};
    use windows_sys::Win32::Storage::FileSystem::{FILE_FLAG_OPEN_REPARSE_POINT, FILE_ATTRIBUTE_REPARSE_POINT, FILE_SHARE_READ};
    let file = OpenOptions::new().read(true).share_mode(FILE_SHARE_READ).custom_flags(FILE_FLAG_OPEN_REPARSE_POINT)
        .open(path).map_err(|_| "Cannot open selected file")?;
    let meta = file.metadata().map_err(|_| "Cannot inspect selected file")?;
    if !meta.is_file() || meta.len() > limit || meta.file_attributes() & FILE_ATTRIBUTE_REPARSE_POINT != 0 {
        return Err("Choose a regular file, not a reparse point, within the size limit".into());
    }
    if private { check_private_acl(&file)?; }
    Ok(file)
}

#[cfg(windows)]
fn check_private_acl(file: &File) -> Result<(), String> {
    use std::{os::windows::io::AsRawHandle, ptr::null_mut};
    use windows_sys::Win32::{
        Foundation::{CloseHandle, LocalFree, ERROR_SUCCESS, HANDLE},
        Security::{*, Authorization::{GetSecurityInfo, SE_FILE_OBJECT}},
        System::Threading::{GetCurrentProcess, OpenProcessToken},
    };
    unsafe {
        let mut token = null_mut();
        if OpenProcessToken(GetCurrentProcess(), TOKEN_QUERY, &mut token) == 0 { return Err("Cannot query current user".into()); }
        struct Token(HANDLE);
        impl Drop for Token { fn drop(&mut self) { unsafe { CloseHandle(self.0); } } }
        let _token = Token(token);
        let mut size = 0;
        GetTokenInformation(token, TokenUser, null_mut(), 0, &mut size);
        if size == 0 || size > 65536 { return Err("Cannot query current user SID".into()); }
        let mut buffer = vec![0usize; (size as usize).div_ceil(std::mem::size_of::<usize>())];
        if GetTokenInformation(token, TokenUser, buffer.as_mut_ptr().cast(), size, &mut size) == 0 { return Err("Cannot query current user SID".into()); }
        let user = (*buffer.as_ptr().cast::<TOKEN_USER>()).User.Sid;
        let mut owner = null_mut();
        let mut dacl = null_mut();
        let mut descriptor = null_mut();
        if GetSecurityInfo(file.as_raw_handle(), SE_FILE_OBJECT, OWNER_SECURITY_INFORMATION | DACL_SECURITY_INFORMATION,
            &mut owner, null_mut(), &mut dacl, null_mut(), &mut descriptor) != ERROR_SUCCESS {
            return Err("Cannot inspect Windows file permissions".into());
        }
        struct Descriptor(PSECURITY_DESCRIPTOR);
        impl Drop for Descriptor { fn drop(&mut self) { unsafe { LocalFree(self.0.cast()); } } }
        let _descriptor = Descriptor(descriptor);
        if owner.is_null() || user.is_null() || EqualSid(owner, user) == 0 || dacl.is_null() {
            return Err("Private file must be owned by your Windows account and have a restricted ACL".into());
        }
        for i in 0..u32::from((*dacl).AceCount) {
            let mut ace = null_mut();
            if GetAce(dacl, i, &mut ace) == 0 || ace.is_null() { return Err("Cannot inspect Windows file ACL".into()); }
            let header = &*ace.cast::<ACE_HEADER>();
            // Reject unrecognized ACE formats rather than guessing their effective grant.
            match header.AceType {
                1 => (), // ACCESS_DENIED_ACE_TYPE
                0 => {
                    let a = &*ace.cast::<ACCESS_ALLOWED_ACE>();
                    let sid = (&a.SidStart as *const u32).cast_mut().cast();
                    if IsValidSid(sid) == 0 || (EqualSid(sid, user) == 0 &&
                        IsWellKnownSid(sid, WinLocalSystemSid) == 0 &&
                        IsWellKnownSid(sid, WinBuiltinAdministratorsSid) == 0) {
                        return Err("Private file grants access to another Windows principal; remove shared permissions and retry".into());
                    }
                }
                _ => return Err("Private file contains an unsupported Windows ACL entry".into()),
            }
        }
    }
    Ok(())
}
