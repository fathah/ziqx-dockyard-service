package pgcopy

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ziqx/ziqx-dockyard-service/internal/config"
	"github.com/ziqx/ziqx-dockyard-service/internal/migration/prepare"
	"github.com/ziqx/ziqx-dockyard-service/internal/model"
	"github.com/ziqx/ziqx-dockyard-service/internal/state"
)

// Exercise the same release, container discovery, stream and fresh-destination
// entry points as Desktop. All Docker resources are unique to this fixture.
func TestDockerMongoAndProjectFolder(t *testing.T) {
	if os.Getenv("DOCKYARD_TEST_MONGO") != "1" {
		t.Skip("requires local MongoDB 7 and the folder worker image")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 9*time.Minute)
	t.Cleanup(cancel)
	docker, err := exec.LookPath("docker")
	if err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) string {
		t.Helper()
		b, e := exec.CommandContext(ctx, docker, args...).CombinedOutput()
		if e != nil {
			t.Fatalf("docker %s: %v: %s", args[0], e, b)
		}
		return strings.TrimSpace(string(b))
	}
	nonce := make([]byte, 6)
	if _, err := rand.Read(nonce); err != nil {
		t.Fatal(err)
	}
	prefix := fmt.Sprintf("dy-mongo-%x", nonce)
	host := func(name string) Host {
		d := t.TempDir()
		os.Chmod(d, 0700)
		db, e := state.Open(d)
		if e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() { db.Close() })
		dc := t.TempDir()
		plugins := filepath.Join(dc, "cli-plugins")
		os.Mkdir(plugins, 0700)
		plugin := run("info", "--format", `{{range .ClientInfo.Plugins}}{{if eq .Name "compose"}}{{.Path}}{{end}}{{end}}`)
		if plugin != "" {
			if e = os.Symlink(plugin, filepath.Join(plugins, "docker-compose")); e != nil {
				t.Fatal(e)
			}
		}
		return Host{Config: config.Config{StateDir: d, ProjectsRoot: t.TempDir(), ServerID: name, DockerBinary: docker, DockerConfig: dc}, Store: db}
	}
	src, dst := host("old"), host("new")
	folder := prefix + "-target"
	sourceDir := filepath.Join(src.Config.ProjectsRoot, folder)
	targetDir := filepath.Join(dst.Config.ProjectsRoot, folder)
	write := func(name, content string) {
		t.Helper()
		p := filepath.Join(sourceDir, name)
		if err = os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(p, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	compose := "services:\n  web:\n    image: example/web\n    env_file: [.env.backend]\n  mongo:\n    image: mongo:7\n    environment:\n      MONGO_INITDB_ROOT_USERNAME: fixture\n      MONGO_INITDB_ROOT_PASSWORD: fixture-only\n    volumes: [mongo_data:/data/db]\nvolumes: {mongo_data: {}}\nconfigs: {proxy: {file: ./haproxy.cfg}}\nsecrets: {push: {file: ./secret.json}}\n"
	write("compose.yml", compose)
	write(".env", "")
	write(".env.backend", "FLAG=1\n")
	write("haproxy.cfg", "fixture proxy")
	write("secret.json", "fixture secret")
	write("uploads/nested/.hidden", "exact content")
	const image = "mongo:7"
	resolved, _ := json.Marshal(map[string]any{"services": map[string]any{"web": map[string]any{"image": "example/web"}, "mongo": map[string]any{"image": image, "environment": map[string]string{"MONGO_INITDB_ROOT_USERNAME": "fixture", "MONGO_INITDB_ROOT_PASSWORD": "fixture-only"}}}, "x-dockyard-source-sha256": fmt.Sprintf("%x", sha256.Sum256([]byte(compose))), "x-dockyard-env-sha256": fmt.Sprintf("%x", sha256.Sum256(nil))})
	release := model.Release{ID: "release-fixture", Compose: fmt.Sprintf("cmp-%x", sha256.Sum256(resolved)), Environment: "env-" + strings.Repeat("a", 32)}
	write(".dockyard/source/"+release.Compose+".yml", compose)
	write(".dockyard/compose/"+release.Compose+".yml", string(resolved))
	write(".dockyard/env/"+release.Environment+".env", "")
	project := model.Project{ID: "site", Mode: "compose", State: "running", AppID: "testapp", Environment: "production", Active: "blue", Slots: map[string]model.Release{"blue": release}, Adoption: &model.Adoption{SourceName: folder, ComposeProject: prefix + "-source", ConfigFiles: []string{filepath.Join(sourceDir, "compose.yml")}}}
	raw, _ := json.Marshal(project)
	if _, err = src.Store.DB.Exec("INSERT INTO projects(id,data) VALUES(?,?)", project.ID, raw); err != nil {
		t.Fatal(err)
	}
	q := MongoRequest{Selection: prepare.Selection{Source: "old", Destination: "new", Project: "site", Service: "web"}, Mongo: "mongo", SourceDB: "chat", TargetDB: "chat"}
	pack, err := prepare.Export(src.Config, src.Store, q.Selection)
	if err != nil {
		t.Fatal(err)
	}
	q.Digest = pack.Digest
	if _, err = prepare.Stage(dst.Config.StateDir, "new", q.Selection, pack); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{sourceDir, targetDir} {
		name := prefix + "-source"
		if dir == targetDir {
			name = folder
		}
		t.Cleanup(func() {
			if _, e := os.Stat(filepath.Join(dir, "compose.yml")); e == nil {
				run("compose", "-p", name, "-f", filepath.Join(dir, "compose.yml"), "down", "-v", "--remove-orphans")
			}
		})
	}
	run("compose", "-p", prefix+"-source", "-f", filepath.Join(sourceDir, "compose.yml"), "up", "--no-deps", "-d", "mongo")
	id := run("compose", "-p", prefix+"-source", "-f", filepath.Join(sourceDir, "compose.yml"), "ps", "-q", "mongo")
	shell := func(container, script string) {
		t.Helper()
		run("exec", container, "mongosh", "--quiet", "--username", "fixture", "--password", "fixture-only", "--authenticationDatabase", "admin", "--eval", script)
	}
	for i := 0; i < 70; i++ {
		_, err = src.MongoCatalog(ctx, q.pair(), "mongo")
		if err == nil {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	if err != nil {
		t.Fatal("source MongoDB did not become ready", err)
	}
	shell(id, `const d=db.getSiblingDB("chat");d.messages.insertMany([{_id:2,text:"one"},{_id:7,text:"two"}]);d.messages.createIndex({text:1},{unique:true});d.createCollection("empty");d.createView("visible","messages",[])`)
	t.Run("folder", func(t *testing.T) {
		if runtime.GOOS != "linux" {
			t.Skip("Docker Desktop file sharing cannot preserve Linux xattrs; the SSH fixture tests the folder copy on Ubuntu")
		}
		var data bytes.Buffer
		if err := src.FolderExport(ctx, q.Selection, release.ID, q.Digest, &data); err != nil {
			t.Fatal("export project folder", err)
		}
		if _, err := dst.FolderReceive(ctx, q.Selection, release.ID, q.Digest, bytes.NewReader(data.Bytes()[:len(data.Bytes())/2])); err == nil {
			t.Fatal("accepted partial folder")
		}
		rec, err := dst.FolderReceive(ctx, q.Selection, release.ID, q.Digest, bytes.NewReader(data.Bytes()))
		if err != nil {
			t.Fatal("receive folder", err)
		}
		if !rec.Installed {
			t.Fatalf("project folder was not installed: %+v", rec)
		}
		for _, name := range []string{".env.backend", "uploads/nested/.hidden", "secret.json", "haproxy.cfg"} {
			got, e := os.ReadFile(filepath.Join(rec.ProjectPath, name))
			orig, _ := os.ReadFile(filepath.Join(sourceDir, name))
			if e != nil || !bytes.Equal(got, orig) {
				t.Fatal(name, e)
			}
		}
		if _, e := os.Stat(filepath.Join(rec.Backup, ".dockyard/source", release.Compose+".yml")); e != nil {
			t.Fatal("original revisions missing", e)
		}
		if _, e := os.Stat(filepath.Join(rec.ProjectPath, ".dockyard")); !os.IsNotExist(e) {
			t.Fatal("source ownership installed")
		}
	})
	cat, err := src.MongoCatalog(ctx, q.pair(), q.Mongo)
	if err != nil || len(cat.Databases) != 1 || cat.Databases[0] != "chat" {
		t.Fatal("catalog", err, cat.Databases)
	}
	plan, err := dst.MongoPlan(ctx, q, cat.MongoOrigin)
	if err != nil || !plan.Create {
		t.Fatal("plan", err, plan)
	}
	var buf bytes.Buffer
	if err = src.MongoExport(ctx, q, id, &buf); err != nil {
		t.Fatal("dump", err)
	}
	if _, err = dst.MongoImport(ctx, q, plan.Token, bytes.NewReader(buf.Bytes()[:buf.Len()/2])); err == nil {
		t.Fatal("accepted truncated MongoDB archive")
	}
	result, err := dst.MongoImport(ctx, q, plan.Token, bytes.NewReader(buf.Bytes()))
	if err != nil {
		t.Fatal("restore", err)
	}
	if result.Documents != 2 || result.Collections != 3 || result.Indexes != 3 {
		t.Fatal("incorrect verification", result)
	}
	plan, err = dst.MongoPlan(ctx, q, cat.MongoOrigin)
	if err != nil || plan.Create {
		t.Fatal("existing target", err)
	}
	if _, err = dst.MongoImport(ctx, q, plan.Token, bytes.NewReader(buf.Bytes())); err != nil {
		t.Fatal("idempotent restore", err)
	}
	targetID := run("compose", "-p", folder, "-f", filepath.Join(targetDir, "compose.yml"), "ps", "-q", "mongo")
	shell(targetID, `db.getSiblingDB("chat").messages.insertOne({_id:21,text:"destination-only"})`)
	_, err = dst.MongoImport(ctx, q, plan.Token, bytes.NewReader(buf.Bytes()))
	dbFault(t, err, "MONGO_CONFLICT")
}
