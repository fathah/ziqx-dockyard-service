package api

import (
	"database/sql"
	"errors"
	"net/http"

	"github.com/ziqx/ziqx-dockyard-service/internal/auth"
	"github.com/ziqx/ziqx-dockyard-service/internal/config"
	"github.com/ziqx/ziqx-dockyard-service/internal/migration"
)

func (a *API) migrationPreflight(w http.ResponseWriter, r *http.Request, p auth.Principal, role, name string) {
	if !require(w, p, "deploy.read", "") || !a.nativeAuthority(w, p) {
		return
	}
	if _, err := query(r); err != nil || !config.ID.MatchString(name) {
		problem(w, 400, "REQUEST_INVALID", p.RequestID)
		return
	}
	e := a.Engine
	if role == "destination" {
		report, err := migration.InspectDestination(e.Config, e.Store, name)
		if err != nil {
			problem(w, 503, "MIGRATION_INSPECTION_UNAVAILABLE", p.RequestID)
			return
		}
		write(w, 200, report)
		return
	}
	inspector, ok := e.Docker.(migration.MountInspector)
	if !ok {
		problem(w, 503, "MIGRATION_INSPECTION_UNAVAILABLE", p.RequestID)
		return
	}
	report, err := migration.InspectSource(r.Context(), e.Config, e.Store, inspector, name)
	if errors.Is(err, sql.ErrNoRows) {
		problem(w, 404, "PROJECT_NOT_FOUND", p.RequestID)
		return
	}
	if err != nil {
		problem(w, 503, "MIGRATION_INSPECTION_UNAVAILABLE", p.RequestID)
		return
	}
	write(w, 200, report)
}
