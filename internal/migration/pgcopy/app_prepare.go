// Prepare a migrated service on the destination without starting its process.
package pgcopy

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/ziqx/ziqx-dockyard-service/internal/config"
	"github.com/ziqx/ziqx-dockyard-service/internal/migration/prepare"
	"github.com/ziqx/ziqx-dockyard-service/internal/process"
	"github.com/ziqx/ziqx-dockyard-service/internal/secure"
)

type AppOption struct {
	Service    string `json:"service"`
	Image      string `json:"image"`
	Token      string `json:"token"`
	ProjectEnv bool   `json:"project_env,omitempty"`
}
type AppPlan struct {
	Folder   string            `json:"folder"`
	Present  []string          `json:"present"`
	Missing  []string          `json:"missing"`
	Options  []AppOption       `json:"options"`
	Prepared string            `json:"prepared,omitempty"`
	Blocked  map[string]string `json:"blocked,omitempty"`
}

func (h Host) stagedAppFiles(project string) (setupFiles, error) {
	var zero setupFiles
	if !config.ID.MatchString(project) || !strings.HasPrefix(project, "existing-") {
		return zero, fail("SELECTION")
	}
	inventory, err := h.Store.Inventory()
	if err != nil {
		return zero, err
	}
	folder := ""
	for _, p := range inventory.Projects {
		if p.ID == project && p.Present && !p.Managed && config.ID.MatchString(p.Name) {
			folder = p.Name
			break
		}
	}
	if folder == "" {
		return zero, fail("APP_FOLDER")
	}
	dir := filepath.Join(h.Config.ProjectsRoot, folder)
	if privateDir(dir) != nil {
		return zero, fail("APP_FOLDER")
	}
	marker, err := privateFile(filepath.Join(dir, setupMarker))
	if err != nil {
		return zero, fail("APP_FOLDER")
	}
	owner, err := io.ReadAll(io.LimitReader(marker, 65))
	marker.Close()
	if err != nil || !hashRX.Match(owner) {
		return zero, fail("APP_FOLDER")
	}
	receipts, err := prepare.StagedProjects(h.Config.StateDir, h.Config.ServerID, folder)
	if err != nil {
		return zero, err
	}
	for _, r := range receipts {
		if string(owner) != sum([]string{r.Source, r.Destination, r.Project, folder, r.Digest}) {
			continue
		}
		s := Selection{r.Source, r.Destination, r.Project}
		var origin ProjectIdentity
		if rec, e := readFolderRecord(h.Config.StateDir, string(owner)); e == nil && rec.Installed && rec.ProjectPath == dir && rec.ConfigDigest == r.Digest && rec.Selection == r.Selection {
			origin = rec.ProjectIdentity
		} else if f, e := privateFile(filepath.Join(h.Config.StateDir, ".mongo-setup-"+string(owner))); e == nil {
			e = json.NewDecoder(io.LimitReader(f, 8192)).Decode(&origin)
			f.Close()
			if e != nil {
				return zero, fail("APP_FOLDER")
			}
		} else {
			archives, err := h.Archives(s)
			if err != nil {
				return zero, err
			}
			for _, a := range archives {
				if a.Folder == folder {
					origin = a.ProjectIdentity
					break
				}
			}
		}
		if origin.Folder != folder {
			continue
		}
		f, err := h.stagedSetupFiles(s, Header{Selection: s, ProjectIdentity: origin}, r.Service, r.Digest)
		if err != nil {
			return zero, err
		}
		if ok, e := f.checkFolder(); e != nil || !ok {
			return zero, fail("SETUP_FOLDER")
		}
		for name := range f.files {
			if _, e := os.Lstat(filepath.Join(dir, name)); e != nil {
				return zero, fail("SETUP_FOLDER")
			}
		}
		return f, nil
	}
	return zero, fail("APP_FOLDER")
}

type appContainer struct {
	ID, Status, StartedAt, Image string
	Labels                       map[string]string
	Mounts                       []struct{ Type, Name, Destination string }
}

func (h Host) appContainers(ctx context.Context, f setupFiles, m setupModel) (map[string]appContainer, error) {
	idsFor := func(filter string) ([]string, error) {
		b, err := output(h.docker(ctx, "ps", "-aq", "--no-trunc", "--filter", "label=com.docker.compose.project"+filter), "", 128<<10)
		ids := strings.Fields(string(b))
		slices.Sort(ids)
		return ids, err
	}
	namespace, err := idsFor("=" + f.name)
	if err != nil {
		return nil, err
	}
	folder, err := idsFor(".working_dir=" + f.dir)
	if err != nil || len(folder) == 0 || len(folder) > 128 || !slices.Equal(namespace, folder) {
		return nil, fail("APP_INVENTORY")
	}
	items := map[string]appContainer{}
	for _, id := range folder {
		if !hashRX.MatchString(id) {
			return nil, fail("APP_INVENTORY")
		}
		format := `{"ID":{{json .Id}},"Status":{{json .State.Status}},"StartedAt":{{json .State.StartedAt}},"Image":{{json .Config.Image}},"Labels":{{json .Config.Labels}},"Mounts":{{json .Mounts}}}`
		b, err := output(h.docker(ctx, "inspect", "--type", "container", "--format", format, id), "", 256<<10)
		var c appContainer
		if err != nil || json.Unmarshal(b, &c) != nil || c.ID != id {
			return nil, fail("APP_INVENTORY")
		}
		l := c.Labels
		svc := l["com.docker.compose.service"]
		if m.Services[svc] == nil || items[svc].ID != "" || l["com.docker.compose.project"] != f.name ||
			l["com.docker.compose.project.working_dir"] != f.dir || l["com.docker.compose.project.config_files"] != filepath.Join(f.dir, f.file) ||
			strings.EqualFold(l["com.docker.compose.oneoff"], "true") || l["io.ziqx.dockyard.project"] != "" || l["io.ziqx.dockyard.server"] != "" {
			return nil, fail("APP_INVENTORY")
		}
		items[svc] = c
	}
	return items, nil
}

func reviewApp(f setupFiles, name string, raw map[string]json.RawMessage) (image, reason string) {
	image = jsonString(raw["image"])
	var active struct {
		Image       string
		Environment map[string]*string
	}
	var env map[string]*string
	sameValue := func(a, b *string) bool { return a == b || a != nil && b != nil && *a == *b }
	if !config.ServiceName.MatchString(name) || image == "" || len(image) > 512 || strings.HasPrefix(image, "-") ||
		strings.ContainsAny(image, " \t\r\n") || (postgresImage(image) || mongoImage(image)) || json.Unmarshal(f.resolved[name], &active) != nil || active.Image != image {
		return "", "image"
	}
	for _, k := range slices.Sorted(maps.Keys(raw)) {
		v := raw[k]
		if bytes.Equal(v, []byte("null")) {
			continue
		}
		switch k {
		case "image", "container_name", "command", "entrypoint", "environment", "depends_on", "networks", "ports", "expose", "healthcheck", "restart", "logging", "user", "init", "working_dir", "read_only", "stop_signal", "stop_grace_period", "mem_limit", "cpus", "hostname", "platform", "extra_hosts", "cap_drop", "security_opt", "pull_policy", "tty", "stdin_open":
		case "labels":
			var labels map[string]string
			if json.Unmarshal(v, &labels) != nil {
				return "", "compose"
			}
			for label := range labels {
				if strings.HasPrefix(label, "com.docker.compose.") || strings.HasPrefix(label, "io.ziqx.dockyard.") {
					return "", "compose"
				}
			}
		case "network_mode":
			if jsonString(v) != "none" {
				return "", "compose"
			}
		case "volumes", "volumes_from":
			return "", "storage"
		default:
			// Includes persistent mounts, host devices, hooks, builds and replicas.
			return "", "compose"
		}
	}
	if (raw["environment"] != nil && json.Unmarshal(raw["environment"], &env) != nil) || !maps.EqualFunc(env, active.Environment, sameValue) {
		return "", "environment"
	}
	return image, ""
}

func (h Host) appPlan(ctx context.Context, f setupFiles) (AppPlan, setupModel, map[string]appContainer, error) {
	p := AppPlan{Folder: f.dir, Present: []string{}, Missing: []string{}, Options: []AppOption{}, Blocked: map[string]string{}}
	m, err := h.resolveSetup(ctx, f, f.dir)
	if err != nil {
		return p, m, nil, err
	}
	items, err := h.appContainers(ctx, f, m)
	if err != nil {
		return p, m, nil, err
	}
	// Prove that the running database still has its dedicated migration volume.
	if err = checkSetupDeclarations(f, m); err != nil {
		return p, m, nil, err
	}
	var databases []SetupOption
	for name, svc := range m.Services {
		image := jsonString(svc["image"])
		if !postgresImage(image) && !mongoImage(image) {
			continue
		}
		option, e := databaseServiceOption(f, m, name, f.owner, mongoImage(image))
		if e == nil {
			databases = append(databases, option)
		}
	}
	verifiedDB := false
	for _, db := range databases {
		c := items[db.Service]
		if c.Status != "running" || c.Image != db.Image {
			continue
		}
		for _, mount := range c.Mounts {
			if mount.Type != "volume" || mount.Name != db.Volume || mount.Destination != db.Mount {
				continue
			}
			b, err := output(h.docker(ctx, "volume", "inspect", "--format", `{{index .Labels "io.ziqx.dockyard.db-setup"}}`, db.Volume), "", 256)
			if err == nil && strings.TrimSpace(string(b)) == f.owner {
				verifiedDB = true
			}
		}
	}
	if !verifiedDB {
		return p, m, nil, fail("APP_INVENTORY")
	}
	p.Present = slices.Sorted(maps.Keys(items))
	binding := sum([]any{h.Config.ServerID, f.owner, m, items})
	for _, service := range slices.Sorted(maps.Keys(m.Services)) {
		if _, ok := items[service]; ok {
			continue
		}
		p.Missing = append(p.Missing, service)
		image, reason := reviewApp(f, service, m.Services[service])
		var projected []byte
		if reason == "environment" {
			projected, image = h.reviewProjectEnv(ctx, f, service, m)
			if image != "" {
				reason = ""
			}
		}
		if reason != "" {
			p.Blocked[service] = reason
			continue
		}
		p.Options = append(p.Options, AppOption{Service: service, Image: image, ProjectEnv: len(projected) > 0, Token: sum([]any{binding, service, image, projected})})
	}
	return p, m, items, nil
}

// Keep Compose's application process stopped even if its entrypoint starts workers.
// Pull only the reviewed application image. Inspect image-declared storage before create.
func (h Host) ensureAppImage(ctx context.Context, opt AppOption, raw map[string]json.RawMessage) error {
	platform := jsonString(raw["platform"])
	inspect := []string{"image", "inspect", "--format", "{{json .Config.Volumes}}"}
	pull := []string{"image", "pull"}
	if platform != "" {
		inspect = append(inspect, "--platform", platform)
		pull = append(pull, "--platform", platform)
	}
	inspect = append(inspect, opt.Image)
	b, err := output(h.docker(ctx, inspect...), "", 64<<10)
	if err != nil {
		// Use the destination's normal deployment credentials for private images.
		runner := process.Exec{Timeout: time.Duration(h.Config.CommandSeconds) * time.Second, Limit: 4 << 20,
			DockerConfig: h.Config.DockerConfig, RuntimeDockerConfig: filepath.Join(h.Config.StateDir, "docker")}
		if _, err = runner.Run(ctx, h.Config.DockerBinary, h.Config.StateDir, append(pull, opt.Image)); err != nil {
			return fail("APP_IMAGE")
		}
		b, err = output(h.docker(ctx, inspect...), "", 64<<10)
	}
	var mounts map[string]json.RawMessage
	if err != nil || json.Unmarshal(b, &mounts) != nil {
		return fail("APP_IMAGE")
	}
	if len(mounts) > 0 {
		return fail("APP_VOLUME")
	}
	return nil
}

// Compose may reconcile a network even with --no-recreate. Authorize only a
// dry run whose complete list of changes creates the one reviewed container.
func (h Host) checkAppCreate(ctx context.Context, args []string, containerName string) error {
	dryArgs := append([]string{"compose", "--dry-run", "--progress", "json"}, args[1:]...)
	cmd := h.docker(ctx, dryArgs...)
	out := &bounded{limit: 128 << 10}
	cmd.Stdout, cmd.Stderr = out, out
	if cmd.Run() != nil || !onlyAppCreate(out.b.Bytes(), containerName) {
		return fail("APP_CREATE_PLAN")
	}
	return nil
}

func onlyAppCreate(progress []byte, containerName string) bool {
	created := false
	decoder := json.NewDecoder(bytes.NewReader(progress))
	for {
		var event struct{ ID, Status, Text string }
		err := decoder.Decode(&event)
		if err == io.EOF {
			return created
		}
		id := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(event.ID), "DRY-RUN MODE -"))
		if err != nil || id != "Container "+containerName {
			return false
		}
		switch {
		case event.Status == "Working" && event.Text == "Creating":
		case event.Status == "Done" && event.Text == "Created":
			created = true
		default:
			return false
		}
	}
}

func (h Host) PrepareApp(ctx context.Context, project, approval string) (AppPlan, error) {
	var zero AppPlan
	lock, err := os.Open(h.Config.StateDir)
	if err != nil {
		return zero, err
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return zero, fail("SETUP_BUSY")
	}
	f, err := h.stagedAppFiles(project)
	if err != nil {
		return zero, err
	}
	plan, m, before, err := h.appPlan(ctx, f)
	if err != nil || approval == "" {
		return plan, err
	}
	i := slices.IndexFunc(plan.Options, func(o AppOption) bool { return o.Token == approval })
	if i < 0 {
		return zero, fail("APP_CHANGED")
	}
	opt := plan.Options[i]
	if err = h.ensureAppImage(ctx, opt, m.Services[opt.Service]); err != nil {
		return zero, err
	}
	// Pulling may take time. Re-read files, management status, container IDs,
	// DB volume and Compose model before using the original approval.
	f, err = h.stagedAppFiles(project)
	if err != nil {
		return zero, err
	}
	current, freshModel, _, err := h.appPlan(ctx, f)
	if err != nil || !slices.Contains(current.Options, opt) {
		return zero, fail("APP_CHANGED")
	}
	if opt.ProjectEnv {
		data, image := h.reviewProjectEnv(ctx, f, opt.Service, freshModel)
		if len(data) == 0 || image != opt.Image {
			return zero, fail("APP_CHANGED")
		}
		// Record the two accepted hashes first so an interrupted file replacement can be retried.
		previous, err := f.currentCompose()
		if err != nil {
			return zero, err
		}
		if err = secure.Atomic(f.appReceipt(), []byte(sum(previous)+"\n"+sum(data)), 0600); err != nil {
			return zero, err
		}
		if err = secure.Atomic(filepath.Join(f.dir, f.file), data, 0600); err != nil {
			return zero, err
		}
	}
	args := append(f.args(f.dir), "up", "--no-start", "--no-deps", "--no-build", "--no-recreate", "--pull", "never", opt.Service)
	name := jsonString(m.Services[opt.Service]["container_name"])
	if name == "" {
		name = f.name + "-" + opt.Service + "-1"
	}
	if err = h.checkAppCreate(ctx, args, name); err != nil {
		return zero, err
	}
	if _, err = output(h.docker(ctx, args...), "", 128<<10); err != nil {
		return zero, fail("APP_CREATE")
	}
	after, err := h.appContainers(ctx, f, m)
	created := after[opt.Service]
	if err != nil || created.Status != "created" || created.Image != opt.Image || len(after) != len(before)+1 {
		return zero, fail("APP_VERIFY")
	}
	delete(after, opt.Service)
	if sum(after) != sum(before) {
		return zero, fail("APP_VERIFY")
	}
	current.Prepared = opt.Service
	current.Present = append(current.Present, opt.Service)
	current.Missing = slices.DeleteFunc(current.Missing, func(s string) bool { return s == opt.Service })
	current.Options = []AppOption{}
	return current, nil
}
