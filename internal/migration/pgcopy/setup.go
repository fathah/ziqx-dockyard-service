// Destination database setup uses the active release's Compose and environment
// files. A reviewed plan is bound to one saved snapshot and one new project folder.
package pgcopy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/ziqx/ziqx-dockyard-service/internal/config"
	"github.com/ziqx/ziqx-dockyard-service/internal/migration/prepare"
	"github.com/ziqx/ziqx-dockyard-service/internal/process"
	"github.com/ziqx/ziqx-dockyard-service/internal/secure"
)

const setupMarker = ".dockyard-db-setup"
const setupLabel = "io.ziqx.dockyard.db-setup"

var composeName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,127}$`)
var composeControl = regexp.MustCompile(`^\s*(?:export\s+)?["']?(?:COMPOSE_|DOCKER_|BUILDX_)`)
var projectNameAssignment = regexp.MustCompile(`^\s*(?:export\s+)?(?:COMPOSE_PROJECT_NAME|"COMPOSE_PROJECT_NAME"|'COMPOSE_PROJECT_NAME')[ \t]*=`)

func hasSetupEnvControl(env []byte) bool {
	// Every setup Compose invocation pins --project-name. Keep the original
	// assignment for service env_file consumers and reject other CLI controls.
	for line := range bytes.SplitSeq(env, []byte("\n")) {
		if composeControl.Match(line) && !projectNameAssignment.Match(line) {
			return true
		}
	}
	return false
}

type SetupOption struct {
	Service string `json:"service"`
	Image   string `json:"image"`
	Volume  string `json:"volume"`
	Mount   string `json:"mount"`
	Token   string `json:"token"`
}
type SetupPlan struct {
	Folder  string        `json:"folder"`
	Options []SetupOption `json:"options"`
}
type setupFiles struct {
	name, file, dir, owner, stateDir string
	files                            map[string][]byte
	resolved                         map[string]json.RawMessage
	reviewCompose                    []byte
	dirs                             map[string]bool
	resources                        map[string]bool
}

func postgresImage(image string) bool {
	repo, _, _ := strings.Cut(image, "@")
	repo, _, _ = strings.Cut(repo, ":")
	repo = strings.TrimPrefix(repo, "docker.io/")
	return slices.Contains([]string{"postgres", "library/postgres", "postgis/postgis", "pgvector/pgvector", "timescale/timescaledb"}, repo)
}

func (h Host) setupFiles(s Selection, archive, app, digest string) (setupFiles, error) {
	var f setupFiles
	a, err := h.archive(s, archive)
	if err != nil {
		return f, err
	}
	return h.stagedSetupFiles(s, a.Header, app, digest)
}

func (h Host) stagedSetupFiles(s Selection, a Header, app, digest string) (setupFiles, error) {
	var f setupFiles
	t, err := h.projectTarget(a)
	if err != nil {
		return f, err
	}
	if t.project != "" {
		return f, fail("SETUP_REGISTERED")
	}
	m, files, err := prepare.ActiveFiles(h.Config.StateDir, h.Config.ServerID, prepare.Selection{Source: s.Source, Destination: s.Destination, Project: s.Project, Service: app}, digest)
	if err != nil {
		return f, err
	}
	if ext := filepath.Ext(a.ComposeFile); m.Folder != a.Folder || !config.ServiceName.MatchString(a.ComposeFile) || (ext != ".yml" && ext != ".yaml") {
		return f, fail("SETUP_RELEASE")
	}
	var compiled struct{ Services map[string]json.RawMessage }
	if json.Unmarshal(files["resolved.json"], &compiled) != nil || len(compiled.Services) == 0 {
		return f, fail("SETUP_RELEASE")
	}
	delete(files, "resolved.json")
	raw := files["compose.yml"]
	delete(files, "compose.yml")
	if _, dup := files[a.ComposeFile]; dup {
		return f, fail("SETUP_FILE_PATH")
	}
	dirs := map[string]bool{}
	for n, b := range files {
		if reservedSetupPath(n) {
			return f, fail("SETUP_FILE_PATH")
		}
		for parent := filepath.Dir(n); parent != "."; parent = filepath.Dir(parent) {
			if _, collision := files[parent]; collision || parent == a.ComposeFile {
				return f, fail("SETUP_FILE_PATH")
			}
			dirs[parent] = true
		}
		if n == ".env" && hasSetupEnvControl(b) {
			return f, fail("SETUP_ENV_CONTROL")
		}
	}
	// Old snapshots used the configured project folder on both servers.
	// Never infer a source directory from an environment file's basename.
	sourceDir := m.SourceDirectory
	if sourceDir == "" {
		sourceDir = t.dir
	}
	resources := make(map[string]bool)
	name, portable, err := portableSetupCompose(raw, files, sourceDir, a.ComposeFile, resources)
	if err != nil {
		return f, err
	}
	files[a.ComposeFile] = raw
	if sourceDir != t.dir && portable != nil {
		files[a.ComposeFile] = portable
	}
	if name == "" {
		name = a.Folder
	}
	if !composeName.MatchString(name) {
		return f, fail("SETUP_PROJECT_NAME")
	}
	owner := sum([]string{s.Source, s.Destination, s.Project, m.Folder, digest})
	return setupFiles{name: name, file: a.ComposeFile, dir: t.dir, owner: owner, stateDir: h.Config.StateDir, files: files, resolved: compiled.Services, reviewCompose: portable, dirs: dirs, resources: resources}, nil
}

func (f setupFiles) args(dir string) []string {
	return []string{"compose", "--project-name", f.name, "--project-directory", dir, "--env-file", filepath.Join(dir, ".env"), "-f", filepath.Join(dir, f.file)}
}

func (f setupFiles) checkFolder() (bool, error) {
	st, err := os.Lstat(f.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil || !st.IsDir() || privateDir(f.dir) != nil {
		return false, fail("SETUP_FOLDER")
	}
	marker, err := privateFile(filepath.Join(f.dir, setupMarker))
	if err != nil {
		return false, fail("SETUP_FOLDER")
	}
	defer marker.Close()
	binding, err := io.ReadAll(io.LimitReader(marker, int64(len(f.owner))+1))
	if err != nil || string(binding) != f.owner {
		return false, fail("SETUP_FOLDER")
	}
	full := f.fullFolder()
	err = filepath.WalkDir(f.dir, func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name, err := filepath.Rel(f.dir, path)
		if err != nil {
			return err
		}
		if name == "." || name == setupMarker {
			return nil
		}
		if e.IsDir() && f.dirs[name] && privateDir(path) == nil {
			return nil
		}
		want, ok := f.files[name]
		if full && !ok && !f.dirs[name] {
			if e.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if !ok || !e.Type().IsRegular() {
			return fail("SETUP_FOLDER")
		}
		file, err := regularFile(path, !(full && f.resources[name]))
		if err != nil {
			return fail("SETUP_FOLDER")
		}
		limit := int64(len(want))
		if name == f.file {
			limit = max(limit, maxPreparedCompose)
		}
		b, err := io.ReadAll(io.LimitReader(file, limit+1))
		file.Close()
		if err != nil || !bytes.Equal(b, want) && !(name == f.file && f.matchesAppCompose(b)) {
			return fail("SETUP_FOLDER")
		}
		return nil
	})
	return err == nil, err
}

func (f setupFiles) writeFiles(dir string) error {
	// Create parents in order and check existing entries before descending.
	for _, name := range slices.Sorted(maps.Keys(f.dirs)) {
		path := filepath.Join(dir, name)
		if err := os.Mkdir(path, 0700); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
		if privateDir(path) != nil {
			return fail("SETUP_FOLDER")
		}
	}
	for name, data := range f.files {
		path := filepath.Join(dir, name)
		if name == f.file && dir != f.dir && f.reviewCompose != nil {
			data = f.reviewCompose
		}
		if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
			if err = secure.Atomic(path, data, 0600); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
	}
	for name := range f.dirs {
		if err := syncDirectory(filepath.Join(dir, name)); err != nil {
			return err
		}
	}
	return syncDirectory(dir)
}

type composeResource struct {
	Name     string
	Driver   string
	External bool
	Options  map[string]any `json:"driver_opts"`
}
type setupModel struct {
	Services          map[string]map[string]json.RawMessage
	Volumes, Networks map[string]composeResource
}

func (h Host) resolveSetup(ctx context.Context, f setupFiles, dir string, profileArgs ...string) (setupModel, error) {
	args := append(f.args(dir), profileArgs...)
	return h.readSetupModel(ctx, args, "")
}

func (h Host) readSetupModel(ctx context.Context, args []string, compose string) (setupModel, error) {
	var model setupModel
	cmd := h.docker(ctx, append(args, "config", "--format", "json")...)
	var diagnostic bytes.Buffer
	cmd.Stderr = &process.Capped{W: &diagnostic, Limit: 8 << 10}
	data, err := output(cmd, compose, 4<<20)
	if err != nil {
		// Compose diagnostics can contain environment values. Return fixed
		// categories so a failure is actionable without emitting those values.
		msg := strings.ToLower(diagnostic.String())
		switch {
		case strings.Contains(msg, "required variable"), strings.Contains(msg, "invalid interpolation"):
			return model, fail("SETUP_INTERPOLATION")
		case strings.Contains(msg, "unknown flag"), strings.Contains(msg, "unknown shorthand flag"), strings.Contains(msg, "unknown command"):
			return model, fail("SETUP_COMPOSE_CLI")
		default:
			return model, fail("SETUP_RENDER")
		}
	}
	if json.Unmarshal(data, &model) != nil || len(model.Services) == 0 {
		return model, fail("SETUP_RENDER")
	}
	return model, nil
}

func jsonString(v json.RawMessage) string {
	var s string
	_ = json.Unmarshal(v, &s)
	return s
}

func setupOption(f setupFiles, model setupModel, svc, archive string) (SetupOption, error) {
	return databaseServiceOption(f, model, svc, archive, false)
}

func databaseServiceOption(f setupFiles, model setupModel, svc, archive string, mongo bool) (SetupOption, error) {
	raw := model.Services[svc]
	image := jsonString(raw["image"])
	opt := SetupOption{Service: svc, Image: image}
	if !config.ServiceName.MatchString(svc) || (!mongo && !postgresImage(image) || mongo && !mongoImage(image)) {
		return opt, fail("SETUP_SERVICE")
	}
	// A fresh standalone database may use its normal environment, healthcheck
	// and resource settings. Host access, hooks, builds and replication
	// entrypoints require an operator-provisioned destination.
	for key, value := range raw {
		if string(value) == "null" {
			continue
		}
		switch key {
		case "image", "environment", "volumes", "networks", "restart", "healthcheck", "expose", "ports", "container_name", "shm_size", "mem_limit", "cpus", "logging", "labels", "profiles", "network_mode", "stop_grace_period", "init", "user", "platform":
		case "pull_policy":
			policy := jsonString(value)
			if !slices.Contains([]string{"always", "missing", "if_not_present", "never", "daily", "weekly"}, policy) && !(strings.HasPrefix(policy, "every_") && len(policy) > len("every_")) {
				return opt, fail("SETUP_PULL_POLICY")
			}
		case "security_opt":
			var options []string
			if json.Unmarshal(value, &options) != nil {
				return opt, fail("SETUP_SERVICE")
			}
			for _, option := range options {
				switch option {
				case "no-new-privileges", "no-new-privileges:true", "no-new-privileges=true":
				default:
					return opt, fail("SETUP_SERVICE")
				}
			}
		default:
			return opt, fail("SETUP_SERVICE")
		}
	}
	if mode := jsonString(raw["network_mode"]); mode != "" && mode != "none" {
		return opt, fail("SETUP_SERVICE")
	}
	var ports []struct {
		HostIP string `json:"host_ip"`
	}
	if p := raw["ports"]; p != nil && json.Unmarshal(p, &ports) != nil {
		return opt, fail("SETUP_SERVICE")
	}
	for _, p := range ports {
		if p.HostIP != "127.0.0.1" && p.HostIP != "::1" {
			return opt, fail("SETUP_PORT")
		}
	}
	var mounts []struct {
		Type, Source, Target string
		ReadOnly             bool `json:"read_only"`
		Volume               struct{ Subpath string }
	}
	if json.Unmarshal(raw["volumes"], &mounts) != nil || len(mounts) != 1 {
		return opt, fail("SETUP_VOLUME")
	}
	v := mounts[0]
	def, ok := model.Volumes[v.Source]
	if !ok || v.Type != "volume" || v.ReadOnly || v.Volume.Subpath != "" || !config.ServiceName.MatchString(v.Source) || def.Name != f.name+"_"+v.Source || def.External || (def.Driver != "" && def.Driver != "local") || len(def.Options) != 0 {
		return opt, fail("SETUP_VOLUME")
	}
	var env map[string]string
	var active struct {
		Image       string
		Environment map[string]string
	}
	if json.Unmarshal(f.resolved[svc], &active) != nil || active.Image != image {
		return opt, fail("SETUP_IMAGE")
	}
	if raw["environment"] != nil && json.Unmarshal(raw["environment"], &env) != nil {
		return opt, fail("SETUP_ENV")
	}
	if mongo {
		for _, key := range []string{"MONGO_INITDB_DATABASE", "MONGO_INITDB_ROOT_USERNAME", "MONGO_INITDB_ROOT_PASSWORD"} {
			if env[key] != active.Environment[key] || env[key+"_FILE"] != "" {
				return opt, fail("MONGO_CONFIG")
			}
		}
		if v.Target != "/data/db" {
			return opt, fail("MONGO_CONFIG")
		}
	} else if err := validatePostgresSetupEnv(env, active.Environment); err != nil {
		return opt, err
	}
	for name, sibling := range model.Services {
		if name == svc || sibling["volumes"] == nil {
			continue
		}
		var mounts []struct{ Type, Source string }
		if json.Unmarshal(sibling["volumes"], &mounts) != nil {
			return opt, fail("SETUP_VOLUME")
		}
		for _, mount := range mounts {
			if mount.Type == "volume" && mount.Source == v.Source {
				return opt, fail("SETUP_VOLUME")
			}
		}
	}
	// The fresh cluster must initialize on the reviewed named volume.
	base := filepath.Clean(v.Target)
	data := env["PGDATA"]
	if !mongo && data == "" && base != "/var/lib/postgresql/data" && base != "/var/lib/postgresql" {
		return opt, fail("SETUP_VOLUME")
	}
	if !mongo && data != "" && (base == "/" || !filepath.IsAbs(base) || !(data == base || strings.HasPrefix(data, base+"/"))) {
		return opt, fail("SETUP_VOLUME")
	}
	opt.Volume = def.Name
	opt.Mount = base
	opt.Token = sum([]any{archive, f.owner, opt, raw})
	return opt, nil
}

func validatePostgresSetupEnv(env, active map[string]string) error {
	for _, key := range []string{"POSTGRES_USER", "POSTGRES_PASSWORD", "POSTGRES_DB", "PGDATA", "POSTGRES_INITDB_ARGS", "POSTGRES_HOST_AUTH_METHOD"} {
		if env[key] != active[key] {
			return fail("SETUP_ENV")
		}
	}
	if env["POSTGRES_PASSWORD"] == "" || strings.EqualFold(env["POSTGRES_HOST_AUTH_METHOD"], "trust") {
		return fail("SETUP_ENV")
	}
	for key := range env {
		if strings.HasPrefix(key, "POSTGRES_") && strings.HasSuffix(key, "_FILE") {
			return fail("SETUP_ENV")
		}
	}
	return nil
}

func setupOptions(f setupFiles, m setupModel, archive string) (SetupPlan, error) {
	p := SetupPlan{Folder: f.dir}
	if err := checkSetupDeclarations(f, m); err != nil {
		return p, err
	}
	reason := fail("SETUP_NO_SERVICE")
	for name, raw := range m.Services {
		if !postgresImage(jsonString(raw["image"])) {
			continue
		}
		opt, err := setupOption(f, m, name, archive)
		if err != nil {
			reason = err
			continue
		}
		p.Options = append(p.Options, opt)
	}
	if len(p.Options) == 0 {
		return p, reason
	}
	slices.SortFunc(p.Options, func(a, b SetupOption) int { return strings.Compare(a.Service, b.Service) })
	return p, nil
}

func checkSetupDeclarations(f setupFiles, m setupModel) error {
	// Compose can prepare resources before starting the requested service.
	// Check every declaration for external/shared drivers, even on siblings.
	for key, v := range m.Volumes {
		if !config.ServiceName.MatchString(key) || v.External || v.Name != f.name+"_"+key || (v.Driver != "" && v.Driver != "local") || len(v.Options) > 0 {
			return fail("SETUP_VOLUME")
		}
	}
	for key, n := range m.Networks {
		if !config.ServiceName.MatchString(key) || n.External || n.Name != f.name+"_"+key || (n.Driver != "" && n.Driver != "bridge") || len(n.Options) > 0 {
			return fail("SETUP_NETWORK")
		}
	}
	return nil
}

func (h Host) SetupPlan(ctx context.Context, s Selection, archive, app, digest string) (SetupPlan, error) {
	f, err := h.setupFiles(s, archive, app, digest)
	if err != nil {
		return SetupPlan{}, err
	}
	if _, err = f.checkFolder(); err != nil {
		return SetupPlan{}, err
	}
	dir, err := os.MkdirTemp(h.Config.StateDir, ".review-postgres-")
	if err != nil {
		return SetupPlan{}, err
	}
	defer os.RemoveAll(dir)
	if err = f.writeFiles(dir); err != nil {
		return SetupPlan{}, err
	}
	m, err := h.resolveSetup(ctx, f, dir, "--profile", "*")
	if err != nil {
		return SetupPlan{}, err
	}
	return setupOptions(f, m, archive)
}

// Check stopped containers as well as running ones. A pre-existing namespace,
// folder, volume or network cannot silently become part of a fresh setup.
func (h Host) setupResources(ctx context.Context, f setupFiles, m setupModel, opt SetupOption, resume bool) error {
	check := func(args ...string) (string, error) {
		b, e := output(h.docker(ctx, args...), "", 1<<20)
		return strings.TrimSpace(string(b)), e
	}
	for _, filter := range []string{"label=com.docker.compose.project=" + f.name, "label=com.docker.compose.project.working_dir=" + f.dir, "volume=" + opt.Volume} {
		ids, err := check("ps", "-aq", "--filter", filter)
		if err != nil {
			return fail("CONNECT")
		}
		for _, id := range strings.Fields(ids) {
			info, err := check("inspect", "--format", `{{index .Config.Labels "com.docker.compose.project"}}|{{index .Config.Labels "com.docker.compose.project.working_dir"}}|{{index .Config.Labels "com.docker.compose.project.config_files"}}|{{index .Config.Labels "com.docker.compose.service"}}`, id)
			if err != nil || !resume || info != strings.Join([]string{f.name, f.dir, filepath.Join(f.dir, f.file), opt.Service}, "|") {
				return fail("SETUP_CONFLICT")
			}
		}
	}
	for _, kind := range []string{"volume", "network"} {
		items := m.Volumes
		if kind == "network" {
			items = m.Networks
		}
		names, err := check(kind, "ls", "--format", "{{.Name}}")
		if err != nil {
			return fail("CONNECT")
		}
		for name, resource := range items {
			if !slices.Contains(strings.Split(names, "\n"), resource.Name) {
				continue
			}
			labels, err := check(kind, "inspect", "--format", "{{json .Labels}}", resource.Name)
			var l map[string]string
			if !resume || err != nil || json.Unmarshal([]byte(labels), &l) != nil || l["com.docker.compose.project"] != f.name || l["com.docker.compose."+kind] != name || kind == "volume" && l[setupLabel] != f.owner {
				return fail("SETUP_CONFLICT")
			}
			if kind == "volume" {
				metadata, err := check("volume", "inspect", "--format", `{{.Driver}}|{{json .Options}}`, resource.Name)
				if err != nil || metadata != "local|null" && metadata != "local|{}" {
					return fail("SETUP_CONFLICT")
				}
			}
		}
	}
	return nil
}

func (h Host) SetupDatabase(ctx context.Context, s Selection, archive, app, digest, service, token string) (Target, error) {
	var zero Target
	if !hashRX.MatchString(token) || !config.ServiceName.MatchString(service) {
		return zero, fail("SELECTION")
	}
	lock, err := os.Open(h.Config.StateDir)
	if err != nil {
		return zero, err
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return zero, fail("SETUP_BUSY")
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	f, err := h.setupFiles(s, archive, app, digest)
	if err != nil {
		return zero, err
	}
	existing, err := f.checkFolder()
	if err != nil {
		return zero, err
	}
	tmp, err := os.MkdirTemp(h.Config.StateDir, ".setup-postgres-")
	if err != nil {
		return zero, err
	}
	defer os.RemoveAll(tmp)
	if err = f.writeFiles(tmp); err != nil {
		return zero, err
	}
	m, err := h.resolveSetup(ctx, f, tmp, "--profile", "*")
	if err != nil {
		return zero, err
	}
	plan, err := setupOptions(f, m, archive)
	if err != nil {
		return zero, err
	}
	i := slices.IndexFunc(plan.Options, func(o SetupOption) bool { return o.Service == service && o.Token == token })
	if i < 0 {
		return zero, fail("SETUP_CHANGED")
	}
	opt := plan.Options[i]
	if err = h.setupResources(ctx, f, m, opt, existing); err != nil {
		return zero, err
	}
	if existing {
		// Recover a lost acknowledgement without invoking Compose on a running database.
		targets, err := h.DestinationEndpoints(ctx, s, archive)
		if err != nil {
			return zero, err
		}
		for _, t := range targets {
			if t.Compose == f.name && t.Service == service {
				if t.Problem != "" {
					return zero, fail("SETUP_TARGET")
				}
				if err := f.writeFiles(f.dir); err != nil {
					return zero, err
				}
				return t, nil
			}
		}
	}
	if err = h.startDatabaseService(ctx, f, opt, archive, existing, false); err != nil {
		return zero, err
	}
	wait, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	for {
		ts, err := h.DestinationEndpoints(wait, s, archive)
		if err == nil {
			for _, t := range ts {
				if t.Service == service && t.Compose == f.name {
					if t.Problem == "" {
						return t, nil
					}
					if t.Problem != "unavailable" {
						return zero, fail("SETUP_TARGET")
					}
				}
			}
		}
		select {
		case <-wait.Done():
			return zero, fail("SETUP_WAIT")
		case <-time.After(time.Second):
		}
	}
}

func (h Host) startDatabaseService(ctx context.Context, f setupFiles, opt SetupOption, binding string, existing, mongo bool) error {
	var err error
	if !existing {
		if err = os.Mkdir(f.dir, 0700); err != nil {
			return fail("SETUP_FOLDER")
		}
		if err = secure.Atomic(filepath.Join(f.dir, setupMarker), []byte(f.owner), 0600); err != nil {
			return err
		}
		if err = syncDirectory(h.Config.ProjectsRoot); err != nil {
			return err
		}
	}
	if err = f.writeFiles(f.dir); err != nil {
		return err
	}
	actual, err := h.resolveSetup(ctx, f, f.dir, "--profile", "*")
	if err != nil {
		return err
	}
	final, err := databaseServiceOption(f, actual, opt.Service, binding, mongo)
	if err != nil || final.Token != opt.Token {
		return fail("SETUP_CHANGED")
	}
	// Reserve this project's volume before Compose can attach it, then verify
	// its owner (Docker returns success even if a named volume already exists).
	key := strings.TrimPrefix(opt.Volume, f.name+"_")
	_, err = output(h.docker(ctx, "volume", "create", "--driver", "local", "--label", setupLabel+"="+f.owner, "--label", "com.docker.compose.project="+f.name, "--label", "com.docker.compose.volume="+key, opt.Volume), "", 4096)
	if err != nil {
		return fail("SETUP_VOLUME")
	}
	if err = h.setupResources(ctx, f, actual, opt, true); err != nil {
		return err
	}
	// For an image-only service Compose defaults to pulling missing images.
	// An explicit pull policy must also govern the actual database creation.
	args := append(f.args(f.dir), "up", "--detach", "--no-deps", "--no-build", "--no-recreate", opt.Service)
	if _, err = output(h.docker(ctx, args...), "", 128<<10); err != nil {
		return fail("SETUP_START")
	}
	return nil
}
