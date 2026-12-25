# Dockyard for macOS

A Tauri 2 desktop control room with a Rust API client and a bundled React interface. It manages the existing Go agent; the agent remains the 24/7 VPS service. Closing or locking this Mac app does not interrupt running services.

## Run on this Mac

Desktop bundles the VPS service version recorded in [`VERSION`](../VERSION). **Project → Migrate** installs the standalone migration helper directly from GitHub Releases on each selected VPS.

Use **Services → Pull & update → Seamless updates** for a stateless frontend or API with a Compose healthcheck. Dockyard keeps its replica count, checks all replacements and switches traffic before retiring the old group. Other services keep running. An internal API without a direct domain needs the opt-in [HAProxy integration](../docs/HAPROXY_UPDATES.md). Server updates are installed separately through **Server details → Updates** and leave application containers running.

On **Projects**, click **CPU** or **Memory** to see up to 20 processes ranked by that resource. Switch rankings to compare the same sample, or click **Refresh** for a new one. The dialog shows each process name, PID, Docker container when available, CPU share across all cores and resident memory. It samples for one second independently of the dashboard’s five-minute inventory scan. Reopening shows the last reading while a new one loads. Locking the app or changing servers clears that in-memory cache. This view requires agent **0.7.58** or later and server-wide read access.

The local Apple Silicon build is **Desktop 0.1.48** with **backend 0.7.58**. To open that build, run this command from the repository root.

```sh
open desktop/src-tauri/target/release/bundle/macos/Dockyard.app
```

Quit any previously opened Dockyard instance first so the single-instance guard does not bring an older build to the foreground. This local artifact uses an ad-hoc signature; it is not notarized for distribution.

Package the app with `npm run desktop:build`; a standalone `cargo build --release` does not embed the frontend and produces a blank window when copied into an app bundle.

The local build produces `src-tauri/target/release/bundle/macos/Dockyard.app`:

```sh
cd desktop
npm ci
bash scripts/generate-icon.sh
npm run server:bundle
npm run desktop:build
open src-tauri/target/release/bundle/macos/Dockyard.app
```

Requirements: macOS 12+, Node 22.12+ or 24+, Rust 1.88+, and Xcode Command Line Tools. The default build targets the current Mac architecture; the initial verified build is Apple Silicon. Local builds seal the bundle with an ad-hoc signature and hardened runtime; this is not Developer ID notarization. The app starts locked and disconnected. **Explore the interface** opens clearly labeled, read-only sample data. No production health is inferred from the preview.

For development: `npm run desktop:dev`. For a browser-only visual preview: `npm run build && npm run preview`, then open `http://127.0.0.1:1420/`. A browser preview cannot enroll, read your API, or submit writes. Frontend assets and icons are bundled; no CDN, remote fonts, analytics, or desktop auto-update service is used.

## Manage multiple servers

Open **Server details → Manage Servers → Add server** for a new Ubuntu 22.04 or 24.04 x86-64 VPS. Enter its IP and SSH port (normally 22). An optional connection name identifies it in the picker. Verify the SSH fingerprint, enter the root password in the Mac prompt, and review the installation. Dockyard makes the new VPS available in Migration after verifying its API connection. Your current server stays active. Open a project’s **Migrate** tab to select the new VPS.

If setup is interrupted, reopen **Manage Servers** and choose **Resume setup** beside that VPS. For a server already running Dockyard, use **Import enrollment file**. Each saved server has its own credentials, pending requests and tracked jobs in macOS Keychain.

Use the **Server** picker above the workspace navigation to switch servers. Dockyard verifies the selected connection before switching. Accepted jobs continue on the VPS that owns them. From the lock screen, **Switch server** lets you choose another enrollment if the current VPS is unreachable.

## Copy a project to another server

From **Projects**, open a running Compose project and select **Migrate**. The tab uses that project's active release and suggests the destination when exactly one other saved server is available. Choose **Check servers and continue** to open the app files, database, and volume controls. The source server continues serving traffic while you prepare the copy.

1. Switch to the source server, open the project’s **Migrate** tab, and choose another saved VPS as the destination.
2. Select **Check both servers**. Use **Set up migrator** wherever setup is required. Desktop verifies the enrolled SSH host key, Dockyard certificate, server identity and helper checksum. Each server needs a pinned SSH enrollment, root SSH access, Python 3, and a server-wide key with `compose.admin`, `deploy.read` and `deploy.environment`. During setup the VPS downloads the Linux x86-64 helper directly from the GitHub release selected by Desktop. It verifies the release’s SHA-256 checksum before publishing the helper and running its readiness check. Both servers use the same release during the app session.
3. Choose **App files → Copy project folder**. One transfer copies the whole Compose project, including dotfiles, nested uploads, project-local configuration and secrets. Dockyard checks the file tree before and after transfer and reads back the destination backup. Source changes during the transfer require a retry.
4. Read the destination path in the receipt, usually `/docker/<project-folder>`. A fresh working copy uses the destination’s own Dockyard metadata and the verified active configuration when available. The exact source tree is available under `<state_dir>/migration-project-folders/<fingerprint>/contents`, including the source’s management history. If the destination folder already exists, the incoming copy is saved separately. **Verify folder backup** compares it with the current source.

For direct folder, PostgreSQL and Docker volume copies, Dockyard reuses the root password it verified when connecting to the destination. If the source needs that password, approving the copy lets Dockyard save it in this Mac’s Keychain and send it to the source for the direct SSH login. Later copies to the same pinned destination reuse it after reopening Dockyard. To remove it, select the destination server and choose **Server details → Updates → Forget saved root password**.

The destination inventory discovers a new project folder on its next scan. Named Docker volumes, databases and files mounted from outside the project need their own migration step. Symlinks retain their target paths. Check external paths on the destination before starting the project.

### Copy a service's Docker volumes

1. In **Migration**, select the saved destination and running project. Choose **Check both servers**, set up the helper wherever prompted, then choose **Continue to migration**.
2. Under **Docker volumes**, choose the service that owns the files and select **Inspect volumes**. Each row shows the mount points and whether the selected service owns the entire named volume. The migrator checks Compose ownership, local storage options and Docker consumers, including stopped containers. Shared PostgreSQL, external or shared volumes, subpaths and host bind mounts are excluded.
3. Choose **Copy and verify volume**, or use the group action for several eligible volumes. The source sends the archive directly to the destination over SSH using its enrolled host key. Keep Dockyard open and unlocked to follow progress and receive the result. Docker may pull the digest-pinned Python Official Image on first use. Temporary workers mount source data read-only and restore into a freshly named, detached destination volume. Destination space, source changes, and the restored file tree are checked before Desktop shows a receipt.
4. **Verify existing volume** compares the current source with an independent read of its staged copy. The destination keeps a private receipt in its Dockyard state directory under `migration-volume-staging`. It identifies the service, release, source and destination volumes, entry count, logical file bytes and SHA-256. A changed source can be copied again to a separate volume. After an interruption, retry from the same screen to restart that volume’s transfer. Earlier verified volumes remain available.

Verification covers file contents, names, permissions, numeric ownership, modification times, links, and supported extended attributes. Special files, external hard links and unsupported metadata block verification. A live copy is valid for the files observed during that run. Concurrent and subsequent writes, application transactions and consistency across multiple volumes require coordination before a future cutover. The application continues to use the original volumes and traffic routes. Shared PostgreSQL requires its own database migration.

**Project checks → Check project** shows the project-wide mount inventory and known destination conflicts on agents with migration preflight support. Configuration staging uses the independent helper and works without updating the running agent.

## Copy a MongoDB database

In **Project → Migrate → Database**, choose the project’s MongoDB service and source database, then **Copy MongoDB**. Dockyard can start the project’s MongoDB service on a fresh destination. It restores into a temporary database and verifies documents, collection options, views and indexes before publishing. Both servers need the same MongoDB major version. Use a fresh database name when the destination already has different data. For the final transfer, pause source writers, including workers and scheduled jobs, and enable destination writers after verification.

## Copy a project database

1. Open the project's **Migrate** tab, choose the destination, check the two migrators, then open **Database**.
2. Select **Find my database**. Dockyard checks the active app service’s connection settings on your Mac. When it needs a suggestion, TypeSafe Jev compares project and catalog names using an API key saved in Keychain. Review the proposed database, or use **Choose manually** to search. The list includes this project’s running PostgreSQL containers. When its app points to local shared PostgreSQL, it also includes the configured logical database.
3. Select **Copy database to** the destination. Dockyard takes a consistent source dump, checks the saved archive, finds the project’s PostgreSQL service and imports after you review the native restore confirmation. An empty snapshot pauses for review. When several destination services are eligible, choose the one the app uses.
4. On a fresh destination, choose **Review destination setup**. Review the project folder, PostgreSQL image and named data volume. Choose **Set up destination database** and confirm on your Mac. Dockyard copies the active Compose and environment files into the destination project folder (by default `/docker/<project-folder>`), starts the selected service and checks its cluster and storage. Confirm the import to use the snapshot already on that server. Existing project folders and storage with a different identity require review.
5. Desktop shows **Database copied and verified** after the destination passes verification. The destination service must be running with persistent storage and a new or empty database. If the service is not ready yet, the snapshot remains available on the destination. **Saved snapshots → Use a saved snapshot** resumes a copy after reopening Desktop.

Once the copy is verified, you can prepare the app on the destination. Open its project, choose **Manage on this server**, review the listed containers, then choose **Create … container**. Expand **Details** for the Compose folder and image. This uses the project files that Migration placed beside its running PostgreSQL service. Dockyard checks the stopped container and rechecks local management. Services with their own persistent mounts require a separate storage handoff. Before starting an app that used the old VPS’s core PostgreSQL, check that its destination connection points to the project’s Compose database.

For Jev suggestions, open **Settings** at the bottom of the sidebar. Under **Jev**, choose **Add API key** and paste your TypeSafe key into the Mac prompt. The key is shared across projects and servers on this Mac. Settings shows whether a key is saved and lets you replace or remove it. **Jev settings** in Migration opens the same dialog and preserves your project selection.

The helper supports PostgreSQL 12 and newer with a compatible dump client. The destination needs the same or a newer PostgreSQL major version, compatible locales and the extensions used by the database. The destination Compose login owns the restored objects. Configure additional login roles and permissions on the destination when the app uses them. Foreign tables and subscriptions require a separate migration.

Dockyard checks the archive SHA-256 on the destination and compares per-table row counts, row-value fingerprints and large-object contents against the source snapshot. The restore runs as one transaction. After an interrupted connection, retry the same saved dump and target to recover or verify the result. Archives are retained under `migration-database-dumps` in the destination state directory.

### Sync writes made after the dump

Select **Sync newer writes** after verification. To resume an existing verified restore, choose its saved snapshot, open **Restore options → Review destination before import**, select the original service and database, then choose **Sync an already verified restore**. Keep the destination database idle while the source continues accepting writes.

Dockyard scans a repeatable-read source snapshot, transfers the contents of changed tables, and reconciles sequence allocation state and PostgreSQL large objects. The destination validates its previous checkpoint, applies the changes in one transaction and fingerprints the result before commit. It then reads the committed data back in a fresh transaction. An interrupted transfer rolls back. If acknowledgement is lost after commit, the next sync recovers its checkpoint. A changed schema, independent edits on the destination, active destination clients, or a changed materialized view can block the sync. A fresh database restored from a new dump can be used when the schema has changed. For an older restore whose large-object identities cannot be established, restore the saved dump into a fresh staging database.

Desktop checks a fresh source snapshot after commit and makes a second pass if it observes more changes. The result shows the times of the applied snapshot and the last source check. Later writes still go to the source. Plan for full database reads, and for the transfer and destination rewrite of each changed table. A lossless traffic cutover still needs a coordinated handoff of writers.

## Browse database tables and rows

Open the project’s **Databases** tab and choose **Set up migrator** if prompted. Select a PostgreSQL instance and database. Use **Find table** to search across schemas. **Data** shows 50 rows per page, with column selection and a filter for the current page. Select a cell to inspect the row, copy its displayed fields as JSON or read a long value in chunks. **Structure** lists column types and primary and foreign keys. **SQL** provides a sample query to copy.

To enable backups, open **Settings → Cloudflare R2 → Set up R2**. Enter the Cloudflare account ID, bucket name and R2 access key ID for a bucket-scoped Object Read & Write credential. Enter its secret in the Mac prompt. Select **Test connection** to upload and remove a small test file in that bucket. Choose **Back up** on the selected database to stream a PostgreSQL custom-format dump through Dockyard to that bucket. Keep Dockyard open until it displays the object path. The downloaded archive can be restored with `pg_restore`.

## Connect service domains and repair readiness checks

Use **Services → Connect domain** on a running or stopped Compose service. Dockyard fills the detected container port and keeps sibling services' domains. With desktop **0.1.8+** and VPS service **0.7.36+**, a stopped project's domain shows **Pending activation** until Start passes health checks. **Domains → Unlink** removes a selected service assignment without changing DNS records or containers. Choose **Use a domain**, or **Cloudflare subdomain** to select an account, domain and subdomain. The DNS review fills the record value from the enrolled VPS IP, creates an A/AAAA record, or reviews an existing record update. Matching records are reused on retries. An account can be connected from the same form; its token is entered through the secure native prompt.

The connection review reuses an existing published binding where possible. A missing binding is published privately through a reviewed controlled deployment, preserving resolved inputs and images from individual service updates. These service routes require VPS Dockyard **0.7.21** or later; use **Server details → Updates** to install the bundled update. Whole-stack blue/green projects retain their existing route workflow.

If review reports a Caddy problem, **Check & repair connection** shows the same repair buttons as **Server details → Access & health**. Review and approve the required repair with Touch ID, then review the domain again. Buttons cover the private admin connection/runtime directory, generated-route import and directory, saved/live route synchronization, folder/socket access, starting Caddy or Docker, and installing the Compose plugin. Repairs bind approval to the observed state, keep private backups, pause Dockyard admissions, validate Caddy, and verify the result. Missing-socket repair reviews a brief Caddy restart; permission repairs restart only Dockyard. Detached server workers finish even if the Mac disconnects.

## Built-in terminal

After unlocking Dockyard, click the terminal icon in the bottom-right corner of any workspace page. The terminal opens in its own Mac window. Click the icon again to bring that window forward. Choose **Connect with Touch ID** for a VPS root shell. To open a container shell, click the terminal icon in that service’s **Services** row. A separate root SSH connection checks the server IP, port and host fingerprint saved during enrollment before sending credentials. Password entry uses a native macOS secure field; passwords never enter the webview, enrollment JSON, SQLite or app logs. This requires an SSH enrollment and root password login already permitted by the server; the app does not change SSH policy.

Dockyard keeps saved server credentials, remembered SSH passwords and provider keys in one JSON record in the local macOS login Keychain. After you authorize access, the native app reads the record once and reuses it in memory. Opening the lock screen checks enrollment metadata. Touch ID still gates access to protected actions. Legacy items move into the record when first needed, so macOS may prompt for those items during the upgrade. Root passwords remain bound to their server IP, port and SSH fingerprint. Quitting clears the in-memory cache.

The native SSH prompt offers **Remember this server’s password in Keychain**. Terminal selects it by default. For setup, updates and migration, select it to reuse the verified credential after quitting. Touch ID still protects root access; passwords stay outside the webview. Failed root authentication invalidates the process copy so reconnecting can request a corrected password, which replaces the saved value after successful authentication. The terminal toolbar shows the target, resolved container name, and connect/disconnect controls on one row; the black terminal fills the remaining window space.

The root terminal opens a full administrative login shell without querying Docker. The terminal icon in **Services** opens that service's running container directly using its exact Compose project and current instance name, including adopted projects and seamless replacements. SSH looks up only that target's name and full ID, then opens a PTY using `docker exec -it … /bin/sh`. There is no container list or picker. Missing or ambiguous targets show an error without opening a root shell. Docker uses the container’s configured user. The API-only `dockyard-link` account and Go API never gain arbitrary shell execution.

The Services table shows verified running container names and short IDs, with copy actions for the name and full ID. These come from the same project-scoped inspection used for host ports; stopped services and unavailable runtime information are shown explicitly. VPS service **0.7.35+** supplies this metadata. The terminal shortcut also works with older VPS services. Local fixtures at `/tests/terminal-preview.html` (add `?missing` for a missing container) and `/tests/service-availability-preview.html` exercise both flows without a VPS.

One terminal is open at a time. It stays connected when switching Dockyard pages. Closing the terminal window, disconnecting, exiting the shell, switching servers or locking Dockyard ends its connection. The workspace stays open when you close the terminal. Disconnecting does not roll back commands or guarantee that remote background processes have stopped; terminal commands bypass managed deployment reviews and may change any server resource. To preserve deployment tracking, use Dockyard’s Compose deployment controls for normal releases.

Terminal history is held only in memory, with 2,000 lines of scrollback, bounded output/backpressure and 8 KiB input chunks. Remote clipboard (OSC 52), hyperlinks (OSC 8) and window control are disabled. Commands run on the VPS may still appear in its shell history or server audit logs; this app does not disable those logs. This local ad-hoc Mac build does not claim production code-signing or absolute protection against a compromised Mac/root server.

## Update the VPS service from the Mac app

After the first successful connection on each fresh app launch, Dockyard reads the VPS binary's embedded version over SSH and checks the latest GitHub release. The Projects home page shows both versions and an **Update server** action with an inline confirmation. **Server details → Updates** shares the same status. Version results stay in memory through navigation, workspace refresh and lock/unlock; there is no background polling. A successful update immediately changes the cached VPS version. Closing the app clears this cache, so the next launch checks again.

Desktop caches the verified GitHub release commit and checksums. **Check version** fetches current release metadata even when a previous check succeeded. Version checks fetch only release metadata. For a published update, the VPS downloads the binaries directly from that commit’s release and checks their SHA-256 digests. If the VPS cannot download an asset, the Mac downloads and verifies the same asset and sends it over SSH. If GitHub cannot be checked, the app clearly labels the bundled fallback; **Check version** can retry. A failed initial check does not automatically repeat. Choosing **Update server** refreshes the VPS version and unfinished-job review before confirmation, without another successful GitHub lookup. Installation still verifies the exact candidate, installed binaries and jobs again before writing.

The app offers updates for a newer verified candidate or a legacy VPS binary with no version metadata. It blocks automatic replacement when the VPS reports a newer version or a different build of the same version. Older binaries cannot report a version until updated. The app requires its saved, pinned SSH host identity and root SSH access. The launch check can show the native root-password prompt if no credential is available. Root credentials are reused from the current app run; updater connections do not save new passwords to Keychain. A failed login clears the process copy. **Forget saved root password** in Server details removes it. The password and update command do not pass through the webview.

**Access & health → Check access** checks this Mac's Compose grant, Docker/Compose, Caddy service, the configured top-level generated-route import, route files, configuration validation, private admin socket, and saved/live route consistency. It checks folder write access inside Dockyard's running mount namespace using `nsenter`, plus the daemon's effective private-socket capability. An empty generated directory is normal; a missing import is flagged before you start a seamless update. The import check recognizes directory globs in the main Caddyfile or recursively imported files; custom snippet/environment-based imports need manual review.

The same report includes root SSH, updater directory, installed binaries, and database/service access. It shows the latest five failed or recovery operations, with job IDs, phases and error codes, using Python's built-in read-only SQLite connection (no `sqlite3` CLI required). Journal checks summarize recognized inventory, certificate and upstream errors from up to 300 entries in the last two hours. Raw configuration, job inputs and journal messages are excluded from the response; repair and recheck buttons are available for flagged checks. These server-wide diagnostics supplement each deployment's service and route review.

If the updater directory is missing or its root-owned permissions need tightening, **Prepare updater access** creates or restricts only `/var/lib/dockyard-desktop-updates` after Touch ID. Unsafe paths and problems with binaries, database, or service are reported for VPS review; the app does not broadly grant system permissions. Update uploads place binaries in that private directory with owner-execute permission before validating and installing them. The diagnostics ship with the Mac client and work over its existing pinned root SSH connection; they do not require a new VPS API endpoint.

The updater uploads only the selected, verified `dockyard` and `dockyardctl` binaries, fixed updater scripts and checksums to a private root-owned stage. It checks the current hashes again, rejects queued or running jobs, binds approval to an exact read-only unfinished-job snapshot, validates the candidate against the existing configuration, stops only the Dockyard service, snapshots SQLite and old binaries, replaces the binaries and starts the service. Docker containers and Caddy are not restarted. If the new service fails to stay active, it restores the binaries and database and restarts the old service. Recovery-only jobs permit a binary update so recovery failures cannot prevent installing a fix. The updater verifies that the exact recovery jobs and their write lock survive the restart; it does not reconcile them. A changed job snapshot cancels the update. No Compose files, Caddy routes, server credentials or project data are edited by the updater. If SSH disconnects mid-update or automatic recovery fails, inspect the private stage path reported by the app before retrying. The first release supports Ubuntu x86-64 installations using `/usr/local/bin/dockyard`, `/usr/local/bin/dockyardctl`, `/var/lib/dockyard/state.db`, and the `dockyard` systemd unit.

`npm run server:bundle` builds both Ubuntu binaries and records their version, source commit and SHA-256 hashes in `resources/ubuntu/manifest.json`. The updater refuses to run if the packaged binaries differ from that manifest. An older local bundle without version metadata is labeled unversioned; it can replace only another unversioned VPS build after an explicit review of its source commit. A versioned VPS build cannot be replaced with an unversioned bundle. Rebuild the Ubuntu bundle with Docker Desktop to show exact target versions. Updates use the verified GitHub release or the verified packaged bundle; the app does not accept arbitrary binary URLs from the webview or VPS.

Verification: Rust unit tests cover target validation, dimensions, credential scoping and session revocation. The optional loopback SSH fixture verifies streaming, root/container channel selection, resize requests, bounded output and disconnect on lock without executing OS commands. The separate OpenSSH fixture verifies actual PTYs and Docker CLI dispatch against a simulated container command; it does not mount the host Docker socket. Native Touch ID/Keychain prompts and real VPS/container acceptance require an operator check.

```sh
# From desktop; prepare only the loopback test fixture dependency cache.
(cd tests/terminal && GOMODCACHE=/private/tmp/dockyard-terminal-go-mod-cache go mod download)
cargo test --offline --locked --manifest-path src-tauri/Cargo.toml loopback_streaming_resize_container_and_revocation -- --ignored
# With dockyard-ssh-fixture:local built and Docker Desktop running:
cargo test --offline --locked --manifest-path src-tauri/Cargo.toml interactive_pty_container_resize_backpressure_and_lock -- --ignored
```

## First-time Ubuntu setup

Choose **Set up Dockyard on your server** in the Mac app. Select Ubuntu, enter the server IP and SSH port, verify its SSH fingerprint against your provider's console, and enter the root password in the native secure Mac dialog. Review the installation and confirm with Touch ID. The installer generates the certificates and HMAC credentials automatically; no enrollment file is needed. See [the complete setup and recovery guide](FIRST_TIME.md).

Ubuntu 22.04/24.04 x86-64 with working root SSH password access is supported by this installer. The app contains its Ubuntu agent binaries; first-time installation does not depend on a GitHub release. `server:bundle` builds those resources with Docker when building the app from source. It needs Docker Desktop or another functioning local Docker builder.

The server IP/SSH port/fingerprint and restricted connector key are saved in Keychain; the verified root password can also be saved there when selected in the native prompt. Terminal, Migration and setup share this choice for the pinned server. The API remains on the VPS's loopback address, reached through a pinned SSH tunnel automatically when the app is unlocked. Caddy is backed up, adapted and compared before a reload; existing Docker/Compose files are preserved. Installation receipts and generated credentials are saved before writes so the same installation can be resumed after an uncertain disconnect.

New setup grants server-wide Compose management. The advanced policy option accepts private root-policy JSON for legacy templates/domains/resource limits; it does not import credential paths or Cloudflare secrets. DNS still requires an explicit VPS Cloudflare configuration and zone-scoped token; the saved IP does not grant DNS permissions. Existing projects remain production observations until explicitly migrated.

## Import an already configured private VPS

The desktop uses the existing certificate-pinned mTLS + HMAC API protocol. It does not introduce an alternate public API or a bearer-token bypass.

1. Provision a **dedicated Mac client certificate** signed by the configured control CA, its private key, and a dedicated random HMAC key. Keep the CA signing key offline. Keep the client key on this Mac; provide only the client certificate fingerprint and HMAC material to the VPS root policy. Give the client certificate the clientAuth extended key usage. See [server installation](../docs/INSTALL.md).
2. In `/etc/dockyard/config.json`, configure a key such as `desktop-01`, with its matching `certificate_sha256`, a root-owned HMAC `secret_file`, desired scopes, and permitted project IDs. To administer inventory and audit, use `projects: ["*"]` plus `deploy.read`. All management features require the ten scopes listed in the example policy. Do not send the root config or Cloudflare token to the Mac.
3. For desktop-exclusive enrollment, remove other client keys/certificate pins and stop sharing the desktop credentials with `dockyardctl` or automation. Use a dedicated control CA with no other issued clients, and limit network ingress to this Mac's private VPN identity. Check/restart the daemon after the policy change. Removing a local enrollment does **not** revoke its server key.
4. Keep API access on a private IP or SSH tunnel. For example, with the server certificate containing the `127.0.0.1` IP SAN:

   ```sh
   ssh -N -o ExitOnForwardFailure=yes -o ServerAliveInterval=30 \
     -L 127.0.0.1:9123:127.0.0.1:9123 your-user@your-vps
   ```

   Enrollment origin: `https://127.0.0.1:9123`. The Rust client accepts private/loopback IP literals, not public hosts. Server SAN verification is mandatory. A tunnel transports end-to-end mTLS; no TLS-intercepting Caddy proxy is used for the control API.

5. On this Mac, package the provisioned identity using private local files:

   ```sh
   chmod 600 /secure/mac-client.key /secure/desktop-01.key
   python3 desktop/scripts/enroll.py \
     --name "Production VPS" --origin https://127.0.0.1:9123 \
     --server-id vps-01 --key-id desktop-01 --actor-id mac-owner \
     --server-ca /secure/server-ca.crt --server-cert /secure/server.crt \
     --client-cert /secure/mac-client.crt \
     --client-key /secure/mac-client.key --hmac-file /secure/desktop-01.key \
     --out /secure/mac.enrollment.json
   ```

   The output directory must belong to you and not be writable by other users. The helper refuses existing output files, validates certificate/key agreement, and creates mode 600. It prints only the public client certificate fingerprint, for the VPS policy. It never generates a shared CA or exports server credentials.

6. Choose **Import existing enrollment** and authenticate with Touch ID. A configured fingerprint and a working Touch ID sensor are required; Dockyard does not offer a password or Apple Watch fallback. Select the enrollment using the native file chooser. Rust verifies a signed `/v1/projects` request before saving the enrollment to the non-synchronized macOS login Keychain. Credentials are never returned to the webview. Remove the transfer bundle and unneeded credential copies after successful enrollment; keep a protected offline recovery procedure. File deletion on SSDs is not guaranteed secure erasure.

## Managing services

- Projects: search/filter and page through application flavors; create a Compose project with development, staging or production and optional domains. Use **Add flavor** on a project to create another environment under the same application identity. Port allocation is automatic; **Check next available port** is advisory, not a reservation.
- Deploy Compose: after creation succeeds, open the project and choose **Deploy Compose**. Import or paste Compose and `.env` in Configuration, then **Deploy all services**. Every service, including profile services, is included. Each flavor keeps its own files under `/docker/<project-id>`. See [Compose deployments](../docs/COMPOSE.md).
- Production supports stateless blue-green stacks. Dev/staging always use one slot. Persistent volumes require a single-instance production project. New projects accept ordinary Compose and `.env` without templates or required digests. Enable Compose management in Server details after updating an older VPS. This action requires root SSH and Touch ID.
- Inspect live status separately from recorded state, browse release/service metadata, read bounded container logs by service/slot, and start/restart/stop/rollback services. Stop requires typing the exact project ID. The VPS API does not claim public TLS verification. **Domains → Check HTTPS** verifies the assigned hostname from this Mac with ordinary certificate chain, hostname and expiry checks. It uses a credential-free HEAD request, pins public DNS answers, and follows no redirects. HTTP error statuses remain visible even when TLS is valid. Results are local, dated checks and reset when routing changes; they do not prove origin health behind a Cloudflare proxy.
- Domains: edit managed Caddy assignments and optional ports, then create Cloudflare DNS for an assigned hostname in the project detail. The VPS selects the permitted zone and origin. Manual Caddy sites appear in read-only inventory.
- Dockyard scans existing project directories into inventory every five minutes. **Manage on this server** reviews the local Compose project and container identities. Approval with Touch ID saves private copies of Compose and .env, preserves running containers, volumes and published ports, and enables deployments, lifecycle controls and logs on VPS service 0.4.0 or later. Future redeployments use a single instance. Existing Caddy routes are managed externally. For a server-to-server database copy, open **Migrate → Database** on the source project. On the destination, **Browse databases** opens the read-only table and row browser. [Local project management](../docs/LEGACY_MIGRATION.md)
- Deployments: tracks the newest ten jobs started by this Mac, retains up to 100 job IDs in Keychain, and supports job lookup by ID. This API has no global jobs-list endpoint. Audit reads the server's paginated event log.

All writes have a native review dialog, separate from the webview. The desktop permits one outstanding write at a time. Before sending, Rust saves the exact JSON bytes, stable operation/request IDs, and an attempted marker in Keychain. A definitive rejection of the first attempt can clear the operation; any rejection after an uncertain attempt retains it, since authentication or policy changes do not prove the earlier request was never accepted. Uncertain outcomes retain them across restarts; **Retry safely** refreshes the timestamp/signature while reusing those bytes and IDs. Successful job acceptance retains the operation until its terminal result is read, then removes the payload from saved state. A saved operation prevents replacing or removing enrollment. A single-instance guard prevents concurrent desktop processes from overwriting the saved state. Never re-submit the same change with new IDs after a network error. If a recorded operation cannot be resolved because of key rotation or state recovery, inspect its IDs and the VPS before removing local state.

From VPS service 0.7.39, `recovery_required` blocks API mutations only for the affected project until verified reconciliation; unrelated projects and Dockyard server updates remain available. A failed unrouted worker restart can be reconciled after its exact image/configuration and unchanged routes are verified, even while unhealthy, allowing a corrected Controlled restart deployment. Desktop 0.1.12 clears definite recovery/maintenance rejections and resolves older unconfirmed writes before new submissions; **Check & clear** performs the same read-only lookup without resending. Older services still apply their global recovery gate. The API has no arbitrary host shell or recovery bypass. The separate root terminal has full VPS access after Touch ID. Backups, legacy adoption, other root-policy edits, database migrations and destructive cleanup remain explicit VPS operator work.

## Configuring imported routes

From VPS service **0.7.21**, the domain review reads the configured main
Caddyfile before connecting a service. Existing sites offer **Move to this
service**: the reviewed host is removed from the main file and added to the
project's generated route file, while other hosts in a shared block remain
unchanged. A single local reverse-proxy destination can be retargeted while
keeping headers, authentication, matchers and other site rules. Custom routes
that cannot be retargeted offer an explicit review to replace their rules with
a standard service route. Source and live configuration hashes bind the review;
original files are recorded privately in the durable job for recovery.

Existing published bindings keep containers in place. Missing bindings require
a reviewed controlled deployment. The transfer validates the combined Caddy
configuration and checks that unrelated routes remain equivalent before reload.
Imported rules are retained on future route generation and repair. Saved/live
route repair recovers supported running-only HTTPS sites, retaining headers,
compression, basic authentication, responses, redirects and supported proxy
headers/transports, load-balancing policies and retries, active/passive health
checks, keepalive, buffering, streaming timeouts, trusted proxies and request
rewrites. It adapts a temporary candidate and compares the complete
active handler chains, listeners, server settings and certificate policies before
offering approval, then checks again before reload. Every reload repair refuses
to remove existing running hostnames. Unsupported rules identify their domain
and unsupported field names (without private values) and block sync instead of
being erased. The review explicitly lists still-running sites that will be
restored to the saved Caddyfile; pending manual deletions are not applied by
route sync. The expanded repair runs
from the updated desktop app. Per-service seamless rollouts require the bundled VPS service **0.7.22**.
Access checks, repair previews and detached worker launch/status send script
source through SSH stdin, retaining bounded responses, timeouts and argument
validation. A disposable OpenSSH test reproduces the former oversized exec
failure and exercises streamed previews and the detached worker result.

## Security boundaries and production signing

TLS 1.3 is mandatory, using only the enrolled server CA and an exact SHA-256 pin of the server leaf certificate, checked during the handshake before API payloads are sent. Standard chain, expiry, SAN and handshake signature verification remain mandatory. Proxy inheritance, redirects, automatic request retries, cookies and TLS bypasses are disabled. HTTP responses are bounded to 3 MiB (32 MiB for the project index, which includes release history for all projects) and requests to the existing API limits. Enrolled signing material and session clients stay in Rust; credential buffers and retained write bodies use best-effort zeroization. Compose/environment editor values necessarily exist in UI memory while being edited; there is no localStorage, plaintext payload cache or credential export command.

Only the bundled `main` window has explicit command capabilities. Release CSP denies webview network connections other than Tauri IPC. Remote navigation/popups are rejected, devtools are disabled, and there are no HTTP/shell/filesystem/opener plugins. Rust validates operation types, IDs and parameters; the VPS remains the final authorization and Compose validation boundary. Sessions remain unlocked while Dockyard is the active app, with no fixed lifetime. Five continuous minutes away (including hiding/minimizing the app), or a suspension lasting at least five minutes triggers the lock (returning sooner cancels the away timer). App activation is read from macOS, so switching Dockyard tabs or controls does not count as leaving. Native prompts are treated as app use. Touch ID is required to open/unlock. A successful Dockyard verification is reused for up to two minutes for sensitive actions such as service/traffic changes, DNS writes, credential changes, root terminals, updates and permission changes. Reuse does not extend that window. Manual/automatic locking and app exit clear the approval; failed or cancelled verification grants no reuse. Operation review and confirmation still apply. Browsing, logs, refreshes, DNS lists and read-only version/access checks reuse the unlocked session; root passwords are requested only when an SSH feature needs them. If macOS locks out Touch ID, unlock the Mac with its login password to restore Touch ID and then retry; Dockyard itself remains locked. It checks Touch ID availability before requesting authentication and does not reuse a recent Mac unlock. Locks discard the session and clear visible server data/editors. An already accepted VPS job continues running.

**An API can authenticate this Mac's enrolled credentials; it cannot prove that only a particular UI/binary sent a request.** A copied client private key + HMAC secret can impersonate the app. The initial enrollment is exportable software key material, not a Secure Enclave non-exportable identity or remote attestation. macOS Keychain/native prompts improve local protection but do not protect a compromised Mac or an operator who explicitly allows another program access. A compromised enrolled server could supply malicious content to the UI; React renders content as text and native dialogs protect writes, but no application can claim absolute security.

The local artifact has a sealed ad-hoc signature, **not Developer ID notarization**. `desktop:build` applies `tauri.local.conf.json` with the ad-hoc identity. For Developer ID distribution, use `npm run desktop:release` without this local override and configure signing/notarization credentials in your build environment. For production, build with an Apple Developer ID identity using Tauri's documented [macOS signing](https://v2.tauri.app/distribute/sign/macos/) and notarization flow, keep a stable signing identity for Keychain ACLs, and verify the artifact on a clean Mac. Do not disable Gatekeeper, broaden Keychain access to all applications, or add updater/remote-content permissions as a workaround. The app's bundle config enables hardened runtime, but a local ad-hoc build is not equivalent to trusted Developer ID distribution. Do not revoke other legitimate clients until the enrolled desktop has been verified on staging.

## Validation

Environment-file reads run independently of SSH version, access and repair
checks. These checks do not reserve the exclusive native-workflow queue while
waiting on GitHub or the VPS. Only actual macOS dialogs serialize; concurrent
Touch ID requests recheck the two-minute approval window after waiting.
Exclusive workflows queue, and session locking revokes work that has not started.
Environment responses never hold the session mutex during authentication or HTTP
waits, and are discarded if the session locks before delivery.

Container log reads run independently of other API reads and have a 35-second
deadline including native request waiting. The Logs panel shows failures and empty
results explicitly, allows retries after a timeout, and discards replies after
filter changes or session locking. Service choices follow the selected instance.
For a local fixture covering success, errors, empty output, stalled requests and
late replies, run Vite and open `/tests/logs-preview.html`; all requests are mocked.

The Configuration `.env` tab puts the secret generator and next-three-port checker
on one row. Ports are fetched only when you click **Check ports** or refresh;
opening the tab does not run a port lookup. Click a suggested port to copy it. Suggestions
use the VPS allowed range, skip reserved and occupied ports, and remain unreserved.
The port utility requires VPS service **0.7.32+**, bundled with this desktop build;
install it through **Server details → Updates**. The local
`/tests/configuration-update-preview.html` fixture covers copying, refresh, partial
availability and server errors without accessing a VPS.

With VPS service **0.7.33+**, the `.env` tab has an **Environment file** selector
for `.env`, `.env.frontend`, `.env.backend`, and other project-root `.env.*` files.
Use **Add file** to create one and **Import** to replace only the selected file's
contents. Switching files keeps unsaved edits. **Save** writes Compose and all
environment files together without deploying; **Deploy** submits the same set.
Reference named files with the service's `env_file` in Compose; the main `.env`
continues to supply Compose interpolation variables. Named files share the main
file's Touch ID protection, and each deployed release keeps its own snapshot.
Up to 16 named files and 64 KiB of combined environment contents are supported.
The local `/tests/named-env-preview.html` fixture verifies switching, adding,
importing, saving, reloading, and deployment using simulated files only.

```sh
cd desktop
npm run build
cargo test --locked --manifest-path src-tauri/Cargo.toml
cargo clippy --locked --manifest-path src-tauri/Cargo.toml --all-targets -- -D warnings
cargo test --locked --manifest-path src-tauri/Cargo.toml -- --ignored
```

The ignored test requires Go and permission to listen on loopback. It starts a disposable TLS 1.3/mTLS agent, proves valid Rust/Go signatures, rejects wrong HMAC/client pin/server CA/server pin, proves that matching pins cannot bypass SAN/expiry/TLS-version checks, verifies no redirects and bounded responses, and simulates an accepted write with a lost response followed by an idempotent retry. It also verifies a 100-project index with 200 releases each. It never touches Keychain, your VPS, Docker or Caddy. It is not a pentest or a live deployment acceptance test.

Before production enrollment, verify native authentication, Keychain denial behavior, idle/focus locking, certificate/key rotation, interrupted-write recovery, server recovery, and live Docker/Caddy/Cloudflare deployment on a disposable VPS. No real production credentials were used during local implementation.

Server certificate rotation requires a new authenticated enrollment containing the new trusted leaf fingerprint. Resolve pending operations first; never bypass pin/CA validation to restore access. Rotating the client certificate or HMAC key also requires updating the matching VPS policy. Keep the stable server fingerprint key and request records for retry recovery.

### Cloudflare domain providers

Open **Domains → Providers → Add Cloudflare**. Create a **user API token** in Cloudflare with **Zone / Zone / Read** and **Zone / DNS / Edit**, scoped to the domains you want to manage. The app opens Cloudflare’s token page; after creating the token, return to Dockyard and choose **Enter token & connect**. Touch ID and the secure native macOS prompt keep the token out of the webview. Browser OAuth requires a registered Dockyard public PKCE client and is not configured in this build.

**Domains** lists Cloudflare zones across connected accounts. Search by domain or hostname, filter by account or server, and open a zone to see each hostname’s origin, proxy setting, observed Caddy route, and HTTPS check. Review a routing issue to compare a hostname’s current target with the server running its project. **Edit** previews the DNS change before saving. Expand **Email** for MX, SPF, DKIM and DMARC records, or **All DNS records** for the full record editor and nameservers. **Caddy routes** opens the selected server’s route management.

Use **Add domain** to create a Cloudflare zone in the selected account and review the assigned nameservers. The token needs permission to create zones in that account. Connections are desktop-wide and kept in the Mac’s Keychain. Reconnect replaces the local token. Disconnect removes the local connection. Cloudflare DNS edits use the existing native authorization and stale-record checks.


Native requests use a fixed HTTPS Cloudflare endpoint, no redirects or environment proxies, bounded responses and timeouts, and an unlocked-session lease. Record edits/deletes re-read `modified_on` before applying a change to detect stale forms (Cloudflare does not provide an atomic compare-and-swap through this flow). Writes are never retried automatically; after a connection failure, refresh to determine whether the change succeeded.

Tests: `cargo test --locked --manifest-path src-tauri/Cargo.toml` includes local-only Cloudflare HTTP fixtures (requires permission to bind loopback). For a credential-free visual fixture, run Vite and visit `/tests/providers-preview.html`. This test page uses mocked IPC and is not included in the packaged app.

### Edit project files

Native Compose projects have a Configuration tab. Edit files retrieves
verified Compose source and `.env` from the current release. Contents stay in memory
while the tab is open, and are cleared on navigation or lock. Update & deploy sends
both files through the existing validated, authenticated deployment flow. An empty
`.env` intentionally clears saved values. Concurrent release changes are rejected
so an old editor cannot overwrite a newer release. Requires server 0.5.0 or later.
Migrated projects use their saved adoption snapshot; inline Compose environment
values take precedence over `.env` interpolation, as in Docker Compose.

The Compose editor uses bundled CodeMirror YAML/JSON support and an offline Compose schema for inline diagnostics and property completion. Syntax errors prevent submission; schema warnings remain advisory because Docker resolves interpolation and version-specific features before deployment. The editor supports formatting, folding, search, and JSON-to-YAML conversion. `.env` has a separate editor and undo history. File contents are never sent to an external language service.

Run `npm run test:editor` for the editor validation tests. To update Compose schema support, replace `src/schemas/compose-spec.json` from its documented upstream source, then run `npm run editor:schema` to regenerate the CSP-compatible validator.

Existing single-instance production Compose projects can enable **Seamless updates** from **Configuration → Deployment strategy** (VPS service 0.6.0+). Edit the proposed Compose/.env, review the detected app connection, review the plan, then confirm (Touch ID is requested when the two-minute verification window has expired). Preview never starts containers or changes routes. The submitted review is invalidated by changed files, release metadata, route files, or port allocations.

Conversion requires a running stateless source and candidate, healthchecks on every candidate service, and routed domains. Fixed container/network names, shared storage, extra published ports and privileged/shared resources must be removed or separated first. Adopted routes can be imported automatically only when they are plain local `reverse_proxy` site blocks in the configured main Caddyfile; custom/imported route definitions fail closed. A green candidate is checked before traffic moves, and the original stack remains through draining. A failed health check during draining restores the original route. Ambiguous routing outcomes retain containers and require the normal root `dockyardctl` reconciliation flow. The private job journal retains the old project and complete original route file; old release files remain, while UI release history begins with the conversion.

The Configuration editor supports first deployments without fetching an existing release. **Import .env** uses a native file picker (Command–Shift–period shows hidden files). Both files are submitted explicitly, and an empty `.env` clears saved values. The first deployment carries an empty expected-release guard so a concurrent deployment cannot be overwritten silently. The development-only `/tests/deployment-preview.html` fixture checks this path with simulated file imports and no VPS access.

Seamless updates detects app services and TCP container ports from Compose `ports`/`expose`, including numeric `.env` interpolation and defaults. A valid existing route is preferred; otherwise a single candidate is selected. Multiple services or ports require a choice. Missing ports can be entered under **Change app connection**. Optional HTTP readiness is under **Advanced health check**; Docker validates the final configuration on the VPS. Run `npm run test:route` for detection tests or open `/tests/seamless-preview.html` to try automatic detection and ambiguous choices without server access.

Individual service updates are available in **Services → Pull & update** with VPS service 0.7.0+. Production website services can use Seamless updates; databases and workers use Controlled restart. Other services stay running, and the Compose/.env editor remains the full project source. Build the matching VPS bundle with `npm run server:bundle` before packaging or using Server software → Update. A Rust command change requires the native development app to rebuild/restart; frontend changes still reload through Vite.

VPS service 0.7.1+ supplies the Services table's dependency names from the saved Compose manifest. Older servers show “Not recorded” rather than assuming a service has no dependencies. Status reflects recorded project state; Overview's live check verifies runtime health.

Project logos are saved locally in the app data directory, under `project-logos` (on macOS: `~/Library/Application Support/com.ziqx.dockyard/project-logos`). Each VPS and project has its own logo. The project header opens a square crop editor with centered zoom; saved images are compressed WebP (or PNG on webviews without WebP encoding) and at most 900 × 900 pixels, with no enlargement of smaller images. Logos are copied into app storage and do not depend on the original image file. Browser previews store logos in IndexedDB separately from the native app.

Configuration Deploy supports seamless Compose/environment updates with VPS service **0.7.24+**. It starts healthy replacements for changed eligible website services, switches their routes together, and drains the previous apps while databases and unchanged services stay running. Choose Controlled restart for worker/database changes or incompatible topology/storage edits. Seamless requests never automatically fall back to a stack restart. Rebuild the server bundle and native desktop app to use this feature.

With bundled VPS service **0.7.25+**, running Compose projects check GHCR tags on open and show available image updates. Pull & update downloads the selected service in the background while its dialog is open, then reviews and deploys the pinned, downloaded image without a second pull. Refresh after installing the bundled server update.
