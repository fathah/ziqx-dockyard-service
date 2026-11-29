package engine

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"time"

	"github.com/ziqx/ziqx-dockyard-service/internal/model"
	"github.com/ziqx/ziqx-dockyard-service/internal/runtime"
	"github.com/ziqx/ziqx-dockyard-service/internal/state"
)

type serviceDocker interface {
	VerifyServiceUpdate(context.Context, model.Project, model.ServiceUpdate) error
	PullServiceUpdate(context.Context, model.Project, *model.ServiceUpdate) (bool, error)
	StartServiceUpdate(context.Context, model.Project, model.ServiceUpdate) error
	HealthyServiceUpdate(context.Context, model.Project, model.ServiceUpdate) error
	PromoteServiceUpdate(context.Context, model.Project, model.ServiceUpdate) error
	StopServiceInstance(context.Context, model.Project, model.ServiceInstance) error
}

func (e *Engine) updateService(ctx context.Context, j *model.Job, p *model.Project) (result error) {
	if j.Input.Previous == nil || j.Input.Project == nil || j.Input.ServiceUpdate == nil {
		return model.Fail("SERVICE_UPDATE_INVALID")
	}
	old, next := *j.Input.Previous, *j.Input.Project
	plan := j.Input.ServiceUpdate
	if !reflect.DeepEqual(*p, old) {
		return model.Fail("SERVICE_REVIEW_CHANGED")
	}
	// Admission reserved these ports. Retain the reusable pool even when
	// pulling or readiness fails; sibling replacements can share free entries.
	p.ServicePorts = next.ServicePorts
	if err := e.Store.Update(*j, p); err != nil {
		return model.Uncertain("STATE_WRITE_FAILED")
	}
	d, ok := e.Docker.(serviceDocker)
	if !ok {
		return model.Fail("SERVICE_UPDATE_UNAVAILABLE")
	}
	if err := e.Routes.Ensure(ctx, old); err != nil {
		return err
	}
	if err := d.VerifyServiceUpdate(ctx, old, *plan); err != nil {
		return err
	}
	phase := "pulling"
	if plan.PreparedImage != "" {
		phase = "preparing_image"
	}
	if err := e.phase(j, phase); err != nil {
		return err
	}
	changed, err := d.PullServiceUpdate(ctx, next, plan)
	if err != nil {
		return err
	}
	if !changed {
		// Keep the reserved pair reusable even if the registry image was unchanged.
		p.ServicePorts = next.ServicePorts
		j.Warning = "SERVICE_ALREADY_CURRENT"
		j.Phase = "unchanged"
		return e.Store.Update(*j, p)
	}
	plan.Instance.Release.ID = state.NewID("rel-")
	plan.Instance.Release.Created = time.Now().UTC()
	// Accepted jobs are read back from SQLite. JSON omits an empty service map,
	// so the first individual update must initialize it again before writing.
	if next.ServiceInstances == nil {
		next.ServiceInstances = make(map[string]model.ServiceInstance)
	}
	next.ServiceInstances[plan.Service] = plan.Instance
	j.Input.Project = &next
	if err := e.phase(j, "service_candidate_intent"); err != nil {
		return err
	}
	started, switched, proxyExposed := false, false, false
	defer func() {
		var fault *model.Fault
		if result != nil && proxyExposed {
			// DNS can already expose healthy candidates before the proxy drain.
			// Preserve both groups until proxy state is positively reconciled.
			if !errors.As(result, &fault) || !fault.Recovery {
				result = model.Uncertain("SERVICE_PROXY_RECOVERY_REQUIRED")
			}
			return
		}
		if result != nil && started && plan.Mode == "seamless" && !switched && ctx.Err() == nil && (!errors.As(result, &fault) || !fault.Recovery) {
			if err := d.StopServiceInstance(ctx, next, plan.Instance); err != nil {
				result = model.Uncertain("SERVICE_CLEANUP_REQUIRED")
			}
		}
	}()
	started = true
	if err := d.StartServiceUpdate(ctx, next, *plan); err != nil {
		if plan.Mode == "restart" {
			return model.Uncertain("SERVICE_UPDATE_RECOVERY_REQUIRED")
		}
		return err
	}
	if resolver, ok := e.Docker.(interface {
		ResolveServiceRouteBindings(context.Context, *model.Project, *model.ServiceUpdate) error
	}); ok {
		if err := resolver.ResolveServiceRouteBindings(ctx, &next, plan); err != nil {
			return model.Uncertain("SERVICE_UPDATE_RECOVERY_REQUIRED")
		}
		next.ServiceInstances[plan.Service] = plan.Instance
		j.Input.Project = &next
	}
	if err := e.phase(j, "service_readiness"); err != nil {
		return err
	}
	if err := d.HealthyServiceUpdate(ctx, next, *plan); err != nil {
		if plan.Mode == "restart" {
			return model.Uncertain("SERVICE_UPDATE_RECOVERY_REQUIRED")
		}
		return err
	}
	if plan.Mode == "restart" {
		if !bytes.Equal(runtime.Snippet(old, old.Active), runtime.Snippet(next, next.Active)) {
			if err := e.Routes.Ensure(ctx, old); err != nil {
				return err
			}
			if err := e.phase(j, "service_route_intent"); err != nil {
				return err
			}
			if err := e.Routes.Set(ctx, next, next.Active); err != nil {
				return err
			}
		}
		*p = next
		if err := e.Store.Update(*j, p); err != nil {
			return model.Uncertain("STATE_WRITE_FAILED")
		}
		return nil
	}
	if err := e.phase(j, "service_network_intent"); err != nil {
		return err
	}
	proxyExposed = plan.Proxy != nil
	if err := d.PromoteServiceUpdate(ctx, next, *plan); err != nil {
		return err
	}
	// Reconnecting the last network can assign a new ephemeral host port.
	// Journal the verified binding before checking health or switching routes.
	if resolver, ok := e.Docker.(interface {
		ResolveServiceRouteBindings(context.Context, *model.Project, *model.ServiceUpdate) error
	}); ok {
		if err := resolver.ResolveServiceRouteBindings(ctx, &next, plan); err != nil {
			return model.Uncertain("SERVICE_UPDATE_RECOVERY_REQUIRED")
		}
		next.ServiceInstances[plan.Service] = plan.Instance
		j.Input.Project = &next
		if err := e.Store.Update(*j, nil); err != nil {
			return model.Uncertain("STATE_WRITE_FAILED")
		}
	}
	if err := d.HealthyServiceUpdate(ctx, next, *plan); err != nil {
		return err
	}
	if plan.Proxy != nil {
		return e.finishProxyService(ctx, j, p, old, next, *plan, d)
	}
	if err := e.Routes.Ensure(ctx, old); err != nil {
		return err
	}
	if err := e.phase(j, "service_route_intent"); err != nil {
		return err
	}
	if len(j.Input.RouteEdits) > 0 {
		routes, ok := e.Routes.(routeImport)
		if !ok {
			return model.Fail("SERVICE_UPDATE_UNAVAILABLE")
		}
		if err := routes.ImportRoutes(ctx, j.Input.RouteEdits, next); err != nil {
			return err
		}
	} else if err := e.Routes.Set(ctx, next, next.Active); err != nil {
		return err
	}
	switched = true
	*p = next
	if err := e.Store.Update(*j, p); err != nil {
		return model.Uncertain("STATE_WRITE_FAILED")
	}
	if err := e.wait(ctx, j); err != nil {
		return err
	}
	if err := e.Routes.Ensure(ctx, next); err != nil {
		return err
	}
	if err := d.HealthyServiceUpdate(ctx, next, *plan); err != nil {
		if err := d.VerifyServiceUpdate(ctx, old, *plan); err != nil {
			return model.Uncertain("SERVICE_ROLLBACK_REQUIRED")
		}
		if err := e.phase(j, "service_rollback_intent"); err != nil {
			return err
		}
		if len(j.Input.RouteEdits) > 0 {
			restorer, ok := e.Routes.(interface {
				RestoreImportedRoutes(context.Context, []model.RouteEdit, model.Project) error
			})
			if !ok {
				return model.Uncertain("RECOVERY_UNAVAILABLE")
			}
			if err := restorer.RestoreImportedRoutes(ctx, j.Input.RouteEdits, next); err != nil {
				return err
			}
		} else if err := e.Routes.Set(ctx, old, old.Active); err != nil {
			return model.Uncertain("SERVICE_ROLLBACK_REQUIRED")
		}
		*p = old
		p.ServicePorts = next.ServicePorts
		if err := e.Store.Update(*j, p); err != nil {
			return model.Uncertain("STATE_WRITE_FAILED")
		}
		switched = false
		return model.Fail("SERVICE_UNHEALTHY_ROLLED_BACK")
	}
	if err := e.phase(j, "service_retire_intent"); err != nil {
		return err
	}
	if err := d.StopServiceInstance(ctx, old, *plan.Previous); err != nil {
		return model.Uncertain("SERVICE_DRAIN_RECOVERY_REQUIRED")
	}
	return nil
}

func (e *Engine) reconcileService(ctx context.Context, j *model.Job) (model.Project, error) {
	if j.Input.ServiceUpdate == nil || j.Input.Previous == nil || j.Input.Project == nil {
		return model.Project{}, model.Uncertain("STATE_DIVERGED")
	}
	old, next, plan := *j.Input.Previous, *j.Input.Project, *j.Input.ServiceUpdate
	d, ok := e.Docker.(serviceDocker)
	if !ok {
		return old, model.Uncertain("RECOVERY_UNAVAILABLE")
	}
	if plan.Proxy != nil {
		return e.reconcileProxyService(ctx, j, old, next, plan, d)
	}
	instance, journaled := next.ServiceInstances[plan.Service]
	journaled = journaled && instance.Name == plan.Instance.Name && instance.Release.Compose == plan.Instance.Release.Compose && instance.Release.Image == plan.Instance.Release.Image
	if plan.Mode == "restart" && journaled {
		if resolver, ok := e.Docker.(interface {
			ResolveServiceRouteBindings(context.Context, *model.Project, *model.ServiceUpdate) error
		}); ok {
			if err := resolver.ResolveServiceRouteBindings(ctx, &next, &plan); err != nil {
				return e.reconcileRejectedServiceRestart(ctx, j, old, next, plan, d, err)
			}
			next.ServiceInstances[plan.Service] = plan.Instance
			j.Input.Project, j.Input.ServiceUpdate = &next, &plan
			if err := e.Store.Update(*j, nil); err != nil {
				return old, model.Uncertain("STATE_WRITE_FAILED")
			}
		}
		if err := d.HealthyServiceUpdate(ctx, next, plan); err != nil {
			// A failed, unrouted worker must not prevent deploying its fix. Close
			// the failed update only after identifying its exact replacement and
			// proving that all public routes still match the original snapshot.
			var fault *model.Fault
			observer, ok := e.Docker.(interface {
				ObserveFailedServiceRestart(context.Context, model.Project, model.ServiceUpdate) (model.ServiceInstance, error)
			})
			_, oldDomains, oldErr := runtime.ServiceUpdateTarget(old, plan.Service)
			_, nextDomains, nextErr := runtime.ServiceUpdateTarget(next, plan.Service)
			if !errors.As(err, &fault) || fault.Code != "SERVICE_UNHEALTHY" || !ok || oldErr != nil || nextErr != nil || len(oldDomains) != 0 || len(nextDomains) != 0 || len(j.Input.RouteEdits) != 0 || !bytes.Equal(runtime.Snippet(old, old.Active), runtime.Snippet(next, next.Active)) {
				return old, err
			}
			if err := e.Routes.Ensure(ctx, old); err != nil {
				return old, err
			}
			observed, err := observer.ObserveFailedServiceRestart(ctx, next, plan)
			if err != nil {
				return old, err
			}
			plan.Instance = observed
			next.ServiceInstances[plan.Service] = observed
			j.Input.Project, j.Input.ServiceUpdate = &next, &plan
			j.Warning = "SERVICE_UNHEALTHY_RECONCILED"
			j.Diagnostic = "The failed service replacement was verified without restarting it. Its health is still failing. Deploy the corrected configuration with Controlled restart."
			return next, nil
		}
		if err := e.Routes.Ensure(ctx, next); err != nil {
			if err := e.Routes.Ensure(ctx, old); err != nil {
				return old, err
			}
			if err := e.Routes.Set(ctx, next, next.Active); err != nil {
				return old, err
			}
		}
		return next, nil
	}
	if err := e.Routes.Ensure(ctx, next); plan.Mode == "seamless" && journaled && err == nil {
		if err := d.HealthyServiceUpdate(ctx, next, plan); err != nil {
			return old, err
		}
		if err := e.wait(ctx, j); err != nil {
			return old, err
		}
		if err := d.StopServiceInstance(ctx, old, *plan.Previous); err != nil {
			return old, err
		}
		return next, nil
	}
	if len(j.Input.RouteEdits) > 0 {
		routes, ok := e.Routes.(interface {
			VerifyOriginalRoutes(context.Context, []model.RouteEdit) error
		})
		if !ok {
			return old, model.Uncertain("RECOVERY_UNAVAILABLE")
		}
		if err := routes.VerifyOriginalRoutes(ctx, j.Input.RouteEdits); err != nil {
			return old, err
		}
	} else if err := e.Routes.Ensure(ctx, old); err != nil {
		return old, err
	}
	// An interruption may have happened before the candidate existed. Validate
	// the live service first, then remove only a positively identified candidate.
	if err := d.VerifyServiceUpdate(ctx, old, plan); err != nil {
		return old, err
	}
	if journaled {
		if err := d.StopServiceInstance(ctx, next, plan.Instance); err != nil {
			return old, err
		}
	}
	old.ServicePorts = next.ServicePorts
	return old, nil
}

func (e *Engine) reconcileRejectedServiceRestart(ctx context.Context, j *model.Job, old, next model.Project, plan model.ServiceUpdate, d serviceDocker, cause error) (model.Project, error) {
	var fault *model.Fault
	previous := plan.Previous
	if j.Phase != "service_candidate_intent" || len(j.Input.RouteEdits) != 0 ||
		previous == nil || previous.Name != plan.Instance.Name || (previous.ContainerID == "" && len(previous.ContainerIDs) == 0) ||
		!errors.As(cause, &fault) || fault.Code != "ENVIRONMENT_IDENTITY_UNKNOWN" {
		return old, cause
	}
	// Older daemons could journal an invalid manifest/environment pair. The
	// restart can be closed if the exact reviewed containers are still running
	// and the live routes match the previous snapshot.
	if err := d.VerifyServiceUpdate(ctx, old, plan); err != nil {
		return old, err
	}
	if err := e.Routes.Ensure(ctx, old); err != nil {
		return old, err
	}
	old.ServicePorts = next.ServicePorts
	j.Diagnostic = "The update's saved environment did not match its Compose configuration. Dockyard verified the previous service containers and routes. Retry the service update."
	return old, nil
}
