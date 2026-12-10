package runtime

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/ziqx/ziqx-dockyard-service/internal/config"
	"github.com/ziqx/ziqx-dockyard-service/internal/model"
	"github.com/ziqx/ziqx-dockyard-service/internal/process"
	"github.com/ziqx/ziqx-dockyard-service/internal/state"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"time"
)

type Docker struct {
	Store  *state.Store
	Config config.Config
	Runner process.Runner
}
type Container struct {
	ID                      string          `json:"Id"`
	Name                    string          `json:"Name"`
	Image                   string          `json:"Image"`
	ImageManifestDescriptor imageDescriptor `json:"ImageManifestDescriptor,omitzero"`
	Config                  struct {
		ExposedPorts map[string]json.RawMessage `json:"ExposedPorts"`
		Image        string                     `json:"Image"`
		Env          []string                   `json:"Env"`
		Labels       map[string]string          `json:"Labels"`
		Healthcheck  struct {
			Test []string `json:"Test"`
		} `json:"Healthcheck"`
	} `json:"Config"`
	State struct {
		Running  bool `json:"Running"`
		ExitCode int  `json:"ExitCode"`
		Health   *struct {
			Status string `json:"Status"`
		} `json:"Health"`
	} `json:"State"`
	HostConfig struct {
		NetworkMode string `json:"NetworkMode"`
	} `json:"HostConfig"`
	NetworkSettings struct {
		Networks map[string]struct {
			NetworkID string
			IPAddress string
			Aliases   []string
		} `json:"Networks"`
		Ports map[string][]struct{ HostIP, HostPort string } `json:"Ports"`
	} `json:"NetworkSettings"`
	Mounts []struct {
		Type, Name, Destination string
		RW                      bool
	} `json:"Mounts"`
}

func (d Docker) composeName(p model.Project, slot string) string {
	if p.Adoption != nil {
		return p.Adoption.ComposeProject
	}
	return "dy-" + d.Config.ServerID + "-" + p.ID + "-" + slot
}
func (d Docker) workingDir(p model.Project) string {
	return ProjectWorkingDirectory(d.Config, p)
}
func (d Docker) args(p model.Project, slot string, args ...string) []string {
	base := []string{"compose", "--project-name", d.composeName(p, slot), "--project-directory", d.workingDir(p), "--file", filepath.Join(projectDir(d.Config, p), "compose.yml"), "--env-file", bindingPath(d.Config, p, slot)}
	return append(base, args...)
}
func (d Docker) command(ctx context.Context, p model.Project, slot string, args ...string) (process.Result, error) {
	path, _, err := ReleaseCompose(d.Config, p, p.Slots[slot])
	if err != nil {
		return process.Result{}, err
	}
	argv := d.args(p, slot, args...)
	argv[6] = path
	return d.Runner.Run(ctx, d.Config.DockerBinary, projectDir(d.Config, p), argv)
}
func (d Docker) releaseCommand(ctx context.Context, p model.Project, r model.Release, code string, args ...string) error {
	path, _, err := ReleaseCompose(d.Config, p, r)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(projectDir(d.Config, p), ".compose-binding-*")
	if err != nil {
		return model.Fail("PROJECT_FILES_FAILED")
	}
	defer os.Remove(f.Name())
	_, err = f.Write(bindingBytes(d.Config, p, "blue", r))
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		return model.Fail("PROJECT_FILES_FAILED")
	}
	argv := d.args(p, "blue", args...)
	if p.Adoption == nil {
		argv[2] = "dy-" + d.Config.ServerID + "-" + p.ID + "-validation"
	}
	argv[6], argv[8] = path, f.Name()
	res, err := d.Runner.Run(ctx, d.Config.DockerBinary, projectDir(d.Config, p), argv)
	if err != nil {
		var fault *model.Fault
		if errors.As(err, &fault) {
			return err
		}
		return d.failure(p, code, res)
	}
	return nil
}
func (d Docker) Validate(ctx context.Context, p model.Project, r model.Release) error {
	return d.releaseCommand(ctx, p, r, "COMPOSE_INVALID", "config", "--quiet")
}

// Pull fetches the newest image for every tag in the release, so deploy, start
// and restart never reuse a stale local copy of a moving tag such as :latest.
// Compose skips build-only services and tolerates pull failures for buildable
// ones; other failures stop the job before any container changes.
func (d Docker) Pull(ctx context.Context, p model.Project, r model.Release) error {
	return d.releaseCommand(ctx, p, r, "IMAGE_PULL_FAILED", "pull")
}
func (d Docker) Start(ctx context.Context, p model.Project, slot string) error {
	if p.NativeCompose() {
		if slot == p.Active && len(p.ServiceInstances) > 0 {
			_, b, err := nativeRelease(d.Config, p, p.Slots[slot])
			if err != nil {
				return err
			}
			var doc map[string]any
			if json.Unmarshal(b, &doc) != nil {
				return model.Fail("COMPOSE_CONFIG_DIVERGED")
			}
			args := []string{"up", "--detach", "--force-recreate", "--no-deps"}
			for name := range object(doc["services"]) {
				if _, overridden := p.ServiceInstances[name]; !overridden {
					args = append(args, name)
				}
			}
			if len(args) > 4 {
				if res, err := d.command(ctx, p, slot, args...); err != nil {
					d.explainStart(ctx, p, slot)
					return d.failure(p, "CONTAINER_START_FAILED", res)
				}
			}
			for name, instance := range p.ServiceInstances {
				if err = d.StartServiceUpdate(ctx, p, model.ServiceUpdate{Service: name, Mode: "restart", Instance: instance}); err != nil {
					return err
				}
			}
			return nil
		}
		res, err := d.command(ctx, p, slot, "up", "--detach", "--force-recreate", "--wait", "--wait-timeout", strconv.Itoa(d.Config.HealthSeconds))
		if err != nil {
			d.explainStart(ctx, p, slot)
			return d.failure(p, "CONTAINER_START_FAILED", res)
		}
		return nil
	}
	if err := d.checkVolumes(ctx, p, slot, false); err != nil {
		return err
	}
	res, e := d.command(ctx, p, slot, "up", "-d", "--no-build", "--pull", "never", "--force-recreate", "--wait", "--wait-timeout", strconv.Itoa(d.Config.HealthSeconds))
	if e != nil {
		var fault *model.Fault
		if errors.As(e, &fault) {
			return e
		}
		d.explainStart(ctx, p, slot)
		return d.failure(p, "CONTAINER_START_FAILED", res)
	}
	return nil
}
func (d Docker) Inspect(ctx context.Context, p model.Project, slot string) (Container, error) {
	return d.inspectService(ctx, p, slot, "app")
}
func (d Docker) inspectService(ctx context.Context, p model.Project, slot, service string) (Container, error) {
	var c Container
	res, e := d.command(ctx, p, slot, "ps", "--all", "--quiet", service)
	if e != nil {
		return c, e
	}
	if res.Truncated {
		return c, model.Fail("DOCKER_UNAVAILABLE")
	}
	id := strings.TrimSpace(string(res.Output))
	if len(id) != 64 || strings.ContainsAny(id, " \n\r") {
		return c, model.Fail("CONTAINER_UNAVAILABLE")
	}
	for _, r := range id {
		if !strings.ContainsRune("0123456789abcdef", r) {
			return c, model.Fail("CONTAINER_UNAVAILABLE")
		}
	}
	res, e = d.Runner.Run(ctx, d.Config.DockerBinary, projectDir(d.Config, p), []string{"inspect", "--type", "container", id})
	var containers []Container
	if e != nil || res.Truncated || json.Unmarshal(res.Output, &containers) != nil || len(containers) != 1 {
		return c, model.Fail("DOCKER_UNAVAILABLE")
	}
	c = containers[0]
	labels := c.Config.Labels
	if c.ID != id || labels["io.ziqx.dockyard.server"] != d.Config.ServerID || labels["io.ziqx.dockyard.project"] != p.ID || labels["com.docker.compose.project"] != "dy-"+d.Config.ServerID+"-"+p.ID+"-"+slot || labels["com.docker.compose.service"] != service {
		return Container{}, model.Uncertain("CONTAINER_OWNERSHIP_UNKNOWN")
	}
	return c, nil
}
func (d Docker) Healthy(ctx context.Context, p model.Project, slot string, r model.Release) error {
	if p.NativeCompose() {
		return d.nativeHealthy(ctx, p, slot, r)
	}
	services, err := d.services(p, r)
	if err != nil {
		return err
	}
	if err := d.checkVolumes(ctx, p, slot, true); err != nil {
		return err
	}
	for name, expected := range services {
		c, err := d.inspectService(ctx, p, slot, name)
		if err != nil {
			return err
		}
		image := expected.Image
		if r.Compose == "" {
			image = r.Image
		}
		if c.Config.Image != image || !c.State.Running || c.State.Health == nil || c.State.Health.Status != "healthy" {
			return model.Fail("CANDIDATE_UNHEALTHY")
		}
		if !reflect.DeepEqual(c.Config.Healthcheck.Test, expected.Healthcheck.Test) {
			return model.Uncertain("HEALTHCHECK_DIVERGED")
		}
		for key, value := range expected.Labels {
			if c.Config.Labels[key] != value {
				return model.Uncertain("CONTAINER_OWNERSHIP_UNKNOWN")
			}
		}
		envFile := envPath(d.Config, p, r.Environment)
		if name != "app" {
			envFile = filepath.Join(projectDir(d.Config, p), "env", r.Environment, name+".env")
		}
		variables, err := os.ReadFile(envFile)
		if err != nil {
			return model.Uncertain("ENVIRONMENT_IDENTITY_UNKNOWN")
		}
		actual := map[string]string{}
		for _, line := range c.Config.Env {
			key, value, ok := strings.Cut(line, "=")
			if ok {
				actual[key] = value
			}
		}
		for _, line := range strings.Split(string(variables), "\n") {
			key, value, ok := strings.Cut(line, "=")
			if ok {
				got, present := actual[key]
				if !present || got != value {
					return model.Uncertain("ENVIRONMENT_IDENTITY_UNKNOWN")
				}
			}
		}
		if name == "app" {
			ports := c.NetworkSettings.Ports[fmt.Sprintf("%d/tcp", d.Config.Templates[p.Template].ContainerPort)]
			if len(ports) != 1 || ports[0].HostIP != "127.0.0.1" || ports[0].HostPort != strconv.Itoa(p.Port(slot)) {
				return model.Uncertain("CONTAINER_BINDING_DIVERGED")
			}
		}
		for port, bindings := range c.NetworkSettings.Ports {
			if len(bindings) > 0 && (name != "app" || port != fmt.Sprintf("%d/tcp", d.Config.Templates[p.Template].ContainerPort)) {
				return model.Uncertain("CONTAINER_BINDING_DIVERGED")
			}
		}
		mounts := map[string]string{}
		readOnly := map[string]bool{}
		for _, volume := range expected.Volumes {
			parts := strings.Split(volume, ":")
			mounts[parts[1]] = "dy-" + d.Config.ServerID + "-" + p.ID + "-" + slot + "_" + parts[0]
			readOnly[parts[1]] = len(parts) == 3 && parts[2] == "ro"
		}
		for _, mount := range c.Mounts {
			if mount.Type == "tmpfs" && mount.Destination == "/tmp" {
				continue
			}
			if mount.Type != "volume" || mounts[mount.Destination] != mount.Name || mount.RW == readOnly[mount.Destination] {
				return model.Uncertain("CONTAINER_MOUNT_DIVERGED")
			}
			delete(mounts, mount.Destination)
		}
		if len(mounts) != 0 {
			return model.Uncertain("CONTAINER_MOUNT_DIVERGED")
		}
		res, err := d.Runner.Run(ctx, d.Config.DockerBinary, projectDir(d.Config, p), []string{"image", "inspect", "--format", "{{.Id}}", image})
		if err != nil || res.Truncated || strings.TrimSpace(string(res.Output)) != c.Image {
			return model.Uncertain("IMAGE_IDENTITY_UNKNOWN")
		}
	}
	httpClient := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{Proxy: nil}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer httpClient.CloseIdleConnections()
	req, e := http.NewRequestWithContext(ctx, "GET", fmt.Sprintf("http://127.0.0.1:%d%s", p.Port(slot), d.Config.Templates[p.Template].ReadinessPath), nil)
	if e != nil {
		return model.Fail("READINESS_FAILED")
	}
	resp, e := httpClient.Do(req)
	if e != nil {
		return model.Fail("READINESS_FAILED")
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		return model.Fail("READINESS_FAILED")
	}
	return nil
}
func (d Docker) Stop(ctx context.Context, p model.Project, slot string) error {
	if p.NativeCompose() {
		if _, err := d.nativeContainers(ctx, p, slot); err != nil {
			return err
		}
		if _, err := d.command(ctx, p, slot, "stop", "--timeout", "30"); err != nil {
			return model.Fail("CONTAINER_STOP_FAILED")
		}
		containers, err := d.nativeContainers(ctx, p, slot)
		if err != nil {
			return err
		}
		for _, c := range containers {
			if c.State.Running {
				return model.Uncertain("CONTAINER_STOP_FAILED")
			}
		}
		if slot == p.Active {
			for _, instance := range p.ServiceInstances {
				if err := d.StopServiceInstance(ctx, p, instance); err != nil {
					return err
				}
			}
		}
		return nil
	}
	services, err := d.services(p, p.Slots[slot])
	if err != nil {
		return err
	}
	// Positively identify every service before stopping the Compose stack.
	for name := range services {
		if _, err := d.inspectService(ctx, p, slot, name); err != nil {
			return err
		}
	}
	if _, err := d.command(ctx, p, slot, "stop", "--timeout", "30"); err != nil {
		return model.Fail("CONTAINER_STOP_FAILED")
	}
	for name := range services {
		container, err := d.inspectService(ctx, p, slot, name)
		if err != nil || container.State.Running {
			return model.Uncertain("CONTAINER_STOP_FAILED")
		}
	}
	return nil
}
func (d Docker) Logs(ctx context.Context, p model.Project, slot, service string, tail int, since string) ([]byte, bool, error) {
	services, err := d.services(p, p.Slots[slot])
	if err != nil {
		return nil, false, err
	}
	if _, exists := services[service]; !exists {
		return nil, false, model.Fail("REQUEST_INVALID")
	}
	if p.NativeCompose() {
		if _, err := d.nativeContainers(ctx, p, slot); err != nil {
			return nil, false, err
		}
	} else if _, e := d.inspectService(ctx, p, slot, service); e != nil {
		return nil, false, e
	}
	var res process.Result
	var e error
	if instance, ok := p.ServiceInstances[service]; ok && slot == p.Active {
		if _, err := d.inspectServiceContainers(ctx, p, instance); err != nil {
			return nil, false, err
		}
		res, e = d.serviceCommand(ctx, p, instance, "logs", "--no-color", "--timestamps", "--tail", strconv.Itoa(tail), "--since", since, instance.Name)
	} else {
		res, e = d.command(ctx, p, slot, "logs", "--no-color", "--timestamps", "--tail", strconv.Itoa(tail), "--since", since, service)
	}
	if e != nil {
		return nil, false, model.Fail("LOGS_UNAVAILABLE")
	}
	// Drop partial final lines independently before concatenating streams.
	if res.Truncated {
		res.Output = completeLines(res.Output)
		res.Stderr = completeLines(res.Stderr)
	}
	data := append(res.Output, res.Stderr...)
	secrets, err := d.secrets(p)
	if err != nil {
		return nil, false, err
	}
	return Redact(data, secrets, 2<<20, res.Truncated), res.Truncated || len(data) > 2<<20, nil
}

func (d Docker) PortFree(ctx context.Context, port int) (bool, error) {
	// Docker may reserve a published port without a userspace listening socket.
	res, e := d.Runner.Run(ctx, d.Config.DockerBinary, d.Config.ProjectsRoot, []string{"ps", "--format", "{{json .Ports}}"})
	if e != nil || res.Truncated {
		return false, model.Fail("DOCKER_UNAVAILABLE")
	}
	if strings.Contains(string(res.Output), ":"+strconv.Itoa(port)+"->") {
		return false, nil
	}
	l, e := net.Listen("tcp", net.JoinHostPort("0.0.0.0", strconv.Itoa(port)))
	if e != nil {
		return false, nil
	}
	l.Close()
	l, e = net.Listen("tcp6", net.JoinHostPort("::", strconv.Itoa(port)))
	if e == nil {
		l.Close()
	} else if strings.Contains(e.Error(), "address already in use") {
		return false, nil
	}
	return true, nil
}

func (d Docker) services(p model.Project, r model.Release) (map[string]runtimeService, error) {
	if d.Store == nil {
		return releaseServices(d.Config, p, r)
	}
	services, err := d.Store.ComposeServices(p.ID, r.Compose)
	if err == sql.ErrNoRows {
		if err = IndexCompose(d.Config, d.Store, p, r); err != nil {
			return nil, err
		}
		return d.Store.ComposeServices(p.ID, r.Compose)
	}
	return services, err
}

// secrets lists every retained environment value for redaction, including
// inactive and rolled-back releases.
func (d Docker) secrets(p model.Project) ([]string, error) {
	envRoot := filepath.Join(projectDir(d.Config, p), "env")
	var files []string
	err := filepath.WalkDir(envRoot, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil || entry.Type()&os.ModeSymlink != 0 {
			return model.Fail("LOGS_UNAVAILABLE")
		}
		if entry.IsDir() {
			if path != envRoot && filepath.Dir(path) != envRoot {
				return model.Fail("LOG_REDACTION_LIMIT")
			}
			return nil
		}
		if strings.HasSuffix(entry.Name(), ".env") || strings.HasSuffix(entry.Name(), ".secrets.json") || ValidEnvFilename(entry.Name()) {
			files = append(files, path)
			if len(files) > 4000 {
				return model.Fail("LOG_REDACTION_LIMIT")
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	var secrets []string
	unique := map[string]bool{}
	secretBytes := 0
	for _, file := range files {
		b, e := os.ReadFile(file)
		if e != nil {
			return nil, model.Fail("LOGS_UNAVAILABLE")
		}
		if strings.HasSuffix(file, ".secrets.json") {
			var values []string
			if json.Unmarshal(b, &values) != nil {
				return nil, model.Fail("LOGS_UNAVAILABLE")
			}
			for _, v := range values {
				if secretLike(v) && !unique[v] {
					unique[v] = true
					secrets = append(secrets, v)
					secretBytes += len(v)
				}
			}
			if len(unique) > 5000 || secretBytes > 1<<20 {
				return nil, model.Fail("LOG_REDACTION_LIMIT")
			}
			continue
		}
		for _, line := range strings.Split(string(b), "\n") {
			_, v, ok := strings.Cut(line, "=")
			if ok && secretLike(v) && !unique[v] {
				unique[v] = true
				secretBytes += len(v)
				if len(unique) > 5000 || secretBytes > 1<<20 {
					return nil, model.Fail("LOG_REDACTION_LIMIT")
				}
				secrets = append(secrets, v)
			}
		}
	}
	return secrets, nil
}

// failure keeps a redacted tail of Docker's error output so the operator can
// see why a command failed. Only known secret values are removed.
func (d Docker) failure(p model.Project, code string, res process.Result) error {
	text := strings.TrimSpace(string(res.Stderr))
	if text == "" {
		text = strings.TrimSpace(string(res.Output))
	}
	if text == "" {
		return model.Fail(code)
	}
	lines := strings.Split(text, "\n")
	if len(lines) > 30 {
		lines = lines[len(lines)-30:]
	}
	secrets, err := d.secrets(p)
	if err != nil {
		return model.Fail(code)
	}
	detail := string(Redact([]byte(strings.Join(lines, "\n")), secrets, 4096, false))
	return model.FailDetail(code, detail)
}

// secretLike skips short values, numbers and booleans: redacting "5" or "true"
// would mangle every log line (timestamps, ports) without protecting anything.
func secretLike(v string) bool {
	v = strings.Trim(strings.TrimSpace(v), "'\"")
	if len(v) < 6 {
		return false
	}
	if _, err := strconv.ParseFloat(v, 64); err == nil {
		return false
	}
	switch strings.ToLower(v) {
	case "true", "false", "production", "development", "staging":
		return false
	}
	return true
}
