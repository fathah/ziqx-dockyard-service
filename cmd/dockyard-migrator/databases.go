package main

import (
	"context"
	"encoding/json"
	"io"
	"os/signal"
	"strings"
	"syscall"

	"github.com/ziqx/ziqx-dockyard-service/internal/config"
	"github.com/ziqx/ziqx-dockyard-service/internal/migration/pgcopy"
	"github.com/ziqx/ziqx-dockyard-service/internal/model"
	"github.com/ziqx/ziqx-dockyard-service/internal/state"
)

func (q preparation) databaseOperation(c config.Config, in io.Reader, out io.Writer) error {
	s := pgcopy.Selection{Source: q.Source, Destination: q.Destination, Project: q.Project}
	localApp := q.operation == "app-plan" || q.operation == "app-prepare"
	if !strings.HasPrefix(q.operation, "browse-") && !localApp && !s.Valid() {
		return model.Fail("MIGRATION_IDENTITY")
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGHUP, syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	db, err := state.OpenReadOnly(c.StateDir)
	if err != nil {
		return err
	}
	defer db.Close()
	host := pgcopy.Host{Config: c, Store: db}
	if closer, ok := in.(io.Closer); ok {
		cancelRead := context.AfterFunc(ctx, func() { _ = closer.Close() })
		defer cancelRead()
	}
	if view, ok := strings.CutPrefix(q.operation, "browse-project-"); ok {
		host, err = host.ForProject(ctx, q.Project)
		if err != nil {
			return err
		}
		q.operation = "browse-" + view
	}
	var result any
	if strings.HasPrefix(q.operation, "db-cut-") {
		switch q.operation {
		case "db-cut-control", "db-cut-status":
			return host.CutControl(s, in, out, q.operation == "db-cut-status")
		case "db-cut-target":
			name, x := pgcopy.DecodeName(q.databaseHex)
			if x != nil {
				return x
			}
			b, x := host.CutBinding(ctx, s, pgcopy.SyncTarget{Dump: q.archive, Endpoint: q.endpoint, Cluster: q.cluster, Database: name})
			if x != nil {
				return x
			}
			return json.NewEncoder(out).Encode(b)
		default:
			return host.CutOperation(ctx, s, strings.TrimPrefix(q.operation, "db-cut-"), in, out)
		}
	}
	switch q.operation {
	case "db-folder-config":
		result, err = host.FolderConfiguration(q.Selection, q.release)
	case "db-folder-scan":
		result, err = host.FolderScan(ctx, q.Selection, q.release, q.digest)
	case "db-folder-verify":
		var snap pgcopy.FolderSnapshot
		if err = json.NewDecoder(io.LimitReader(in, 16384)).Decode(&snap); err == nil {
			result, err = host.FolderVerify(ctx, q.Selection, q.release, q.digest, snap)
		}
	case "db-folder-export":
		return host.FolderExport(ctx, q.Selection, q.release, q.digest, out)
	case "db-folder-stage":
		result, err = host.FolderReceive(ctx, q.Selection, q.release, q.digest, in)
	case "db-mongo-catalog":
		result, err = host.MongoCatalog(ctx, s, q.dbService)
	case "db-mongo-plan", "db-mongo-export", "db-mongo-import":
		sourceName, e := pgcopy.DecodeName(q.databaseHex)
		if e != nil {
			return e
		}
		targetName, e := pgcopy.DecodeName(q.endpoint)
		if e != nil {
			return e
		}
		request := pgcopy.MongoRequest{Selection: q.Selection, Digest: q.digest, Mongo: q.dbService, SourceDB: sourceName, TargetDB: targetName}
		switch q.operation {
		case "db-mongo-export":
			return host.MongoExport(ctx, request, q.approval, out)
		case "db-mongo-plan":
			o, e := pgcopy.ReadMongoOrigin(in)
			if e != nil {
				return e
			}
			result, err = host.MongoPlan(ctx, request, o)
		case "db-mongo-import":
			result, err = host.MongoImport(ctx, request, q.approval, in)
		}
	case "app-plan":
		result, err = host.PrepareApp(ctx, q.Project, "")
	case "app-prepare":
		if len(q.approval) != 64 || strings.Trim(q.approval, "0123456789abcdef") != "" {
			return model.Fail("MIGRATION_REQUEST_INVALID")
		}
		result, err = host.PrepareApp(ctx, q.Project, q.approval)
	case "browse-backup":
		return host.Backup(ctx, q.endpoint, q.digest, out)
	case "browse-instances":
		result, err = host.Instances(ctx)
	case "browse-catalog":
		result, err = host.BrowseCatalog(ctx, q.endpoint)
	case "browse-tables":
		result, err = host.BrowseTables(ctx, q.endpoint, q.digest)
	case "browse-rows", "browse-cell":
		if q.relation > 4294967295 {
			return model.Fail("MIGRATION_DB_SELECTION")
		}
		if q.operation == "browse-cell" {
			result, err = host.BrowseCell(ctx, q.endpoint, q.digest, uint32(q.relation), q.rowVersion, q.columnOffset, q.offset)
		} else {
			result, err = host.BrowseRows(ctx, q.endpoint, q.digest, uint32(q.relation), q.offset, q.columnOffset)
		}
	case "db-sync-export", "db-sync-check":
		plan, readErr := pgcopy.ReadPlan(in)
		if readErr != nil {
			return readErr
		}
		if q.operation == "db-sync-export" {
			return host.SyncExport(ctx, s, plan, out)
		}
		result, err = host.SyncCheck(ctx, s, plan)
	case "db-sync-plan", "db-sync-apply":
		name, decodeErr := pgcopy.DecodeName(q.databaseHex)
		if decodeErr != nil {
			return decodeErr
		}
		target := pgcopy.SyncTarget{Dump: q.archive, Endpoint: q.endpoint, Cluster: q.cluster, Database: name}
		if q.operation == "db-sync-plan" {
			result, err = host.PlanSync(ctx, s, target)
		} else {
			result, err = host.ApplySync(ctx, s, target, in)
		}
	case "db-sources":
		result, err = host.Sources(ctx, s)
	case "db-catalog":
		result, err = host.Catalog(ctx, s, q.endpoint)
	case "db-export":
		return host.Export(ctx, s, q.endpoint, q.digest, out)
	case "db-stage":
		result, err = host.Stage(ctx, s, q.endpoint, q.digest, in)
	case "db-dumps":
		result, err = host.Archives(s)
	case "db-targets":
		result, err = host.DestinationEndpoints(ctx, s, q.archive)
	case "db-setup-plan":
		result, err = host.SetupPlan(ctx, s, q.archive, q.Service, q.digest)
	case "db-setup-apply":
		result, err = host.SetupDatabase(ctx, s, q.archive, q.Service, q.digest, q.dbService, q.approval)
	case "db-restore":
		name, decodeErr := pgcopy.DecodeName(q.databaseHex)
		if decodeErr != nil {
			return decodeErr
		}
		result, err = host.Restore(ctx, s, q.archive, q.endpoint, q.cluster, name)
	default:
		return model.Fail("MIGRATION_REQUEST_INVALID")
	}
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(result)
}
