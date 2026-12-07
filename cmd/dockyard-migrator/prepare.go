package main

import (
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"runtime"
	"slices"
	"strings"

	"github.com/ziqx/ziqx-dockyard-service/internal/config"
	"github.com/ziqx/ziqx-dockyard-service/internal/migration/prepare"
	"github.com/ziqx/ziqx-dockyard-service/internal/model"
	"github.com/ziqx/ziqx-dockyard-service/internal/secure"
	"github.com/ziqx/ziqx-dockyard-service/internal/state"
)

type preparation struct {
	prepare.Selection
	operation, server, key, digest, release             string
	endpoint, archive, cluster, databaseHex, rowVersion string
	dbService, approval                                 string
	relation                                            uint
	offset, columnOffset                                int
}

func preparationFlags() *preparation {
	q := new(preparation)
	flag.StringVar(&q.operation, "operation", "", "desktop preparation operation")
	flag.StringVar(&q.server, "server", "", "expected local Dockyard server identity")
	flag.StringVar(&q.key, "key", "", "enrolled administrator key ID")
	flag.StringVar(&q.Source, "source", "", "source server ID")
	flag.StringVar(&q.Destination, "destination", "", "destination server ID")
	flag.StringVar(&q.Project, "project", "", "managed project ID")
	flag.StringVar(&q.Service, "service", "", "logical Compose service name")
	flag.StringVar(&q.digest, "digest", "", "expected configuration fingerprint")
	flag.StringVar(&q.release, "release", "", "expected active service release")
	flag.StringVar(&q.endpoint, "endpoint", "", "selected PostgreSQL endpoint")
	flag.StringVar(&q.archive, "archive", "", "staged PostgreSQL archive ID")
	flag.StringVar(&q.dbService, "db-service", "", "destination Compose database service")
	flag.StringVar(&q.approval, "approval", "", "reviewed database setup plan token")
	flag.StringVar(&q.cluster, "cluster", "", "expected destination PostgreSQL cluster")
	flag.StringVar(&q.databaseHex, "database-hex", "", "UTF-8 destination database name in hex")
	flag.StringVar(&q.rowVersion, "row-version", "", "row version on the selected page")
	flag.UintVar(&q.relation, "relation", 0, "selected relation OID")
	flag.IntVar(&q.offset, "offset", 0, "row page offset")
	flag.IntVar(&q.columnOffset, "column-offset", 0, "column page offset")
	return q
}

func (q preparation) run(path string, in io.Reader, out io.Writer) (err error) {
	// This protocol crosses SSH. Never return filesystem errors, file contents,
	// Compose diagnostics, credentials or an untrusted error string to Desktop.
	defer func() {
		var fault *model.Fault
		if err != nil && !errors.As(err, &fault) {
			err = model.Fail("MIGRATION_UNAVAILABLE")
		}
	}()
	if runtime.GOOS != "linux" || os.Geteuid() != 0 {
		return model.Fail("MIGRATION_HOST_UNSUPPORTED")
	}
	c, err := config.Load(path)
	if err != nil {
		return model.Fail("MIGRATION_CONFIG_UNAVAILABLE")
	}
	if c.ServerID != q.server {
		return model.Fail("MIGRATION_IDENTITY")
	}
	allowed := slices.ContainsFunc(c.Keys, func(k config.Key) bool {
		return k.ID == q.key && slices.Contains(k.Projects, "*") && slices.Contains(k.Scopes, "deploy.read") && slices.Contains(k.Scopes, "deploy.environment") && slices.Contains(k.Scopes, "compose.admin")
	})
	if !allowed {
		return model.Fail("MIGRATION_ACCESS_REQUIRED")
	}
	enc := json.NewEncoder(out)
	if strings.HasPrefix(q.operation, "db-") || strings.HasPrefix(q.operation, "browse-") || strings.HasPrefix(q.operation, "app-") {
		return q.databaseOperation(c, in, out)
	}
	if q.operation != "ready" && !q.Valid() {
		return model.Fail("MIGRATION_IDENTITY")
	}
	switch q.operation {
	case "volume-plan", "volume-scan", "volume-export", "volume-stage", "volume-verify":
		return q.volumeOperation(c, in, out)
	case "ready", "export", "fingerprint":
		db, err := state.OpenReadOnly(c.StateDir)
		if err != nil {
			return err
		}
		defer db.Close()
		if q.operation == "ready" {
			var one int
			if err = db.DB.QueryRow("SELECT COUNT(*) FROM (SELECT id FROM projects LIMIT 1)").Scan(&one); err != nil {
				return err
			}
			return enc.Encode(map[string]string{"state": "ready", "server": c.ServerID})
		}
		pack, err := prepare.Export(c, db, q.Selection)
		if err != nil {
			return err
		}
		if q.operation == "fingerprint" {
			return enc.Encode(pack.Receipt())
		}
		if q.digest == "" || q.digest != pack.Digest {
			return model.Fail("MIGRATION_SOURCE_CHANGED")
		}
		return enc.Encode(pack)
	case "stage":
		data, err := io.ReadAll(io.LimitReader(in, prepare.MaxWire+1))
		var pack prepare.Bundle
		if err != nil || len(data) > prepare.MaxWire || secure.Decode(data, &pack) != nil || pack.Digest != q.digest {
			return model.Fail("MIGRATION_VERIFY_FAILED")
		}
		result, err := prepare.Stage(c.StateDir, c.ServerID, q.Selection, &pack)
		if err != nil {
			return err
		}
		return enc.Encode(result)
	case "verify":
		result, err := prepare.Verify(c.StateDir, c.ServerID, q.Selection, q.digest)
		if err != nil {
			return err
		}
		return enc.Encode(result)
	default:
		return model.Fail("MIGRATION_REQUEST_INVALID")
	}
}
