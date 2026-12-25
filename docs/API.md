# Implemented API contract

The machine-readable [OpenAPI 3.1.1 contract](openapi.json) includes request examples, response schemas, error responses, authentication, and per-operation permissions. The agent embeds this file and a searchable, read-only viewer: `GET /openapi.json`, `GET /docs`, and its fixed `/docs/style.css` and `/docs/app.js` assets. These resources require TLS client authentication but no signed headers. They use only local assets and cannot execute API operations or store signing credentials. Client certificate pins apply to signed `/v1/` calls; static docs and health resources use the listener's client CA verification.

All `/v1/` operations require mTLS and the [existing signing contract](IMPLEMENTATION_SPEC.md#5-signed-request-protocol). The implementation additionally pins each signing key to a client-certificate DER SHA-256 fingerprint and a locally configured scope/project allow-list. Sign the exact transmitted body bytes and exact path/query. Identifiers are bounded ASCII; encoded paths, duplicate security headers, duplicate JSON keys, unknown JSON fields, duplicate/unknown query keys, and noncanonical scopes are rejected. Maximum body size is 128 KiB. Timestamp skew is at most 60 seconds.

The agent defaults to `https://127.0.0.1:9123`; it can bind an explicitly configured private IP. It rejects wildcard listening addresses. Access it from the backend through a private network or tunnel. `/healthz` and `/readyz` still require mTLS at the TLS listener; they do not require HMAC. Readiness currently represents local state/admission, while project `/status` checks the route and container dependencies.

| Method | Path | Required scope | Behavior |
| --- | --- | --- | --- |
| GET | `/v1/projects` | `deploy.read` | Projects allowed for this key |
| GET | `/v1/processes` | `deploy.read` plus all-project access | One-second Linux process sample with separate CPU and resident memory rankings |
| GET | `/v1/inventory` | `deploy.read` plus all-project access | Cached host-wide existing Compose/Caddy metadata, timestamps, warnings and retained observed ports |
| GET | `/v1/inventory/{id}/migration` | `deploy.read` plus all-project access | Read-only safe-first migration checks for one observed project; no takeover or secrets |
| GET | `/v1/migration/source/{id}` | `deploy.read` plus server-wide `compose.admin` | Inspect a managed project's active release and persistent mounts for a cross-server preflight |
| GET | `/v1/migration/destination/{folder}` | `deploy.read` plus server-wide `compose.admin` | Check whether the folder exists and read project identities, domains, and cached Caddy host matchers |
| GET | `/v1/projects/{id}` | `deploy.read` | Safe metadata; no environment values |
| GET | `/v1/projects/{id}/status` | `deploy.read` | Route coherence, active container health, busy state, expected downtime |
| GET | `/v1/projects/{id}/releases` | `deploy.read` | Successfully activated image/environment pairs |
| GET | `/v1/projects/{id}/services` | `deploy.read` | Recorded service inventory; native active services also include update eligibility and dependency names from the immutable Compose manifest |
| GET | `/v1/projects/{id}/domains` | `deploy.read` | SQLite inventory of assigned/reserved domains and known Cloudflare record IDs |
| GET | `/v1/projects/{id}/configuration` | `deploy.environment` plus server-wide `compose.admin` | Private editable Compose and main `.env`; named-file metadata by default, named contents with `?env_files=1`; returns the draft when saved |
| GET | `/v1/projects/{id}/logs` | `deploy.logs` | Bounded, redacted snapshot |
| GET | `/v1/jobs/{job_id}` | `deploy.read` | Job outcome/phases/warnings; key must allow its project |
| GET | `/v1/ports/next` | `projects.write` | Next free allowed port; optional `count=1..3` returns up to three; advisory, not a reservation |
| GET | `/v1/audit?after=0` | `deploy.read` plus all-project access | Next 100 transactional audit events |
| POST | `/v1/projects` | `projects.write` | Create project files, reserve ports/domain, install maintenance route |
| PUT | `/v1/projects/{id}/routes` | `sites.write` | Replace assigned domain list; update ports while stopped |
| POST | `/v1/projects/{id}/route-setup-preview` | `projects.write sites.write` | Review connecting or unlinking domains for one Compose service |
| POST | `/v1/projects/{id}/route-setup` | `projects.write sites.write` | Apply the reviewed service domain connection or unlink |
| POST | `/v1/projects/{id}/dns` | `dns.write` | Create a Cloudflare record for an already assigned subdomain |
| POST | `/v1/projects/{id}/draft` | `deploy.environment` plus server-wide `compose.admin` | Save Compose and environment files without deploying |
| POST | `/v1/projects/{id}/deploy` | `deploy.execute`; also `deploy.environment` when new environments supplied | Validate Compose YAML; full-stack deployment or `mode: seamless` configuration rollout (also requires `projects.write sites.write`) |
| POST | `/v1/projects/{id}/service-update-preview` | `deploy.environment deploy.execute`; Seamless also needs `projects.write sites.write` | Review a selected service, immutable configuration, routes and network identities; no live mutation |
| POST | `/v1/projects/{id}/image-status` | `deploy.read` | Start/poll a background GHCR metadata check; no image layers or containers changed |
| POST | `/v1/projects/{id}/image-prepare` | `deploy.execute` and server-wide `compose.admin` | Start/poll a selected-service image download; containers and routes stay running |
| POST | `/v1/projects/{id}/service-update` | Same as preview; server-wide `compose.admin` required | Pull and update only the reviewed service; apply saved .env; skip only unchanged image and environment; preserve dependencies |
| POST | `/v1/projects/{id}/rollback` | `deploy.rollback` | Activate a retained Compose/environment configuration |
| POST | `/v1/projects/{id}/restart` | `deploy.execute`; also `deploy.environment` when applying a saved Compose `.env` | Rolling in blue-green mode; downtime in single-slot mode; 0.7.27+ applies the latest saved environment |
| POST | `/v1/projects/{id}/stop` | `deploy.stop` | Confirmed maintenance route, drain, then stop identified services |
| POST | `/v1/projects/{id}/start` | `deploy.lifecycle`; also `deploy.environment` when applying a saved Compose `.env` | Restore the recorded release from stopped state; 0.7.27+ applies the latest saved environment |

Mutations require `Content-Type: application/json`, stable `Idempotency-Key` and `X-Request-ID`, and have no query parameters. Retries must preserve actor, request ID, method, path, canonical scopes, and raw body, while refreshing timestamp/signature. The transport key may rotate. The identical stored acceptance envelope is returned even when the original job has completed; poll its job ID for the current outcome. Different content returns `409 IDEMPOTENCY_CONFLICT`; reusing a request ID under a different idempotency key returns `409 REQUEST_ID_CONFLICT`. The first version retains identity records until a planned archival mechanism is implemented.

```json
{"job_id":"job_illustration","project_id":"demo","action":"deploy","status":"queued"}
```

## Create and deploy

New projects omit `template_id` and require a server-wide credential explicitly granted `compose.admin`, in addition to normal signed action scopes. This grants root-equivalent Docker control. Domains are optional; single-instance is the default in every environment.

```json
{"id":"demo","app_id":"demo","environment":"production","domains":[]}
```

After the create job succeeds:

```json
{"environment":"production","compose_yaml":"services:\n  web:\n    image: nginx:${TAG}\n    ports: [\"8080:80\"]\n","env_file":"TAG=alpine\n"}
```

Docker Compose validates the YAML and environment inputs before admission. Compose is limited to 64 KiB and the main `.env` plus all named environment contents share a separate 64 KiB UTF-8 limit; signed JSON bodies must fit the 128 KiB request limit. Build contexts and unmanaged external files must exist on the VPS. `env_file` contains raw main dotenv contents; omission reuses the saved Configuration `.env`, falling back to the deployed snapshot. Compose-mode deployments always require `deploy.environment`. No template, mandatory `app` service, registry allowlist or image digest is required.

Optional `domains`, `route_service` and `route_port` on creation enable managed Caddy routing. Only compatible stateless production stacks support `zerodowntime: true`. See [Compose deployments](COMPOSE.md) for lifecycle, blue-green, persistent-data and rollback behavior. Older projects explicitly created with `template_id` retain the [legacy policy](LEGACY_COMPOSE.md).

`env_files` optionally maps additional filenames to raw contents, for example `{".env.frontend":"PUBLIC_API_URL=https://api.example.com\n",".env.backend":"TOKEN=secret\n"}`. Up to 16 additional files are supported. Names must start with `.env.` followed by 1–64 ASCII letters, digits, underscores, periods or hyphens, beginning with a letter/digit; `..` and path separators are rejected. Main `.env` stays in `env_file` and supplies Compose `${VARIABLE}` interpolation. Each named file is used only where a service explicitly references it, such as `env_file: .env.backend`.

`POST /v1/projects/{id}/draft` accepts `compose_yaml`, optional `env_file` and optional `env_files`, and responds with `{project_id, draft_sha, saved:true}`. Omitted environment fields preserve saved/current values; `env_file: ""` clears main contents and `env_files: {}` clears the managed named-file map. An explicit map is the complete set of named files for that save/deploy. Host files are not silently added to explicit deployment maps. Saving does not validate Compose or change running containers. Successful deployment clears only the exact deployed draft, including named files.

`GET /v1/projects/{id}/configuration` returns `env_files_supported: true` and sorted `env_file_names` on supporting servers. Its default response preserves the main `env_file` for compatibility and omits named contents. Request the exact optional query `?env_files=1` to also receive the `env_files` map (including `{}`). Other query values, unknown keys and duplicates are rejected. This explicit opt-in lets native clients fetch named secrets only after the environment-read authorization step; older desktops never receive new named contents in their default response. Reads combine saved/current named snapshots with safely readable existing `.env.*` files in the VPS project folder so they can be selected and adopted by the editor; managed contents take precedence. These secrets require `deploy.environment` and server-wide `compose.admin`, use `Cache-Control: no-store`, and are excluded from ordinary project/job metadata. Named files are captured in immutable deployment revisions, preserved by service updates and lifecycle actions, and mirrored to the project folder only after successful activation. Removing a file from the managed map does not delete an unrelated host file or remove its Compose reference. Legacy template projects reject `env_files`.

## Routes and DNS

`GET /v1/processes` returns `sampled_at` and two arrays, `cpu` and `memory`, each limited to the 20 highest positive readings in descending order. Each entry includes `pid`, the short kernel `name`, optional Docker `container` name, `cpu_percent` across all host cores, and `memory_bytes` (resident memory including shared pages). Only processes present in both reads with matching start times are counted. This live sample is independent of cached inventory. No arguments, command lines or environment values are read. Two concurrent samples are allowed. Unavailable counters return `503 PROCESS_STATS_UNAVAILABLE`.

`GET /v1/ports/next` checks the configured allowed port range, durable managed and observed reservations, Docker published ports, and host listeners. The default response remains `{"port":3005,"reserved":false}`. Supply `?count=3` to read the next three distinct available ports in ascending order: `{"port":3005,"ports":[3005,3007,3008],"reserved":false}`. An explicit `count` of 1, 2, or 3 includes the `ports` list; fewer entries are returned when fewer ports are available. An empty pool returns `409 PORT_POOL_EXHAUSTED`. These checks do not reserve ports, so availability can change before deployment.

Project, release, service and domain inventory reads use SQLite without accessing project files or live adapters. Service entries contain `slot`, `name`, `image`, `template_id`, `compose_revision` (omitted for legacy releases) and `environment_revision`. Domain entries contain `hostname`, `assigned` and optional `dns_record_id`; retired reservations remain visible with `assigned: false`. These are recorded metadata, not live health, DNS propagation or Caddy verification. See [database storage and migration](DATABASE.md).

`PUT /v1/projects/demo/routes` replaces the domain list:

```json
{"domains":["new.example.com"],"port":3005,"secondary_port":3006}
```

Port changes require the project to be stopped; omitted ports stay unchanged. Domain-only changes can apply to running projects. Caddy manual sites/control-plane domains are protected. Domains/ports removed through this endpoint stay reserved; use the reviewed service-domain unlink below to release a hostname. Mode/template migration and automatic retirement are deferred.

For individual Compose service domains, use `POST /v1/projects/demo/route-setup-preview` with server-wide `compose.admin` authority:

```json
{"expected_release_id":"rel-current","domains":["api.example.com"],"service":"api","container_port":3000}
```

Submit the same body plus the returned `review_sha256` to `/route-setup`. Running projects reuse a verified published binding or review a controlled deployment to add one (`deploy.execute` is also required for that deployment). Stopped projects return `pending_activation: true` and `containers_unchanged: true`: the assignment is saved with a Caddy unavailable page, while the release and stopped containers stay in place. Start compiles the saved private bindings, discovers Docker's assigned ports, checks health, and only then activates proxy routing. A failed start leaves the domains pending. The desktop displays **Pending activation** for assigned domains while the project is stopped.

To unlink, include `"unlink": true` in both preview and apply, naming the currently assigned service and container port. This returns a `route_unlink` job that removes only the selected domains and their imported Caddy templates. It does not inspect, restart, or stop containers and works while running or stopped. DNS records are preserved. Explicit unlink releases the hostname reservation after the route change is verified, allowing another service or project to use it; known DNS records remain visible as unassigned. An unassigned domain returns `409 DOMAIN_NOT_ASSIGNED`, and a changed service or port returns `409 DOMAIN_TARGET_MISMATCH`. Unlink cannot be combined with `replace_existing_rules`. Both operations reject stale releases/reviews, active jobs, recovery blockers, and whole-stack blue/green projects.

`POST /v1/projects/demo/dns`:

```json
{"hostname":"new.example.com"}
```

The hostname must already belong to the project's domain list and be a subdomain of a configured Cloudflare zone. Record type is A/AAAA according to the locally configured origin IP. Callers cannot choose record content, zone IDs, proxy mode, or TTL. An exact record with this server/project ownership marker is an idempotent no-op; unrelated records are rejected. DNS creation and route updates are separate jobs. No cross-service atomicity, automatic DNS deletion, propagation, or public TLS readiness is claimed. Cloudflare uses a zone-restricted DNS API token ([Cloudflare API](https://developers.cloudflare.com/api/resources/dns/subresources/records/methods/create/)).

## Lifecycle, logs, errors

Rollback accepts `{"release_id":"rel_illustration"}` or `{}` for the preceding activation. Restart/start accept `{}`. Stop requires `{"confirmation":"demo"}`. Deploy rejects a stopped project; start restores its recorded release. Single-slot failures after maintenance leave traffic in maintenance until an explicit start succeeds.

Logs accept `service` (default `app`, must belong to the selected slot revision), `slot=active|inactive|blue|green`, `tail=1..2000` (default 200), and `since` as a positive Go duration up to 24h (default 30m). Response: `{"slot":"blue","service":"app","logs":"...","truncated":false}`. Output is capped at 2 MiB, stripped of unsafe controls, and redacted against retained app and companion environment values. Application-transformed/unrelated secrets cannot be reliably recognized; applications must avoid secret logging.

Log reads have a separate concurrency cap of two. Redaction refuses more than 5000 distinct retained values or 1 MiB of unique value data with `LOG_REDACTION_LIMIT`, rather than exposing output or allowing unbounded redaction work.

One outstanding job per project returns `409 PROJECT_BUSY` until completion; unrelated projects enter a global FIFO with one worker. Queue/project/history quotas reject further work when exhausted. From 0.7.39, uncertain side effects use `recovery_required` and block mutations/reviews only for the affected project (`503 RECOVERY_REQUIRED`). Other projects continue through the queue, including after a daemon restart. The affected project's logs, configuration drafts and recovery remain accessible. Recovery and deployment side effects are serialized; online recovery returns `409 PROJECT_BUSY` while the worker is executing another operation. Shared Caddy changes still require coherent disk/live routing. State/database failures and the brief control-service update maintenance window remain server-wide gates (`503 STATE_WRITE_FAILED` / `UPDATE_IN_PROGRESS`). `/readyz` reflects these server-wide gates rather than individual project recoveries. See [recovery](INSTALL.md#interrupted-jobs).

Errors follow `{"error":{"code":"PORT_IN_USE","message":"The operation could not be completed.","request_id":"..."}}`. Auth failures are 401; scope/project failures 403; invalid inputs 400/422; missing resources 404; conflicts 409; quotas 429; unavailable dependencies/recovery 503. A job accepted with 202 reports any later failure on its job resource.

## Individual service update request

Preview and execute use `expected_release_id` (the current full Compose slot release), `service` and `mode` (`restart` or `seamless`). Seamless requires `container_port` and accepts `readiness_path`; restart omits both. Execute additionally sends the exact preview's `review_sha256`. No source files or environment values are transmitted. The latest saved Configuration main and named environment files are resolved against the deployed Compose file and applied to the selected container; other draft Compose edits require a full configuration deployment. The review is bound to the resolved environment, project snapshot, previous image, actual Docker networks, routes and available ports. Changed reviews return `409 SERVICE_REVIEW_CHANGED`. Accepted jobs use action `service_update` and retain the full recovery plan privately; retries return the same job. GET services adds `updatable`, `seamless`, `container_ports` and `update_reason`, and shows the active service image/manifest from the recorded override.

From 0.7.22, seamless preview returns only the selected service's assigned domains, including explicit `service_routes`. Its `container_port` must match those routes (`409 SERVICE_ROUTE_MISMATCH` otherwise); routing several container ports requires controlled restart. The candidate records its own container port and readiness path, and Caddy generation resolves each domain through its selected service's current instance. Sibling instances and routes survive cutover, rollback and reconciliation. Free reserved service ports are reused; the pool grows if all entries are occupied by active replacements.

Replica-aware updates preserve `scale` / `deploy.replicas`, bind review to every previous container identity, verify every replacement, and proxy managed domains to all replacement ports. Preview adds `replicas`; active service instances can include `replicas`, `container_ids` and `ports`, with singular `port` retained for compatibility. Private route binding groups are persisted but omitted from public project responses.

Internal services may opt into the [HAProxy integration](HAPROXY_UPDATES.md) using Compose labels. GET services and update preview add `load_balancer`. Such seamless previews return an empty `domains` array and still require the configured `container_port`; no domain or Caddy route is created. Review also binds the owned proxy identity, backend and shared network. Execution verifies all new proxy backends before draining old ones and verifies zero active sessions before retirement. Uncertain proxy transitions preserve both groups and require actual proxy reconciliation; identical Caddy routes are not proof of a completed switch. Configuration-wide seamless deployments remain limited to routed website services.

## Seamless configuration deployments

From VPS service 0.7.24, `POST /v1/projects/{id}/deploy` accepts `mode: "seamless"` with the submitted `compose_yaml`, `env_file`, and a nonempty `expected_release_id`. Requires `deploy.environment deploy.execute projects.write sites.write` and server-wide Compose authority. Running production single-stack projects with managed domains can replace changed eligible website services while keeping databases and unchanged services running. The resolved configuration is compared with the current full release; additions/removals, shared resource edits, network/mount changes, worker/database changes, local builds, and incompatible app settings are rejected before Docker mutations. Domain or route-target changes require a controlled deployment. An unchanged configuration can still pull the routed apps' current image tags.

Accepted jobs use `configuration_update`. Environment-only changes create replacements even when image IDs match. All replacements pass health checks before a single route switch; old apps drain before retirement. Failed readiness leaves the previous source/environment release active. Post-switch failure restores the old routes when the old instances can be verified. Interrupted jobs reconcile verified old/new route snapshots without guessing. Successful activation records the submitted full source/environment as current and clears only the deployed draft. `mode: "restart"` (or omitted mode) retains full-stack deployment behavior. There is no automatic fallback from seamless to restart.

From 0.7.25, `image-status` accepts `{ "expected_release_id": "rel-current" }`; `image-prepare` additionally requires `service` and accepts optional `retry: true` to retry a failed pull. Both are signed POST requests that return a task snapshot: `202` on start, `200` on subsequent polls. States are `checking`/`pulling`, `ready`, or `failed` with a safe error code. Poll at about 1.5 seconds while active. These bounded, deduplicated tasks change only the image cache, do not reserve the project, and do not return a durable deployment job. Checks are cached for one minute and pulls for ten minutes per exact project snapshot. From 0.7.38, optional `refresh: true` on `image-status` replaces a completed cached check, shares any in-flight check, and preserves prepared image downloads. Send it only when starting a fresh metadata check, then omit it when polling. It requires the same `deploy.read` scope and is rejected on `image-prepare`. Registry checks report per-service `available`, `current`, `pinned`, or `unknown`, with configured image references and comparable running and registry digests (platform manifest digests for containerd images, configuration digests for classic Docker images); failures never imply an image is current. If containers change during a registry request, the comparison is discarded with `SERVICE_IMAGE_CHANGED` and should be checked again. `service-update-preview` returns `prepared_image` when a completed pull is available and binds that digest into its review hash. Execution journals that digest and inspects it locally without pulling the mutable tag again. Expiry or snapshot changes invalidate the review; older clients that did not prepare an image retain the normal pull-before-start behavior.
