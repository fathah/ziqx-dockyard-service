# Compose deployments

New Dockyard projects use **Docker Compose YAML and `.env` contents**. No templates, required service names, image repository allowlists, or mandatory image digests. Docker's installed Compose version validates and resolves the configuration.

## Desktop

1. Update the VPS service using **Server details → Server software**.
2. For an existing enrollment, select **Required server access → Compose management → Enable with Touch ID** once. New installations enable management during setup.
3. Create a project and choose a flavor: development, staging, or production. Configure its domains and web service if using Caddy. Deploy the complete stack first; update individual services from Services afterward.
4. Once creation succeeds, open the project and choose **Deploy Compose**. Import or paste Compose YAML and `.env` in **Configuration**, then choose **Deploy all services**. New projects open an empty editor without fetching a nonexistent release. The native `.env` picker supports hidden files with Command–Shift–period.
5. For another flavor, choose **Add flavor** on the project, select an unused environment, and give it its own domains and files. This preserves the same application identity. Existing flavors cannot be created twice.

Services without an explicit `env_file` receive the project’s `.env` as their default container environment. Explicit `environment` entries take precedence; services with an explicit `env_file` keep their selected files.

In the `.env` tab, select `.env`, `.env.frontend`, `.env.backend`, or another named file to edit. Use **Add file** to create a named file, and **Import** to replace the selected file. Save and deploy include all files in the editor; switching the selected file retains your edits. An empty main `.env` clears saved main values. The older Deploy Compose dialog leaves saved values unchanged when its environment field is blank; import an empty file or enter `# empty` there to clear them.

Dockyard assigns its own Compose project identity and ownership labels; supplied top-level `name` and `COMPOSE_PROJECT_NAME` do not override them. All services in the supplied Compose file are deployed, including services behind `profiles`; Dockyard explicitly enables every profile during resolution. Supply a separate Compose file per flavor when the service set should differ.

Domains are optional. To use Caddy, provide domains, the web service name, and its container port when creating the project. The desktop prefills the container port from Compose `ports` targets or `expose` when detected; you can enter it when the file does not declare it. Docker assigns a free loopback host port when creating the service. Dockyard inspects that assignment, records it, and updates Caddy before sending traffic. You never choose or reserve host ports for domains. Docker gives these bindings a new host port whenever it restarts a container (a VPS reboot, a Docker restart, or a restart policy after a crash). With VPS service **0.7.34+**, Dockyard watches published ports every few seconds and, when a running project's live port no longer matches its route, queues an automatic **Route repair** job that points Caddy at the new port. It trusts only running containers it positively owns; a repair that cannot verify the containers fails without blocking other jobs. With no domains, your Compose ports are used as supplied.

Each flavor has a separate directory, such as `/docker/shop-development`, `/docker/shop-staging`, and `/docker/shop-production`, containing its own `compose.yml` and `.env`. Caddy web ports are allocated separately. Any additional explicit host ports, fixed container names, external networks, and bind paths in your files must also be distinct where isolation is needed; Dockyard does not rewrite arbitrary shared resources.

```yaml
services:
  web:
    image: nginx:${NGINX_TAG}
    ports:
      - "8080:80"
  database:
    image: postgres:17
    env_file: .env
    volumes:
      - database:/var/lib/postgresql/data
volumes:
  database: {}
```

```dotenv
NGINX_TAG=alpine
POSTGRES_PASSWORD=replace-with-your-secret
```

Dockyard manages main `.env` and up to 16 named `.env.*` files, with a combined 64 KiB UTF-8 content limit. The main `.env` supplies Compose `${VARIABLE}` interpolation. Named files supply environment to services that explicitly reference them:

```yaml
services:
  frontend:
    image: your/frontend:latest
    env_file: .env.frontend
  backend:
    image: your/backend:latest
    env_file: .env.backend
```

Safe existing `.env.*` files in the VPS project folder appear in the editor for adoption. Each deployment privately snapshots its managed files; save alone does not change running services. Additional build contexts, bind sources, includes, configs, and unmanaged secret/env files must already exist on the VPS. Relative paths resolve from `/docker/<project-id>`. Dockyard uploads Compose and managed environment inputs; it does not upload a source tree. Use Docker healthchecks for application readiness. Without them, Compose waits for services to run, which does not prove application readiness.

### Optional recurring health checks

In **Configuration → Health checks**, select a service and choose **Off** or set a check interval such as `1m` or `5m`, then **Apply to Compose**. Save keeps the change as a draft; Deploy applies the new settings using the selected deployment strategy. Controlled restart recreates the full stack. New probes suggested by Dockyard default to one minute. Existing Compose settings are preserved until you edit them.

Off writes `healthcheck.disable: true`, including for probes inherited from an image. The configured command is retained so it can be enabled again. If another service uses `depends_on: condition: service_healthy`, explicitly choose to wait for container startup instead before applying Off. Dockyard changes only those dependencies on the selected service. Changes involving shared YAML anchor definitions must be made directly in the editor.

Enabled uses the existing Compose or image healthcheck command; an image without one still needs a command in Compose. The interval controls recurring Docker probes; timeout, retries and startup timing remain as configured. This does not schedule a cron job or stop probes automatically after a startup window. HAProxy's own backend probes are configured separately in HAProxy.

With checks off, controlled deployments still verify container identity and running state, but cannot prove application readiness from a Docker health result. Seamless and blue-green deployments retain their healthcheck requirement. Turning checks off selects Controlled restart in the configuration editor. This does not fix a crashing application or invalid environment settings.

Application health endpoints remain available to UptimeRobot or a future cron task independently of Docker's healthcheck setting. Dockyard itself already serves `/healthz` (agent liveness) and `/readyz` (local admission/recovery readiness), with the same private mTLS access as the API; neither periodically probes project endpoints.

A successful deployment mirrors submitted `compose.yml`, main `.env`, and managed `.env.*` files into `/docker/<project-id>/`. Docker runs private, verified revisions. Normal API reads expose safe service metadata from SQLite; environment values and resolved source are write-only.

## Authorization

Full Compose can mount the Docker socket, host directories, or run privileged services. It grants **root-equivalent control of the VPS**. Only a server-wide credential explicitly granted `compose.admin` can create or mutate Compose projects. Existing action scopes, mTLS, HMAC signatures, replay protection, and desktop Touch ID still apply. Project-scoped credentials cannot gain this capability. Template-mode policy remains enforced for older projects.

Fresh desktop setup grants this access. For existing servers, the desktop's Touch ID action validates the updated configuration, saves a private backup, and restarts Dockyard. If startup fails it restores the previous configuration. Containers and Caddy are not restarted by that action.

## Individual service updates

Open **Services → Pull & update** beside a service. Review its update strategy, then approve the selected service. This requires the desktop and VPS service 0.7.0 or later.

With VPS service **0.7.25+**, opening a running Compose project checks its configured GHCR tags in the background and shows **New image available** when the registry's platform-specific image differs from the running container. Checks use the VPS's Docker registry login and metadata only; failed checks are shown as unavailable. Digest-pinned images stay pinned. Dockyard tracks the configured tag (including `latest`); it does not select a different tag automatically.

Desktop **0.1.11** rechecks while the project is visible, when returning to the app, on Services refresh and after project operations complete. VPS service **0.7.38+** supports bypassing completed metadata checks for these refreshes. Image notices are hidden during updates and while a fresh check runs. Dockyard compares the running container’s platform manifest digest with the registry’s manifest for that platform, or compares configuration digests on classic Docker image stores. It checks services sharing a tag separately. Downloaded images stay pinned for review and are not automatically repulled by these checks.

Opening **Pull & update** starts a background download of only that service's image. The current container keeps serving while you choose the update settings. After download completes, review and approve the update. Deployment uses the downloaded image's immutable ID without repulling the tag. Completed downloads are reused for ten minutes for the same project snapshot; changes or expiry require another review. A failed pull can be retried without restarting any containers.

**Seamless updates** are available for each eligible production service with assigned domains (per-service routes require VPS service 0.7.22+). Dockyard pulls only its image, skips deployment when both the image ID and resolved container environment are unchanged, starts a replacement on another loopback port, checks its Compose healthcheck and optional HTTP path, switches only that service's Caddy upstreams, drains requests, and stops only its previous application container. Each replacement records its own container port and readiness path. Docker allocates each replacement's host port atomically; Dockyard discovers it before health checks and the traffic switch. Existing imported site rules and sibling service routes remain in the generated Caddy configuration. Databases and other dependencies continue running in the same Compose project and on the same networks. There is no need to split your database into another project or another supplied Compose file.

The app must safely support two running versions. Writable persistent mounts, image-declared volumes, extra published ports, fixed IPs, shared runtime namespaces require a controlled restart. Individual service updates preserve the configured `scale` / `deploy.replicas` count, verify every running replica, start an equally sized replacement group, and route managed domains to all healthy replacement ports. A fixed `container_name` is removed only from the generated app replacement. Database names, volumes, networks and the full supplied Compose file are retained. Readiness checks and a traffic switch alone cannot guarantee uninterrupted connections: the app must handle graceful shutdown, compatible database migrations and the configured drain interval.

An internal API behind a load balancer does not need a public host port or its own domain. The opt-in [HAProxy update integration](HAPROXY_UPDATES.md) verifies Docker DNS discovery and HAProxy health checks before draining old backend addresses, then checks their active sessions before stopping them. Other internal services retain controlled restart until a supported traffic-switch integration is configured.

**Controlled restart** pulls and recreates only the selected service with `--no-deps`. Other services and data volumes remain in place. Use it for databases, background workers, development and staging. Locally built services use **Edit & deploy** instead; the button pulls registry images, not a build context. Database image upgrades still require the operator's usual backup and version-compatibility process.

Service updates use the deployed Compose and the latest `.env` saved in Configuration. Saving alone does not change running containers; **Pull & update** applies the resolved environment to the selected service, including changed or removed values when the image is unchanged. From VPS service **0.7.27**, **Start** and **Restart** also apply the latest saved `.env` to all recreated services while preserving deployed Compose settings and individually selected images. Other draft Compose changes require **Configurations → Deploy**. With desktop support and VPS service **0.7.24+**, **Configurations → Deploy** defaults to **Seamless update** for running production projects with managed domains. It applies eligible website configuration and environment changes, even with an unchanged image, while databases and unchanged services stay running. Multiple changed website services pass health checks before their routes switch together. Changes to databases/workers, service topology, shared resources, networks or mounts require selecting **Controlled restart**; incompatible seamless requests leave the running stack in place.

Individual image updates preserve the deployed Compose settings and apply the latest saved `.env` to the selected service. Generated immutable manifests and image IDs, actual Docker-assigned ports, active service versions and recovery plans are tracked privately in SQLite and the project folder. A controlled service restart refreshes its Caddy route when Docker assigns a different host port. Logs follow the active service version. **Start** and **Restart** preserve those selected images, recreate the full stack, and refresh domain bindings from the new containers. **Controlled restart** configuration deployments and full-stack rollback are explicit maintenance operations and replace individual overrides with the full saved configuration. They do not roll back volume contents, database migrations or external files.

For adopted projects, the first seamless update reviews the existing plain `reverse_proxy` Caddy sites and imports those routes into Dockyard while preserving the existing Compose identity. Custom handlers need manual route review. Existing projects using the older whole-stack update strategy retain that behavior; the desktop does not automatically convert them.

If readiness fails before switching, the existing app remains live and the failed replacement is stopped. If a traffic switch has an uncertain outcome, both versions are preserved and writes are blocked until local reconciliation verifies which route is live. After a completed switch, an unhealthy replacement is routed back to the previous app before cleanup when the old route can be verified. Controlled-restart failures also require reconciliation of the selected image and running container.

## API

Create without `template_id`:

```json
{"id":"demo-production","app_id":"demo","environment":"production","domains":[]}
```

Then submit to `/v1/projects/demo-production/deploy`:

```json
{"environment":"production","compose_yaml":"services:\n  web:\n    image: nginx:${TAG}\n    ports: [\"8080:80\"]\n","env_file":"TAG=alpine\n"}
```

`env_file` contains raw main file contents. `env_files` maps extra filenames to raw contents, for example `{".env.frontend":"URL=https://example.com\n",".env.backend":"TOKEN=secret\n"}`. Omitting either environment field reuses its saved Configuration value, falling back to the deployed snapshot; `env_file: ""` supplies an empty main `.env`, and `env_files: {}` clears the managed named-file map. Explicit maps are complete and do not rediscover host files during deployment. Names use `.env.` followed by 1–64 ASCII letters, digits, underscores, periods or hyphens, beginning with a letter/digit; `..` is rejected. Compose has a 64 KiB limit; main and all named environment contents share a separate 64 KiB limit, within the HTTP body limit. Configuration reads advertise `env_files_supported: true` and `env_file_names`; add `?env_files=1` to the configuration GET to include named contents. The desktop performs that private read after environment access is authorized. Refer to `/docs` for signed headers and job polling.

Existing Compose domain bindings move to Docker-assigned ports on their next full deployment, start, restart, or rollback. Connecting an already-published service can reuse its verified current binding without recreating containers; subsequent full deployments manage that binding automatically. Ports belonging to services or targets without domain routes are retained as supplied.

With VPS service **0.7.36+** and desktop **0.1.8+**, you can connect a domain from **Services** while the project is stopped. The assignment shows **Pending activation** and serves an unavailable page until **Start** creates the service bindings and passes health checks. Saving the domain leaves the project stopped. In **Domains**, choose **Unlink** to remove a domain from its service while running or stopped. This removes its managed Caddy route and frees the hostname for another service or project; DNS records and containers stay in place.

Existing template-managed projects keep their previous behavior; see [legacy Compose policy](LEGACY_COMPOSE.md). Existing VPS inventory can be adopted conservatively in place. Migration assessment does not require templates or pinned images.
