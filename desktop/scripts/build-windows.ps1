#Requires -Version 7.0
$ErrorActionPreference = 'Stop'
Set-Location (Join-Path $PSScriptRoot '..')
$resources = 'src-tauri/resources/ubuntu'
$manifest = Get-Content "$resources/manifest.json" -Raw | ConvertFrom-Json
foreach ($name in @('dockyard', 'dockyardctl')) {
    # A streaming .NET hash avoids dependence on PowerShell utility module availability.
    $stream = [System.IO.File]::OpenRead((Join-Path (Get-Location).Path "$resources/$name"))
    $sha = [System.Security.Cryptography.SHA256]::Create()
    try { $actual = [Convert]::ToHexString($sha.ComputeHash($stream)).ToLowerInvariant() }
    finally { $sha.Dispose(); $stream.Dispose() }
    $expected = $manifest."${name}_sha256"
    if ($expected -notmatch "^[a-f0-9]{64}$" -or $actual -ne $expected) { throw "Invalid Ubuntu resource: $name" }
}
npm exec -- tauri icon src-tauri/icons/icon.png --output src-tauri/icons/windows-generated
if ($LASTEXITCODE -ne 0) { throw 'Icon generation failed' }
Copy-Item src-tauri/icons/windows-generated/icon.ico src-tauri/icons/icon.ico -Force
npm run build
if ($LASTEXITCODE -ne 0) { throw 'Frontend build failed' }
cargo test --locked --manifest-path src-tauri/Cargo.toml
if ($LASTEXITCODE -ne 0) { throw 'Rust tests failed' }
npm exec -- tauri build --bundles nsis -- --locked
if ($LASTEXITCODE -ne 0) { throw 'Windows installer build failed' }
