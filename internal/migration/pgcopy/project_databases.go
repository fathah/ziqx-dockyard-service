package pgcopy

import (
	"context"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ziqx/ziqx-dockyard-service/internal/config"
	"github.com/ziqx/ziqx-dockyard-service/internal/model"
	"github.com/ziqx/ziqx-dockyard-service/internal/process"
	dy "github.com/ziqx/ziqx-dockyard-service/internal/runtime"
)

type projectDatabases struct {
	instances []Endpoint
	shared    map[string]map[string]bool
}

// A folder name alone does not establish ownership. Resolve the active release
// or the observed Compose files, then match Docker's actual container labels.
func (h Host) projectContainers(ctx context.Context, project string, containers []container) ([]container, error) {
	if !config.ID.MatchString(project) {
		return nil, fail("PROJECT")
	}
	projects, err := h.Store.Projects()
	if err != nil {
		return nil, err
	}
	for _, p := range projects {
		if p.ID != project {
			continue
		}
		if !p.NativeCompose() {
			return nil, fail("PROJECT")
		}
		if _, active := p.Current(); p.State == "running" && active {
			return h.runningProjectContainers(ctx, p, containers)
		}
		dir := dy.ProjectWorkingDirectory(h.Config, p)
		target, err := h.projectTarget(Header{Selection: Selection{Project: project}, ProjectIdentity: ProjectIdentity{Folder: filepath.Base(dir), ComposeFile: "compose.yml", App: p.AppID, Environment: p.Environment}})
		if err != nil {
			return nil, err
		}
		return h.ownedContainers(target, containers)
	}
	inventory, err := h.Store.Inventory()
	if err != nil {
		return nil, err
	}
	for _, p := range inventory.Projects {
		if p.ID != project || p.Managed || !p.Present || !config.ID.MatchString(p.Name) {
			continue
		}
		t := projectTarget{dir: filepath.Join(h.Config.ProjectsRoot, p.Name)}
		for _, file := range p.ComposeFiles {
			if filepath.Base(file) != file || file == "." || file == ".." {
				return nil, fail("PROJECT")
			}
			t.files = append(t.files, filepath.Join(t.dir, file))
		}
		return h.ownedContainers(t, containers)
	}
	return nil, fail("PROJECT")
}

// Use the same live service inventory as the Services API. A dependency can
// keep running with an older Compose config_files label after an app update.
func (h Host) runningProjectContainers(ctx context.Context, p model.Project, containers []container) ([]container, error) {
	docker := dy.Docker{Store: h.Store, Config: h.Config, Runner: process.Exec{
		Timeout: 30 * time.Second, Limit: 8 << 20, DockerConfig: h.Config.DockerConfig,
	}}
	services, err := docker.ServiceRuntime(ctx, p)
	if err != nil {
		return nil, err
	}
	ids := map[string]bool{}
	for _, service := range services {
		for _, c := range service.Containers {
			ids[c.ID] = true
		}
	}
	var owned []container
	for _, c := range containers {
		if ids[c.ID] {
			delete(ids, c.ID)
			if !strings.EqualFold(c.Labels["com.docker.compose.oneoff"], "true") {
				owned = append(owned, c)
			}
		}
	}
	if len(ids) != 0 {
		return nil, fail("IDENTITY")
	}
	return owned, nil
}

func (h Host) ForProject(ctx context.Context, project string) (Host, error) {
	containers, err := h.containers(ctx)
	if err != nil {
		return h, err
	}
	owned, err := h.projectContainers(ctx, project, containers)
	if err != nil {
		return h, err
	}
	scope := projectDatabases{instances: []Endpoint{}, shared: map[string]map[string]bool{}}
	local := map[string]bool{}
	addresses, _ := net.InterfaceAddrs()
	for _, a := range addresses {
		if ip, _, e := net.ParseCIDR(a.String()); e == nil && !ip.IsLoopback() {
			local[ip.String()] = true
		}
	}
	published := map[string]bool{}
	for _, c := range containers {
		for _, bindings := range c.Ports {
			for _, b := range bindings {
				published[b.HostPort] = true
			}
		}
	}
	for _, c := range owned {
		if ep, ok := c.endpoint(); ok {
			scope.instances = append(scope.instances, ep)
			continue
		}
		for _, link := range localConnections(c, local) {
			if published[link.port] {
				continue
			}
			id := "host-" + link.port
			if _, ok := hostPort(id); !ok {
				continue
			}
			st, err := os.Lstat(filepath.Join(socketDir, ".s.PGSQL."+link.port))
			if err != nil || st.Mode()&os.ModeSocket == 0 {
				continue
			}
			if scope.shared[id] == nil {
				scope.shared[id] = map[string]bool{}
				scope.instances = append(scope.instances, hostEndpoint(link.port))
			}
			scope.shared[id][link.database] = true
		}
	}
	h.browse = &scope
	return h, nil
}

type databaseLink struct{ port, database string }

func localConnections(c container, local map[string]bool) []databaseLink {
	env := map[string]string{}
	for _, v := range c.Env {
		k, value, ok := strings.Cut(v, "=")
		if ok {
			env[k] = value
		}
	}
	var links []databaseLink
	add := func(host, port, name string) {
		if !validName(name) || strings.Contains(name, "$") || host == "" {
			return
		}
		host = strings.Trim(host, "[]")
		socket := slices.ContainsFunc(c.Mounts, func(m struct{ Source, Destination, Type string }) bool {
			return m.Type == "bind" && m.Source == socketDir && m.Destination == host
		})
		loopback := host == "localhost" || net.ParseIP(host).IsLoopback()
		if !(local[host] || socket || loopback && c.NetworkMode == "host" || host == "host.docker.internal" || host == "host.containers.internal") {
			return
		}
		if port == "" {
			port = "5432"
		}
		if _, ok := hostPort("host-" + port); ok {
			links = append(links, databaseLink{port, name})
		}
	}
	first := func(keys ...string) string {
		for _, k := range keys {
			if env[k] != "" {
				return env[k]
			}
		}
		return ""
	}
	add(first("PGHOSTADDR", "PGHOST", "DB_HOST", "DATABASE_HOST"), first("PGPORT", "DB_PORT", "DATABASE_PORT"), first("PGDATABASE", "DB_DATABASE", "DB_NAME", "DATABASE_NAME"))
	for _, key := range []string{"DATABASE_URL", "DATABASE_URI", "POSTGRES_URL", "POSTGRESQL_URL", "DB_URL", "SQLALCHEMY_DATABASE_URI", "SPRING_DATASOURCE_URL"} {
		u, err := url.Parse(strings.TrimPrefix(env[key], "jdbc:"))
		if err != nil {
			continue
		}
		scheme, _, _ := strings.Cut(u.Scheme, "+")
		if scheme != "postgres" && scheme != "postgresql" {
			continue
		}
		query := u.Query()
		host := u.Hostname()
		port := u.Port()
		name := strings.TrimPrefix(u.Path, "/")
		if query.Has("host") {
			host = query.Get("host")
		}
		if query.Has("hostaddr") {
			host = query.Get("hostaddr")
		}
		if query.Has("port") {
			port = query.Get("port")
		}
		if query.Has("dbname") {
			name = query.Get("dbname")
		}
		add(host, port, name)
	}
	return links
}
