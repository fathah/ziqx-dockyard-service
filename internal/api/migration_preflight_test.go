package api

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ziqx/ziqx-dockyard-service/internal/auth"
	"github.com/ziqx/ziqx-dockyard-service/internal/migration"
	"github.com/ziqx/ziqx-dockyard-service/internal/model"
	"github.com/ziqx/ziqx-dockyard-service/internal/runtime"
)

type migrationDockerStub struct {
	*dockerStub
	inspections int
}

func (d *migrationDockerStub) MigrationMounts(context.Context, model.Project) ([]runtime.MigrationMount, error) {
	d.inspections++
	return []runtime.MigrationMount{{Service: "app", Type: "volume", Volume: "demo-data", Destination: "/data", Writable: true}}, nil
}

func TestCrossServerPreflightRequiresServerWideAdministration(t *testing.T) {
	a, docker, routes, send := apiFixture(t)
	inspector := &migrationDockerStub{dockerStub: docker}
	a.Engine.Docker = inspector
	sourcePath := "/v1/migration/source/demo"
	targetPath := "/v1/migration/destination/demo"
	if w := send("GET", targetPath, "", "deploy.read", "target-project-key"); w.Code != 403 {
		t.Fatalf("project-scoped credential read destination inventory: %d", w.Code)
	}
	key := &a.Engine.Config.Keys[0]
	key.Projects = []string{"*"}
	var err error
	a.Auth, err = auth.New(a.Engine.Config)
	if err != nil {
		t.Fatal(err)
	}
	if w := send("GET", sourcePath, "", "deploy.read", "source-no-compose"); w.Code != 403 || !strings.Contains(w.Body.String(), "COMPOSE_ACCESS_REQUIRED") {
		t.Fatalf("credential without Compose grant read source: %d", w.Code)
	}
	key.Scopes = append(key.Scopes, "compose.admin")
	a.Auth, err = auth.New(a.Engine.Config)
	if err != nil {
		t.Fatal(err)
	}
	if w := send("GET", sourcePath, "", "deploy.read", "source-not-found"); w.Code != 404 {
		t.Fatalf("missing source returned %d", w.Code)
	}
	p := model.Project{ID: "demo", AppID: "demo", Environment: model.Production, Mode: "compose", Domains: []string{"demo.example.com"}, State: "running", Active: "blue", Slots: map[string]model.Release{"blue": {ID: "release-active"}}}
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Engine.Store.DB.Exec("INSERT INTO projects(id,data) VALUES(?,?)", p.ID, b); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(a.Engine.Config.ProjectsRoot, p.ID), 0700); err != nil {
		t.Fatal(err)
	}
	w := send("GET", sourcePath, "", "deploy.read", "source-preview")
	var source migration.Source
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &source) != nil || source.Release != "release-active" || len(source.Mounts) != 1 || source.Blocker != "" || inspector.inspections != 1 {
		t.Fatalf("unexpected source report: %d %s", w.Code, w.Body.String())
	}
	w = send("GET", targetPath, "", "deploy.read", "target-preview")
	var destination migration.Destination
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &destination) != nil || !destination.FolderExists || len(destination.Projects) != 1 {
		t.Fatalf("unexpected destination report: %d %s", w.Code, w.Body.String())
	}
	if w := send("GET", sourcePath+"?include=secrets", "", "deploy.read", "source-query"); w.Code != 400 {
		t.Fatalf("request with unknown query accepted: %d", w.Code)
	}
	w = send("POST", sourcePath, "{}", "deploy.read", "source-write")
	if w.Code < 400 || docker.calls != 0 || routes.calls != 0 || inspector.inspections != 1 {
		t.Fatalf("preflight accepted a mutation or changed a service: %d", w.Code)
	}
}

func TestCrossServerPreflightRejectsSourceSymlink(t *testing.T) {
	a, docker, _, send := apiFixture(t)
	inspector := &migrationDockerStub{dockerStub: docker}
	a.Engine.Docker = inspector
	key := &a.Engine.Config.Keys[0]
	key.Projects = []string{"*"}
	key.Scopes = append(key.Scopes, "compose.admin")
	var err error
	a.Auth, err = auth.New(a.Engine.Config)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Engine.Store.DB.Exec("INSERT INTO projects(id,data) VALUES('demo',?)", `{"id":"demo"}`); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(a.Engine.Config.ProjectsRoot, "demo")); err != nil {
		t.Fatal(err)
	}
	w := send("GET", "/v1/migration/source/demo", "", "deploy.read", "source-symlink")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "MIGRATION_FOLDER_UNAVAILABLE") || inspector.inspections != 0 {
		t.Fatalf("preflight followed a source symlink: %d %s", w.Code, w.Body.String())
	}
}
