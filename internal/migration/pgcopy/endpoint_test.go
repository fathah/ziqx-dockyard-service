package pgcopy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ziqx/ziqx-dockyard-service/internal/config"
	"github.com/ziqx/ziqx-dockyard-service/internal/model"
	"github.com/ziqx/ziqx-dockyard-service/internal/state"
)

// Registered Dockyard projects run a sealed Compose revision. An unrelated
// stack in the very same directory must never appear in the destination picker.
func TestRegisteredDestinationPinsCompose(t *testing.T) {
	stateDir := t.TempDir()
	if err := os.Chmod(stateDir, 0700); err != nil {
		t.Fatal(err)
	}
	db, err := state.Open(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	root := t.TempDir()
	h := Host{Config: config.Config{ServerID: "new", StateDir: stateDir, ProjectsRoot: root}, Store: db}
	work := filepath.Join(root, "site")
	revisions := filepath.Join(work, "compose")
	if err = os.MkdirAll(revisions, 0700); err != nil {
		t.Fatal(err)
	}
	envHash := sha256.Sum256(nil)
	env := "env-" + strings.Repeat("e", 32)
	if err = os.Mkdir(filepath.Join(work, "env"), 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(work, "env", env+".env"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	body := []byte(`{"services":{"database":{"image":"postgres:16"}},"x-dockyard-env-sha256":"` + hex.EncodeToString(envHash[:]) + `"}`)
	hash := sha256.Sum256(body)
	rev := "cmp-" + hex.EncodeToString(hash[:])
	file := filepath.Join(revisions, rev+".yml")
	if err = os.WriteFile(file, body, 0600); err != nil {
		t.Fatal(err)
	}
	p := model.Project{ID: "site", Mode: "compose", State: "running", AppID: "app", Environment: "production", Active: "blue", Slots: map[string]model.Release{"blue": {Compose: rev, Environment: env}}}
	raw, _ := json.Marshal(p)
	if _, err = db.DB.Exec("INSERT INTO projects(id,data) VALUES(?,?)", p.ID, raw); err != nil {
		t.Fatal(err)
	}
	containers := []container{}
	ids := []string{}
	add := func(char, stack, owner, path string) {
		id := strings.Repeat(char, 64)
		ids = append(ids, id)
		containers = append(containers, container{ID: id, Name: "/" + stack, Image: "postgres:16", Labels: map[string]string{
			"com.docker.compose.service": "database", "com.docker.compose.project": stack,
			"com.docker.compose.project.working_dir": work, "com.docker.compose.project.config_files": path,
			"io.ziqx.dockyard.server": "new", "io.ziqx.dockyard.project": owner,
		}})
	}
	add("a", "dy-new-site-blue", "site", file)
	add("b", "different-project", "site", file)
	add("c", "dy-new-site-blue", "other", file)
	add("d", "dy-new-site-blue", "site", filepath.Join(work, "other-compose.yml"))
	folder := t.TempDir()
	h.Config.DockerBinary = filepath.Join(folder, "docker")
	// Compose reports the surviving dependency by ID. Its creation-time
	// config label still points at a previous revision.
	live, _ := json.Marshal([]any{map[string]any{
		"Id": ids[3], "State": map[string]bool{"Running": true},
		"Config": map[string]any{"Labels": containers[3].Labels},
	}})
	script := "#!/bin/sh\ncase $1 in\ncompose) echo '" + ids[3] + "' ;;\nps) echo '" + strings.Join(ids, " ") + "' ;;\ninspect) if [ \"$4\" != --format ]; then echo '" + string(live) + "'; exit; fi\ncat <<'DATA'\n"
	for _, c := range containers {
		raw, _ := json.Marshal(c)
		script += string(raw) + "\n"
	}
	script += "DATA\n;;\n*) exit 1;;\nesac\n"
	if err = os.WriteFile(h.Config.DockerBinary, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	a := Header{Selection: Selection{"old", "new", "site"}, ProjectIdentity: ProjectIdentity{Folder: "site", ComposeFile: "compose.yml", App: "app", Environment: "production"}}
	list, err := h.targets(context.Background(), a)
	if err != nil || len(list) != 1 || list[0].ID != "docker-"+ids[0] {
		t.Fatalf("unexpected destination Compose services: %+v %v", list, err)
	}
	scoped, err := h.ForProject(context.Background(), p.ID)
	if err != nil {
		t.Fatal(err)
	}
	instances, err := scoped.Instances(context.Background())
	if err != nil || len(instances) != 1 || instances[0].ID != "docker-"+ids[3] {
		t.Fatal("project browser included unrelated database", err)
	}
	sources, err := h.Sources(context.Background(), Selection{"new", "old", p.ID})
	if err != nil || len(sources) != 1 || sources[0].ID != "docker-"+ids[3] {
		t.Fatalf("migration missed the running dependency: %+v, %v", sources, err)
	}
	if _, err = scoped.instance(context.Background(), "docker-"+ids[1]); err == nil {
		t.Fatal("a direct request could browse a different stack")
	}
	if _, err = scoped.instance(context.Background(), "host-5432"); err == nil {
		t.Fatal("offered unlinked shared PostgreSQL")
	}
	a.ProjectIdentity.App = "unrelated"
	_, err = h.targets(context.Background(), a)
	dbFault(t, err, "PROJECT")
}

func TestContainerDiscoveryRetriesAfterUnrelatedExit(t *testing.T) {
	dir := t.TempDir()
	selected := strings.Repeat("a", 64)
	exited := strings.Repeat("b", 64)
	bin := filepath.Join(dir, "docker")
	script := `#!/bin/sh
case "$1" in
ps)
  if [ -e "$DOCKER_CONFIG/exited" ]; then echo "$SELECTED"; else echo "$SELECTED $EXITED"; fi
  ;;
inspect)
  if [ ! -e "$DOCKER_CONFIG/exited" ]; then touch "$DOCKER_CONFIG/exited"; exit 1; fi
  for id in "$@"; do [ "$id" != "$EXITED" ] || exit 1; done
  printf '{"ID":"%s","Name":"/app-db","Image":"postgres:16"}\n' "$SELECTED"
  ;;
*) exit 1 ;;
esac
`
	script = strings.ReplaceAll(strings.ReplaceAll(script, "$SELECTED", selected), "$EXITED", exited)
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	h := Host{Config: config.Config{DockerBinary: bin, DockerConfig: dir}}
	items, err := h.containers(context.Background())
	if err != nil || len(items) != 1 || items[0].ID != selected {
		t.Fatalf("fresh inventory = %+v, %v", items, err)
	}
}

func TestSharedDatabaseNeedsAnExplicitProjectConnection(t *testing.T) {
	service := container{NetworkMode: "bridge", Env: []string{
		"DATABASE_URL=postgresql://app:test@host.docker.internal:5433/owned",
		"DB_HOST=localhost", "DB_NAME=other",
		"POSTGRESQL_URL=postgresql://app@test.invalid/external",
	}}
	links := localConnections(service, nil)
	if len(links) != 1 || links[0] != (databaseLink{"5433", "owned"}) {
		t.Fatalf("unexpected links: %v", links)
	}
	service.NetworkMode = "host"
	if links = localConnections(service, nil); len(links) != 2 {
		t.Fatal("missing verified host-network link")
	}
}
