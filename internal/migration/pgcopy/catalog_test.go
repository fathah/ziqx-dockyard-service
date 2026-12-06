package pgcopy

import (
	"errors"
	"testing"
)

func TestCatalogFailureClassifiesOnlyDatabaseSpecificRefusalsForFallback(t *testing.T) {
	for _, tc := range []struct{ message, code string }{
		{`FATAL:  database "postgres" does not exist`, "MAINTENANCE"},
		{`FATAL:  database "postgres" is not currently accepting connections`, "MAINTENANCE"},
		{`FATAL:  permission denied for database "postgres"`, "MAINTENANCE"},
		{`FATAL:  role "postgres" does not exist`, "AUTH"},
		{`FATAL:  Peer authentication failed for user "sensitive"`, "AUTH"},
		{`connection over socket "/var/run/postgresql/.s.PGSQL.5432" failed: No such file or directory`, "SOCKET"},
		{`ERROR: 42501: permission denied for function pg_control_system`, "CATALOG_ACCESS"},
		{`runuser: user postgres does not exist or the user entry does not contain all the required fields`, "HOST_ACCOUNT"},
		{`Error: You must install at least one postgresql-client-<version> package`, "CLIENT_MISSING"},
		{`private database text`, "CATALOG"},
	} {
		err := catalogFailure("postgres", tc.message, errors.New("private subprocess error"))
		dbFault(t, err, tc.code)
		if (err == maintenanceUnavailable) != (tc.code == "MAINTENANCE") {
			t.Fatalf("unexpected fallback for %q", tc.message)
		}
	}
}
