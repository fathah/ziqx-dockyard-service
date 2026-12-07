package volumes

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path"
	"slices"
	"strings"

	"github.com/ziqx/ziqx-dockyard-service/internal/migration/prepare"
	"github.com/ziqx/ziqx-dockyard-service/internal/model"
	"github.com/ziqx/ziqx-dockyard-service/internal/runtime"
)

type Request struct {
	prepare.Selection
	Release string `json:"release"`
}
type Item struct {
	Name    string   `json:"name"`
	Targets []string `json:"targets"`
	Reason  string   `json:"reason,omitempty"`
	Token   string   `json:"token,omitempty"`
}
type Plan struct {
	Request
	Volumes []Item `json:"volumes"`
}

type specMount struct {
	Type, Source, Target string
	Volume               struct{ Subpath string }
}
type definition struct {
	Name, Driver string
	External     bool
	DriverOpts   map[string]string `json:"driver_opts"`
}
type document struct {
	Services map[string]struct {
		Image   string
		Volumes []specMount
	}
	Volumes map[string]definition
}
type consumer struct {
	ID        string
	Mounts    []struct{ Type, Name, Source, Destination string }
	Requested []struct {
		Type, Source, Target string
		VolumeOptions        *struct{ Subpath string }
	}
}

func digest(v any) string {
	b, _ := json.Marshal(v)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func (e engine) consumers(ctx context.Context) ([]consumer, error) {
	out, err := e.output(ctx, "ps", "--all", "--quiet", "--no-trunc")
	if err != nil {
		return nil, err
	}
	ids := strings.Fields(string(out))
	for _, id := range ids {
		if !hashPattern.MatchString(id) {
			return nil, model.Fail("MIGRATION_VOLUME_IDENTITY")
		}
	}
	all := []consumer{}
	for group := range slices.Chunk(ids, 64) {
		args := []string{"inspect", "--type", "container", "--format", `{"ID":{{json .Id}},"Mounts":{{json .Mounts}},"Requested":{{json (index .HostConfig "Mounts")}}}`}
		rows, err := e.output(ctx, append(args, group...)...)
		if err != nil {
			return nil, err
		}
		lines := bytes.Split(bytes.TrimSpace(rows), []byte{'\n'})
		if len(lines) != len(group) {
			return nil, model.Fail("MIGRATION_VOLUME_IDENTITY")
		}
		for i, line := range lines {
			var c consumer
			if json.Unmarshal(line, &c) != nil || c.ID != group[i] {
				return nil, model.Fail("MIGRATION_VOLUME_IDENTITY")
			}
			all = append(all, c)
		}
	}
	return all, nil
}

func postgres(names ...string) bool {
	for _, n := range names {
		n = strings.ToLower(n)
		if strings.Contains(n, "postgres") || strings.Contains(n, "pgdata") || strings.Contains(n, "postgis") || strings.Contains(n, "timescaledb") {
			return true
		}
	}
	return false
}
func overlaps(a, b string) bool {
	if !path.IsAbs(a) || !path.IsAbs(b) {
		return false
	}
	a = path.Clean(a)
	b = path.Clean(b)
	return a == b || strings.HasPrefix(a, strings.TrimSuffix(b, "/")+"/") || strings.HasPrefix(b, strings.TrimSuffix(a, "/")+"/")
}
func exclusive(info volumeInfo, owners []string, all []consumer) bool {
	seen := false
	for _, c := range all {
		own := slices.Contains(owners, c.ID)
		for _, m := range c.Mounts {
			if m.Type == "volume" && m.Name == info.Name {
				if !own {
					return false
				}
				seen = true
			} else if overlaps(m.Source, info.Mountpoint) {
				return false
			}
		}
		for _, m := range c.Requested {
			if m.Type == "volume" && m.Source == info.Name && m.VolumeOptions != nil && m.VolumeOptions.Subpath != "" {
				return false
			}
		}
	}
	return seen
}
func (d document) name(key, namespace string) string {
	if def, ok := d.Volumes[key]; ok {
		if def.Name != "" {
			return def.Name
		}
		if def.External {
			return key
		}
		return namespace + "_" + key
	}
	return ""
}
func (d document) owner(service, name, namespace string, targets []string) (string, string) {
	key := ""
	for _, target := range targets {
		found := false
		for _, m := range d.Services[service].Volumes {
			if m.Type != "volume" || m.Target != target || m.Source == "" {
				continue
			}
			def, ok := d.Volumes[m.Source]
			if !ok || def.External || def.Driver != "" && def.Driver != "local" || len(def.DriverOpts) != 0 || m.Volume.Subpath != "" {
				return "", "external_or_custom"
			}
			if d.name(m.Source, namespace) != name || key != "" && m.Source != key {
				return "", "unowned"
			}
			found, key = true, m.Source
		}
		if !found {
			return "", "anonymous_or_unowned"
		}
	}
	for svc, s := range d.Services {
		if svc == service {
			continue
		}
		for _, m := range s.Volumes {
			if m.Type == "volume" && d.name(m.Source, namespace) == name {
				return "", "shared"
			}
		}
	}
	return key, ""
}

func Inventory(ctx context.Context, d runtime.Docker, q Request) (Plan, error) {
	plan := Plan{Request: q, Volumes: []Item{}}
	if !q.Valid() || q.Source != d.Config.ServerID {
		return plan, model.Fail("MIGRATION_IDENTITY")
	}
	p, err := d.Store.Project(q.Project)
	if err != nil {
		return plan, err
	}
	r, ok := p.Current()
	if !ok || r.ID != q.Release || p.ID != q.Project {
		return plan, model.Fail("MIGRATION_RELEASE_CHANGED")
	}
	if busy, err := d.Store.Busy(p.ID); err != nil || busy {
		return plan, model.Fail("PROJECT_BUSY")
	}
	selected, manifest, ns, err := d.MigrationService(ctx, p, q.Service)
	if err != nil {
		return plan, err
	}
	e := engine{d.Config}
	var doc document
	if json.Unmarshal(manifest, &doc) != nil {
		return plan, model.Fail("MIGRATION_VOLUME_IDENTITY")
	}
	dbService := postgres(p.ID, p.AppID, p.StorageFolder, q.Service, ns)
	grouped := map[string]*Item{}
	owners := make([]string, 0, len(selected))
	for _, c := range selected {
		owners = append(owners, c.ID)
		dbService = dbService || postgres(c.Config.Image, c.Name) || slices.ContainsFunc(c.Config.Env, func(v string) bool { return strings.HasPrefix(v, "PGDATA=") })
		for _, m := range c.Mounts {
			key := m.Type + "@" + m.Name
			reason := ""
			if m.Type != "volume" {
				key += "@" + m.Destination
				reason = "mount_" + m.Type
			}
			item := grouped[key]
			if item == nil {
				item = &Item{Name: m.Name, Reason: reason}
				grouped[key] = item
			}
			if !slices.Contains(item.Targets, m.Destination) {
				item.Targets = append(item.Targets, m.Destination)
			}
		}
	}
	// A declared volume can survive a container losing its mount. Keep that
	// data visible as an exclusion until the active declaration and mount agree.
	for _, m := range doc.Services[q.Service].Volumes {
		if m.Type != "volume" || m.Source == "" {
			continue
		}
		name := doc.name(m.Source, ns)
		item := grouped["volume@"+name]
		if item != nil && slices.Contains(item.Targets, m.Target) {
			continue
		}
		grouped["unmounted@"+m.Target] = &Item{Name: name, Targets: []string{m.Target}, Reason: "not_mounted"}
	}
	var consumers []consumer
	slices.Sort(owners)
	for _, item := range grouped {
		slices.Sort(item.Targets)
		if item.Reason == "" {
			key, reason := doc.owner(q.Service, item.Name, ns, item.Targets)
			switch {
			case strings.Split(path.Base(strings.Split(doc.Services[q.Service].Image, "@")[0]), ":")[0] == "mongo" && slices.ContainsFunc(item.Targets, func(t string) bool { return overlaps(t, "/data/db") || overlaps(t, "/data/configdb") }):
				item.Reason = "mongo"
			case dbService || postgres(item.Name, key) || slices.ContainsFunc(item.Targets, func(t string) bool { return postgres(t) }):
				item.Reason = "postgres"
			case reason != "":
				item.Reason = reason
			case !volumeName.MatchString(item.Name):
				item.Reason = "unowned"
			default:
				info, err := e.inspect(ctx, item.Name)
				if err != nil {
					return plan, err
				}
				switch {
				case info.Driver != "local" || info.Scope != "local" || len(info.Options) > 0:
					item.Reason = "external_or_custom"
				case info.Labels["com.docker.compose.project"] != ns || info.Labels["com.docker.compose.volume"] != key || info.CreatedAt == "" || !path.IsAbs(info.Mountpoint):
					item.Reason = "unowned"
				default:
					// Only a volume that could be copied needs the full-server
					// consumer check. An empty or excluded set needs no scan.
					if consumers == nil {
						consumers, err = e.consumers(ctx)
						if err != nil {
							return plan, err
						}
					}
					if exclusive(info, owners, consumers) {
						item.Token = digest([]any{q, r, p.ServiceInstances[q.Service], ns, owners, key, info, *item})
					} else {
						item.Reason = "shared"
					}
				}
			}
		}
		plan.Volumes = append(plan.Volumes, *item)
	}
	slices.SortFunc(plan.Volumes, func(a, b Item) int {
		if n := strings.Compare(a.Name, b.Name); n != 0 {
			return n
		}
		return strings.Compare(a.Targets[0], b.Targets[0])
	})
	return plan, nil
}

func resolve(ctx context.Context, d runtime.Docker, q Request, token string) (string, error) {
	plan, err := Inventory(ctx, d, q)
	if err != nil {
		return "", err
	}
	for _, v := range plan.Volumes {
		if v.Token == token && hashPattern.MatchString(token) && v.Reason == "" {
			return v.Name, nil
		}
	}
	return "", model.Fail("MIGRATION_VOLUME_IDENTITY")
}
