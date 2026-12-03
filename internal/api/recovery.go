package api

import (
	"net/http"
	"strings"

	"github.com/ziqx/ziqx-dockyard-service/internal/auth"
	"github.com/ziqx/ziqx-dockyard-service/internal/secure"
)

// Recover an interrupted operation from the desktop app. This runs the same
// verified reconcile as `dockyard -reconcile-job`: containers are never
// started, stopped or relabeled; only observed state is recorded.
func (a *API) reconcileJob(w http.ResponseWriter, r *http.Request, principal auth.Principal, id string) {
	request := principal.RequestID
	if !strings.HasPrefix(id, "job-") || len(id) > 64 || strings.ContainsAny(id, "/\\.") {
		problem(w, 400, "REQUEST_INVALID", request)
		return
	}
	e := a.Engine
	job, err := e.Store.Job(id)
	if err != nil {
		problem(w, 404, "JOB_NOT_FOUND", request)
		return
	}
	if !require(w, principal, "deploy.execute", job.ProjectID) {
		return
	}
	if p, err := e.Store.Project(job.ProjectID); err == nil && p.NativeCompose() && !a.nativeAuthority(w, principal) {
		return
	}
	if job.Status != "recovery_required" {
		problem(w, 409, "JOB_NOT_RECOVERABLE", request)
		return
	}
	job, project, err := e.ReconcileOnline(r.Context(), id)
	if err != nil {
		fail(w, err, request)
		return
	}
	write(w, 200, map[string]any{"job_id": job.ID, "project_id": job.ProjectID, "status": job.Status, "error": job.Error, "warning": job.Warning, "project_state": project.State, "containers_preserved": true})
}

// A full controlled deploy can replace a failed in-place service start. The
// full deploy verifies the original routes and Docker ownership before replacing
// containers, then verifies health and routing before activating the release.
func (a *API) restartRecoveryReplacement(r *http.Request, project string, body []byte) string {
	var input deployRequest
	if secure.Decode(body, &input) != nil || input.Mode != "restart" ||
		input.ExpectedRelease == nil || *input.ExpectedRelease == "" ||
		input.Domains != nil || input.RouteService != nil || input.RoutePort != nil {
		return ""
	}
	e := a.Engine
	p, err := e.Store.Project(project)
	if err != nil || !p.NativeCompose() || p.ZeroDowntime || p.State != "running" {
		return ""
	}
	job, err := e.Store.RecoveryJob(project)
	if err != nil || job.Action != "service_update" || job.Phase != "service_candidate_intent" ||
		job.Error != "SERVICE_UPDATE_RECOVERY_REQUIRED" || len(job.Input.RouteEdits) != 0 {
		return ""
	}
	plan := job.Input.ServiceUpdate
	if plan == nil || plan.Mode != "restart" || plan.Proxy != nil || plan.Previous == nil ||
		plan.Instance.Name != plan.Previous.Name {
		return ""
	}
	if err := e.Routes.Ensure(r.Context(), p); err != nil {
		return ""
	}
	return job.ID
}
