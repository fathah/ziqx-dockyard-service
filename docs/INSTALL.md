# VPS installation and recovery

This is a staging installation procedure, not a record of an installed agent. Run on a disposable Linux VPS first. The agent controls Docker and is consequently privileged at the host level. Native TLS/HMAC and constrained operations reduce its exposed capabilities; systemd hardening does not make Docker access an unprivileged boundary.

## Prepare the host

You can download prebuilt Ubuntu x86-64 binaries from GitHub Releases after pushing to the `release` branch, verify their checksums, and install them as described in [automated releases](RELEASES.md). The source-build procedure below is an alternative.

Use a patched, supported Linux distribution, Docker Engine, Docker Compose >=2.30, and Caddy. The agent requires a trusted `caddy` service account. Keep the Docker and Caddy admin APIs off public networks. Pin the actual versions used in acceptance testing. The repository has a Go 1.24 language floor; build production releases with a current patched Go toolchain. The provided Linux builder selects Go 1.27.1 ([Go releases](https://go.dev/dl/)). It is a build/export image, not the daemon's runtime image.

```sh
make linux-build
sudo install -o root -g root -m 0755 bin/linux/dockyard /usr/local/bin/dockyard
sudo install -o root -g root -m 0755 bin/linux/dockyardctl /usr/local/bin/dockyardctl

sudo install -d -o root -g root -m 0700 /etc/dockyard /etc/dockyard/tls /etc/dockyard/docker /var/lib/dockyard /docker
sudo install -d -o root -g caddy -m 0750 /etc/caddy/dockyard
sudo install -o root -g root -m 0600 deploy/config.example.json /etc/dockyard/config.json
```

Review the example configuration and replace every placeholder before startup. New Compose projects need no templates. The sample grants `compose.admin` to its server-wide credential, which permits root-equivalent host control through Compose. Keep this credential private. Configure project quotas, reserved ports/control-plane hostnames, and optional Cloudflare settings.

Docker Compose validates submitted stacks and `.env` contents. Ordinary image tags, multiple services, networks, builds, mounts and volumes are supported. Additional files/build contexts must exist on the VPS. Keep databases in the same Compose stack; eligible production apps can use individual Seamless updates with healthchecks. Database and worker updates use a controlled restart. See [Compose deployments](COMPOSE.md). The [legacy sample](../deploy/config.legacy.example.json) is retained for existing template-mode installations; do not remove templates referenced by existing projects.

## Caddy and API network access

Merge [Caddyfile.include.example](../deploy/Caddyfile.include.example) into the existing main Caddyfile: one global `admin unix//run/caddy/admin.sock|0600` option and a top-level `import /etc/caddy/dockyard/*.caddy`. Keep manual sites outside the managed include. Make the main file root-owned and not group/other writable. Test it with the installed Caddy before enabling the agent. Caddy supports permissioned Unix socket administration ([Caddy conventions](https://caddyserver.com/docs/conventions), [admin option](https://caddyserver.com/docs/caddyfile/options#admin)).

If needed, install this Caddy systemd drop-in to create its private runtime directory:

```ini
[Service]
RuntimeDirectory=caddy
RuntimeDirectoryMode=0700
```

The agent checks that the admin socket has mode 0600 and that its ancestors are owned by root or the trusted `caddy` account without group/other write permission. Caddy must be the sole route writer alongside the coordinated agent. Out-of-band config edits cause a disk/live divergence and block route changes.

The root systemd service retains `CAP_DAC_OVERRIDE` so it can traverse Caddy's private service directory and connect to the caddy-owned socket. Its bounding set permits only this capability; `NoNewPrivileges`, the read-only filesystem mounts and configured writable paths still apply. An empty capability bounding set prevents the agent from reaching this private socket even when its Unix user is root.

### Repair `CADDY_UNAVAILABLE` on an older installation

In the current Mac app, open **Server details → Access & health → Check access** and use the repair button for the flagged check. **Repair private connection** configures the private socket and its standard runtime directory; **Repair socket access** fixes the Dockyard service capability; **Sync saved routes** reviews the saved configuration before activation. The domain connection form exposes the same checks and repairs. Review each change, approve with Touch ID, and run checks again. The manual procedures below remain available for server administrators.

This error means the agent could not read Caddy's live configuration. It does not by itself mean the website is down. Check the actual VPS before changing configuration:

```sh
sudo systemctl is-active caddy
sudo systemctl show dockyard -p User -p CapabilityBoundingSet
sudo test -S /run/caddy/admin.sock && echo socket-present || echo socket-missing
sudo curl --max-time 5 --silent --show-error --output /dev/null --unix-socket /run/caddy/admin.sock --write-out 'Caddy HTTP %{http_code}\n' http://127.0.0.1/config/
```

Expect HTTP 200. A socket file can exist without a listener. If curl reports a connection failure and HTTP 000, inspect `sudo ss -xlpn` and Caddy's active admin endpoint. If the Caddyfile has no global `admin unix//run/caddy/admin.sock|0600` setting, Caddy may still be using its default loopback TCP endpoint. Verify that endpoint separately before applying a graceful reload to configure the private socket. Changing Dockyard's capabilities or updating its binary does not repair an absent Caddy listener.

To repair that specific case, first verify `http://127.0.0.1:2019/config/` returns HTTP 200 and that the saved Caddyfile represents the running sites. Back up the Caddyfile and add the private admin option to its existing global block, or prepend this block if none exists. Preserve all website blocks and imports:

```caddyfile
{
    admin unix//run/caddy/admin.sock|0600
}
```

Ensure `/run/caddy` is owned by `caddy` with mode 0700 and has the runtime-directory drop-in above for future boots. Validate the updated Caddyfile, then reload through the **currently running TCP endpoint**, rather than the new socket:

```sh
sudo caddy validate --config /etc/caddy/Caddyfile --adapter caddyfile
sudo caddy reload --config /etc/caddy/Caddyfile --adapter caddyfile --address 127.0.0.1:2019
sudo curl --max-time 5 --silent --show-error --output /dev/null --unix-socket /run/caddy/admin.sock --write-out 'Caddy HTTP %{http_code}\n' http://127.0.0.1/config/
```

Run the reload only if validation succeeds. Caddy supports graceful configuration reloads ([reload documentation](https://caddyserver.com/docs/command-line#caddy-reload)). Verify HTTP 200 from the socket before retrying Dockyard's update review. If the TCP endpoint does not answer, identify the actual active endpoint before attempting this procedure.

For the supplied root unit, if Caddy is active, its socket answers, and `CapabilityBoundingSet=` is empty, an old systemd unit is blocking socket access. The desktop binary updater preserves the installed service unit, so a binary upgrade does not repair this setting. Wait until no Dockyard jobs are queued or running, then run `sudo systemctl edit dockyard` and save this drop-in:

```ini
[Service]
CapabilityBoundingSet=CAP_DAC_OVERRIDE
```

Apply it to the control service:

```sh
sudo systemctl daemon-reload
sudo systemctl restart dockyard
sudo systemctl show dockyard -p CapabilityBoundingSet
```

Only Dockyard restarts; Docker, Caddy and application containers remain running. Retry the service update review. Do not loosen socket permissions or expose the Caddy admin API publicly. If the capability was already present, or the socket check failed, inspect `sudo journalctl -u caddy -u dockyard -n 50 --no-pager` and verify the configured `caddy_admin_socket` against the private admin option above. A missing/inactive socket or mismatched Caddy instance needs its own repair; the capability change will not fix it.

The agent defaults to `127.0.0.1:9123`; only loopback/private IPs are accepted. Use a private control network or an SSH tunnel from the Super Admin backend. Restrict network ingress to that backend with your host/network firewall. The server certificate SAN must match the IP/name the backend verifies. Keep the agent's end-to-end mTLS connection intact; an ordinary public Caddy reverse proxy would change the peer certificate and must not be added without a separately designed gateway contract.

## Credentials

Provision a server TLS certificate/key and a dedicated control-plane client CA. The CA private key stays off the VPS. The backend/operator client has its own certificate/key and verifies the agent's server certificate. Each configured HMAC key is additionally pinned to that client's certificate DER hash:

```sh
openssl x509 -in client.crt -outform DER | openssl dgst -sha256
```

Put only the lowercase hexadecimal hash in `certificate_sha256`. Store each HMAC secret and the separate stable idempotency fingerprint secret as base64-encoded random bytes (at least 32 bytes). Create them in a private administrative session, without exposing them in shell history or application logs. Files referenced as secrets must be root-owned mode 0600; all ancestors must be root-owned and not writable by other users. Set the TLS private key to 0600 as well.

Registry credentials belong in the root-owned private Docker config directory. Grant read access to the approved GHCR repositories. Credential helpers must be installed in the runner's fixed `/usr/bin:/bin` PATH or use an appropriate root-protected Docker config. The runner does not inherit the agent's environment, HMAC keys, SSH agent, or arbitrary Docker endpoints.

Cloudflare is optional: remove the entire `cloudflare` object when unused. When enabled, provide a DNS edit token restricted to the configured zone(s), its private token file, zone IDs, and this VPS's public origin IP. Clients cannot substitute a zone/IP. Prefer DNS-only records while testing certificates, then validate the selected proxy mode separately.

Use separate keys with narrow project and scope lists for automation, logs, and provisioning. `projects: ["*"]` grants every project and access to audit records when combined with `deploy.read`; grant it only to the administrative backend. Key rotation may keep both old/new entries temporarily. Both require matching certificate pins. Remove a compromised key/pin and restart the agent to revoke its access; replace CA/certificates if their trust is compromised.

## Private registries

Log in once as root (`docker login ghcr.io`). Before any command that may pull (`up`, `pull`, `build`), Dockyard writes `<state_dir>/docker/config.json`: its `docker_config` settings (read-only) plus root's registry logins from `/root/.docker/config.json`, as plain entries, and runs Docker with that directory. If root uses a credential helper (`credsStore`/`credHelpers`, e.g. `pass`), Dockyard runs the helper as root with root's `HOME` to read those logins. Root's login wins for a registry both define; without root logins Docker uses `docker_config` directly. Each deployment log records which registry logins were used. The service unit uses `ProtectHome=read-only` (0.7.12+) so it can read `/root/.docker`; the Mac app installs the updated unit during server updates.

## Start and call

For existing `/docker` projects and Caddy sites, run `sudo dockyard -config /etc/dockyard/config.json -sync-existing` with the daemon stopped to populate safe production inventory first. Normal startup refreshes it and repeats every five minutes. Manual sites and Compose files remain unchanged; existing deployments require an explicit migration before lifecycle control. See [existing services and 24/7 operation](EXISTING.md).

```sh
sudo /usr/local/bin/dockyard -config /etc/dockyard/config.json -check
sudo install -o root -g root -m 0644 deploy/dockyard.service /etc/systemd/system/dockyard.service
sudo systemctl daemon-reload
sudo systemctl enable --now dockyard
sudo journalctl -u dockyard
```

`-check` checks policy, ownership, TLS credentials, and HMAC material without starting the service. Startup additionally requires compatible Compose and a protected Caddy admin socket. The process lock prevents two agents or recovery commands from controlling the same state directory. Paths in the supplied unit match the example policy; update its `ReadWritePaths` if your root policy uses other locations.

Importing reviewed existing domain routes requires write access to the main Caddyfile's **parent directory**, as well as the generated sites directory. Dockyard replaces files atomically by creating and renaming a temporary file in that parent. The supplied unit allows `/etc/caddy` while retaining `ProtectSystem=strict`. Older installations that allow only `/etc/caddy/dockyard` fail with `CADDY_FILE_WRITE_FAILED` during route import, even as root. Binary updates preserve the installed unit. Add the following systemd drop-in for such installations, then reload the unit configuration and restart Dockyard:

```ini
# /etc/systemd/system/dockyard.service.d/60-caddy-write.conf
[Service]
ReadWritePaths=/etc/caddy
```

Use the configured Caddyfile's parent and sites directory if they are elsewhere. This setting appends to existing writable paths. If an update already needs recovery, stop Dockyard and reconcile that exact job before starting it again (see below); do not retry while the recovery lock remains. Version 0.7.3 checks directory write access during route-import review and returns `CADDY_CONFIG_WRITE_REQUIRED` before admitting an update.

Example client request from the backend/operator host:

```sh
dockyardctl -url https://127.0.0.1:9123 -server vps-01 \
  -key-id control-01 -key-file /secure/control-01.key \
  -cert /secure/client.crt -key /secure/client.key -ca /secure/server-ca.crt \
  -scopes projects.write -actor operator-01 \
  -method POST -path /v1/projects -body /secure/create-project.json \
  -idempotency create-demo-01 -request-id req-create-demo-01
```

Keep request body files containing environment values private. Reuse the same operation/request IDs and exact body for uncertain retries. The client refuses mutations without explicit retry IDs. Poll `/v1/jobs/{job_id}` using `deploy.read` before submitting dependent operations.

## OpenAPI reference

Open `https://127.0.0.1:9123/docs` through the same private network/tunnel, using a browser configured to trust the server CA and present a trusted operator client certificate. The viewer is read-only; it does not accept HMAC secrets or execute operations. It contains no CDN assets. Documentation and health access verify the client CA at the listener; signed API calls additionally verify the configured certificate pin and key permissions.

To download the OpenAPI contract without a browser:

```sh
curl --cacert /secure/server-ca.crt \
  --cert /secure/client.crt --key /secure/client.key \
  https://127.0.0.1:9123/openapi.json --output dockyard-openapi.json
```

All documentation assets are embedded in the Go binary. Rebuild and install the agent to publish documentation changes alongside API changes.

## Deployment environment selection

New project creation requires `app_id` plus `environment`; new Compose deploy requests require the same environment as the target project. Grant the operator key each environment's project ID explicitly. The CLI prompts if the body omits the choice, or accepts `-environment development|staging|production` for unattended calls. Reuse that flag/value, unchanged body file and the same request/idempotency IDs for retries. See [environment isolation and upgrades](ENVIRONMENTS.md).

## Interrupted jobs

Any job left running at restart becomes `recovery_required`. Unknown route/DNS outcomes also use that state. From 0.7.39, the recovery lock applies only to the affected project; other projects can accept and execute jobs. Read APIs, configuration draft saving and Dockyard server updates remain available. Recovery does not mark a failed deployment healthy or bypass container/route verification. Shared Caddy changes still require coherent disk/live routing. Stopping the agent never stops serving apps.

Control-service updates refuse queued/running work, but allow recovery-only jobs and preserve their exact records. During replacement and startup verification, the updater holds `/var/lib/dockyard/maintenance.lock` exclusively. The daemon pauses admissions and worker claims until it is released; a crashed updater releases the advisory lock automatically, so the file itself does not leave a permanent block. This prevents accepted work from being lost if the update has to restore its database backup.

Inspect the job/status, then stop the daemon and reconcile locally:

```sh
sudo systemctl stop dockyard
sudo /usr/local/bin/dockyard -config /etc/dockyard/config.json -reconcile-job job-ACTUAL_ID
sudo systemctl start dockyard
```

For projects with managed routes, reconciliation requires the full live Caddy JSON to match the adapted disk config, an exact generated route snippet, and a healthy container with the recorded image/environment identity for any serving slot. Version 0.7.5 also recovers single-instance native Compose lifecycle jobs without managed routes: it observes the complete Compose namespace, verifies original adoption IDs or a unique pinned configuration hash match, and checks the identified running release's health and service counts. All verified containers stopped/absent means the project is stopped. Foreign/recreated unlabelled containers, ambiguous releases and changed observations keep recovery blocked. Separate service overrides require their existing dedicated recovery path. External Caddy routes and Compose source files are preserved. DNS recovery recognizes or creates only the exact locally authorized ownership-marked record. It never guesses from health alone, reloads Caddy, or stops containers. The interrupted request remains failed with `JOB_INTERRUPTED_RECONCILED`; project state reflects the observation. A fresh drain is required before the next deployment reuses a retained slot.

For individual service updates, recovery verifies the original routes and service identity if traffic has not switched. An interruption in `pulling` occurs before any candidate start; reconciliation preserves the current services and the reusable reserved ports. If a candidate was journaled, recovery may clean up that verified candidate, or finish draining the old app after positively verifying the new route and app. Waiting or refreshing does not clear a recovery lock. Inspect the Dockyard journal for the interruption's cause before retrying. Version 0.7.2 fixes a crash after pulling the first individual service update from a persisted job; update the server before retrying that failure.

If the filesystem/live route is divergent, no recognized snippet exists, or the serving container cannot be verified, reconciliation refuses to clear the block. Preserve evidence and restore a known, coherent configuration under an explicit operator recovery procedure. Automatic compensation of these cases is not implemented. A failed initial provisioning job is left visible rather than silently adopted or retried.

From 0.7.39, a failed controlled restart of a service without assigned public domains can be closed even while it is unhealthy: recovery verifies its immutable Compose configuration hash, image, replica/container identity and unchanged public routes. It records the observed replacement and finishes the job as failed with `SERVICE_UNHEALTHY_RECONCILED`, preserving a diagnostic that health is still failing. The project can then accept a corrected configuration deployment using Controlled restart. No container is started or stopped by this recovery branch. Routed apps, unknown identities, changed routes, and ambiguous configuration remain subject to their existing recovery checks.

When a controlled service restart fails during container start, a controlled full configuration deployment can replace its recovery job after validating the new Compose, checking the expected release, and verifying the existing route. Route changes and seamless updates still require recovery. A replacement that fails before changing live state restores the original recovery job.

Desktop 0.1.12 clears a first-attempt `503 RECOVERY_REQUIRED` or `UPDATE_IN_PROGRESS` rejection rather than keeping an unconfirmed write. Existing unconfirmed writes can be resolved with **Check & clear**; a new submission also tries a read-only request lookup first. It clears a request only after the server confirms absence and the signed-request settling window has elapsed, or tracks the accepted job if one exists. Unknown network outcomes are retained for inspection rather than resent automatically.

## Backups and quotas

Metadata lives in `state_dir/state.db` (default `/var/lib/dockyard/state.db`). Startup automatically migrates the original SQLite schema and imports missing verified service metadata. Back up the matching state/artifacts before upgrading; do not downgrade a migrated database to an older binary. See [database storage and migration](DATABASE.md).

Back up the SQLite database through a consistent SQLite backup or while the stopped agent has closed it; include project files, immutable Compose/environment revisions, managed Caddy snippets, root policy, and the stable fingerprint key. Back up managed Docker named volumes using an application-consistent database/data backup procedure as well. Treat the entire backup as sensitive. Restore all of these as a matching set and reconcile before accepting writes. Do not copy just `state.db` while ignoring an active WAL.

The first implementation does not automatically remove history, images, environment revisions, or retired port/domain reservations. It caps stored jobs at 10,000, top-level environment entries at 500 (companion directories also count), Compose revisions at 500, and activations at 500 per project, then rejects new work. Monitor disk space and plan a tested archival/retention mechanism before production. Files created before an acceptance transaction fails can become protected orphans; never remove a referenced revision. No broad Docker prune, volume deletion, or Compose down is used.
