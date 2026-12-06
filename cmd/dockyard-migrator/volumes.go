package main

import (
	"context"
	"encoding/json"
	"io"
	"os/signal"
	"syscall"
	"time"

	"github.com/ziqx/ziqx-dockyard-service/internal/config"
	"github.com/ziqx/ziqx-dockyard-service/internal/migration/volumes"
	"github.com/ziqx/ziqx-dockyard-service/internal/model"
	"github.com/ziqx/ziqx-dockyard-service/internal/process"
	"github.com/ziqx/ziqx-dockyard-service/internal/runtime"
	"github.com/ziqx/ziqx-dockyard-service/internal/state"
)

func (q preparation) volumeOperation(c config.Config, in io.Reader, out io.Writer) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGHUP, syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	req := volumes.Request{Selection: q.Selection, Release: q.release}
	if q.release == "" || len(q.release) > 128 {
		return model.Fail("MIGRATION_REQUEST_INVALID")
	}
	switch q.operation {
	case "volume-stage", "volume-verify":
		return volumes.Destination(ctx, c, req, q.digest, in, out, q.operation == "volume-stage")
	case "volume-plan", "volume-scan", "volume-export":
		db, err := state.OpenReadOnly(c.StateDir)
		if err != nil {
			return err
		}
		defer db.Close()
		d := runtime.Docker{Config: c, Store: db, Runner: process.Exec{Timeout: time.Duration(c.CommandSeconds) * time.Second, Limit: 8 << 20, DockerConfig: c.DockerConfig}}
		if q.operation == "volume-plan" {
			plan, err := volumes.Inventory(ctx, d, req)
			if err != nil {
				return err
			}
			return json.NewEncoder(out).Encode(plan)
		}
		return volumes.Source(ctx, d, req, q.digest, out, q.operation == "volume-export")
	default:
		return model.Fail("MIGRATION_REQUEST_INVALID")
	}
}
