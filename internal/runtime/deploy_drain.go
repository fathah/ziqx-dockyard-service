package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"reflect"
	"strconv"
	"strings"

	"github.com/ziqx/ziqx-dockyard-service/internal/model"
)

// DrainProbe reports whether every retiring backend is idle and whether that
// observation covers all of them.
type DrainProbe func(context.Context) (idle, observed bool)

func (c Caddy) SetDeployMaintenance(ctx context.Context, previous, next model.Project) (DrainProbe, error) {
	var track map[string]int
	// Retain counters only when the maintenance snippet can also be reproduced
	// from the saved project during recovery.
	if backends := deployBackends(previous); len(backends) > 0 && maps.Equal(backends, deployBackends(next)) &&
		bytes.Equal(Snippet(previous, previous.Active), Snippet(next, next.Active)) {
		track = backends
	}
	return c.set(ctx, next, "", track)
}

func deployBackends(p model.Project) map[string]int {
	if p.Active == "" || len(p.Domains) == 0 || len(p.CaddyRoutes) > 0 || len(p.ExternalDomains) > 0 || routeBindingsReady(p, p.Active) != nil {
		return nil
	}
	backends := map[string]int{}
	for _, domain := range p.Domains {
		for _, port := range routeHostPorts(p, domain, p.Active) {
			backends[deployBackend(port)]++
		}
	}
	return backends
}

func deployBackend(port int) string { return "127.0.0.1:" + strconv.Itoa(port) }

func trackedMaintenanceSnippet(p model.Project) []byte {
	if len(deployBackends(p)) == 0 {
		return nil
	}
	// The unconditional response ends routing before the proxy runs. Keeping
	// the static proxies provisioned preserves Caddy's shared request counters
	// while handlers from the previous config finish serving their requests.
	var b strings.Builder
	for _, domain := range p.Domains {
		fmt.Fprintf(&b, "%s {\n\troute {\n\t\theader Retry-After 30\n\t\trespond \"Application unavailable\" 503\n\t\treverse_proxy", domain)
		for _, port := range routeHostPorts(p, domain, p.Active) {
			fmt.Fprintf(&b, " %s", deployBackend(port))
		}
		b.WriteString("\n\t}\n}\n")
	}
	return []byte(b.String())
}

func matchesSnippet(p model.Project, slot string, contents []byte) bool {
	if bytes.Equal(contents, Snippet(p, slot)) {
		return true
	}
	if slot != "" {
		return false
	}
	tracked := trackedMaintenanceSnippet(p)
	return len(tracked) > 0 && bytes.Equal(contents, tracked)
}

// VerifyDeployIngress limits early shutdown to stacks whose Docker-published
// ports are all private loopback bindings covered by managed Caddy routes.
func (d Docker) VerifyDeployIngress(ctx context.Context, p model.Project) bool {
	backends := deployBackends(p)
	if len(backends) == 0 {
		return false
	}
	var containers []Container
	if p.NativeCompose() {
		release, ok := p.Current()
		if !ok {
			return false
		}
		_, contents, err := nativeRelease(d.Config, p, release)
		var doc map[string]any
		if err != nil || json.Unmarshal(contents, &doc) != nil {
			return false
		}
		for _, raw := range object(doc["networks"]) {
			network := object(raw)
			if network["external"] == true || network["driver"] != nil && network["driver"] != "bridge" || len(object(network["driver_opts"])) > 0 {
				return false
			}
		}
		containers, err = d.nativeContainers(ctx, p, p.Active)
		if err != nil {
			return false
		}
		for _, instance := range p.ServiceInstances {
			group, err := d.inspectServiceContainers(ctx, p, instance)
			if err != nil || !instanceIdentity(instance, group) {
				return false
			}
			containers = append(containers, group...)
		}
	} else {
		app, err := d.Inspect(ctx, p, p.Active)
		if err != nil {
			return false
		}
		containers = []Container{app}
	}
	return coveredDeployIngress(containers, d.composeName(p, p.Active)+"_", backends)
}

func coveredDeployIngress(containers []Container, networkPrefix string, backends map[string]int) bool {
	ports := map[string]bool{}
	for _, container := range containers {
		if !container.State.Running {
			continue
		}
		mode := container.HostConfig.NetworkMode
		if !strings.HasPrefix(mode, networkPrefix) || len(container.NetworkSettings.Networks) == 0 {
			return false
		}
		for name := range container.NetworkSettings.Networks {
			if !strings.HasPrefix(name, networkPrefix) {
				return false
			}
		}
		for target, bindings := range container.NetworkSettings.Ports {
			for _, binding := range bindings {
				address := net.JoinHostPort(binding.HostIP, binding.HostPort)
				if !strings.HasSuffix(target, "/tcp") || backends[address] == 0 {
					return false
				}
				ports[address] = true
			}
		}
	}
	return len(ports) == len(backends)
}

// Other routes to a retiring backend can still send it requests during
// maintenance. Count references in the entire config, including manual sites.
func onlyTrackedBackends(live any, expected map[string]int) bool {
	if object(object(live)["apps"])["layer4"] != nil {
		return false
	}
	found := map[string]int{}
	var visit func(any) bool
	visit = func(node any) bool {
		switch n := node.(type) {
		case map[string]any:
			if n["handler"] == "reverse_proxy" {
				if n["dynamic_upstreams"] != nil {
					return false
				}
				for _, raw := range array(n["upstreams"]) {
					dial, _ := object(raw)["dial"].(string)
					if expected[dial] > 0 {
						found[dial]++
						continue
					}
					_, port, err := net.SplitHostPort(dial)
					number, portErr := strconv.Atoi(port)
					if err != nil || portErr != nil || expected[deployBackend(number)] > 0 {
						return false
					}
				}
			}
			for _, child := range n {
				if !visit(child) {
					return false
				}
			}
		case []any:
			for _, child := range n {
				if !visit(child) {
					return false
				}
			}
		}
		return true
	}
	return visit(live) && maps.Equal(found, expected)
}

func (c Caddy) upstreamsIdle(ctx context.Context, expected map[string]int) (idle, observed bool) {
	var backends []struct {
		Address string `json:"address"`
		Active  *int   `json:"num_requests"`
	}
	if len(expected) == 0 || c.readAdmin(ctx, "/reverse_proxy/upstreams", &backends) != nil {
		return false, false
	}
	seen := map[string]bool{}
	idle = true
	for _, backend := range backends {
		if expected[backend.Address] == 0 {
			continue
		}
		if seen[backend.Address] || backend.Active == nil || *backend.Active < 0 {
			return false, false
		}
		seen[backend.Address] = true
		idle = idle && *backend.Active == 0
	}
	if len(seen) != len(expected) {
		return false, false
	}
	return idle, true
}

func (c Caddy) drainProbe(backends map[string]int, maintenance any) DrainProbe {
	return func(ctx context.Context) (bool, bool) {
		idle, observed := c.upstreamsIdle(ctx, backends)
		if !idle {
			return false, observed
		}
		live, err := c.live(ctx)
		if err != nil || !reflect.DeepEqual(live, maintenance) {
			return false, false
		}
		return true, true
	}
}
