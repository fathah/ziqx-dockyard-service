package volumes

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ziqx/ziqx-dockyard-service/internal/config"
	"github.com/ziqx/ziqx-dockyard-service/internal/migration/prepare"
	"github.com/ziqx/ziqx-dockyard-service/internal/model"
	"github.com/ziqx/ziqx-dockyard-service/internal/process"
	"github.com/ziqx/ziqx-dockyard-service/internal/runtime"
	"github.com/ziqx/ziqx-dockyard-service/internal/state"
)

// Opt-in rehearsal against local Docker. All workload and stage objects belong
// to this unique fixture. The two enrollments use separate Dockyard state roots.
func TestDockerVolumeMigration(t *testing.T) {
	if os.Getenv("DOCKYARD_TEST_LOCAL_VOLUMES") != "1" {
		t.Skip("requires local Docker and the pinned worker and PostgreSQL test images")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	docker, err := exec.LookPath("docker")
	if err != nil {
		t.Fatal(err)
	}
	random, err := newLocation(Snapshot{})
	if err != nil {
		t.Fatal(err)
	}
	id := "voltest-" + random.Nonce[:12]
	ns := "dy-" + id + "-site-blue"
	src := config.Config{ServerID: id, DockerBinary: docker, DockerConfig: t.TempDir(), StateDir: t.TempDir(), ProjectsRoot: t.TempDir(), CommandSeconds: 30}
	dst := src
	dst.ServerID = "target"
	dst.StateDir = t.TempDir()
	e := engine{src}
	command := func(args ...string) string {
		t.Helper()
		var output bytes.Buffer
		if err := e.command(ctx, nil, &output, args...); err != nil {
			t.Fatalf("Docker %s: %v", args[0], err)
		}
		return strings.TrimSpace(output.String())
	}
	deferCommand := func(args ...string) {
		t.Cleanup(func() {
			if _, err := e.output(context.Background(), args...); err != nil {
				t.Errorf("fixture cleanup %s failed: %v", args[0], err)
			}
		})
	}
	makeVolume := func(key string) string {
		name := ns + "_" + key
		command("volume", "create", "--label", "com.docker.compose.project="+ns, "--label", "com.docker.compose.volume="+key, name)
		deferCommand("volume", "rm", name)
		return name
	}
	data, dbName, shared := makeVolume("files"), makeVolume("postgresdb"), makeVolume("shared")
	app, dbNameContainer := id+"-web", id+"-db"
	run := func(name, service string, mounts ...string) string {
		args := []string{"run", "-d", "--name", name, "--network=none", "--read-only", "--label", "io.ziqx.dockyard.server=" + id, "--label", "io.ziqx.dockyard.project=site", "--label", "com.docker.compose.project=" + ns, "--label", "com.docker.compose.service=" + service}
		for _, m := range mounts {
			args = append(args, "--mount", "type=volume,volume-nocopy,"+m)
		}
		if service == "postgresdb" {
			const postgresImage = "postgres:16-alpine@sha256:aa6cb33cf4c19c765cefcf48d96176258800870a9a1e930ad126200f9d825139"
			args = append(args, "--tmpfs", "/var/run/postgresql", "--tmpfs", "/tmp", "-e", "POSTGRES_PASSWORD=local-volume-fixture", postgresImage)
		} else {
			args = append(args, image, "sleep", "600")
		}
		out := command(args...)
		deferCommand("rm", "-f", name)
		return out
	}
	run(app, "web", "src="+data+",dst=/files", "src="+shared+",dst=/shared")
	run(dbNameContainer, "postgresdb", "src="+dbName+",dst=/var/lib/postgresql/data", "src="+shared+",dst=/shared")
	started := func(name string) string {
		return command("inspect", "--format", "{{.Id}} {{.State.Running}} {{.State.StartedAt}}", name)
	}
	appStart, dbStart := started(app), started(dbNameContainer)
	ready := false
	for i := 0; i < 100; i++ {
		if command("exec", dbNameContainer, "cat", "/proc/1/comm") == "postgres" && e.command(ctx, nil, io.Discard, "exec", dbNameContainer, "pg_isready", "-q", "-U", "postgres") == nil {
			ready = true
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if !ready {
		t.Fatal("disposable PostgreSQL did not start")
	}
	query := func(sql string) string {
		return command("exec", dbNameContainer, "psql", "-XAtq", "-v", "ON_ERROR_STOP=1", "-U", "postgres", "-c", sql)
	}
	query("CREATE TABLE migration_probe(label text PRIMARY KEY)")
	query("INSERT INTO migration_probe VALUES ('before')")
	pgStart := query("SELECT pg_postmaster_start_time()")
	command("exec", app, "python", "-c", `import os
os.chdir('/files')
os.mkdir('empty')
with open('.binary','wb') as f: f.write(bytes(range(256))*56000)
os.link('.binary','hardlink')
os.symlink('/inert/target','symlink')
os.chmod('.binary',0o640)
os.chown('.binary',1234,2345)
os.setxattr('.binary','user.fixture',b'value')
`)
	if err := os.Chmod(src.StateDir, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := state.Open(src.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	sha := func(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }
	var doc map[string]any
	if err = json.Unmarshal([]byte(`{"services":{"web":{"volumes":[{"type":"volume","source":"files","target":"/files"},{"type":"volume","source":"shared","target":"/shared"}]},"postgresdb":{"volumes":[{"type":"volume","source":"postgresdb","target":"/var/lib/postgresql/data"},{"type":"volume","source":"shared","target":"/shared"}]}},"volumes":{"files":{},"shared":{},"postgresdb":{}}}`), &doc); err != nil {
		t.Fatal(err)
	}
	doc["x-dockyard-env-sha256"] = sha(nil)
	manifest, _ := json.Marshal(doc)
	release := model.Release{ID: "r1", Compose: "cmp-" + sha(manifest), Environment: "env-" + strings.Repeat("a", 32)}
	p := model.Project{ID: "site", Mode: "compose", State: "running", Active: "blue", Slots: map[string]model.Release{"blue": release}}
	dir := runtime.ProjectDirectory(src, p)
	for file, data := range map[string][]byte{"compose/" + release.Compose + ".yml": manifest, "env/" + release.Environment + ".env": {}} {
		path := filepath.Join(dir, file)
		if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	project, _ := json.Marshal(p)
	if _, err = store.DB.Exec("INSERT INTO projects(id,data) VALUES(?,?)", p.ID, project); err != nil {
		t.Fatal(err)
	}
	d := runtime.Docker{Config: src, Store: store, Runner: process.Exec{DockerConfig: src.DockerConfig, Timeout: time.Minute, Limit: 8 << 20}}
	q := Request{prepare.Selection{Source: id, Destination: dst.ServerID, Project: p.ID, Service: "web"}, release.ID}
	if _, err := e.consumers(ctx); err != nil {
		t.Fatalf("Docker consumer inventory: %v", err)
	}
	if _, _, _, err := d.MigrationService(ctx, p, "web"); err != nil {
		t.Fatalf("Dockyard service inventory: %v", err)
	}
	plan, err := Inventory(ctx, d, q)
	if err != nil {
		t.Fatal(err)
	}
	var token string
	for _, v := range plan.Volumes {
		if v.Name == data {
			token = v.Token
		}
		if v.Name == shared && v.Reason != "shared" {
			t.Fatalf("accepted shared data: %+v", v)
		}
	}
	if token == "" || len(plan.Volumes) != 2 {
		t.Fatalf("unexpected inventory %+v", plan)
	}
	// Even a stopped, unrelated Docker consumer blocks a previously valid token.
	foreign := id + "-other"
	command("create", "--name", foreign, "--network=none", "--mount", "type=volume,src="+data+",dst=/shared,readonly", image, "true")
	blocked := Source(ctx, d, q, token, io.Discard, false)
	command("rm", foreign)
	if blocked == nil || blocked.Error() != "MIGRATION_VOLUME_IDENTITY" {
		t.Fatal("foreign stopped container did not block copy", blocked)
	}
	dbq := q
	dbq.Service = "postgresdb"
	dbPlan, err := Inventory(ctx, d, dbq)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range dbPlan.Volumes {
		if v.Token != "" || v.Reason != "postgres" {
			t.Fatal("database volume not protected")
		}
	}
	var wire bytes.Buffer
	pr0, pw0 := io.Pipe()
	go func() { pw0.CloseWithError(Source(ctx, d, q, token, pw0, true)) }()
	r0 := bufio.NewReader(pr0)
	header0, err := r0.ReadBytes('\n')
	if err != nil {
		t.Fatal("source scan", err)
	}
	wire.Write(header0)
	query("INSERT INTO migration_probe VALUES ('during-copy')")
	if _, err = io.Copy(&wire, r0); err != nil {
		t.Fatal("export", err)
	}

	header, _, ok := bytes.Cut(wire.Bytes(), []byte{'\n'})
	if !ok {
		t.Fatal("no header")
	}
	snap := append(bytes.Clone(header), '\n')
	stage := func(b []byte, copy bool) (Receipt, error) {
		var result bytes.Buffer
		var r Receipt
		err := Destination(ctx, dst, q, token, bytes.NewReader(b), &result, copy)
		if err == nil {
			err = json.Unmarshal(result.Bytes(), &r)
		}
		return r, err
	}
	// Incomplete footer despite a complete, extractable tar must never verify.
	if _, err = stage(wire.Bytes()[:wire.Len()-7], true); err == nil {
		t.Fatal("accepted incomplete transfer")
	}
	if _, err = stage(snap, false); err == nil {
		t.Fatal("published incomplete transfer")
	}
	r, err := stage(wire.Bytes(), true)
	if err != nil {
		t.Fatal("stage", err)
	}
	record, err := loadLocation(filepath.Join(dst.StateDir, "migration-volume-staging", r.Snapshot.stageKey()+".verified"))
	if err != nil || record.Name != r.Staged || record.Snapshot != r.Snapshot {
		t.Fatal("destination did not persist the full verified receipt", err)
	}
	deferCommand("volume", "rm", r.Staged)
	if r.Bytes != 256*56000 || r.Entries != 5 {
		t.Fatalf("unexpected contents %+v", r.Tree)
	}
	if again, err := stage(wire.Bytes(), true); err != nil || again != r {
		t.Fatal("idempotent copy", err)
	}
	if again, err := stage(snap, false); err != nil || again != r {
		t.Fatal("verify", err)
	}
	command("run", "--rm", "--network=none", "--mount", "type=volume,src="+r.Staged+",dst=/data,volume-nocopy", image, "python", "-c", "open('/data/.binary','wb').write(b'damaged')")
	if _, err = stage(snap, false); err == nil || err.Error() != "MIGRATION_VOLUME_MISMATCH" {
		t.Fatal("failed to detect destination damage", err)
	}
	fresh, err := stage(wire.Bytes(), true)
	if err != nil || fresh.Staged == r.Staged {
		t.Fatal("failed to recover into a fresh volume", err)
	}
	command("volume", "rm", fresh.Staged)
	if _, err = stage(snap, false); err == nil || err.Error() != "MIGRATION_STAGE_MISSING" {
		t.Fatal("missing volume was accepted", err)
	}
	fresh, err = stage(wire.Bytes(), true)
	if err != nil {
		t.Fatal("could not recreate missing copy", err)
	}
	deferCommand("volume", "rm", fresh.Staged)
	// Change a real file after the source scan, while the source is serving.
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() { err := Source(ctx, d, q, token, pw, true); pw.CloseWithError(err); done <- err }()
	reader := bufio.NewReader(pr)
	if _, err = reader.ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	command("exec", app, "python", "-c", "open('/files/.binary','ab').write(b'change')")
	if _, err = io.Copy(io.Discard, reader); err == nil {
		t.Fatal("live change produced a completed transfer")
	}
	if err = <-done; err == nil {
		t.Fatal("source verified a changed tree")
	}
	command("exec", app, "python", "-c", "open('/files/PG_VERSION','w').write('17')")
	if err = Source(ctx, d, q, token, io.Discard, false); err == nil || err.Error() != "MIGRATION_POSTGRES_PROTECTED" {
		t.Fatal("unrecognized PG data", err)
	}
	if started(app) != appStart || started(dbNameContainer) != dbStart || query("SELECT pg_postmaster_start_time()") != pgStart || query("SELECT string_agg(label, ',' ORDER BY label) FROM migration_probe") != "before,during-copy" {
		t.Fatal("fixture workload or database sentinel changed")
	}
}
