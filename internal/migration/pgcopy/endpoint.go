// Package pgcopy stages a logical dump from a selected PostgreSQL database.
// Restore endpoints are restricted to the project's Docker Compose service.
package pgcopy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ziqx/ziqx-dockyard-service/internal/config"
	"github.com/ziqx/ziqx-dockyard-service/internal/model"
	dy "github.com/ziqx/ziqx-dockyard-service/internal/runtime"
	"github.com/ziqx/ziqx-dockyard-service/internal/state"
)

type Selection struct {
	Source      string `json:"source"`
	Destination string `json:"destination"`
	Project     string `json:"project"`
}

func (s Selection) Valid() bool {
	return config.ID.MatchString(s.Source) && config.ID.MatchString(s.Destination) && s.Source != s.Destination && config.ID.MatchString(s.Project)
}

type ProjectIdentity struct {
	Folder      string `json:"folder"`
	ComposeFile string `json:"compose_file"`
	App         string `json:"app"`
	Environment string `json:"environment"`
}
type Endpoint struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	Compose   string `json:"compose,omitempty"`
	Service   string `json:"service,omitempty"`
	DefaultDB string `json:"default_db,omitempty"`
}
type Host struct {
	Config config.Config
	Store  *state.Store
	browse *projectDatabases
}

var hashRX = regexp.MustCompile(`^[0-9a-f]{64}$`)
var idRX = regexp.MustCompile(`^[0-9a-f]{32}$`)
var numberRX = regexp.MustCompile(`^[0-9]{1,20}$`)

func fail(s string) error { return model.Fail("MIGRATION_DB_" + s) }
func sum(v any) string {
	b, _ := json.Marshal(v)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}
func validName(s string) bool {
	return len(s) > 0 && len(s) <= 63 && utf8.ValidString(s) && !strings.ContainsRune(s, 0)
}
func quoteIdent(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }
func literal(s string) string {
	return "E'" + strings.NewReplacer(`\`, `\\`, "'", "''").Replace(s) + "'"
}
func databaseArg(name string) string {
	return "dbname='" + strings.NewReplacer(`\`, `\\`, "'", `\'`).Replace(name) + "'"
}
func (h Host) project(s Selection) (ProjectIdentity, error) {
	if !s.Valid() || h.Config.ServerID != s.Source {
		return ProjectIdentity{}, fail("IDENTITY")
	}
	p, err := h.Store.Project(s.Project)
	if err != nil || p.ID != s.Project || !p.NativeCompose() {
		return ProjectIdentity{}, fail("PROJECT")
	}
	folder := filepath.Base(dy.ProjectWorkingDirectory(h.Config, p))
	if !config.ID.MatchString(folder) {
		return ProjectIdentity{}, fail("PROJECT")
	}
	file := "compose.yml"
	if p.Adoption != nil && len(p.Adoption.ConfigFiles) > 0 {
		if len(p.Adoption.ConfigFiles) != 1 || filepath.Dir(p.Adoption.ConfigFiles[0]) != dy.ProjectWorkingDirectory(h.Config, p) {
			return ProjectIdentity{}, fail("PROJECT")
		}
		file = filepath.Base(p.Adoption.ConfigFiles[0])
	}
	return ProjectIdentity{Folder: folder, ComposeFile: file, App: p.AppID, Environment: p.Environment}, nil
}

type bounded struct {
	b     bytes.Buffer
	limit int
}

func (b *bounded) Write(data []byte) (int, error) {
	if len(data) > b.limit-b.b.Len() {
		return 0, fail("LIMIT")
	}
	return b.b.Write(data)
}
func command(ctx context.Context, bin string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin", "LANG=C", "HOME=/nonexistent", "DOCKER_HOST=unix:///var/run/docker.sock"}
	cmd.WaitDelay = 3 * time.Second
	return cmd
}
func (h Host) docker(ctx context.Context, args ...string) *exec.Cmd {
	cmd := command(ctx, h.Config.DockerBinary, args...)
	cmd.Env = append(cmd.Env, "DOCKER_CONFIG="+h.Config.DockerConfig)
	return cmd
}

func output(cmd *exec.Cmd, query string, max int) ([]byte, error) {
	b := bounded{limit: max}
	cmd.Stdout = &b
	if query != "" {
		cmd.Stdin = strings.NewReader(query)
	}
	if err := cmd.Run(); err != nil {
		return nil, fail("CONNECT")
	}
	return b.b.Bytes(), nil
}

type container struct {
	ID, Name, Image string
	Labels          map[string]string
	Env             []string
	NetworkMode     string
	Ports           map[string][]struct{ HostPort string }
	Mounts          []struct{ Source, Destination, Type string }
}

func (c container) endpoint() (Endpoint, bool) {
	im := strings.Split(strings.Split(filepath.Base(c.Image), "@")[0], ":")[0]
	name := strings.TrimPrefix(c.Name, "/")
	svc := c.Labels["com.docker.compose.service"]
	pg := slices.Contains([]string{"postgres", "postgresql", "postgis", "timescaledb", "pgvector"}, im) || name == "postgresdb" || svc == "postgresdb"
	var db, user string
	for _, v := range c.Env {
		k, val, _ := strings.Cut(v, "=")
		switch k {
		case "PGDATA":
			pg = pg || val != ""
		case "POSTGRES_DB":
			db = val
		case "POSTGRES_USER":
			user = val
		}
	}
	if db == "" {
		db = user
	}
	if db == "" {
		db = "postgres"
	}
	if !validName(db) {
		db = ""
	}
	return Endpoint{"docker-" + c.ID, name, "docker", c.Labels["com.docker.compose.project"], svc, db}, pg && !strings.EqualFold(c.Labels["com.docker.compose.oneoff"], "true")
}
func (h Host) containers(ctx context.Context) ([]container, error) {
	// A short-lived container can disappear between ps and a batched inspect.
	// Retry with a complete fresh inventory. A partial inventory must never
	// establish the identity of a migration target.
	for attempt := 0; ; attempt++ {
		containers, inspectFailed, err := h.containerSnapshot(ctx)
		if !inspectFailed || attempt == 2 || ctx.Err() != nil {
			return containers, err
		}
	}
}

func (h Host) containerSnapshot(ctx context.Context) ([]container, bool, error) {
	b, err := output(h.docker(ctx, "ps", "--quiet", "--no-trunc"), "", 1<<20)
	if err != nil {
		return nil, false, err
	}
	ids := strings.Fields(string(b))
	for _, id := range ids {
		if !hashRX.MatchString(id) {
			return nil, false, fail("IDENTITY")
		}
	}
	var all []container
	for batch := range slices.Chunk(ids, 16) {
		args := []string{"inspect", "--type", "container", "--format", `{"ID":{{json .Id}},"Name":{{json .Name}},"Image":{{json .Config.Image}},"Labels":{{json .Config.Labels}},"Env":{{json .Config.Env}},"NetworkMode":{{json .HostConfig.NetworkMode}},"Ports":{{json .NetworkSettings.Ports}},"Mounts":{{json .Mounts}}}`}
		rows, err := output(h.docker(ctx, append(args, batch...)...), "", 8<<20)
		if err != nil {
			return nil, true, err
		}
		lines := bytes.Split(bytes.TrimSpace(rows), []byte{'\n'})
		if len(lines) != len(batch) {
			return nil, false, fail("IDENTITY")
		}
		for i, line := range lines {
			var c container
			if json.Unmarshal(line, &c) != nil || c.ID != batch[i] {
				return nil, false, fail("IDENTITY")
			}
			all = append(all, c)
		}
	}
	return all, false, nil
}

const socketDir = "/var/run/postgresql"

func hostPort(id string) (int, bool) {
	s, ok := strings.CutPrefix(id, "host-")
	p, err := strconv.Atoi(s)
	return p, ok && err == nil && p > 0 && p <= 65535 && strconv.Itoa(p) == s
}
func hostEndpoint(port string) Endpoint {
	return Endpoint{ID: "host-" + port, Name: "VPS core PostgreSQL · " + port, Kind: "host"}
}
func (h Host) Sources(ctx context.Context, s Selection) ([]Endpoint, error) {
	if _, err := h.project(s); err != nil {
		return nil, err
	}
	scoped, err := h.ForProject(ctx, s.Project)
	if err != nil {
		return nil, err
	}
	return scoped.Instances(ctx)
}

func (h Host) Instances(ctx context.Context) ([]Endpoint, error) {
	if h.browse != nil {
		return h.browse.instances, nil
	}
	out := []Endpoint{}
	sockets, err := os.ReadDir(socketDir)
	if err != nil && !os.IsNotExist(err) {
		return nil, fail("CONNECT")
	}
	for _, file := range sockets {
		port, ok := strings.CutPrefix(file.Name(), ".s.PGSQL.")
		if !ok || file.Type()&os.ModeSocket == 0 {
			continue
		}
		ep := hostEndpoint(port)
		if _, ok := hostPort(ep.ID); ok {
			out = append(out, ep)
		}
	}
	cs, err := h.containers(ctx)
	if err != nil {
		if len(out) > 0 {
			return out, nil
		}
		return nil, err
	}
	for _, c := range cs {
		if e, ok := c.endpoint(); ok {
			out = append(out, e)
		}
	}
	return out, nil
}

// A registered project pins the active namespace and its Compose revision. A
// project staged before enrollment can use its original single Compose file.
type projectTarget struct {
	instances               map[string]string
	dir, project, namespace string
	files                   []string
}

func (h Host) projectTarget(a Header) (projectTarget, error) {
	if !config.ID.MatchString(a.Folder) || a.ComposeFile == "" || filepath.Base(a.ComposeFile) != a.ComposeFile || a.ComposeFile == "." || a.ComposeFile == ".." {
		return projectTarget{}, fail("PROJECT")
	}
	dir := filepath.Join(h.Config.ProjectsRoot, a.Folder)
	projects, err := h.Store.Projects()
	if err != nil {
		return projectTarget{}, err
	}
	var targets []projectTarget
	for _, p := range projects {
		work := dy.ProjectWorkingDirectory(h.Config, p)
		matches := p.ID == a.Project && (a.App == "" || p.AppID == a.App) && (a.Environment == "" || p.Environment == a.Environment) ||
			a.App != "" && a.Environment != "" && p.AppID == a.App && p.Environment == a.Environment
		if !matches || !p.NativeCompose() {
			if work == dir {
				return projectTarget{}, fail("PROJECT")
			}
			continue
		}
		t := projectTarget{dir: work, project: p.ID, namespace: "dy-" + h.Config.ServerID + "-" + p.ID + "-" + p.Active}
		if p.Adoption != nil {
			t.namespace = p.Adoption.ComposeProject
			if len(p.Adoption.ConfigFiles) == 1 {
				t.files = append(t.files, p.Adoption.ConfigFiles[0])
			}
		}
		if r, ok := p.Slots[p.Active]; ok {
			if path, _, err := dy.ReleaseCompose(h.Config, p, r); err == nil {
				t.files = append(t.files, path)
			}
		}
		// A service-only deployment records its own compiled revision inside
		// the same project. Bind that file to the recorded container IDs.
		t.instances = map[string]string{}
		for _, instance := range p.ServiceInstances {
			if path, _, err := dy.ReleaseCompose(h.Config, p, instance.Release); err == nil {
				for _, id := range instance.ContainerIDs {
					t.instances[id] = path
				}
				if instance.ContainerID != "" {
					t.instances[instance.ContainerID] = path
				}
			}
		}
		targets = append(targets, t)
	}
	if len(targets) > 1 {
		return projectTarget{}, fail("PROJECT")
	}
	if len(targets) == 1 {
		return targets[0], nil
	}
	return projectTarget{dir: dir, files: []string{filepath.Join(dir, a.ComposeFile)}}, nil
}
func (h Host) targets(ctx context.Context, a Header) ([]Endpoint, error) {
	if !a.Selection.Valid() || a.Destination != h.Config.ServerID {
		return nil, fail("IDENTITY")
	}
	target, err := h.projectTarget(a)
	if err != nil {
		return nil, err
	}
	cs, err := h.containers(ctx)
	if err != nil {
		return nil, err
	}
	owned, err := h.ownedContainers(target, cs)
	if err != nil {
		return nil, err
	}
	ret := []Endpoint{}
	for _, c := range owned {
		if e, pg := c.endpoint(); pg {
			ret = append(ret, e)
		}
	}
	return ret, nil
}
func (h Host) ownedContainers(target projectTarget, cs []container) ([]container, error) {
	ret := []container{}
	namespace := target.namespace
	for _, c := range cs {
		file := c.Labels["com.docker.compose.project.config_files"]
		if file == "" || c.Labels["com.docker.compose.project.working_dir"] != target.dir || (!slices.Contains(target.files, file) && target.instances[c.ID] != file) {
			continue
		}
		if st, err := os.Lstat(file); err != nil || !st.Mode().IsRegular() {
			continue
		}
		e, _ := c.endpoint()
		if e.Compose == "" || e.Service == "" || strings.EqualFold(c.Labels["com.docker.compose.oneoff"], "true") {
			continue
		}
		if target.project != "" && e.Compose != target.namespace {
			continue
		}
		if server, project := c.Labels["io.ziqx.dockyard.server"], c.Labels["io.ziqx.dockyard.project"]; (server != "" || project != "") && (server != h.Config.ServerID || project != target.project || project == "") {
			continue
		}
		if namespace != "" && namespace != e.Compose {
			return nil, fail("PROJECT")
		}
		namespace = e.Compose
		ret = append(ret, c)
	}
	return ret, nil
}
func selectEndpoint(all []Endpoint, id string) (Endpoint, error) {
	for _, e := range all {
		if e.ID == id {
			return e, nil
		}
	}
	return Endpoint{}, fail("ENDPOINT")
}

// Local sockets only. The container's own credentials stay inside it. Ignore
// inherited libpq service/host settings that could redirect an operation.
const dockerClient = `set -eu
u=${POSTGRES_USER:-postgres}
if [ -n "${POSTGRES_USER_FILE:-}" ]; then u=$(cat "$POSTGRES_USER_FILE"); fi
pw=${POSTGRES_PASSWORD:-}
if [ -n "${POSTGRES_PASSWORD_FILE:-}" ]; then pw=$(cat "$POSTGRES_PASSWORD_FILE"); fi
export PGPASSWORD="$pw" PGUSER="$u" PGHOST=/var/run/postgresql PGPORT="${PGPORT:-5432}" PGCONNECT_TIMEOUT=8 PGCLIENTENCODING=UTF8
unset PGHOSTADDR PGSERVICE PGSERVICEFILE PGDATABASE PGOPTIONS
export PGOPTIONS="$1" PGAPPNAME=dockyard-migrator
shift
exec "$@"`

func (h Host) client(ctx context.Context, e Endpoint, readOnly bool, tool string, args ...string) (*exec.Cmd, error) {
	return h.pgClient(ctx, e, readOnly, false, tool, args...)
}

// Only a bound cutover may open a writable local-core session. Ordinary dumps,
// browsing, volume migration and staged restores keep their original policy.
func (h Host) pgClient(ctx context.Context, e Endpoint, readOnly, cutover bool, tool string, args ...string) (*exec.Cmd, error) {
	opts := "-c search_path=pg_catalog -c lock_timeout=5s"
	if readOnly {
		opts += " -c default_transaction_read_only=on"
	}
	if p, ok := hostPort(e.ID); ok {
		if !readOnly && !cutover {
			return nil, fail("ENDPOINT")
		}
		base := []string{"-u", "postgres", "--", "/usr/bin/env", "-i", "PATH=/usr/bin:/bin", "HOME=/nonexistent", "PGHOST=" + socketDir, "PGPORT=" + strconv.Itoa(p), "PGUSER=postgres", "PGCONNECT_TIMEOUT=8", "PGCLIENTENCODING=UTF8", "PGAPPNAME=dockyard-migrator", "PGOPTIONS=" + opts, "/usr/bin/" + tool}
		cmd := command(ctx, "/usr/sbin/runuser", append(base, args...)...)
		cmd.Dir = "/" // The postgres OS account may not enter root's SSH working directory.
		return cmd, nil
	}
	id, ok := strings.CutPrefix(e.ID, "docker-")
	if !ok || !hashRX.MatchString(id) {
		return nil, fail("ENDPOINT")
	}
	base := []string{"exec", "-i", id, "sh", "-c", dockerClient, "dockyard", opts, tool}
	return h.docker(ctx, append(base, args...)...), nil
}
func (h Host) psql(ctx context.Context, e Endpoint, db string, ro bool) (*exec.Cmd, error) {
	return h.client(ctx, e, ro, "psql", "-X", "--no-password", "-qAt", "-v", "ON_ERROR_STOP=1", "--dbname="+databaseArg(db))
}
func (h Host) sql(ctx context.Context, e Endpoint, db, sql string, ro bool) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd, err := h.psql(ctx, e, db, ro)
	if err != nil {
		return nil, err
	}
	return output(cmd, sql, 4<<20)
}

type Cluster struct {
	ID       string `json:"id"`
	Version  int    `json:"version"`
	Recovery bool   `json:"recovery"`
}

const clusterFields = `'id',(pg_control_system()).system_identifier::text,'version',current_setting('server_version_num')::int,'recovery',pg_is_in_recovery()`
const clusterQuery = `SELECT json_build_object(` + clusterFields + `);`

func (h Host) cluster(ctx context.Context, e Endpoint) (Cluster, error) {
	var c Cluster
	b, err := h.sql(ctx, e, "postgres", clusterQuery, true)
	if err != nil || json.Unmarshal(b, &c) != nil || !numberRX.MatchString(c.ID) || c.Version < 120000 {
		return c, fail("CONNECT")
	}
	return c, nil
}

// A client container can have access to another server's Unix socket.
// Match the SQL system identifier to local PGDATA and its live postmaster,
// then check that the data directory is backed by a persistent Docker mount.
func (h Host) destinationCluster(ctx context.Context, e Endpoint) (Cluster, error) {
	c, err := h.cluster(ctx, e)
	if err != nil {
		return c, err
	}
	dir, err := h.sql(ctx, e, "postgres", "SHOW data_directory;", true)
	if err != nil {
		return c, err
	}
	path := strings.TrimSpace(string(dir))
	if !filepath.IsAbs(path) {
		return c, fail("TARGET")
	}
	id := strings.TrimPrefix(e.ID, "docker-")
	check := `set -eu
dir=$(readlink -f "$1")
IFS= read -r pid < "$dir/postmaster.pid"
case "$pid" in ''|*[!0-9]*) exit 1;; esac
test "$(cat "/proc/$pid/comm")" = postgres
ctl=$(command -v pg_controldata || echo "/usr/lib/postgresql/$3/bin/pg_controldata")
details=$(LC_ALL=C "$ctl" "$dir")
actual=$(printf '%s\n' "$details" | sed -n 's/^Database system identifier:[[:space:]]*//p')
test "$actual" = "$2"
printf '%s' "$dir"`
	raw, err := output(h.docker(ctx, "exec", id, "sh", "-c", check, "dockyard", path, c.ID, strconv.Itoa(c.Version/10000)), "", 8192)
	if err != nil || !filepath.IsAbs(string(raw)) {
		return c, fail("TARGET")
	}
	path = string(raw)
	var layout struct {
		PID    string
		Mounts []struct {
			Type, Name, Destination string
			RW                      bool
		}
	}
	b, err := output(h.docker(ctx, "inspect", "--type", "container", "--format", `{"PID":{{json .HostConfig.PidMode}},"Mounts":{{json .Mounts}}}`, id), "", 1<<20)
	if err != nil || json.Unmarshal(b, &layout) != nil || (layout.PID != "" && layout.PID != "private") {
		return c, fail("TARGET")
	}
	best := -1
	persistent := false
	for _, m := range layout.Mounts {
		if !filepath.IsAbs(m.Destination) || len(m.Destination) <= best {
			continue
		}
		rel, err := filepath.Rel(m.Destination, path)
		if err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
			continue
		}
		best = len(m.Destination)
		persistent = m.RW && (m.Type == "bind" || m.Type == "volume" && m.Name != "" && !hashRX.MatchString(m.Name))
	}
	if !persistent {
		return c, fail("PERSISTENCE")
	}
	return c, nil
}

type Database struct {
	Name  string `json:"name"`
	OID   uint32 `json:"oid"`
	Token string `json:"token"`
}
type Catalog struct {
	Cluster
	Databases []Database `json:"databases"`
}

func (h Host) Catalog(ctx context.Context, s Selection, id string) (Catalog, error) {
	if _, err := h.project(s); err != nil {
		return Catalog{}, err
	}
	return h.catalog(ctx, s, id)
}
func (h Host) catalog(ctx context.Context, scope any, id string) (Catalog, error) {
	if selection, ok := scope.(Selection); ok && selection.Source == h.Config.ServerID && h.browse == nil {
		scoped, err := h.ForProject(ctx, selection.Project)
		if err != nil {
			return Catalog{}, err
		}
		return scoped.catalog(ctx, scope, id)
	}
	e, err := h.instance(ctx, id)
	if err != nil {
		return Catalog{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	result, err := h.readCatalog(ctx, e, "postgres")
	if err == maintenanceUnavailable && ctx.Err() == nil {
		result, err = h.readCatalog(ctx, e, "template1")
	}
	if err != nil {
		return Catalog{}, err
	}
	if h.browse != nil && e.Kind == "host" {
		allowed := h.browse.shared[e.ID]
		result.Databases = slices.DeleteFunc(result.Databases, func(d Database) bool { return !allowed[d.Name] })
	}
	for i, d := range result.Databases {
		if !validName(d.Name) || d.OID == 0 {
			return result, fail("CATALOG")
		}
		result.Databases[i].Token = sum([]any{scope, id, result.ID, d.OID, d.Name})
	}
	return result, nil
}

func (h Host) instance(ctx context.Context, id string) (Endpoint, error) {
	if h.browse != nil {
		return selectEndpoint(h.browse.instances, id)
	}
	if port, ok := hostPort(id); ok {
		// Recheck only the selected socket. Reading a core database does not
		// depend on inspecting all of the server's Docker containers.
		number := strconv.Itoa(port)
		info, err := os.Lstat(filepath.Join(socketDir, ".s.PGSQL."+number))
		if err != nil && !os.IsNotExist(err) {
			return Endpoint{}, fail("SOCKET")
		}
		if err != nil || info.Mode()&os.ModeSocket == 0 {
			return Endpoint{}, fail("ENDPOINT")
		}
		return hostEndpoint(number), nil
	}
	eps, err := h.Instances(ctx)
	if err != nil {
		return Endpoint{}, err
	}
	return selectEndpoint(eps, id)
}
func (h Host) database(ctx context.Context, scope any, id, token string) (Endpoint, Cluster, Database, error) {
	cat, err := h.catalog(ctx, scope, id)
	if err != nil {
		return Endpoint{}, Cluster{}, Database{}, err
	}
	for _, db := range cat.Databases {
		if db.Token == token {
			return Endpoint{ID: id}, cat.Cluster, db, nil
		}
	}
	return Endpoint{}, Cluster{}, Database{}, fail("SELECTION")
}

type Target struct {
	Endpoint
	ClusterID string `json:"cluster_id"`
	Version   int    `json:"version"`
	Problem   string `json:"problem,omitempty"`
}

func (h Host) Targets(ctx context.Context, a Header) ([]Target, error) {
	all, err := h.targets(ctx, a)
	if err != nil {
		return nil, err
	}
	out := []Target{}
	for _, ep := range all {
		t := Target{Endpoint: ep}
		c, err := h.destinationCluster(ctx, ep)
		switch {
		case err != nil && err.Error() == "MIGRATION_DB_PERSISTENCE":
			t.Problem = "storage"
		case err != nil:
			t.Problem = "unavailable"
		case c.ID == a.ClusterID:
			t.Problem = "same_cluster"
		case c.Recovery:
			t.Problem = "read_only"
		case c.Version/10000 < a.Version/10000:
			t.Problem = "older_version"
		default:
			t.ClusterID = c.ID
			t.Version = c.Version
		}
		out = append(out, t)
	}
	return out, nil
}

var _ io.Writer = (*bounded)(nil)
