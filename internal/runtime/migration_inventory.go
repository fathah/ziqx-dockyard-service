package runtime

import (
	"context"
	"slices"
	"strings"

	"github.com/ziqx/ziqx-dockyard-service/internal/config"
	"github.com/ziqx/ziqx-dockyard-service/internal/model"
)

// MigrationMount is intentionally smaller than Docker's inspect response.
// In particular it omits environment values, bind sources and driver options.
type MigrationMount struct {
	Service     string `json:"service"`
	Type        string `json:"type"`
	Volume      string `json:"volume,omitempty"`
	Destination string `json:"destination"`
	Writable    bool   `json:"writable"`
}

func (d Docker) MigrationMounts(ctx context.Context, p model.Project) ([]MigrationMount, error) {
	release, ok := p.Current()
	if !ok || !p.NativeCompose() || p.State != "running" {
		return nil, model.Fail("MIGRATION_RUNNING_COMPOSE_REQUIRED")
	}
	_, manifest, err := nativeRelease(d.Config, p, release)
	if err != nil {
		return nil, err
	}
	expected, err := nativeServices(manifest)
	if err != nil {
		return nil, err
	}
	containers, err := d.nativeNamespaceContainers(ctx, p, p.Active)
	if err != nil {
		return nil, err
	}
	names := make(map[string]string, len(expected))
	for service := range expected {
		names[service] = service
	}
	for service, instance := range p.ServiceInstances {
		if err := ValidateServiceInstance(d.Config, p, instance); err != nil {
			return nil, err
		}
		if _, ok := expected[service]; !ok || names[instance.Name] != "" && instance.Name != service {
			return nil, model.Uncertain("SERVICE_IDENTITY_UNKNOWN")
		}
		current := slices.DeleteFunc(slices.Clone(containers), func(c Container) bool {
			return c.Config.Labels["com.docker.compose.service"] != instance.Name
		})
		if !instanceIdentity(instance, current) {
			return nil, model.Uncertain("SERVICE_IDENTITY_CHANGED")
		}
		delete(names, service)
		names[instance.Name] = service
	}
	return summarizeMigrationMounts(containers, names)
}

func summarizeMigrationMounts(containers []Container, names map[string]string) ([]MigrationMount, error) {
	seen := make(map[string]bool)
	mounts := make([]MigrationMount, 0)
	running := false
	for _, c := range containers {
		service := names[c.Config.Labels["com.docker.compose.service"]]
		if !config.ServiceName.MatchString(service) {
			return nil, model.Uncertain("CONTAINER_OWNERSHIP_UNKNOWN")
		}
		seen[service] = true
		running = running || c.State.Running
		for _, mount := range c.Mounts {
			// Temporary mounts have no data to preserve.
			if mount.Type == "tmpfs" {
				continue
			}
			mounts = append(mounts, MigrationMount{service, mount.Type, mount.Name, mount.Destination, mount.RW})
		}
	}
	if !running || len(seen) != len(names) {
		return nil, model.Uncertain("MIGRATION_INCOMPLETE_CONTAINER_INVENTORY")
	}
	slices.SortFunc(mounts, func(a, b MigrationMount) int {
		for _, order := range []int{
			strings.Compare(a.Service, b.Service),
			strings.Compare(a.Destination, b.Destination),
			strings.Compare(a.Type, b.Type),
			strings.Compare(a.Volume, b.Volume),
		} {
			if order != 0 {
				return order
			}
		}
		if a.Writable == b.Writable {
			return 0
		}
		if a.Writable {
			return 1
		}
		return -1
	})
	return slices.Compact(mounts), nil
}
