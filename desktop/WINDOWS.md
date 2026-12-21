# Windows desktop (experimental)

This port targets Windows 11 x64 with MSVC, WebView2 and Windows Hello. The remote agent stays Ubuntu 22.04/24.04 x86-64; it is not a Windows server service.

## Authentication

Windows Hello uses the native system verification prompt and supports PIN, fingerprint or face as configured by the current user. A cancelled, unavailable, disabled or failed verification is not an approval. Configure Hello in Settings → Accounts → Sign-in options. The existing macOS Touch ID-only policy is unchanged.

Credential payloads use current-user DPAPI encryption in HKCU\Software\Ziqx\Dockyard\Credentials.v1, with per-service/account binding. This accommodates saved enrollments and pending mutation payloads larger than ordinary Credential Manager entries. It is not hardware-backed key attestation; another compromised process running as the same user remains a threat. Native password/token prompts never send their secret to JavaScript. Windows imports reject reparse points and require private enrollment/policy files owned by the current user with a restricted ACL.

## Build

Enable Actions for the fork if needed and run **Windows desktop build**. The Ubuntu job produces matching server binaries and a hash manifest. The Windows job verifies those resources, generates an ICO from the existing brand image, builds the frontend, runs Rust tests and packages an unsigned per-user NSIS installer. Download the dockyard-windows-x64 artifact and verify SHA256SUMS.txt before installation.

Local prerequisites: Windows 11 x64, PowerShell 7 (`pwsh`), Node 24, Rust stable MSVC (1.88+), Visual Studio Build Tools with Desktop development with C++, Windows SDK, and WebView2. Generate the Ubuntu bundle first on a Linux/WSL environment with working Docker by running `bash desktop/scripts/package-server.sh` from the same source commit, then from the desktop directory:

```powershell
npm ci
npm run desktop:build:windows
```

The installer is under `desktop/src-tauri/target/release/bundle/nsis`. It is unsigned; Windows may show trust warnings. No production signing or release publication is configured.

## Required manual acceptance before production

- Install/uninstall/reinstall on a clean standard-user Windows 11 VM, check start menu and single-instance behavior.
- Set up Hello PIN only, unlock, lock, retry; verify cancelled and unavailable prompts deny access; repeat with fingerprint/face where hardware permits.
- Verify approval expiry, away lock, sleep/resume, cached credentials and denied operations.
- Verify root SSH password/token native prompts, private ACL file imports, persistence and interrupted-operation recovery using disposable credentials.
- Use a disposable Ubuntu VPS to exercise setup, signed TLS API requests, Compose, terminal and server updates.
- Run the existing macOS tests and confirm Touch ID remains mandatory without PIN/password fallback.
