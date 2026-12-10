package engine

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/ziqx/ziqx-dockyard-service/internal/config"
	"github.com/ziqx/ziqx-dockyard-service/internal/model"
	"github.com/ziqx/ziqx-dockyard-service/internal/process"
	"github.com/ziqx/ziqx-dockyard-service/internal/runtime"
	"github.com/ziqx/ziqx-dockyard-service/internal/secure"
	"github.com/ziqx/ziqx-dockyard-service/internal/state"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

type Docker interface {
	Validate(context.Context, model.Project, model.Release) error
	Pull(context.Context, model.Project, model.Release) error
	Start(context.Context, model.Project, string) error
	Healthy(context.Context, model.Project, string, model.Release) error
	Stop(context.Context, model.Project, string) error
	Logs(context.Context, model.Project, string, string, int, string) ([]byte, bool, error)
	PortFree(context.Context, int) (bool, error)
}
type Routes interface {
	Ensure(context.Context, model.Project) error
	Set(context.Context, model.Project, string) error
	DomainsAvailable(context.Context, []string, []string) error
}
type DNS interface {
	Create(context.Context, string, string) (string, error)
}
type Engine struct {
	Config    config.Config
	Store     *state.Store
	Docker    Docker
	Routes    Routes
	DNS       DNS
	Admission sync.Mutex
	execution sync.Mutex // serializes recovery with the one deployment worker
	wake      chan struct{}
	failed    atomic.Bool
	log       io.Writer // current job's deployment log; one worker runs jobs
}

func New(c config.Config, s *state.Store, d Docker, r Routes, dns DNS) *Engine {
	return &Engine{Config: c, Store: s, Docker: d, Routes: r, DNS: dns, wake: make(chan struct{}, 1)}
}
func TemplateHash(t config.Template) string {
	b, _ := json.Marshal(t)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}
func (e *Engine) Ready() bool {
	return e.Availability() == nil
}

// Recovery belongs to a project. Only a durable state failure or the short
// updater maintenance window prevents work across the entire server.
func (e *Engine) Availability() error {
	if e.failed.Load() {
		return model.Uncertain("STATE_WRITE_FAILED")
	}
	available, err := e.Store.Available()
	if err != nil {
		return model.Uncertain("STATE_WRITE_FAILED")
	}
	if !available {
		return model.Fail("UPDATE_IN_PROGRESS")
	}
	return nil
}

// Call under Admission before preparing or accepting a project mutation.
func (e *Engine) ProjectAdmission(id string) error {
	if err := e.Availability(); err != nil {
		return err
	}
	blocked, err := e.Store.Blocked(id)
	if err != nil {
		return model.Uncertain("STATE_WRITE_FAILED")
	}
	if blocked {
		return model.FailDetail("RECOVERY_REQUIRED", "This project has an operation awaiting recovery. Other projects can continue.")
	}
	return nil
}
func (e *Engine) Notify() {
	select {
	case e.wake <- struct{}{}:
	default:
	}
}

func (e *Engine) Initialize() (result error) {
	var relocated []model.Project
	defer func() {
		if result == nil {
			return
		}
		for i := len(relocated) - 1; i >= 0; i-- {
			if err := runtime.RestoreLegacyProjectDirectory(e.Config, relocated[i]); err != nil {
				result = errors.Join(result, err)
			}
		}
	}()
	if err := e.Store.InterruptRunning(); err != nil {
		return err
	}
	ps, err := e.Store.Projects()
	if err != nil {
		return err
	}
	for _, p := range ps {
		if err := p.ValidateTarget(); err != nil {
			return err
		}
		if p.Adoption != nil {
			if _, err := os.Lstat(filepath.Join(e.Config.ProjectsRoot, p.ID)); err == nil {
				relocated = append(relocated, p)
			}
		}
		if err := runtime.ConsolidateAdoptedProjectDirectory(e.Config, p); err != nil {
			return err
		}
		for _, instance := range p.ServiceInstances {
			if err := runtime.ValidateServiceInstance(e.Config, p, instance); err != nil {
				return err
			}
		}
		if !p.NativeCompose() && TemplateHash(e.Config.Templates[p.Template]) != p.TemplateRevision {
			return errors.New("existing project template changed; restore the pinned template")
		}
		seen := map[string]bool{}
		for _, release := range p.Slots {
			if seen[release.Compose] {
				continue
			}
			seen[release.Compose] = true
			if err := runtime.IndexCompose(e.Config, e.Store, p, release); err != nil {
				return errors.New("existing slot Compose revision, metadata or service policy changed; restore its pinned state")
			}
		}
		// Import retained legacy metadata once, without rereading every historical
		// manifest on subsequent startups. Live slot integrity remains verified.
		for _, release := range p.Releases {
			if seen[release.Compose] {
				continue
			}
			seen[release.Compose] = true
			if _, err := e.Store.ComposeServices(p.ID, release.Compose); err == nil {
				continue
			} else if err != sql.ErrNoRows {
				return err
			}
			if err := runtime.IndexCompose(e.Config, e.Store, p, release); err != nil {
				return err
			}
		}
	}
	return nil
}
func (e *Engine) Run(ctx context.Context) error {
	for {
		if ctx.Err() != nil {
			return nil
		}
		if !e.Ready() {
			select {
			case <-ctx.Done():
				return nil
			case <-e.wake:
			case <-time.After(time.Second):
			}
			continue
		}
		e.Admission.Lock()
		if !e.Ready() {
			e.Admission.Unlock()
			continue
		}
		j, err := e.Store.Next()
		if err == nil {
			j.Status = "running"
			j.Phase = "validating"
			err = e.Store.Update(j, nil)
		}
		e.Admission.Unlock()
		if err == sql.ErrNoRows {
			select {
			case <-ctx.Done():
				return nil
			case <-e.wake:
			case <-time.After(time.Second):
			}
			continue
		}
		if err != nil {
			return err
		}
		e.execute(ctx, j)
	}
}

var phaseLabels = map[string]string{
	"preparing_image":               "Preparing downloaded image",
	"service_proxy_intent":          "Checking load balancer and draining old backends",
	"configuration_route_intent":    "Switching app traffic",
	"configuration_rollback_intent": "Restoring previous app traffic",
	"configuration_retire_intent":   "Retiring drained apps",
	"validating":                    "Validating",
	"pulling":                       "Pulling images",
	"candidate_intent":              "Starting new version",
	"readiness":                     "Health check",
	"route_intent":                  "Switching traffic",
	"maintenance_intent":            "Maintenance",
	"draining":                      "Draining old version",
	"dns_intent":                    "Updating DNS",
}

// JobLogPath is where a job's deployment log is kept.
func (e *Engine) JobLogPath(id string) string {
	return filepath.Join(e.Config.StateDir, "job-logs", id+".log")
}

func (e *Engine) openJobLog(j model.Job) (io.Writer, func()) {
	if !filepath.IsAbs(e.Config.StateDir) {
		return nil, func() {}
	}
	if err := os.MkdirAll(filepath.Dir(e.JobLogPath(j.ID)), 0700); err != nil {
		return nil, func() {}
	}
	f, err := os.OpenFile(e.JobLogPath(j.ID), os.O_CREATE|os.O_APPEND|os.O_WRONLY|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, func() {}
	}
	w := &process.Capped{W: f, Limit: 2 << 20}
	fmt.Fprintf(w, "Dockyard · %s %s · %s\n", j.Action, j.ProjectID, time.Now().UTC().Format(time.RFC3339))
	return w, func() { f.Close() }
}

func (e *Engine) phase(j *model.Job, phase string) error {
	if e.log != nil {
		label := phaseLabels[phase]
		if label == "" {
			label = phase
		}
		fmt.Fprintf(e.log, "\n== %s\n", label)
	}
	j.Phase = phase
	if err := e.Store.Update(*j, nil); err != nil {
		e.failed.Store(true)
		return model.Uncertain("STATE_WRITE_FAILED")
	}
	return nil
}
func (e *Engine) execute(ctx context.Context, j model.Job) {
	e.execution.Lock()
	defer e.execution.Unlock()
	log, closeLog := e.openJobLog(j)
	defer closeLog()
	if log != nil {
		e.log = log
		defer func() { e.log = nil }()
		ctx = process.WithJobLog(ctx, log)
	}
	p, err := e.Store.Project(j.ProjectID)
	if err == nil {
		err = p.ValidateTarget()
	}
	if err == nil {
		switch j.Action {
		case "route_setup", "route_unlink":
			err = e.setupRoute(ctx, &j, &p)
		case "route_repair":
			err = e.repairRoutes(ctx, &j, &p)
		case "configuration_update":
			err = e.updateConfiguration(ctx, &j, &p)
		case "service_update":
			err = e.updateService(ctx, &j, &p)
		case "blue_green":
			err = e.blueGreen(ctx, &j, &p)
		case "project_adopt":
			for _, r := range p.Slots {
				if err = runtime.IndexCompose(e.Config, e.Store, p, r); err != nil {
					break
				}
			}
			if err == nil {
				p.State = j.Input.Project.State
				err = e.Store.Update(j, &p)
			}
		case "project_create":
			err = e.create(ctx, &j, &p)
		case "routes_update":
			err = e.routes(ctx, &j, &p)
		case "deploy", "rollback", "restart", "start":
			err = e.deploy(ctx, &j, &p)
		case "stop":
			err = e.stop(ctx, &j, &p)
		case "dns_create":
			err = e.dns(ctx, &j, &p)
		default:
			err = model.Fail("OPERATION_INVALID")
		}
	}
	if err != nil {
		j.Status = "failed"
		j.Error = "DEPENDENCY_FAILED"
		var fault *model.Fault
		if errors.As(err, &fault) {
			j.Error = fault.Code
			j.Diagnostic = fault.Detail
			if fault.Recovery {
				j.Status = "recovery_required"
			}
		}
		if ctx.Err() != nil {
			j.Status = "recovery_required"
			j.Error = "JOB_INTERRUPTED"
		}
	} else {
		j.Status = "succeeded"
	}
	now := time.Now().UTC()
	j.Finished = &now
	if log != nil {
		result := j.Status
		if j.Error != "" {
			result += " · " + j.Error
		}
		fmt.Fprintf(log, "\n== Finished: %s\n", result)
	}
	if err = e.Store.Update(j, nil); err != nil {
		e.failed.Store(true)
		slog.Error("durable job result unavailable", "job_id", j.ID)
	}
}
func (e *Engine) create(ctx context.Context, j *model.Job, p *model.Project) error {
	if err := e.Routes.DomainsAvailable(ctx, p.Domains, nil); err != nil {
		return err
	}
	if err := runtime.Compose(e.Config, *p); err != nil {
		return model.Fail("PROJECT_FILES_FAILED")
	}
	if err := e.phase(j, "route_intent"); err != nil {
		return err
	}
	if err := e.Routes.Set(ctx, *p, ""); err != nil {
		return err
	}
	p.State = "awaiting_release"
	if err := e.Store.Update(*j, p); err != nil {
		return model.Uncertain("STATE_WRITE_FAILED")
	}
	return nil
}
func (e *Engine) routes(ctx context.Context, j *model.Job, p *model.Project) error {
	if err := e.Routes.Ensure(ctx, *p); err != nil {
		return err
	}
	next := *j.Input.Project
	if err := e.Routes.DomainsAvailable(ctx, next.Domains, p.Domains); err != nil {
		return err
	}
	if p.State == "running" {
		r, ok := p.Current()
		if !ok {
			return model.Uncertain("STATE_DIVERGED")
		}
		if err := e.Docker.Healthy(ctx, *p, p.Active, r); err != nil {
			return err
		}
	}
	if err := e.phase(j, "route_intent"); err != nil {
		return err
	}
	slot := ""
	if next.State == "running" {
		slot = next.Active
	}
	if err := e.Routes.Set(ctx, next, slot); err != nil {
		return err
	}
	*p = next
	if err := e.Store.Update(*j, p); err != nil {
		return model.Uncertain("STATE_WRITE_FAILED")
	}
	return nil
}
func (e *Engine) dns(ctx context.Context, j *model.Job, p *model.Project) error {
	if err := e.phase(j, "dns_intent"); err != nil {
		return err
	}
	id, err := e.DNS.Create(ctx, p.ID, j.Input.Hostname)
	if err != nil {
		return err
	}
	j.Input.DNSRecordID = id
	found := false
	for _, s := range p.DNS {
		if s == id {
			found = true
		}
	}
	if !found {
		p.DNS = append(p.DNS, id)
	}
	if err = e.Store.Update(*j, p); err != nil {
		return model.Uncertain("STATE_WRITE_FAILED")
	}
	return nil
}
func (e *Engine) wait(ctx context.Context, j *model.Job) error {
	return e.waitForDrain(ctx, j, nil)
}

func (e *Engine) waitForDrain(ctx context.Context, j *model.Job, probe runtime.DrainProbe) error {
	if err := e.phase(j, "draining"); err != nil {
		return err
	}
	deadline, cancel := context.WithTimeout(ctx, time.Duration(e.Config.DrainSeconds)*time.Second)
	defer cancel()
	if probe != nil && waitForIdleBackends(deadline, probe) {
		if e.log != nil {
			fmt.Fprintln(e.log, "Verified zero in-flight requests on the old backends.")
		}
		return nil
	}
	<-deadline.Done()
	if ctx.Err() != nil {
		return model.Uncertain("JOB_INTERRUPTED")
	}
	return nil
}

func waitForIdleBackends(ctx context.Context, probe runtime.DrainProbe) bool {
	// Observe a quiet interval after reload to let retiring listeners finish
	// starting shutdown and any already accepted requests reach the proxy.
	poll := time.NewTicker(250 * time.Millisecond)
	defer poll.Stop()
	var idleSince time.Time
	for {
		select {
		case <-ctx.Done():
			return false
		case <-poll.C:
		}
		idle, observed := probe(ctx)
		if !observed {
			return false
		}
		if !idle {
			idleSince = time.Time{}
		} else if idleSince.IsZero() {
			idleSince = time.Now()
		} else if time.Since(idleSince) >= 500*time.Millisecond && ctx.Err() == nil {
			return true
		}
	}
}
func (e *Engine) stop(ctx context.Context, j *model.Job, p *model.Project) error {
	if err := e.Routes.Ensure(ctx, *p); err != nil {
		return err
	}
	if err := e.phase(j, "maintenance_intent"); err != nil {
		return err
	}
	if err := e.Routes.Set(ctx, *p, ""); err != nil {
		return err
	}
	p.State = "stopped"
	if err := e.Store.Update(*j, p); err != nil {
		return model.Uncertain("STATE_WRITE_FAILED")
	}
	if err := e.wait(ctx, j); err != nil {
		return err
	}
	// No Compose down/prune/volume deletion; positively identified services only.
	for _, slot := range []string{"blue", "green"} {
		if _, ok := p.Slots[slot]; ok {
			if err := e.Docker.Stop(ctx, *p, slot); err != nil {
				return model.Uncertain("CONTAINER_STOP_FAILED")
			}
		}
	}
	return nil
}
func (e *Engine) deploy(ctx context.Context, j *model.Job, p *model.Project) error {
	if j.Input.Release == nil {
		return model.Fail("RELEASE_INVALID")
	}
	r := *j.Input.Release
	if err := e.Routes.Ensure(ctx, *p); err != nil {
		return err
	}
	previous := *p
	// The release was prepared for these domains, web service and host port;
	// the final route step writes the matching Caddy site.
	if (j.Action == "deploy" || j.Action == "route_setup") && j.Input.Project != nil && p.NativeCompose() {
		next := j.Input.Project
		p.RouteService, p.RoutePort = next.RouteService, next.RoutePort
		p.Domains, p.BluePort = next.Domains, next.BluePort
		p.ServiceRoutes = next.ServiceRoutes
		p.CaddyRoutes = next.CaddyRoutes
		p.ExternalDomains = next.ExternalDomains
	}
	if _, err := os.Stat(runtime.EnvironmentPath(e.Config, *p, r.Environment)); err != nil {
		return model.Fail("ENVIRONMENT_UNAVAILABLE")
	}
	old := p.Active
	if p.RecoveryDrain {
		if err := e.wait(ctx, j); err != nil {
			return err
		}
		p.RecoveryDrain = false
		if err := e.Store.Update(*j, p); err != nil {
			return model.Uncertain("STATE_WRITE_FAILED")
		}
	}
	if p.State == "stopped" && old != "" {
		// Recovery can discover maintenance with old containers still present.
		// A fresh full drain precedes positively identified stops before reuse.
		if err := e.wait(ctx, j); err != nil {
			return err
		}
		for _, oldSlot := range []string{"blue", "green"} {
			if _, ok := p.Slots[oldSlot]; ok {
				if err := e.Docker.Stop(ctx, *p, oldSlot); err != nil {
					return model.Uncertain("CONTAINER_STOP_FAILED")
				}
			}
		}
	}
	if p.State == "running" && !p.NativeCompose() {
		active, ok := p.Current()
		if !ok {
			return model.Uncertain("STATE_DIVERGED")
		}
		if err := e.Docker.Healthy(ctx, *p, old, active); err != nil {
			return err
		}
	}
	if err := e.phase(j, "pulling"); err != nil {
		return err
	}
	if j.Action != "route_setup" {
		if err := e.Docker.Pull(ctx, *p, r); err != nil {
			return err
		}
	}
	slot := "blue"
	if p.ZeroDowntime && old == "blue" {
		slot = "green"
	}
	if !p.ZeroDowntime && p.State == "running" {
		if err := e.phase(j, "maintenance_intent"); err != nil {
			return err
		}
		var probe runtime.DrainProbe
		if j.Action == "route_setup" && len(j.Input.RouteEdits) > 0 {
			routes, ok := e.Routes.(routeImport)
			if !ok {
				return model.Fail("ROUTE_SETUP_UNAVAILABLE")
			}
			maintenance := *p
			maintenance.State = "stopped"
			if err := routes.ImportRoutes(ctx, j.Input.RouteEdits, maintenance); err != nil {
				return err
			}
		} else {
			var err error
			probe, err = e.setDeployMaintenance(ctx, j.Action, previous, *p)
			if err != nil {
				return err
			}
		}
		p.State = "stopped"
		if err := e.Store.Update(*j, p); err != nil {
			return model.Uncertain("STATE_WRITE_FAILED")
		}
		if err := e.waitForDrain(ctx, j, probe); err != nil {
			return err
		}
	}
	if _, ok := p.Slots[slot]; ok {
		if err := e.Docker.Stop(ctx, *p, slot); err != nil {
			return model.Uncertain("CANDIDATE_SLOT_NOT_REUSABLE")
		}
	}
	// A full-stack deployment is an explicit maintenance operation. All active
	// service versions were stopped above; the new full manifest becomes primary.
	// Start/restart also recreates the full stack. Its prepared manifest retains
	// individually updated images; stale instance names and ports must not hide
	// the newly created primary containers during binding/health verification.
	p.ServiceInstances = nil
	var err error
	ports := map[int]bool{}
	if p.Port(slot) > 0 {
		ports[p.Port(slot)] = true
	}
	for _, route := range p.ServiceRoutes {
		if route.Managed {
			ports[route.HostPort] = true
		}
	}
	for port := range ports {
		if p.NativeCompose() {
			continue // Docker allocates managed route bindings during container creation.
		}
		free, checkErr := e.Docker.PortFree(ctx, port)
		if checkErr != nil {
			return checkErr
		}
		if !free {
			return model.Fail("PORT_IN_USE")
		}
	}
	if err = e.phase(j, "candidate_intent"); err != nil {
		return err
	}
	if err = runtime.Binding(e.Config, *p, slot, r); err != nil {
		return model.Uncertain("BINDING_WRITE_FAILED")
	}
	// Journal the candidate binding before invoking Docker, without changing active state.
	p.Slots[slot] = r
	if err = e.Store.Update(*j, p); err != nil {
		return model.Uncertain("STATE_WRITE_FAILED")
	}
	if err = e.Docker.Start(ctx, *p, slot); err != nil {
		return err
	}
	if err = e.resolveRouteBindings(ctx, j, p, slot); err != nil {
		return err
	}
	if err = e.phase(j, "readiness"); err != nil {
		return err
	}
	if err = e.Docker.Healthy(ctx, *p, slot, r); err != nil {
		return err
	}
	if err = e.phase(j, "route_intent"); err != nil {
		return err
	}
	if err = e.Routes.Set(ctx, *p, slot); err != nil {
		return err
	}
	p.Active = slot
	p.State = "running"
	p.Releases = append(p.Releases, r)
	if err = e.Store.Update(*j, p); err != nil {
		return model.Uncertain("STATE_WRITE_FAILED")
	}
	// The deployed draft is now the release; a newer saved draft is kept.
	if p.NativeCompose() {
		runtime.ClearDraft(e.Config, *p, j.Input.DraftSHA)
	}
	// Operator-facing .env mirrors only the successfully activated revision.
	// Containers always use their immutable slot revision, never this mirror.
	if b, readErr := os.ReadFile(runtime.EnvironmentPath(e.Config, *p, r.Environment)); readErr != nil {
		j.Warning = "ENVIRONMENT_MIRROR_FAILED"
	} else if writeErr := secure.Atomic(runtime.ProjectMirrorPath(e.Config, *p, ".env"), b, 0600); writeErr != nil {
		j.Warning = "ENVIRONMENT_MIRROR_FAILED"
	}
	if p.NativeCompose() {
		if err := runtime.MirrorEnvFiles(e.Config, *p, r); err != nil {
			j.Warning = "ENVIRONMENT_MIRROR_FAILED"
		}
	}
	// The running slots use immutable files; this is only an operator mirror.
	if b, readErr := runtime.ComposeMirror(e.Config, *p, r); readErr != nil {
		j.Warning = "COMPOSE_MIRROR_FAILED"
	} else if writeErr := secure.Atomic(runtime.ProjectMirrorPath(e.Config, *p, "compose.yml"), b, 0600); writeErr != nil {
		j.Warning = "COMPOSE_MIRROR_FAILED"
	}
	if old != "" && old != slot {
		if err = e.wait(ctx, j); err != nil {
			return err
		}
		if err = e.Routes.Ensure(ctx, *p); err != nil {
			return err
		}
		if err = e.Docker.Healthy(ctx, *p, slot, r); err != nil {
			j.Warning = "ACTIVE_UNHEALTHY_OLD_SLOT_RETAINED"
			return nil
		}
		if err = e.Docker.Stop(ctx, *p, old); err != nil {
			j.Warning = "OLD_SLOT_STOP_FAILED"
		}
	}
	return nil
}

func (e *Engine) setDeployMaintenance(ctx context.Context, action string, previous, next model.Project) (runtime.DrainProbe, error) {
	routes, canProbe := e.Routes.(interface {
		SetDeployMaintenance(context.Context, model.Project, model.Project) (runtime.DrainProbe, error)
	})
	docker, canVerifyIngress := e.Docker.(interface {
		VerifyDeployIngress(context.Context, model.Project) bool
	})
	if action == "deploy" && canProbe && canVerifyIngress {
		verify, cancel := context.WithTimeout(ctx, 3*time.Second)
		covered := docker.VerifyDeployIngress(verify, previous)
		cancel()
		if covered {
			return routes.SetDeployMaintenance(ctx, previous, next)
		}
	}
	return nil, e.Routes.Set(ctx, next, "")
}

func (e *Engine) resolveRouteBindings(ctx context.Context, j *model.Job, p *model.Project, slot string) error {
	if !p.NativeCompose() {
		return nil
	}
	resolver, ok := e.Docker.(interface {
		ResolveRouteBindings(context.Context, *model.Project, string) error
	})
	if !ok {
		return nil
	}
	if err := resolver.ResolveRouteBindings(ctx, p, slot); err != nil {
		return err
	}
	// Journal the actual assignment before Caddy can send traffic to it.
	// Keep the candidate snapshot in agreement for interruption recovery.
	if j.Input.Project != nil {
		next := *p
		j.Input.Project = &next
	}
	if err := e.Store.Update(*j, p); err != nil {
		return model.Uncertain("STATE_WRITE_FAILED")
	}
	return nil
}

func (e *Engine) AvailablePort(ctx context.Context, exclude map[int]bool) (int, error) {
	ports, err := e.AvailablePorts(ctx, 1, exclude)
	if err != nil {
		return 0, err
	}
	return ports[0], nil
}

// AvailablePorts reports up to count distinct available ports in ascending order.
// These checks are advisory: callers that allocate ports must still reserve them
// under the admission lock. An empty pool retains the single-port error contract.
func (e *Engine) AvailablePorts(ctx context.Context, count int, exclude map[int]bool) ([]int, error) {
	if count < 1 || count > 3 {
		return nil, model.Fail("REQUEST_INVALID")
	}
	ports := make([]int, 0, count)
	for port := e.Config.PortMin; port <= e.Config.PortMax; port++ {
		if !e.Config.PortAllowed(port) || exclude[port] {
			continue
		}
		reserved, err := e.Store.Reserved(port, "")
		if err != nil {
			return nil, err
		}
		if reserved {
			continue
		}
		free, err := e.Docker.PortFree(ctx, port)
		if err != nil {
			return nil, err
		}
		if free {
			ports = append(ports, port)
			if len(ports) == count {
				return ports, nil
			}
		}
	}
	if len(ports) == 0 {
		return nil, model.Fail("PORT_POOL_EXHAUSTED")
	}
	return ports, nil
}

// Reconcile is a local root operation while the daemon is stopped. It never
// stops containers or guesses which healthy instance receives traffic.
func (e *Engine) Reconcile(ctx context.Context, id string) error {
	e.execution.Lock()
	defer e.execution.Unlock()
	return e.reconcile(ctx, id)
}

func (e *Engine) reconcile(ctx context.Context, id string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	j, err := e.Store.Job(id)
	if err != nil {
		return err
	}
	if j.Status != "recovery_required" {
		return model.Fail("JOB_NOT_RECOVERABLE")
	}
	p, err := e.Store.Project(j.ProjectID)
	if err != nil {
		return err
	}
	if routeOnlyJob(j) {
		p, err = e.reconcileRouteChange(ctx, &j)
		if err != nil {
			return err
		}
	} else if j.Action == "configuration_update" {
		p, err = e.reconcileConfiguration(ctx, &j)
		if err != nil {
			return err
		}
	} else if j.Action == "service_update" {
		p, err = e.reconcileService(ctx, &j)
		if err != nil {
			return err
		}
	} else if j.Action == "blue_green" {
		p, err = e.reconcileBlueGreen(ctx, &j)
		if err != nil {
			return err
		}
	} else if j.Action == "dns_create" {
		id, err := e.DNS.Create(ctx, p.ID, j.Input.Hostname)
		if err != nil {
			return err
		}
		j.Input.DNSRecordID = id
		found := false
		for _, r := range p.DNS {
			if r == id {
				found = true
			}
		}
		if !found {
			p.DNS = append(p.DNS, id)
		}
	} else if p.NativeCompose() && len(p.Domains) == 0 && (j.Action == "deploy" || j.Action == "rollback" || j.Action == "start" || j.Action == "restart" || j.Action == "stop") {
		// No managed route exists to observe. Recover from positively identified
		// Compose containers and their pinned release instead of asking Caddy.
		observer, ok := e.Docker.(interface {
			ObserveCompose(context.Context, model.Project) (*model.Release, error)
		})
		if !ok {
			return model.Uncertain("RECOVERY_UNAVAILABLE")
		}
		if err := e.Routes.Ensure(ctx, p); err != nil {
			return err
		}
		release, err := observer.ObserveCompose(ctx, p)
		if err != nil {
			return err
		}
		if release == nil {
			p.State = "stopped"
		} else {
			p.Active, p.State = "blue", "running"
			p.Slots = map[string]model.Release{"blue": *release}
			found := false
			for _, r := range p.Releases {
				found = found || r.ID == release.ID
			}
			if !found {
				p.Releases = append(p.Releases, *release)
			}
		}
	} else {
		observer, ok := e.Routes.(interface {
			Observe(context.Context, model.Project) (string, error)
		})
		if !ok {
			return model.Uncertain("RECOVERY_UNAVAILABLE")
		}
		observed, err := observer.Observe(ctx, p)
		if j.Input.Project != nil {
			candidate := *j.Input.Project
			if j.Action == "route_setup" && j.Input.Release != nil {
				candidate.Slots = map[string]model.Release{"blue": *j.Input.Release}
				candidate.ServiceInstances = nil
			}
			if slot, candidateErr := observer.Observe(ctx, candidate); candidateErr == nil {
				p = candidate
				observed = slot
				err = nil
			}
		}
		if err != nil {
			return err
		}
		if observed != "" {
			release, ok := p.Slots[observed]
			if !ok {
				return model.Uncertain("RELEASE_IDENTITY_UNKNOWN")
			}
			if err = e.Docker.Healthy(ctx, p, observed, release); err != nil {
				return err
			}
			p.Active = observed
			p.State = "running"
			found := false
			for _, r := range p.Releases {
				if r.ID == release.ID {
					found = true
				}
			}
			if !found {
				p.Releases = append(p.Releases, release)
			}
		} else {
			if p.State == "provisioning" {
				p.State = "awaiting_release"
			} else {
				p.State = "stopped"
			}
		}
	}
	// Record the observed state while retaining an honest failed operation result.
	j.Status = "failed"
	j.Error = "JOB_INTERRUPTED_RECONCILED"
	j.Phase = "reconciled"
	if j.Warning != "SERVICE_UNHEALTHY_RECONCILED" {
		j.Warning = "CONTAINERS_PRESERVED"
	}
	if !routeOnlyJob(j) {
		p.RecoveryDrain = j.Action != "service_update" && j.Action != "configuration_update" && j.Action != "route_repair"
	}
	now := time.Now().UTC()
	j.Finished = &now
	return e.Store.Update(j, &p)
}

// ReconcileOnline runs the same verified recovery from inside the daemon, so
// the operator never needs a VPS shell. Recovery and deployment side effects
// share the execution lock; Admission protects the recovered project snapshot.
func (e *Engine) ReconcileOnline(ctx context.Context, id string) (model.Job, model.Project, error) {
	e.Admission.Lock()
	defer e.Admission.Unlock()
	if err := e.Availability(); err != nil {
		return model.Job{}, model.Project{}, err
	}
	if !e.execution.TryLock() {
		return model.Job{}, model.Project{}, model.Fail("PROJECT_BUSY")
	}
	defer e.execution.Unlock()
	if err := e.Availability(); err != nil {
		return model.Job{}, model.Project{}, err
	}
	if err := e.reconcile(ctx, id); err != nil {
		return model.Job{}, model.Project{}, err
	}
	j, err := e.Store.Job(id)
	if err != nil {
		return j, model.Project{}, err
	}
	p, err := e.Store.Project(j.ProjectID)
	if err != nil {
		return j, p, err
	}
	e.Notify()
	return j, p, nil
}
