package pgcopy

import (
	"context"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ziqx/ziqx-dockyard-service/internal/migration"
	"github.com/ziqx/ziqx-dockyard-service/internal/process"
	"github.com/ziqx/ziqx-dockyard-service/internal/runtime"
)

type CutProject struct {
	Project string   `json:"project"`
	Release string   `json:"release"`
	Domains []string `json:"domains"`
	Path    string   `json:"path"`
}

func (h Host) CutProject(ctx context.Context, s Selection, b CutBinding, health bool) (CutProject, error) {
	var result CutProject
	if !b.valid(s) {
		return result, fail("SELECTION")
	}
	id, endpoint := s.Project, b.Archive.Endpoint
	if h.Config.ServerID == s.Source {
		pr, err := h.project(s)
		if err != nil || pr != b.Archive.ProjectIdentity {
			return result, fail("PROJECT")
		}
	} else if h.Config.ServerID == s.Destination {
		a, err := h.archive(s, b.Archive.ID)
		if err != nil || a != b.Archive {
			return result, fail("SELECTION")
		}
		t, err := h.projectTarget(a.Header)
		if err != nil || t.project == "" {
			return result, fail("PROJECT")
		}
		id, endpoint = t.project, b.Target.Endpoint
	} else {
		return result, fail("IDENTITY")
	}
	runner := process.Exec{Timeout: 20 * time.Second, Limit: 8 << 20, DockerConfig: h.Config.DockerConfig}
	docker := runtime.Docker{Store: h.Store, Config: h.Config, Runner: runner}
	info, err := migration.InspectSource(ctx, h.Config, h.Store, docker, id)
	if err != nil || info.Blocker != "" {
		return result, fail("CUT_PROJECT")
	}
	p, err := h.Store.Project(id)
	if err != nil {
		return result, err
	}
	if len(p.ExternalDomains) > 0 || len(info.Domains) == 0 || len(info.Domains) > 32 {
		return result, fail("CUT_ROUTE")
	}
	slot, err := (runtime.Caddy{Config: h.Config, Runner: runner}).Observe(ctx, p)
	if err != nil || slot != p.Active {
		return result, fail("CUT_ROUTE")
	}
	release, ok := p.Current()
	if !ok || release.ID != info.Release {
		return result, fail("CUT_PROJECT")
	}
	if health {
		if err = docker.Healthy(ctx, p, slot, release); err != nil {
			return result, fail("CUT_HEALTH")
		}
	}
	// A live file-volume copy does not cover writes made after its snapshot.
	// Admit the selected PostgreSQL data mount only; every other writable
	// persistent mount needs a separate quiesced handoff.
	for _, m := range info.Mounts {
		if !m.Writable {
			continue
		}
		if !strings.HasPrefix(endpoint, "docker-") || (m.Type != "volume" && m.Type != "bind") {
			return result, fail("CUT_VOLUMES")
		}
		cs, _, _, x := docker.MigrationService(ctx, p, m.Service)
		if x != nil || len(cs) != 1 || "docker-"+cs[0].ID != endpoint {
			return result, fail("CUT_VOLUMES")
		}
		raw, x := h.sql(ctx, Endpoint{ID: endpoint}, "template1", "SHOW data_directory;", true)
		path := strings.TrimSpace(string(raw))
		rel, x2 := filepath.Rel(m.Destination, path)
		if x != nil || x2 != nil || !filepath.IsAbs(path) || !filepath.IsAbs(m.Destination) || rel == ".." || strings.HasPrefix(rel, "../") {
			return result, fail("CUT_VOLUMES")
		}
	}
	path := p.ReadinessPath
	u, err := url.ParseRequestURI(path)
	if err != nil || !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") || u.IsAbs() || u.Host != "" || u.Fragment != "" || strings.ContainsAny(path, "\\\r\n") {
		return result, fail("CUT_HEALTH_PATH")
	}
	return CutProject{id, info.Release, slices.Clone(info.Domains), path}, nil
}
