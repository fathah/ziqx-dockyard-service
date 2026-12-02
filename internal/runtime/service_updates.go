package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ziqx/ziqx-dockyard-service/internal/config"
	"github.com/ziqx/ziqx-dockyard-service/internal/model"
	"github.com/ziqx/ziqx-dockyard-service/internal/process"
	"github.com/ziqx/ziqx-dockyard-service/internal/secure"
	"github.com/ziqx/ziqx-dockyard-service/internal/state"
)

type ServiceOptions struct {
	LoadBalancer string   `json:"load_balancer,omitempty"`
	DependsOn    []string `json:"depends_on"`
	Updatable    bool     `json:"updatable"`
	Seamless     bool     `json:"seamless"`
	Reason       string   `json:"update_reason"`
	Ports        []int    `json:"container_ports"`
}

// ServiceUpdateTarget includes only the selected service's hostnames. A
// project's primary route never owns hosts explicitly assigned to a sibling.
func ServiceUpdateTarget(p model.Project, service string) (int, []string, error) {
	port := 0
	domains := []string{}
	assigned := map[string]bool{}
	for _, route := range p.ServiceRoutes {
		for _, domain := range route.Domains {
			assigned[domain] = true
		}
		if route.Service != service {
			continue
		}
		if port != 0 && port != route.ContainerPort {
			return 0, nil, model.Fail("SERVICE_EXTRA_PORTS")
		}
		port = route.ContainerPort
		domains = append(domains, route.Domains...)
	}
	primaryPort := 0
	if p.RouteService == service {
		primaryPort = p.RoutePort
	} else if p.PublishedRoute != nil && p.PublishedRoute.Service == service {
		primaryPort = p.PublishedRoute.ContainerPort
	}
	for _, domain := range p.Domains {
		if !assigned[domain] && primaryPort > 0 {
			if port != 0 && port != primaryPort {
				return 0, nil, model.Fail("SERVICE_EXTRA_PORTS")
			}
			port = primaryPort
			domains = append(domains, domain)
		}
	}
	if len(domains) == 0 && p.Adoption != nil && len(p.Domains) == 0 && len(p.ServiceRoutes) == 0 && p.RouteService == "" && p.PublishedRoute == nil {
		domains = append(domains, p.ExternalDomains...)
	}
	sort.Strings(domains)
	return port, domains, nil
}

func serviceInstancePort(p model.Project, service string, instance model.ServiceInstance) int {
	if instance.ContainerPort > 0 {
		return instance.ContainerPort
	}
	port, _, _ := ServiceUpdateTarget(p, service)
	return port
}

func ValidateServiceInstance(c config.Config, p model.Project, instance model.ServiceInstance) error {
	if !config.ServiceName.MatchString(instance.Name) {
		return model.Uncertain("SERVICE_IDENTITY_UNKNOWN")
	}
	_, _, err := nativeRelease(c, p, instance.Release)
	return err
}

// This metadata contains no environment values or source file contents.
func ServiceUpdateOptions(c config.Config, p model.Project) (map[string]ServiceOptions, error) {
	r, ok := p.Current()
	if !ok {
		return map[string]ServiceOptions{}, nil
	}
	_, b, err := nativeRelease(c, p, r)
	if err != nil {
		return nil, err
	}
	var doc map[string]any
	if json.Unmarshal(b, &doc) != nil {
		return nil, model.Fail("COMPOSE_CONFIG_DIVERGED")
	}
	out := map[string]ServiceOptions{}
	for name, raw := range object(doc["services"]) {
		svc := object(raw)
		dependencies := []string{}
		switch value := svc["depends_on"].(type) {
		case map[string]any:
			for dependency := range value {
				dependencies = append(dependencies, dependency)
			}
		case []any:
			for _, dependency := range value {
				if name, ok := dependency.(string); ok {
					dependencies = append(dependencies, name)
				}
			}
		}
		sort.Strings(dependencies)
		reason := serviceSeamlessReason(svc)
		ports := []int{}
		seen := map[int]bool{}
		for _, raw := range array(svc["ports"]) {
			v := object(raw)
			if v["protocol"] != nil && v["protocol"] != "tcp" {
				continue
			}
			n, _ := strconv.Atoi(fmt.Sprint(v["target"]))
			if n > 0 && n <= 65535 && !seen[n] {
				ports = append(ports, n)
				seen[n] = true
			}
		}
		for _, raw := range array(svc["expose"]) {
			target, protocol, qualified := strings.Cut(fmt.Sprint(raw), "/")
			if qualified && protocol != "tcp" {
				continue
			}
			n, _ := strconv.Atoi(target)
			if n > 0 && n <= 65535 && !seen[n] {
				ports = append(ports, n)
				seen[n] = true
			}
		}
		sort.Ints(ports)
		proxy, proxyErr := serviceProxySpec(svc)
		if proxy != nil && !seen[proxy.AppPort] {
			ports = append(ports, proxy.AppPort)
			sort.Ints(ports)
		}
		image, _ := svc["image"].(string)
		_, domains, routeErr := ServiceUpdateTarget(p, name)
		updatable := p.State == "running" && !p.ZeroDowntime && image != ""
		if image == "" {
			reason = "This service is built locally. Use Edit & deploy to rebuild it."
		} else if p.ZeroDowntime {
			reason = "This project uses the older whole-stack update strategy."
		} else if p.Environment != model.Production {
			reason = "This flavor uses a controlled restart."
		} else if routeErr != nil {
			reason = "This service routes multiple container ports. Use a controlled restart."
		} else if proxyErr != nil {
			reason = "Complete this service's HAProxy update labels to enable seamless updates."
		} else if proxy != nil && len(domains) > 0 {
			reason = "This service has direct domain routes. Remove its internal HAProxy update labels or use a controlled restart."
		} else if len(domains) == 0 && reason == "" && proxy == nil {
			reason = "Assign a domain or configure the HAProxy update integration for this internal service."
		}
		if serviceReplicas(svc) < 1 {
			updatable = false
			reason = "Start at least one replica before updating this service."
		}
		if p.State != "running" {
			reason = "Start this project before updating individual services."
		}
		out[name] = ServiceOptions{DependsOn: dependencies, Updatable: updatable, Seamless: updatable && reason == "", Reason: reason, Ports: ports}
		if proxy != nil {
			option := out[name]
			option.LoadBalancer = proxy.Service
			out[name] = option
		}
	}
	return out, nil
}

func serviceSeamlessReason(svc map[string]any) string {
	for _, raw := range array(svc["volumes"]) {
		if object(raw)["read_only"] != true {
			return "Persistent storage requires a controlled restart."
		}
	}
	if svc["network_mode"] != nil || svc["pid"] != nil || svc["ipc"] != nil || svc["privileged"] == true || len(array(svc["devices"])) > 0 || len(array(svc["links"])) > 0 || len(object(svc["develop"])) > 0 {
		return "This service shares runtime resources and requires a controlled restart."
	}
	if serviceReplicas(svc) < 1 {
		return "Start at least one replica before updating this service."
	}
	for _, raw := range object(svc["networks"]) {
		cfg := object(raw)
		if cfg["ipv4_address"] != nil || cfg["ipv6_address"] != nil {
			return "A fixed container IP requires a controlled restart."
		}
	}
	h := object(svc["healthcheck"])
	test := array(h["test"])
	if h["disable"] == true || len(test) == 0 || test[0] == "NONE" {
		return "Add a Compose healthcheck to enable seamless updates."
	}
	return ""
}

func serviceReplicas(svc map[string]any) int {
	want := 1
	for _, value := range []any{svc["scale"], object(svc["deploy"])["replicas"]} {
		if value == nil {
			continue
		}
		n, ok := value.(float64)
		if !ok || n < 0 || n > 1000 || n != float64(int(n)) {
			return 0
		}
		want = int(n)
	}
	return want
}

func instanceReplicas(instance model.ServiceInstance) int {
	if instance.Replicas > 0 {
		return instance.Replicas
	}
	return 1 // Journals created before replica-aware updates.
}

func instanceIdentity(instance model.ServiceInstance, containers []Container) bool {
	if len(containers) != instanceReplicas(instance) {
		return false
	}
	if len(instance.ContainerIDs) > 0 {
		ids := make([]string, 0, len(containers))
		for _, c := range containers {
			ids = append(ids, c.ID)
		}
		if !slices.Equal(ids, instance.ContainerIDs) {
			return false
		}
	} else if instance.ContainerID != "" && containers[0].ID != instance.ContainerID {
		return false
	}
	for _, c := range containers {
		if instance.Release.Image != "" && c.Image != instance.Release.Image {
			return false
		}
	}
	return true
}

func (d Docker) serviceCommand(ctx context.Context, p model.Project, instance model.ServiceInstance, args ...string) (process.Result, error) {
	if !config.ServiceName.MatchString(instance.Name) {
		return process.Result{}, model.Fail("SERVICE_UPDATE_INVALID")
	}
	path, _, err := nativeRelease(d.Config, p, instance.Release)
	if err != nil {
		return process.Result{}, err
	}
	f, err := os.CreateTemp(projectDir(d.Config, p), ".service-binding-*")
	if err != nil {
		return process.Result{}, err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(bindingBytes(d.Config, p, p.Active, instance.Release))
	ce := f.Close()
	if err != nil || ce != nil {
		return process.Result{}, model.Fail("PROJECT_FILES_FAILED")
	}
	argv := d.args(p, p.Active, args...)
	argv[6], argv[8] = path, f.Name()
	return d.Runner.Run(ctx, d.Config.DockerBinary, projectDir(d.Config, p), argv)
}

func (d Docker) inspectServiceInstance(ctx context.Context, p model.Project, instance model.ServiceInstance) (Container, error) {
	cs, err := d.inspectServiceContainers(ctx, p, instance)
	if err != nil {
		return Container{}, err
	}
	if len(cs) != 1 {
		return Container{}, model.Fail("SERVICE_ROUTE_REPLICAS_UNSUPPORTED")
	}
	return cs[0], nil
}

func (d Docker) inspectServiceContainers(ctx context.Context, p model.Project, instance model.ServiceInstance) ([]Container, error) {
	result, err := d.serviceCommand(ctx, p, instance, "ps", "--all", "--quiet", instance.Name)
	ids := strings.Fields(string(result.Output))
	if err != nil || result.Truncated || len(ids) == 0 || len(ids) > 1000 {
		return nil, model.Fail("CONTAINER_UNAVAILABLE")
	}
	expected := map[string]bool{}
	for _, id := range ids {
		if len(id) != 64 || strings.Trim(id, "0123456789abcdef") != "" || expected[id] {
			return nil, model.Uncertain("CONTAINER_OWNERSHIP_UNKNOWN")
		}
		expected[id] = true
	}
	result, err = d.Runner.Run(ctx, d.Config.DockerBinary, projectDir(d.Config, p), append([]string{"inspect", "--type", "container"}, ids...))
	var cs []Container
	if err != nil || result.Truncated || json.Unmarshal(result.Output, &cs) != nil || len(cs) != len(ids) {
		return nil, model.Fail("DOCKER_UNAVAILABLE")
	}
	for _, c := range cs {
		if !expected[c.ID] || c.Config.Labels["com.docker.compose.service"] != instance.Name || !d.ownsNative(p, p.Active, c) {
			return nil, model.Uncertain("CONTAINER_OWNERSHIP_UNKNOWN")
		}
		delete(expected, c.ID)
	}
	sort.Slice(cs, func(i, j int) bool { return cs[i].ID < cs[j].ID })
	return cs, nil
}

// Review checks the selected service, not the database or other siblings.
// Immutable source remains the complete user-supplied Compose file.
func (d Docker) PlanServiceUpdate(ctx context.Context, p model.Project, service, mode string, containerPort, hostPort int, readiness string) (model.ServiceUpdate, error) {
	var zero model.ServiceUpdate
	if !p.NativeCompose() || p.ZeroDowntime || p.State != "running" || !config.ServiceName.MatchString(service) {
		return zero, model.Fail("SERVICE_UPDATE_UNAVAILABLE")
	}
	r, ok := p.Current()
	if !ok {
		return zero, model.Fail("CONFIGURATION_UNAVAILABLE")
	}
	_, b, err := nativeRelease(d.Config, p, r)
	if err != nil {
		return zero, err
	}
	var doc map[string]any
	if json.Unmarshal(b, &doc) != nil {
		return zero, model.Fail("COMPOSE_CONFIG_DIVERGED")
	}
	svc := object(object(doc["services"])[service])
	image, _ := svc["image"].(string)
	if image == "" {
		return zero, model.Fail("SERVICE_IMAGE_REQUIRED")
	}
	previous, ok := p.ServiceInstances[service]
	if !ok {
		previous = model.ServiceInstance{Name: service, Release: r}
		if service == p.RouteService {
			previous.Port = p.Port(p.Active)
		}
	}
	containers, err := d.inspectServiceContainers(ctx, p, previous)
	if err != nil {
		return zero, err
	}
	want := serviceReplicas(svc)
	if want < 1 || len(containers) != want {
		return zero, model.Fail("SERVICE_REPLICAS_CHANGED")
	}
	previous.Replicas = want
	// The review pins the live IDs. A normal Docker recreation since the last
	// successful deployment may have changed IDs without changing the image.
	if previous.Release.Image != "" && previous.Release.Image != containers[0].Image {
		return zero, model.Uncertain("IMAGE_IDENTITY_UNKNOWN")
	}
	previous.Release.Image = containers[0].Image
	previous.ContainerID = containers[0].ID
	previous.ContainerIDs = nil
	for _, c := range containers {
		if !c.State.Running {
			return zero, model.Fail("SERVICE_NOT_RUNNING")
		}
		if c.Image != previous.Release.Image {
			return zero, model.Uncertain("IMAGE_IDENTITY_UNKNOWN")
		}
		previous.ContainerIDs = append(previous.ContainerIDs, c.ID)
	}
	plan := model.ServiceUpdate{Service: service, Mode: mode, Previous: &previous, NetworkAliases: map[string][]string{}, NetworkIDs: map[string]string{}}
	if mode == "restart" {
		plan.Instance = previous
		plan.Instance.ContainerID = "" // Docker recreates the selected container.
		plan.Instance.ContainerIDs = nil
		return plan, nil
	}
	if mode != "seamless" || p.Environment != model.Production || containerPort < 1 || containerPort > 65535 || hostPort < 0 || hostPort > 65535 {
		return zero, model.Fail("SERVICE_UPDATE_INVALID")
	}
	targetPort, domains, err := ServiceUpdateTarget(p, service)
	if err != nil {
		return zero, err
	}
	proxy, proxyErr := serviceProxySpec(svc)
	if proxyErr != nil {
		return zero, proxyErr
	}
	if len(domains) == 0 && proxy == nil {
		return zero, model.Fail("SERVICE_DOMAIN_REQUIRED")
	}
	if proxy != nil && (len(domains) > 0 || proxy.AppPort != containerPort) {
		return zero, model.Fail("SERVICE_PROXY_INVALID")
	}
	if targetPort > 0 && targetPort != containerPort {
		return zero, model.Fail("SERVICE_ROUTE_MISMATCH")
	}
	if serviceSeamlessReason(svc) != "" {
		return zero, model.Fail("SERVICE_SEAMLESS_INCOMPATIBLE")
	}
	for _, c := range containers {
		for _, m := range c.Mounts {
			if m.Type != "tmpfs" && m.RW {
				return zero, model.Fail("SERVICE_HAS_STORAGE")
			}
		}
		if c.State.Health == nil || c.State.Health.Status != "healthy" {
			return zero, model.Fail("SERVICE_HEALTHCHECK_REQUIRED")
		}
	}
	for _, raw := range array(svc["ports"]) {
		v := object(raw)
		if fmt.Sprint(v["target"]) != strconv.Itoa(containerPort) || v["protocol"] != nil && v["protocol"] != "tcp" {
			return zero, model.Fail("SERVICE_EXTRA_PORTS")
		}
	}
	if want > 1 && hostPort != 0 {
		return zero, model.Fail("SERVICE_UPDATE_INVALID")
	}
	plan.Instance = model.ServiceInstance{Name: "dy-update-" + strings.TrimPrefix(stateID(), "svc-")[:16], Replicas: want, Release: r, Port: hostPort, ContainerPort: containerPort, ReadinessPath: readiness}
	// Candidate gets a unique DNS name until its readiness checks pass. Original
	// service aliases are attached only during promotion, while the old app is live.
	for network, connection := range containers[0].NetworkSettings.Networks {
		if len(connection.NetworkID) != 64 || strings.Trim(connection.NetworkID, "0123456789abcdef") != "" {
			return zero, model.Uncertain("SERVICE_NETWORK_CHANGED")
		}
		plan.NetworkIDs[network] = connection.NetworkID
		plan.NetworkAliases[network] = []string{service}
		// Preserve reviewed aliases per network, excluding ephemeral container names.
		for _, alias := range connection.Aliases {
			ephemeral := false
			for _, c := range containers {
				ephemeral = ephemeral || alias == strings.TrimPrefix(c.Name, "/") || alias == c.ID[:12]
			}
			if alias != service && alias != previous.Name && !ephemeral && config.ServiceName.MatchString(alias) {
				plan.NetworkAliases[network] = append(plan.NetworkAliases[network], alias)
			}
		}
		sort.Strings(plan.NetworkAliases[network])
	}
	if len(plan.NetworkAliases) == 0 {
		return zero, model.Fail("SERVICE_NETWORK_REQUIRED")
	}
	for _, c := range containers {
		if len(c.NetworkSettings.Networks) != len(plan.NetworkIDs) {
			return zero, model.Uncertain("SERVICE_NETWORK_CHANGED")
		}
		for name, id := range plan.NetworkIDs {
			if c.NetworkSettings.Networks[name].NetworkID != id {
				return zero, model.Uncertain("SERVICE_NETWORK_CHANGED")
			}
		}
	}
	plan.Instance.NetworkAliases = plan.NetworkAliases
	if proxy != nil {
		if err := d.planServiceProxy(ctx, p, &plan, proxy, containers); err != nil {
			return zero, err
		}
		plan.Proxy = proxy
	}
	return plan, nil
}

// Separate from planning so the review token never depends on a random name.
func stateID() string { return state.NewID("svc-") }

func checkServiceHTTP(ctx context.Context, port int, path string) error {
	client := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{Proxy: nil}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, "GET", fmt.Sprintf("http://127.0.0.1:%d%s", port, path), nil)
	if err != nil {
		return model.Fail("READINESS_FAILED")
	}
	res, err := client.Do(req)
	if err != nil {
		return model.Fail("READINESS_FAILED")
	}
	res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 400 {
		return model.Fail("READINESS_FAILED")
	}
	return nil
}

func (d Docker) PullServiceUpdate(ctx context.Context, p model.Project, plan *model.ServiceUpdate) (bool, error) {
	r, _ := p.Current()
	if plan.SourceRelease != nil {
		r = *plan.SourceRelease
	}
	_, b, err := nativeRelease(d.Config, p, r)
	if err != nil {
		return false, err
	}
	var doc map[string]any
	json.Unmarshal(b, &doc)
	svc := object(object(doc["services"])[plan.Service])
	image, _ := svc["image"].(string)
	image = strings.ReplaceAll(image, "$$", "$")
	base := model.ServiceInstance{Name: plan.Service, Release: r}
	if plan.PreparedImage != "" {
		if !imageDigest(plan.PreparedImage) {
			return false, model.Fail("IMAGE_IDENTITY_UNKNOWN")
		}
		image = plan.PreparedImage
	} else {
		if _, err = d.serviceCommand(ctx, p, base, "pull", plan.Service); err != nil {
			return false, model.Fail("IMAGE_PULL_FAILED")
		}
	}
	result, err := d.Runner.Run(ctx, d.Config.DockerBinary, projectDir(d.Config, p), []string{"image", "inspect", image})
	var images []struct {
		ID     string `json:"Id"`
		Config struct {
			Volumes map[string]any `json:"Volumes"`
		} `json:"Config"`
	}
	if err != nil || result.Truncated || json.Unmarshal(result.Output, &images) != nil || len(images) != 1 || len(images[0].ID) != 71 || !strings.HasPrefix(images[0].ID, "sha256:") || strings.Trim(images[0].ID[7:], "0123456789abcdef") != "" {
		return false, model.Fail("IMAGE_IDENTITY_UNKNOWN")
	}
	if plan.PreparedImage != "" && images[0].ID != plan.PreparedImage {
		return false, model.Fail("IMAGE_IDENTITY_UNKNOWN")
	}
	if images[0].ID == plan.Previous.Release.Image && plan.SourceRelease == nil {
		return false, nil
	}
	if plan.Mode == "seamless" && len(images[0].Config.Volumes) > 0 {
		return false, model.Fail("SERVICE_IMAGE_HAS_STORAGE")
	}
	if plan.SourceRelease == nil {
		// Pull the configured tag, then reuse the active service's manifest and
		// environment snapshot. A prior individual update may have applied a
		// newer environment without changing the project's current release.
		r = plan.Previous.Release
		_, b, err = nativeRelease(d.Config, p, r)
		if err != nil {
			return false, err
		}
		doc = nil
		json.Unmarshal(b, &doc)
		svc = object(object(doc["services"])[plan.Previous.Name])
		if plan.Mode == "restart" {
			for key, raw := range object(doc["networks"]) {
				name, _ := object(raw)["name"].(string)
				if aliases := plan.Previous.NetworkAliases[name]; len(aliases) > 0 {
					object(svc["networks"])[key] = map[string]any{"aliases": aliases}
				}
			}
		}
	}
	svc["image"] = images[0].ID
	delete(svc, "build")
	delete(svc, "pull_policy")
	delete(svc, "depends_on")
	delete(svc, "profiles")
	if plan.Mode == "seamless" {
		delete(svc, "container_name")
		delete(svc, "hostname")
		delete(svc, "links")
		// Retain the reviewed replica count in the isolated candidate manifest.
		svc["scale"] = instanceReplicas(plan.Instance)
		if deploy := object(svc["deploy"]); deploy != nil {
			deploy["replicas"] = instanceReplicas(plan.Instance)
		}
		binding := automaticRouteBinding(serviceInstancePort(p, plan.Service, plan.Instance))
		if plan.Instance.Port > 0 {
			binding["published"] = strconv.Itoa(plan.Instance.Port) // Older accepted jobs.
		}
		svc["ports"] = []any{binding}
		nets := map[string]any{}
		defs := map[string]any{}
		names := []string{}
		for n := range plan.NetworkAliases {
			names = append(names, n)
		}
		sort.Strings(names)
		for i, n := range names {
			key := fmt.Sprintf("connection%d", i)
			nets[key] = map[string]any{}
			defs[key] = map[string]any{"external": true, "name": n}
		}
		svc["networks"] = nets
		doc["networks"] = defs
	}
	labels := object(svc["labels"])
	if labels == nil {
		labels = map[string]any{}
	}
	labels["io.ziqx.dockyard.server"] = d.Config.ServerID
	labels["io.ziqx.dockyard.project"] = p.ID
	svc["labels"] = labels
	// The restart keeps definitions for depends_on/config validation, but --no-deps
	// ensures Docker never starts or recreates any of these sibling services.
	services := object(doc["services"])
	services[plan.Instance.Name] = svc
	if plan.Mode == "seamless" {
		doc["services"] = map[string]any{plan.Instance.Name: svc}
	}
	b, err = json.MarshalIndent(doc, "", "  ")
	if err != nil || len(b) > 2<<20 {
		return false, model.Fail("COMPOSE_LIMIT")
	}
	sum := sha256.Sum256(b)
	revision := "cmp-" + hex.EncodeToString(sum[:])
	entries, err := os.ReadDir(projectDir(d.Config, p) + "/compose")
	if err != nil || len(entries) >= 500 {
		return false, model.Fail("COMPOSE_LIMIT")
	}
	if err = secure.Atomic(composeRevisionPath(d.Config, p, revision), b, 0600); err != nil {
		return false, err
	}
	plan.Instance.Release = r
	plan.Instance.Release.Compose = revision
	plan.Instance.Release.Image = images[0].ID
	return true, nil
}

func (d Docker) StartServiceUpdate(ctx context.Context, p model.Project, plan model.ServiceUpdate) error {
	if _, err := d.serviceCommand(ctx, p, plan.Instance, "up", "--detach", "--no-deps", "--no-build", "--pull", "never", "--wait", "--wait-timeout", strconv.Itoa(d.Config.HealthSeconds), plan.Instance.Name); err != nil {
		return model.Fail("SERVICE_START_FAILED")
	}
	return nil
}
func (d Docker) HealthyServiceUpdate(ctx context.Context, p model.Project, plan model.ServiceUpdate) error {
	containers, err := d.inspectServiceContainers(ctx, p, plan.Instance)
	if err != nil {
		return err
	}
	if len(containers) != instanceReplicas(plan.Instance) {
		return model.Fail("SERVICE_REPLICAS_CHANGED")
	}
	if len(plan.Instance.ContainerIDs) > 0 && !instanceIdentity(plan.Instance, containers) {
		return model.Uncertain("SERVICE_IDENTITY_CHANGED")
	}
	for _, c := range containers {
		if err := healthyServiceContainer(ctx, p, plan, c); err != nil {
			return err
		}
	}
	return nil
}

// Record a failed controlled restart without claiming that its app is healthy.
// The immutable Compose hash and image identify the replacement even when a
// crash loop prevents the original update from recording its new container IDs.
func (d Docker) ObserveFailedServiceRestart(ctx context.Context, p model.Project, plan model.ServiceUpdate) (model.ServiceInstance, error) {
	instance := plan.Instance
	if plan.Mode != "restart" || plan.Proxy != nil || instance.Release.Image == "" {
		return instance, model.Uncertain("SERVICE_RECOVERY_REQUIRES_INSPECTION")
	}
	before, err := d.inspectServiceContainers(ctx, p, instance)
	if err != nil {
		return instance, err
	}
	if !instanceIdentity(instance, before) {
		return instance, model.Uncertain("SERVICE_IDENTITY_CHANGED")
	}
	hashes, err := d.recoveryHashes(ctx, p, instance.Release)
	if err != nil {
		return instance, err
	}
	for _, c := range before {
		if hashes[instance.Name] == "" || c.Config.Labels["com.docker.compose.config-hash"] != hashes[instance.Name] {
			return instance, model.Uncertain("COMPOSE_LIVE_RELEASE_UNKNOWN")
		}
	}
	instance.ContainerID, instance.ContainerIDs = "", nil
	for _, c := range before {
		instance.ContainerIDs = append(instance.ContainerIDs, c.ID)
	}
	after, err := d.inspectServiceContainers(ctx, p, instance)
	if err != nil {
		return instance, err
	}
	if !instanceIdentity(instance, after) {
		return instance, model.Uncertain("SERVICE_IDENTITY_CHANGED")
	}
	for _, c := range after {
		if c.Config.Labels["com.docker.compose.config-hash"] != hashes[instance.Name] {
			return instance, model.Uncertain("COMPOSE_LIVE_RELEASE_UNKNOWN")
		}
	}
	return instance, nil
}

func healthyServiceContainer(ctx context.Context, p model.Project, plan model.ServiceUpdate, c Container) error {
	if !c.State.Running || c.Image != plan.Instance.Release.Image || c.State.Health != nil && c.State.Health.Status != "healthy" || plan.Mode == "seamless" && c.State.Health == nil {
		return model.Fail("SERVICE_UNHEALTHY")
	}
	if plan.Mode == "restart" {
		verify := func(target int, hosts []int) error {
			port, err := livePort(c, target)
			if err != nil || !slices.Contains(hosts, port) {
				return model.Uncertain("CONTAINER_BINDING_DIVERGED")
			}
			return nil
		}
		if p.RouteService == plan.Service {
			if err := verify(p.RoutePort, serviceRoutePorts(p, p.Active, plan.Service, p.RoutePort, p.Port(p.Active))); err != nil {
				return err
			}
		}
		if pin := p.PublishedRoute; pin != nil && pin.Service == plan.Service {
			if err := verify(pin.ContainerPort, serviceRoutePorts(p, p.Active, plan.Service, pin.ContainerPort, pin.HostPort)); err != nil {
				return err
			}
		}
		for _, route := range p.ServiceRoutes {
			if route.Service == plan.Service {
				if err := verify(route.ContainerPort, routeHostPorts(p, route.Domains[0], p.Active)); err != nil {
					return err
				}
			}
		}
	}
	if plan.Mode == "seamless" {
		for _, m := range c.Mounts {
			if m.Type != "tmpfs" && m.RW {
				return model.Fail("SERVICE_HAS_STORAGE")
			}
		}
		port, err := privateRoutePort(c, serviceInstancePort(p, plan.Service, plan.Instance))
		ports := plan.Instance.Ports
		if len(ports) == 0 {
			ports = []int{plan.Instance.Port}
		}
		if err != nil || !slices.Contains(ports, port) {
			return model.Uncertain("CONTAINER_BINDING_DIVERGED")
		}
		readiness := plan.Instance.ReadinessPath
		if plan.Instance.ContainerPort == 0 && plan.Service == p.RouteService {
			readiness = p.ReadinessPath // Older journaled primary-service candidates.
		}
		if readiness != "" {
			return checkServiceHTTP(ctx, port, readiness)
		}
	}
	return nil
}
func (d Docker) PromoteServiceUpdate(ctx context.Context, p model.Project, plan model.ServiceUpdate) error {
	containers, err := d.inspectServiceContainers(ctx, p, plan.Instance)
	if err != nil {
		return err
	}
	if !instanceIdentity(plan.Instance, containers) {
		return model.Uncertain("SERVICE_IDENTITY_CHANGED")
	}
	names := []string{}
	for name := range plan.NetworkAliases {
		names = append(names, name)
	}
	sort.Strings(names)
	if plan.Proxy != nil {
		// Reconnect dependency networks before publishing the discovery alias
		// on the proxy network. HAProxy must never admit a half-connected app.
		for i, name := range names {
			if name == plan.Proxy.Network {
				names = append(append(names[:i:i], names[i+1:]...), name)
				break
			}
		}
	}
	// Validate every replica before changing any network membership.
	for _, c := range containers {
		for _, name := range names {
			if connection, ok := c.NetworkSettings.Networks[name]; !ok || connection.NetworkID != plan.NetworkIDs[name] {
				return model.Uncertain("SERVICE_NETWORK_CHANGED")
			}
		}
	}
	for _, c := range containers {
		for _, name := range names {
			if _, err = d.Runner.Run(ctx, d.Config.DockerBinary, projectDir(d.Config, p), []string{"network", "disconnect", plan.NetworkIDs[name], c.ID}); err != nil {
				return model.Fail("SERVICE_NETWORK_PROMOTION_FAILED")
			}
			args := []string{"network", "connect"}
			for _, alias := range plan.NetworkAliases[name] {
				args = append(args, "--alias", alias)
			}
			args = append(args, plan.NetworkIDs[name], c.ID)
			if _, err = d.Runner.Run(ctx, d.Config.DockerBinary, projectDir(d.Config, p), args); err != nil {
				return model.Fail("SERVICE_NETWORK_PROMOTION_FAILED")
			}
		}
	}
	return nil
}
func (d Docker) StopServiceInstance(ctx context.Context, p model.Project, instance model.ServiceInstance) error {
	containers, err := d.inspectServiceContainers(ctx, p, instance)
	if err != nil {
		// A journaled replacement may not have been created before interruption.
		// An empty, successful query proves absence; never treat inspect failure as absence.
		if strings.HasPrefix(instance.Name, "dy-update-") {
			result, queryErr := d.serviceCommand(ctx, p, instance, "ps", "--all", "--quiet", instance.Name)
			if queryErr == nil && !result.Truncated && strings.TrimSpace(string(result.Output)) == "" {
				return nil
			}
		}
		return err
	}
	if len(instance.ContainerIDs) > 0 || instance.ContainerID != "" {
		if !instanceIdentity(instance, containers) {
			return model.Uncertain("SERVICE_IDENTITY_CHANGED")
		}
	}
	running := false
	for _, c := range containers {
		if instance.Release.Image != "" && c.Image != instance.Release.Image {
			return model.Uncertain("SERVICE_IDENTITY_CHANGED")
		}
		running = running || c.State.Running
	}
	if !running {
		return nil
	}
	if _, err = d.serviceCommand(ctx, p, instance, "stop", "--timeout", "30", instance.Name); err != nil {
		return model.Uncertain("SERVICE_STOP_FAILED")
	}
	stopped, err := d.inspectServiceContainers(ctx, p, instance)
	if err != nil || len(stopped) != len(containers) {
		return model.Uncertain("SERVICE_STOP_FAILED")
	}
	for i, c := range stopped {
		if c.State.Running || c.ID != containers[i].ID {
			return model.Uncertain("SERVICE_STOP_FAILED")
		}
	}
	return nil
}

func (d Docker) VerifyServiceUpdate(ctx context.Context, p model.Project, plan model.ServiceUpdate) error {
	if plan.Previous == nil {
		return model.Fail("SERVICE_UPDATE_INVALID")
	}
	containers, err := d.inspectServiceContainers(ctx, p, *plan.Previous)
	if err != nil {
		return err
	}
	if !instanceIdentity(*plan.Previous, containers) {
		return model.Fail("SERVICE_REVIEW_CHANGED")
	}
	for _, c := range containers {
		if !c.State.Running {
			return model.Fail("SERVICE_REVIEW_CHANGED")
		}
		if plan.Mode == "seamless" {
			if c.State.Health == nil || c.State.Health.Status != "healthy" {
				return model.Fail("SERVICE_REVIEW_CHANGED")
			}
			if len(c.NetworkSettings.Networks) != len(plan.NetworkAliases) {
				return model.Fail("SERVICE_NETWORK_CHANGED")
			}
			for n := range plan.NetworkAliases {
				if connection, ok := c.NetworkSettings.Networks[n]; !ok || connection.NetworkID != plan.NetworkIDs[n] {
					return model.Fail("SERVICE_NETWORK_CHANGED")
				}
			}
		}
	}
	if plan.Proxy != nil {
		if _, err := d.proxyInstanceAddresses(ctx, p, plan, *plan.Previous); err != nil {
			return err
		}
		_, err := d.proxyStats(ctx, p, plan.Proxy)
		return err
	}
	return nil
}
