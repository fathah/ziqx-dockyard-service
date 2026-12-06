package pgcopy

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"strings"
)

// postgres is a conventional database and can be renamed or closed while the
// cluster still serves applications. Only a database-specific refusal permits
// retrying through template1, with the same socket, role and read-only policy.
var maintenanceUnavailable = fail("MAINTENANCE")

const catalogQuery = `\set VERBOSITY verbose
SELECT json_build_object(` + clusterFields + `, 'databases', (
 SELECT coalesce(json_agg(json_build_object('name',datname,'oid',oid::bigint)
 ORDER BY datname::text COLLATE "C"), '[]') FROM pg_database WHERE datallowconn AND NOT datistemplate
));
`

func (h Host) readCatalog(ctx context.Context, e Endpoint, db string) (Catalog, error) {
	cmd, err := h.psql(ctx, e, db, true)
	if err != nil {
		return Catalog{}, err
	}
	rows, diagnostic := bounded{limit: 4 << 20}, bounded{limit: 8 << 10}
	cmd.Stdout, cmd.Stderr = &rows, &diagnostic
	cmd.Stdin = strings.NewReader(catalogQuery)
	if err = cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return Catalog{}, fail("CATALOG_TIMEOUT")
		}
		return Catalog{}, catalogFailure(db, diagnostic.b.String(), err)
	}
	var result Catalog
	if json.Unmarshal(rows.b.Bytes(), &result) != nil || !numberRX.MatchString(result.ID) || result.Version <= 0 || result.Databases == nil {
		return Catalog{}, fail("CATALOG")
	}
	if result.Version < 120000 {
		return Catalog{}, fail("VERSION")
	}
	return result, nil
}

// Return only fixed codes. PostgreSQL, PAM and container stderr can include
// database names, connection details and credentials.
func catalogFailure(db, diagnostic string, err error) error {
	msg := strings.ToLower(diagnostic)
	database := `database "` + db + `"`
	switch {
	case strings.Contains(msg, database+" does not exist"),
		strings.Contains(msg, database+" is not currently accepting connections"),
		strings.Contains(msg, "permission denied for "+database):
		return maintenanceUnavailable
	case strings.Contains(msg, "user postgres does not exist"), strings.Contains(msg, "unknown user postgres"):
		return fail("HOST_ACCOUNT")
	case errors.Is(err, os.ErrNotExist), strings.Contains(msg, "psql: not found"),
		strings.Contains(msg, "/usr/bin/psql") && strings.Contains(msg, "no such file"),
		strings.Contains(msg, "postgresql-client-<version>"):
		return fail("CLIENT_MISSING")
	case strings.Contains(msg, "authentication failed"), strings.Contains(msg, "no password supplied"),
		strings.Contains(msg, "pg_hba.conf"), strings.Contains(msg, "fatal:") && strings.Contains(msg, "role ") && strings.Contains(msg, "does not exist"):
		return fail("AUTH")
	case strings.Contains(msg, "connection refused"), strings.Contains(msg, "server is starting up"),
		strings.Contains(msg, "system is starting up"), strings.Contains(msg, "system is shutting down"),
		strings.Contains(msg, "socket") && (strings.Contains(msg, "no such file") || strings.Contains(msg, "permission denied")):
		return fail("SOCKET")
	case strings.Contains(msg, "42501:") || strings.Contains(msg, "permission denied for function pg_control_system"):
		return fail("CATALOG_ACCESS")
	case strings.Contains(msg, "function pg_control_system() does not exist"):
		return fail("CLUSTER_ID")
	}
	var status *exec.ExitError
	if errors.As(err, &status) && status.ExitCode() == 2 {
		return fail("CONNECT")
	}
	return fail("CATALOG")
}
