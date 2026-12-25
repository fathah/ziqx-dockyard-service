package api

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/ziqx/ziqx-dockyard-service/internal/auth"
	"github.com/ziqx/ziqx-dockyard-service/internal/model"
)

func TestInventoryRequiresHostWideAccessAndReadsOnlySQLite(t *testing.T) {
	a, d, r, send := apiFixture(t)
	if w := send("GET", "/v1/inventory", "", "deploy.read", "denied"); w.Code != 403 {
		t.Fatal("project-only key read host inventory", w.Code)
	}
	a.Engine.Config.Keys[0].Projects = []string{"*"}
	var err error
	a.Auth, err = auth.New(a.Engine.Config)
	if err != nil {
		t.Fatal(err)
	}
	v := model.Inventory{Projects: []model.ExistingProject{{ID: "existing-one", Name: "legacy", Environment: model.Production, Present: true, ComposeFiles: []string{"compose.yml"}, Services: []model.ExistingService{}, Warnings: []string{}}}, Sites: []model.ExistingSite{}, Warnings: []string{}, ReservedPorts: []int{3200}}
	if err := a.Engine.Store.SyncInventory(v, true, true, false); err != nil {
		t.Fatal(err)
	}
	w := send("GET", "/v1/inventory", "", "deploy.read", "read")
	var got model.Inventory
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil || len(got.Projects) != 1 || got.Projects[0].Managed || d.calls+r.calls != 0 {
		t.Fatal("inventory read touched adapters or lost data", w.Code, w.Body.String())
	}
	if w := send("GET", "/v1/inventory?scan=1", "", "deploy.read", "bad-query"); w.Code != 400 {
		t.Fatal("GET invoked a scan")
	}
}

func TestProcessSnapshotRequiresHostWideRead(t *testing.T) {
	a, _, _, send := apiFixture(t)
	calls := 0
	a.processes = func(context.Context) (model.ProcessSnapshot, error) {
		calls++
		return model.ProcessSnapshot{CPU: []model.ProcessUsage{{PID: 19, Name: "worker", CPUPercent: 12.5}}}, nil
	}
	if w := send("GET", "/v1/processes", "", "deploy.read", "project-only"); w.Code != 403 {
		t.Fatal(w.Code)
	}
	a.Engine.Config.Keys[0].Projects = []string{"*"}
	var err error
	a.Auth, err = auth.New(a.Engine.Config)
	if err != nil {
		t.Fatal(err)
	}
	if w := send("GET", "/v1/processes", "", "deploy.logs", "wrong-scope"); w.Code != 403 {
		t.Fatal(w.Code)
	}
	if w := send("GET", "/v1/processes?pid=19", "", "deploy.read", "bad-query"); w.Code != 400 || calls != 0 {
		t.Fatal("invalid request reached sampler", w.Code, calls)
	}
	w := send("GET", "/v1/processes", "", "deploy.read", "sample")
	var got model.ProcessSnapshot
	if w.Code != 200 || calls != 1 || json.Unmarshal(w.Body.Bytes(), &got) != nil || len(got.CPU) != 1 || got.CPU[0].CPUPercent != 12.5 {
		t.Fatal(w.Code, w.Body.String())
	}
	a.processes = func(context.Context) (model.ProcessSnapshot, error) {
		return model.ProcessSnapshot{}, errors.New("private detail")
	}
	w = send("GET", "/v1/processes", "", "deploy.read", "failed-scan")
	if w.Code != 503 || !strings.Contains(w.Body.String(), "PROCESS_STATS_UNAVAILABLE") || strings.Contains(w.Body.String(), "private detail") {
		t.Fatal(w.Code, w.Body.String())
	}
}
