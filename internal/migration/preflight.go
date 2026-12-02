// Package migration implements the read-only inventory used to plan a move
// between two Dockyard servers.
package migration

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"time"

	"github.com/ziqx/ziqx-dockyard-service/internal/config"
	"github.com/ziqx/ziqx-dockyard-service/internal/model"
	"github.com/ziqx/ziqx-dockyard-service/internal/runtime"
	"github.com/ziqx/ziqx-dockyard-service/internal/state"
)

type MountInspector interface {
	MigrationMounts(context.Context, model.Project) ([]runtime.MigrationMount, error)
}

type Target struct {
	ProjectID   string   `json:"project_id"`
	AppID       string   `json:"app_id"`
	Environment string   `json:"environment"`
	Domains     []string `json:"domains"`
}

type Source struct {
	Target
	ServerID string                   `json:"server_id"`
	Folder   string                   `json:"folder"`
	Release  string                   `json:"release_id,omitempty"`
	Mounts   []runtime.MigrationMount `json:"mounts"`
	Blocker  string                   `json:"blocker,omitempty"`
}

type Destination struct {
	ServerID        string     `json:"server_id"`
	FolderExists    bool       `json:"folder_exists"`
	Projects        []Target   `json:"projects"`
	SiteMatchers    []string   `json:"site_matchers"`
	CaddyObservedAt *time.Time `json:"caddy_observed_at,omitempty"`
}

func projectTarget(p model.Project) Target {
	domains := append(slices.Clone(p.Domains), p.ExternalDomains...)
	for _, route := range p.ServiceRoutes {
		domains = append(domains, route.Domains...)
	}
	slices.Sort(domains)
	return Target{p.ID, p.AppID, p.Environment, slices.Compact(domains)}
}

func InspectSource(ctx context.Context, c config.Config, store *state.Store, docker MountInspector, id string) (Source, error) {
	if !config.ID.MatchString(id) {
		return Source{}, model.Fail("REQUEST_INVALID")
	}
	p, err := store.Project(id)
	if err != nil {
		return Source{}, err
	}
	dir := runtime.ProjectWorkingDirectory(c, p)
	result := Source{
		Target:   projectTarget(p),
		ServerID: c.ServerID,
		Folder:   filepath.Base(dir),
		Mounts:   []runtime.MigrationMount{},
	}
	if release, ok := p.Current(); ok {
		result.Release = release.ID
	}
	if !config.ID.MatchString(result.Folder) || filepath.Dir(dir) != c.ProjectsRoot {
		return Source{}, model.Fail("MIGRATION_SOURCE_UNSAFE")
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() {
		result.Blocker = "MIGRATION_FOLDER_UNAVAILABLE"
		return result, nil
	}
	busy, err := store.Busy(id)
	if err != nil {
		return Source{}, err
	}
	if busy {
		result.Blocker = "PROJECT_BUSY"
		return result, nil
	}
	mounts, err := docker.MigrationMounts(ctx, p)
	if err != nil {
		var fault *model.Fault
		result.Blocker = "MIGRATION_INSPECTION_UNAVAILABLE"
		if errors.As(err, &fault) {
			result.Blocker = fault.Code
		}
		return result, nil
	}
	current, err := store.Project(id)
	if err != nil {
		return Source{}, err
	}
	busy, err = store.Busy(id)
	if err != nil {
		return Source{}, err
	}
	if busy || !reflect.DeepEqual(current, p) {
		result.Blocker = "MIGRATION_SOURCE_CHANGED"
		return result, nil
	}
	result.Mounts = mounts
	return result, nil
}

func InspectDestination(c config.Config, store *state.Store, folder string) (Destination, error) {
	if !config.ID.MatchString(folder) {
		return Destination{}, model.Fail("REQUEST_INVALID")
	}
	_, err := os.Lstat(filepath.Join(c.ProjectsRoot, folder))
	if err != nil && !os.IsNotExist(err) {
		return Destination{}, err
	}
	result := Destination{
		ServerID:     c.ServerID,
		FolderExists: err == nil,
		Projects:     []Target{},
		SiteMatchers: []string{},
	}
	projects, err := store.Projects()
	if err != nil {
		return Destination{}, err
	}
	for _, p := range projects {
		result.Projects = append(result.Projects, projectTarget(p))
	}
	inventory, err := store.Inventory()
	if err != nil {
		return Destination{}, err
	}
	result.CaddyObservedAt = inventory.CaddyObservedAt
	for _, site := range inventory.Sites {
		result.SiteMatchers = append(result.SiteMatchers, site.HostMatcher)
	}
	return result, nil
}
