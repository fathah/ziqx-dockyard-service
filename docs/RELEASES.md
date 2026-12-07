# Automated Ubuntu releases

The [release workflow](../.github/workflows/release.yml) runs on pushes to the `release` branch. It checks out that exact commit, installs the current stable Go toolchain, verifies modules, runs race tests and vet, then builds the binaries natively on Ubuntu 22.04 with CGO enabled for SQLite.

The target is **Linux x86-64 (`amd64`) on Ubuntu 22.04 or newer**. These are dynamically linked native binaries; they require the host's compatible glibc. This workflow does not build ARM64 binaries. Build metadata records the source commit, Actions run, Go/compiler and glibc versions.

The release reads the server version from [`VERSION`](../VERSION) and embeds that version and the source commit in the Go binaries. Use `-version` or `-version-json` on any binary without root credentials or a running service. Development builds without release flags report `dev` and `unknown`.

Each successful commit produces a GitHub Release tagged `release-<full-commit-sha>` with these assets:

- `dockyard-linux-amd64` — privileged deployment daemon
- `dockyardctl-linux-amd64` — backend/operator client
- `dockyard-migrator-linux-amd64` — project folders, Docker volumes, PostgreSQL and MongoDB data
- `dockyard-ubuntu-amd64.tar.gz` — install bundle with the binaries, systemd unit, sample policy, Caddy include and documentation
- `BUILD-INFO.txt` — source and build metadata
- `SHA256SUMS` — checksums for all binaries, build metadata and the install bundle

Upload happens to a draft first; the workflow publishes it only after all assets upload successfully. A failed upload can leave a draft, which a rerun resumes. Rerunning an already published commit preserves its existing assets. Separate commit releases remain available. Action versions are pinned to verified commits; the Go toolchain follows the stable channel, so different source releases can use newer Go patches.

The workflow uses GitHub's built-in token with `contents: write` for release/tag creation. No personal token or repository secret is required. Repository or organization policy must permit the workflow and this permission. Creating a release publishes downloadable builds; it does not deploy to a VPS or establish production acceptance.

After downloading the assets from the desired release's **Releases** page, verify and install on the Ubuntu VPS:

```sh
sha256sum --check SHA256SUMS
sudo install -o root -g root -m 0755 dockyard-linux-amd64 /usr/local/bin/dockyard
sudo install -o root -g root -m 0755 dockyardctl-linux-amd64 /usr/local/bin/dockyardctl
```

Then follow [installation and credentials](INSTALL.md). The daemon requires Linux/root, Docker Compose, Caddy and private policy/credentials before it can start. The downloaded operator client runs as a regular user with its authorized credentials.

## Desktop 0.1.40 · backend 0.7.55

The VPS downloads published Dockyard updates directly from GitHub and verifies each binary against its reviewed checksum. When the Mac supplies the files, the updater shows how much the VPS has acknowledged and reports the file and reason if the transfer stops.

## Desktop 0.1.39 · backend 0.7.55

Server updates show the current stage and binary upload percentage. Job-check failures identify SQLite and SSH errors separately. Background refresh reads two deployment jobs at a time.

## Desktop 0.1.38 · backend 0.7.55

**Manage → Edit .env** opens or creates the destination environment file before creating containers. The empty-stack dialog now explains the next action after a file is saved.

## Desktop 0.1.37 · backend 0.7.55

In an existing project folder with no containers, Manage now offers **Edit Compose**. Save the destination file and use **Create stopped containers** to review the services in the saved configuration. Preparation reports the name of an external network or volume Docker cannot inspect.

## Desktop 0.1.36 · backend 0.7.55

- The VPS inventory reports CPU, memory and disk usage, container counts, and unhealthy or restarting containers by project.

## Desktop 0.1.34 · backend 0.7.54

- **Migrate → App files → Copy project folder** transfers the whole project in one action, including hidden files, nested directories, uploads and project-local Compose secrets. Dockyard verifies the private backup on the destination and installs the working copy when the destination folder is free. The receipt shows both paths.
- **Migrate → Database → Copy MongoDB** copies a project-owned MongoDB database, verifies its documents, views and indexes, and preserves conflicting destination data. Pause writers for a final copy.

- Open **Databases** or **Migrate** inside a project. The database picker lists its running Compose instances and shared PostgreSQL databases referenced by its app.
- Destination setup follows the PostgreSQL image’s Compose pull policy and can reuse a saved snapshot. App preparation can restore the source service’s verified `.env` binding. A blocked service shows the reason and a shortcut to the destination terminal.

## Desktop 0.1.33 · backend 0.7.53

- The terminal icon at the bottom right of every unlocked workspace page opens a separate Mac window. The same window hosts service shells. Closing it returns you to your workspace. Locking Dockyard or switching servers closes the terminal session.
- Destination project setup lists each container and its status with one action to create the selected app container. Expand **Details** to see the folder and image.
- Migration shows when the app files have reached private staging and explains when the destination project appears in Projects.

## Desktop 0.1.32 · backend 0.7.53

- After Migration sets up the destination’s Compose PostgreSQL service, **Manage on this server** can review a missing app, create its container stopped and recheck the project. The destination migrator verifies the Compose and environment files, previews the single-container change, and checks PostgreSQL’s container and mounted volume afterward.
- The Mac app stores saved credentials in one local Keychain record and reuses the first authorized read. It imports older entries as each one is needed.

## Desktop 0.1.31 · backend 0.7.52

- **Manage on this server** now identifies the VPS where Dockyard can take over an existing Compose stack. If the containers differ from the Compose file, the review explains how to check a staged database restore. **Browse databases** opens the read-only browser on that VPS.

## Desktop 0.1.30 · backend 0.7.52

- Destination PostgreSQL setup uses the verified project environment files when an adopted Compose project refers to them by absolute path. If the servers use different project roots, the destination Compose points to the copied files. The private staging folder retains the source Compose and environment files.
- If the setup review pauses, the Database tab shows which check failed and lets you retry with the saved snapshot.

## Desktop 0.1.29 · backend 0.7.51

- Migration can review and start the project’s Compose PostgreSQL service on a fresh destination, then import its saved snapshot. Setup checks for conflicting files, existing containers and storage before starting the database.
- The native root SSH prompt offers to save a verified password in this Mac’s Keychain for the selected server.
- The lock screen has a taller Touch ID button. **Keep unlocked for 1 hour** starts on, and **Switch server** appears below it.

## Desktop 0.1.28 · backend 0.7.50

- Open a running Compose project’s **Migrate** tab to prepare its app files, database, and volumes on another saved server. The tab uses the current project and release. Each verified file copy shows its destination staging folder.
- Manage the Mac-wide TypeSafe API key in **Settings → Jev**. Fixed missing desktop permissions that blocked the key prompt and **Find my database**.

## Desktop 0.1.27 · backend 0.7.50

- Migration has a searchable project picker. Database discovery uses the selected project’s active Compose services, with a separate choice for shared VPS PostgreSQL. Find my database checks the app’s connection settings and can ask TypeSafe Jev for a suggestion based on catalog names.
- Copy database takes a consistent dump, imports it into an eligible project database, and verifies the destination. Empty snapshots pause for review. Saved snapshots can resume an interrupted copy.

## 0.7.50 · Desktop 0.1.26

- Migration groups app files, a project database and Docker volumes into separate tasks. Database snapshots, restores and catch-up each have their own step. Returning to a task retains selections and results for the current project and destination.
- Database discovery retries the same local PostgreSQL login through `template1` when the default maintenance database is unavailable. The updated helper identifies socket, login, client and catalog failures and skips the server-wide volume scan for services with no mounts or only excluded mount types. **Set up migrator** installs this helper independently on each server.

## Desktop 0.1.25

- Fixed a VPS setup failure on Caddy’s default static site. Setup compares both previews using the same filename and verifies the active configuration against the real Caddyfile. Existing 0.1.24 setups can resume with their saved credentials. The setup log identifies which Caddy comparison stopped and which configuration section differed.

## Desktop 0.1.24

- VPS setup uploads large files in chunks and resumes at a verified byte offset. **Setup log** shows the filename, progress, and any transfer error. Pending installations from previous builds can resume with the same saved credentials and matching bundled server binaries.

## Desktop 0.1.23

- **Connect and inspect** now shows the OS, CPU architecture and SSH user ID when a VPS fails a compatibility check. SSH welcome messages no longer prevent a supported VPS from reaching the installation review.

## Desktop 0.1.22

- **Manage Servers → Add server** sets up another Ubuntu VPS over SSH. Its credentials and recovery receipt are saved separately. After verification it appears in Migration while the original server stays active. The bundled VPS software is 0.7.49.

## 0.7.49 · Desktop 0.1.21 — unreleased

- PostgreSQL migration refreshes its Docker inventory if a container exits during inspection. The helper closes its SQL sessions on interrupted transfers so PostgreSQL can promptly release locks and roll back pending transactions.
- Desktop restores the SSH timeout after streaming so a subsequent database check can use the same connection reliably.
- Local database rehearsals exercise committed writes during maintenance, a truncated final transfer, and reverse synchronization of writes accepted on the destination. The packaged Migration tab provides configuration and volume staging, PostgreSQL restore, and verified catch-up.

## 0.7.48 · Desktop 0.1.20 — unreleased

- **Server details → Databases** adds a read-only PostgreSQL browser for the active server. Browse schemas, tables, paginated rows and full cell values for Docker PostgreSQL and legacy local PostgreSQL.
- **Migration → Final database sync** reconciles writes since the dump into the project's verified Compose restore and checks a fresh source snapshot for newer commits. Source traffic stays live. The UI reports the last checkpoint and whether another pass is needed.

## 0.7.47 · Desktop 0.1.19 — unreleased

- Select one logical database from a local VPS PostgreSQL cluster or a running Docker PostgreSQL service in **Server details → Migration**. A verified dump stays on the saved destination and can be selected again later.
- Restore into the selected project’s existing Compose PostgreSQL service. The helper checks project, cluster, database identity, target availability, disk space and archive integrity before loading data. It verifies restored row values and large objects against the snapshot. Source writes after capture need a separate synchronization step before cutover.

## 0.7.46 · Desktop 0.1.18 — unreleased

- Copy and verify service-owned Docker volumes from **Server details → Migration**. Desktop shows excluded mounts, transfer progress and a receipt for each detached destination volume. The standalone migrator checks for source changes and rereads destination data. Shared PostgreSQL and traffic stay on the source.

## 0.7.45 · Desktop 0.1.17 — unreleased

- Save multiple server enrollments, switch between them, and select another saved server as the migration destination.
- Check or install the standalone migrator on either VPS from Desktop. Stage a selected service’s Compose and environment files outside the destination’s live projects and compare their SHA-256 fingerprints. The source continues serving traffic. [Desktop migration workflow](../desktop/README.md#stage-a-service-on-another-server)

## 0.7.44 — unreleased

- Allow a controlled configuration deployment to replace a failed in-place service restart after checking the current release and route. If preparation fails before changing live state, the original recovery job is restored.

## 0.7.43 · Desktop 0.1.16 — unreleased

- Add **Server details → Migration** to connect a destination VPS and run a read-only preflight for one project. Inspect the active Compose and environment revisions, persistent mounts, and known destination conflicts.
- Ship `dockyard-migrator` as a separate Ubuntu CLI for the same host-side checks.

Cross-server preflight requires VPS service **0.7.43** on both servers and desktop **0.1.16**.

## 0.7.42 · Desktop 0.1.15 — unreleased

- Preserve the active service's saved environment when a seamless update installs a new image and the resolved environment is unchanged. Previously, a follow-up update could use the older project snapshot and drop variables added by a prior service update.

Desktop **0.1.15** bundles VPS service **0.7.42**. Install the server through **Server details → Updates** to apply the fix to future seamless service updates.

## 0.7.41 · Desktop 0.1.14 — unreleased

- Keep the active service's Compose manifest and saved environment together when a controlled restart installs a new image. This prevents `ENVIRONMENT_IDENTITY_UNKNOWN` after a previous individual environment update.
- Recover a blocked update that failed before its replacement started by verifying the previous containers and routes. The failed update stays in history, and the project can deploy again without restarting the service during recovery.

Desktop **0.1.14** bundles VPS service **0.7.41**. Install the server build through **Server details → Updates**, then click **Recover** on the affected deployment before retrying the service update.

## 0.7.40 · Desktop 0.1.13 — unreleased

- Release HAProxy server-template slots after retiring old service containers, including slots hidden beneath DNS resolution maintenance. Previously, Docker DNS could reuse a slot still forced into `DRAIN` for a healthy replacement, causing a delayed 503 after an otherwise successful rollout.
- Persist the exact drained slots before retirement so interruption recovery and rollback can complete cleanup. Re-enable slots only after verifying the retired group is stopped, wait for stale health/DNS to converge, and verify every kept replica is serving before reporting success.
- Cover recycled and unresolved slots, rollback, stop/control failures and interrupted retirement. Real HAProxy tests reproduce drain surviving an address change and exercise one- and two-replica rollouts while sending traffic.

Desktop **0.1.13** bundles VPS service **0.7.40**. Install it through **Server details → Updates** to apply the fix. Installing the Dockyard daemon leaves application containers running. Existing runtime drain flags require separate verified recovery; a daemon upgrade alone does not change HAProxy state. This entry describes local source changes until a release is published.

## 0.7.39 · Desktop 0.1.12 — unreleased

- Scope recovery locks to the affected project. Other projects can accept and execute operations; recovery evidence and checks remain intact across restart.
- Serialize online recovery with deployment side effects and keep control-service updates available when only recovery jobs remain. Pause new work briefly during updater verification so rollback cannot discard accepted jobs.
- Explain the project recovery boundary in Deployments, Services and Server details.
- Close verified failed worker restarts without requiring their health to pass, so corrected configurations can be deployed. Preserve the failed result and observed identity; keep routed or ambiguous recovery checks intact.
- Clear definitive recovery/maintenance rejections from the desktop's unconfirmed request slot. Resolve older unconfirmed requests before a new submission and provide Check & clear.
- Add per-service optional Docker health checks and configurable intervals in Configuration; suggested probes default to one minute. Existing health endpoints remain available for external monitors.

Requires VPS service **0.7.39+** for project isolation and desktop **0.1.12+** for the new controls. Rebuild the Ubuntu bundle before packaging the desktop. This entry describes local source changes until a release is published.

## 0.7.38 · Desktop 0.1.11 — 2026-10-30

- Refresh image metadata when returning to the app, after deployment completion, on Services refresh, and every minute while the project is visible. Hide previous results during project operations and when the project snapshot changes.
- Let metadata refresh replace a completed cached check while deduplicating active checks and preserving prepared image downloads.
- Discard comparisons if containers change during a registry request. Compare each service's running image separately, including services that share the same tag.

Install desktop **0.1.11** and VPS service **0.7.38** for immediate metadata refresh. Older servers remain compatible with their one-minute cache. Installing the Dockyard server update leaves application containers running.

## Desktop 0.1.10 — 2026-10-30

- Use a compact, searchable service list with a separate details panel for dependencies, container identities, logs, terminal, domains and individual updates.
- Match the supplied blue accent and neutral surfaces; align project tabs to the left.
- Review image updates from a project banner and open logs with the selected service and instance already chosen.

Bundles the same VPS service **0.7.37** as desktop 0.1.9. This desktop-only update requires no new server deployment.

## 0.7.37 · Desktop 0.1.9 — 2026-10-30

- Update a replicated stateless service by starting the full replacement group, checking every replica and switching all its Caddy upstreams together. Sibling services and databases keep running.
- Update internal API replicas behind an existing HAProxy container using the opt-in [HAProxy integration](HAPROXY_UPDATES.md). Verify discovery and health before draining old backends; retain old replicas while requests are active or proxy state is uncertain.
- Show replica counts and review the replica/proxy plan in the desktop. Older servers that report the single-container restriction now show the server update action.

Requires VPS service **0.7.37+** and desktop **0.1.9+**. Rebuild the Ubuntu bundle before packaging the desktop. Installing the Dockyard server update does not restart application containers; configuring HAProxy's private Runtime API is a separate one-time setup.

## 0.7.36 · Desktop 0.1.8 — 2026-10-23

- Connect domains while a Compose project is stopped. Assignments show **Pending activation** and activate routing after a successful start and health checks.
- Unlink individual service domains while running or stopped. DNS records and containers are preserved, and verified unlinking frees the hostname for another service or project.
- Recover interrupted domain changes by verifying their reviewed Caddy state, including removal of the last domain.

These features require VPS service **0.7.36+** and desktop **0.1.8+**. Rebuild the Ubuntu bundle with `npm run server:bundle` before packaging the desktop app so its updater includes the matching service binaries.
