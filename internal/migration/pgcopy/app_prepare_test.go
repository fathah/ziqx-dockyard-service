package pgcopy

import (
	"context"
	"encoding/json"
	"github.com/ziqx/ziqx-dockyard-service/internal/config"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestAppCreateDryRunScope(t *testing.T) {
	creating := `{"id":"Container shop-web-1","status":"Working","text":"Creating"}`
	created := `{"id":"Container shop-web-1","status":"Done","text":"Created"}`
	if !onlyAppCreate([]byte(creating+"\n"+created), "shop-web-1") {
		t.Fatal("single stopped container creation was refused")
	}
	for _, progress := range []string{
		"", creating, created + "\ninvalid",
		created + `{"id":"Container shop-db-1","status":"Done","text":"Created"}`,
		`{"id":"Network shop_default","status":"Done","text":"Removed"}` + created,
		`{"id":"Volume shop_data","status":"Working","text":"Creating"}` + created,
		created + `{"id":"Container shop-web-1","status":"Done","text":"Started"}`,
	} {
		if onlyAppCreate([]byte(progress), "shop-web-1") {
			t.Errorf("accepted out-of-scope or incomplete plan: %q", progress)
		}
	}
}

func TestAppWithUnpreparedStorageIsNotOffered(t *testing.T) {
	f := setupFiles{resolved: map[string]json.RawMessage{"app": json.RawMessage(`{"image":"app:release","environment":{}}`)}}
	service := map[string]json.RawMessage{"image": json.RawMessage(`"app:release"`)}
	if image, reason := reviewApp(f, "app", service); image != "app:release" || reason != "" {
		t.Fatal("empty environment should match omitted environment")
	}
	service["volumes"] = json.RawMessage(`[{"type":"volume","source":"files","target":"/uploads"}]`)
	if image, reason := reviewApp(f, "app", service); image != "" || reason != "storage" {
		t.Fatal("offered an app that requires an unprepared volume")
	}
}

func TestPreparedAppCanMatchTheSourceProjectEnv(t *testing.T) {
	docker, err := exec.LookPath("docker")
	if err != nil {
		t.Skip("Docker Compose CLI unavailable")
	}
	f := setupFiles{name: "test-app-env", file: "compose.yml", dir: t.TempDir(), stateDir: t.TempDir(), owner: sum("test-app"), files: map[string][]byte{
		".env":        []byte("APP_SETTING=fixture\n"),
		"compose.yml": []byte("services:\n  web:\n    image: example.invalid/shop:release\n    environment: {MODE: prod}\n  db:\n    image: postgres:17-alpine\n"),
	}, resolved: map[string]json.RawMessage{"web": json.RawMessage(`{"image":"example.invalid/shop:release","environment":{"MODE":"prod","APP_SETTING":"fixture"}}`)}}
	h := Host{Config: config.Config{DockerBinary: docker, DockerConfig: t.TempDir()}}
	// Use the installed CLI plugin with this fixture's empty Docker config.
	if plugin, e := exec.LookPath("docker-compose"); e == nil {
		plugins := filepath.Join(h.Config.DockerConfig, "cli-plugins")
		if err = os.Mkdir(plugins, 0700); err != nil {
			t.Fatal(err)
		}
		if err = os.Symlink(plugin, filepath.Join(plugins, "docker-compose")); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.docker(context.Background(), "compose", "version").Run(); err != nil {
		t.Skip("Docker Compose plugin unavailable")
	}
	if err := f.writeFiles(f.dir); err != nil {
		t.Fatal(err)
	}
	before, err := h.resolveSetup(context.Background(), f, f.dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, why := reviewApp(f, "web", before.Services["web"]); why != "environment" {
		t.Fatal("expected environment mismatch", why)
	}
	updated, image := h.reviewProjectEnv(context.Background(), f, "web", before)
	if len(updated) == 0 || image != "example.invalid/shop:release" {
		t.Fatal("matching verified .env was not offered")
	}
	if f.matchesAppCompose(updated) {
		t.Fatal("unapproved file accepted")
	}
	if err = os.WriteFile(f.appReceipt(), []byte(sum(f.files[f.file])+"\n"+sum(updated)), 0600); err != nil {
		t.Fatal(err)
	}
	if !f.matchesAppCompose(updated) || f.matchesAppCompose(append(updated, '#')) {
		t.Fatal("approved file binding incorrect")
	}
	f.resolved["web"] = json.RawMessage(`{"image":"example.invalid/shop:release","environment":{"MODE":"wrong"}}`)
	if data, _ := h.reviewProjectEnv(context.Background(), f, "web", before); data != nil {
		t.Fatal("mismatched source values accepted")
	}
}
