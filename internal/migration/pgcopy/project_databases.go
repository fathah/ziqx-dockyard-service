package pgcopy

import (
	"context"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ziqx/ziqx-dockyard-service/internal/config"
	dy "github.com/ziqx/ziqx-dockyard-service/internal/runtime"
)

type projectDatabases struct {
	instances []Endpoint
	shared    map[string]map[string]bool
}

// A folder name alone does not establish ownership. Resolve the active release
// or the observed Compose files, then match Docker's actual container labels.
func (h Host) browseTarget(project string) (projectTarget, error) {
	if !config.ID.MatchString(project) {
		return projectTarget{}, fail("PROJECT")
	}
	projects, err := h.Store.Projects()
	if err != nil {
		return projectTarget{}, err
	}
	for _, p := range projects {
		if p.ID != project {
			continue
		}
		if !p.NativeCompose() {
			return projectTarget{}, fail("PROJECT")
		}
		dir := dy.ProjectWorkingDirectory(h.Config, p)
		return h.projectTarget(Header{Selection: Selection{Project: project}, ProjectIdentity: ProjectIdentity{Folder: filepath.Base(dir), ComposeFile: "compose.yml", App: p.AppID, Environment: p.Environment}})
	}
	inventory, err := h.Store.Inventory()
	if err != nil {
		return projectTarget{}, err
	}
	for _, p := range inventory.Projects {
		if p.ID != project || p.Managed || !p.Present || !config.ID.MatchString(p.Name) {
			continue
		}
		t := projectTarget{dir: filepath.Join(h.Config.ProjectsRoot, p.Name)}
		for _, file := range p.ComposeFiles {
			if filepath.Base(file) != file || file == "." || file == ".." {
				return t, fail("PROJECT")
			}
			t.files = append(t.files, filepath.Join(t.dir, file))
		}
		return t, nil
	}
	return projectTarget{}, fail("PROJECT")
}

func (h Host) ForProject(ctx context.Context, project string) (Host, error) {
	target, err := h.browseTarget(project)
	if err != nil {
		return h, err
	}
	containers, err := h.containers(ctx)
	if err != nil {
		return h, err
	}
	owned, err := h.ownedContainers(target, containers)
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
