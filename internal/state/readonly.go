package state

import (
	"database/sql"
	"net/url"
	"path/filepath"

	"github.com/ziqx/ziqx-dockyard-service/internal/secure"
)

// OpenReadOnly reads the current WAL-backed state without running migrations.
func OpenReadOnly(dir string) (*Store, error) {
	path := filepath.Join(dir, "state.db")
	if err := secure.Check(path, true); err != nil {
		return nil, err
	}
	u := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&_query_only=true&_busy_timeout=5000"}
	db, err := sql.Open("sqlite3", u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return &Store{DB: db, dir: dir}, nil
}
