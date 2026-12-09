package pgcopy

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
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

func dbFault(t *testing.T, err error, code string) {
	t.Helper()
	var f *model.Fault
	if !errors.As(err, &f) || f.Code != "MIGRATION_DB_"+code {
		t.Fatalf("expected %s, received %v", code, err)
	}
}

// Interpose a committed source write after the snapshot has been established.
type afterHeader struct {
	bytes.Buffer
	action func()
}

func (w *afterHeader) Write(b []byte) (int, error) {
	n, err := w.Buffer.Write(b)
	if w.action != nil {
		f := w.action
		w.action = nil
		f()
	}
	return n, err
}

func TestDockerPostgresMigration(t *testing.T) {
	if os.Getenv("DOCKYARD_TEST_LOCAL_DATABASES") != "1" {
		t.Skip("requires local Docker Compose and the pinned PostgreSQL fixture image")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	docker, err := exec.LookPath("docker")
	if err != nil {
		t.Fatal(err)
	}
	command := func(args ...string) string {
		t.Helper()
		b, err := exec.CommandContext(ctx, docker, args...).CombinedOutput()
		if err != nil {
			t.Fatalf("fixture %s: %v: %s", args[0], err, b)
		}
		return strings.TrimSpace(string(b))
	}
	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		t.Fatal(err)
	}
	prefix := "dy-dbtest-" + hex.EncodeToString(nonce[:])
	host := func(id string) Host {
		d := t.TempDir()
		if err := os.Chmod(d, 0700); err != nil {
			t.Fatal(err)
		}
		st, err := state.Open(d)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { st.Close() })
		return Host{Config: config.Config{ServerID: id, ProjectsRoot: t.TempDir(), StateDir: d, DockerBinary: docker, DockerConfig: t.TempDir()}, Store: st}
	}
	src, dst := host("old"), host("new")
	start := func(h Host, name string) string {
		dir := filepath.Join(h.Config.ProjectsRoot, "site")
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		f := filepath.Join(dir, "compose.yml")
		doc := "services:\n  database:\n    image: postgres:16-alpine@sha256:aa6cb33cf4c19c765cefcf48d96176258800870a9a1e930ad126200f9d825139\n    environment:\n      POSTGRES_PASSWORD: fixture-only\n    network_mode: none\n    volumes:\n      - data:/var/lib/postgresql/data\nvolumes:\n  data: {}\n"
		if err := os.WriteFile(f, []byte(doc), 0600); err != nil {
			t.Fatal(err)
		}
		base := []string{"compose", "-p", name, "--project-directory", dir, "-f", f}
		t.Cleanup(func() {
			b, err := exec.Command(docker, append(base, "down", "--volumes")...).CombinedOutput()
			if err != nil {
				t.Errorf("fixture cleanup %v: %s", err, b)
			}
		})
		command(append(base, "up", "-d", "--pull", "never")...)
		id := command(append(base, "ps", "-q", "database")...)
		for range 120 {
			if command("exec", id, "cat", "/proc/1/comm") == "postgres" && exec.CommandContext(ctx, docker, "exec", id, "pg_isready", "-q", "-U", "postgres").Run() == nil {
				return id
			}
			time.Sleep(200 * time.Millisecond)
		}
		t.Fatal("fixture PostgreSQL did not become ready")
		return ""
	}
	from, to := start(src, prefix+"-old"), start(dst, prefix+"-new")
	sql := func(id, db, q string) string {
		t.Helper()
		return command("exec", id, "psql", "-XAtq", "-v", "ON_ERROR_STOP=1", "-U", "postgres", "-d", databaseArg(db), "-c", q)
	}
	p := model.Project{ID: "site", Mode: "compose", State: "running", AppID: "testapp", Environment: "production",
		Adoption: &model.Adoption{SourceName: "site", ComposeProject: prefix + "-old", ConfigFiles: []string{filepath.Join(src.Config.ProjectsRoot, "site", "compose.yml")}}}
	data, _ := json.Marshal(p)
	if _, err := src.Store.DB.Exec("INSERT INTO projects(id,data) VALUES(?,?)", p.ID, data); err != nil {
		t.Fatal(err)
	}
	s := Selection{"old", "new", "site"}
	const name = "app 'primary'"
	sql(from, "postgres", "CREATE DATABASE "+quoteIdent(name))
	sql(from, "postgres", "CREATE DATABASE unrelated")
	sql(from, name, `CREATE TABLE ledger(id bigserial PRIMARY KEY,n text,payload bytea); INSERT INTO ledger(n,payload) VALUES ('before',decode('00ff00','hex')); CREATE TABLE "empty table"(x int); SELECT lo_from_bytea(991001,decode('00ccff','hex')); SELECT setval('ledger_id_seq',42);`)
	before := sql(from, "postgres", "SELECT pg_postmaster_start_time()")
	untouched := sql(to, "postgres", "SELECT pg_postmaster_start_time()")
	ep := "docker-" + from
	cat, err := src.Catalog(ctx, s, ep)
	if err != nil {
		t.Fatal(err)
	}
	var token string
	for _, d := range cat.Databases {
		if d.Name == name {
			token = d.Token
		}
	}
	if token == "" || len(cat.Databases) < 3 {
		t.Fatal("expected independent named source databases")
	}
	t.Run("project backup restores with pg_restore", func(t *testing.T) {
		scoped, err := src.ForProject(ctx, "site")
		if err != nil {
			t.Fatal(err)
		}
		catalog, err := scoped.BrowseCatalog(ctx, ep)
		if err != nil {
			t.Fatal(err)
		}
		var selected string
		for _, d := range catalog.Databases {
			if d.Name == name {
				selected = d.Token
			}
		}
		var output bytes.Buffer
		if err := scoped.Backup(ctx, ep, selected, &output); err != nil {
			t.Fatal(err)
		}
		header, dump, ok := bytes.Cut(output.Bytes(), []byte("\n"))
		var database string
		if !ok || json.Unmarshal(header, &database) != nil || database != name || !bytes.HasPrefix(dump, []byte("PGDMP")) {
			t.Fatal("expected database identity followed by a PostgreSQL custom archive")
		}
		sql(to, "postgres", "CREATE DATABASE backup_check")
		restore := exec.CommandContext(ctx, docker, "exec", "-i", to, "pg_restore", "--exit-on-error", "-U", "postgres", "-d", "backup_check")
		restore.Stdin = bytes.NewReader(dump)
		if msg, err := restore.CombinedOutput(); err != nil {
			t.Fatalf("restore: %v %s", err, msg)
		}
		if got := sql(to, "backup_check", "SELECT n FROM ledger"); got != "before" {
			t.Fatalf("restored row %q", got)
		}
	})
	stream := afterHeader{action: func() { sql(from, name, `INSERT INTO ledger(id,n) VALUES (100,'after snapshot')`) }}
	if err = src.Export(ctx, s, ep, token, &stream); err != nil {
		t.Fatal("dump", err)
	}
	raw := stream.Bytes()
	incomplete := raw[:len(raw)/2]
	_, err = dst.Stage(ctx, s, ep, token, bytes.NewReader(incomplete))
	if err == nil {
		t.Fatal("published truncated dump")
	}
	list, err := dst.Archives(s)
	if err != nil || len(list) != 0 {
		t.Fatal("interrupted dump became available", err)
	}
	a, err := dst.Stage(ctx, s, ep, token, bytes.NewReader(raw))
	if err != nil {
		t.Fatal("stage", err)
	}
	if a.Rows != 1 || a.Tables != 2 || a.LargeObjects != 1 || a.LargeBytes != 3 {
		t.Fatalf("unexpected source verification %+v", a.Contents)
	}
	t.Run("review and prepare a fresh destination from the saved snapshot", func(t *testing.T) {
		fresh := host("new")
		// Keep the fixture's Docker config empty of personal credentials while
		// supporting Docker Desktop's user-installed Compose plugin.
		pluginPath, err := exec.CommandContext(ctx, docker, "info", "--format",
			`{{range .ClientInfo.Plugins}}{{if eq .Name "compose"}}{{.Path}}{{end}}{{end}}`).Output()
		if plugin := strings.TrimSpace(string(pluginPath)); err == nil && filepath.IsAbs(plugin) {
			plugins := filepath.Join(fresh.Config.DockerConfig, "cli-plugins")
			if err := os.Mkdir(plugins, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(plugin, filepath.Join(plugins, "docker-compose")); err != nil {
				t.Fatal(err)
			}
		}
		dump, err := fresh.Stage(ctx, s, ep, token, bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		namespace := prefix + "-fresh"
		// A private, empty image proves the service can be created without running
		// its command. The fixture never pulls an application or invokes its entrypoint.
		testImage := namespace + "-web:fixture"
		importImage := exec.CommandContext(ctx, docker, "image", "import", "-", testImage)
		importImage.Stdin = bytes.NewReader(make([]byte, 1024))
		if b, err := importImage.CombinedOutput(); err != nil {
			t.Fatalf("local test image: %v: %s", err, b)
		}
		t.Cleanup(func() { command("image", "rm", testImage) })
		const image = "postgres:16-alpine@sha256:aa6cb33cf4c19c765cefcf48d96176258800870a9a1e930ad126200f9d825139"
		// The adoption path saves Compose's own normalized document. Its service
		// env_file entries point at the source host, including those on siblings.
		sourceDir := filepath.Join(t.TempDir(), "site")
		if err := os.MkdirAll(filepath.Join(sourceDir, "settings"), 0700); err != nil {
			t.Fatal(err)
		}
		doc := "name: " + namespace + "\nservices:\n  app:\n    profiles: [optional]\n    image: example.invalid/never-run\n    env_file: [.env, {path: settings/optional.env, required: false}]\n    volumes: [other:/unused]\n  web:\n    image: " + testImage + "\n    command: [never-execute]\n    depends_on: [database]\n    env_file: .env\n  database:\n    image: " + image + "\n    env_file: settings/db.env\n    volumes: [data:/var/lib/postgresql/data]\nvolumes:\n  data: {}\n  other: {}\n"
		projectFiles := map[string]string{".env": "APP_SETTING=fixture\n", ".env.app": "UNCHANGED=ok\n", "settings/db.env": "POSTGRES_PASSWORD=fixture-only\n"}
		for name, body := range projectFiles {
			if err := os.WriteFile(filepath.Join(sourceDir, name), []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
		}
		compose := filepath.Join(sourceDir, "compose.yml")
		if err := os.WriteFile(compose, []byte(doc), 0600); err != nil {
			t.Fatal(err)
		}
		adopted := command("compose", "--project-directory", sourceDir, "-f", compose, "--profile", "*", "config", "--format", "json", "--no-interpolate", "--no-env-resolution")
		if !strings.Contains(adopted, filepath.Join(sourceDir, ".env")) {
			t.Fatal("fixture did not exercise adoption's absolute environment references")
		}
		sel := prepare.Selection{Source: s.Source, Destination: s.Destination, Project: s.Project, Service: "app"}
		compiled, _ := json.Marshal(map[string]any{"services": map[string]any{"database": map[string]any{"image": image, "environment": map[string]string{"POSTGRES_PASSWORD": "fixture-only"}}, "web": map[string]any{"image": testImage, "environment": map[string]string{"APP_SETTING": "fixture"}}}})
		pack := prepare.Bundle{Manifest: prepare.Manifest{Selection: sel, Version: 1, Folder: "site", SourceDirectory: sourceDir, Release: "rel-fixture", Instance: "app", Files: map[string]string{}}, Files: map[string][]byte{"active/compose.yml": []byte(adopted), "active/resolved.json": compiled}}
		for name, body := range projectFiles {
			pack.Files["active/"+name] = []byte(body)
		}
		for path, b := range pack.Files {
			pack.Manifest.Files[path] = fmt.Sprintf("%x", sha256.Sum256(b))
		}
		pack.Digest = sum(pack.Manifest)
		if _, err = prepare.Stage(fresh.Config.StateDir, "new", sel, &pack); err != nil {
			t.Fatal(err)
		}
		// Review and startup must succeed using only the staged files.
		if err = os.Rename(sourceDir, sourceDir+"-offline"); err != nil {
			t.Fatal(err)
		}
		t.Run("existing app-file receipt with matching project roots", func(t *testing.T) {
			// Before source_directory was recorded, both servers commonly
			// used /docker/<folder>. Even review on a fresh VPS must work.
			folder := filepath.Join(fresh.Config.ProjectsRoot, "site")
			legacy := pack
			legacy.Manifest.SourceDirectory = ""
			legacy.Manifest.Files = maps.Clone(pack.Manifest.Files)
			legacy.Files = maps.Clone(pack.Files)
			b := []byte(strings.ReplaceAll(adopted, sourceDir, folder))
			legacy.Files["active/compose.yml"] = b
			legacy.Manifest.Files["active/compose.yml"] = fmt.Sprintf("%x", sha256.Sum256(b))
			legacy.Digest = sum(legacy.Manifest)
			if _, err := prepare.Stage(fresh.Config.StateDir, "new", sel, &legacy); err != nil {
				t.Fatal(err)
			}
			plan, err := fresh.SetupPlan(ctx, s, dump.ID, "app", legacy.Digest)
			if err != nil || len(plan.Options) != 1 || plan.Folder != folder {
				t.Fatal("review of previously staged app files", err)
			}
			if _, err := os.Stat(folder); !os.IsNotExist(err) {
				t.Fatal("review touched the destination project folder", err)
			}
		})
		plan, err := fresh.SetupPlan(ctx, s, dump.ID, "app", pack.Digest)
		if err != nil || len(plan.Options) != 1 {
			t.Fatalf("review %+v: %v", plan, err)
		}
		opt := plan.Options[0]
		run := func(token string) (Target, error) {
			return fresh.SetupDatabase(ctx, s, dump.ID, "app", pack.Digest, "database", token)
		}
		if _, err = run(strings.Repeat("0", 64)); err == nil {
			t.Fatal("started without the reviewed token")
		}
		if _, err = os.Stat(plan.Folder); !os.IsNotExist(err) {
			t.Fatal("review wrote the project folder", err)
		}
		command("volume", "create", opt.Volume)
		_, err = run(opt.Token)
		dbFault(t, err, "SETUP_CONFLICT")
		command("volume", "rm", opt.Volume)
		t.Cleanup(func() {
			file := filepath.Join(plan.Folder, "compose.yml")
			if _, err := os.Stat(file); err == nil {
				command("compose", "-p", namespace, "-f", file, "down", "--volumes")
			}
		})
		target, err := run(opt.Token)
		if err != nil {
			t.Fatal("set up destination", err)
		}
		if target.Service != "database" || target.Problem != "" || target.ClusterID == dump.ClusterID {
			t.Fatalf("wrong destination %+v", target)
		}
		if got := command("ps", "-a", "--filter", "label=com.docker.compose.project="+namespace, "--format", "{{.Names}}"); got != namespace+"-database-1" {
			t.Fatal("unexpected containers", got)
		}
		if got := command("volume", "ls", "--format", "{{.Name}}", "--filter", "name="+namespace+"_other"); got != "" {
			t.Fatal("setup created a sibling volume", got)
		}
		for name, want := range projectFiles {
			b, err := os.ReadFile(filepath.Join(plan.Folder, name))
			if err != nil || string(b) != want {
				t.Fatal("project file mismatch", name, err)
			}
		}
		_, original, err := prepare.ActiveFiles(fresh.Config.StateDir, "new", sel, pack.Digest)
		if err != nil || string(original["compose.yml"]) != adopted {
			t.Fatal("the staged source Compose changed", err)
		}
		r, err := fresh.Restore(ctx, s, dump.ID, target.ID, target.ClusterID, "restored")
		if err != nil || r.Contents != dump.Contents {
			t.Fatal("restore saved dump", err)
		}
		retry, err := run(opt.Token)
		if err != nil || retry.ID != target.ID || retry.ClusterID != target.ClusterID {
			t.Fatal("setup retry replaced the cluster", err)
		}
		if sql(strings.TrimPrefix(retry.ID, "docker-"), "restored", "SELECT count(*) FROM ledger") != "1" {
			t.Fatal("setup retry changed restored rows")
		}
		const observed = "existing-prepared"
		if err := fresh.Store.SyncInventory(model.Inventory{Projects: []model.ExistingProject{{ID: observed, Name: "site", Present: true}}}, true, false, false); err != nil {
			t.Fatal(err)
		}
		local := runtime.Docker{Config: fresh.Config, Store: fresh.Store, Runner: process.Exec{DockerConfig: fresh.Config.DockerConfig, Timeout: time.Minute, Limit: 4 << 20}}
		if _, err := local.PlanAdoption(ctx, "site"); err == nil || err.Error() != "MIGRATION_SERVICE_MISMATCH" {
			t.Fatal("expected the original local management blocker", err)
		}
		appPlan, err := fresh.PrepareApp(ctx, observed, "")
		if err != nil || len(appPlan.Options) != 1 || appPlan.Options[0].Service != "web" || len(appPlan.Missing) != 1 {
			t.Fatalf("stopped app review: %+v %v", appPlan, err)
		}
		dbID := strings.TrimPrefix(target.ID, "docker-")
		identity := func() string {
			return command("inspect", "--format", "{{.Id}} {{.State.StartedAt}} {{json .Mounts}}", dbID)
		}
		beforeDB := identity()
		token := appPlan.Options[0].Token
		_, err = fresh.PrepareApp(ctx, observed, strings.Repeat("0", 64))
		dbFault(t, err, "APP_CHANGED")
		result, err := fresh.PrepareApp(ctx, observed, token)
		if err != nil || result.Prepared != "web" {
			t.Fatal("prepare stopped app", result, err)
		}
		if got := command("inspect", "--format", "{{.State.Status}}", namespace+"-web-1"); got != "created" {
			t.Fatal("app ran", got)
		}
		if identity() != beforeDB || sql(dbID, "restored", "SELECT count(*) FROM ledger") != "1" {
			t.Fatal("database container, storage or restored data changed")
		}
		adoption, err := local.PlanAdoption(ctx, "site")
		if err != nil || adoption.Services != 2 || adoption.State != "stopped" {
			t.Fatal("destination management recheck", adoption.Services, adoption.State, err)
		}
		_, err = fresh.PrepareApp(ctx, observed, token)
		dbFault(t, err, "APP_CHANGED")
		if got := command("volume", "ls", "--format", "{{.Name}}", "--filter", "name="+namespace+"_other"); got != "" {
			t.Fatal("sibling volume was created", got)
		}
	})
	targets, err := dst.DestinationEndpoints(ctx, s, a.ID)
	if err != nil || len(targets) != 1 || targets[0].ID != "docker-"+to || targets[0].Problem != "" {
		t.Fatalf("target scope %+v %v", targets, err)
	}
	target := targets[0]
	_, err = dst.Restore(ctx, s, a.ID, ep, a.ClusterID, "forbidden")
	dbFault(t, err, "ENDPOINT")
	_, err = dst.Restore(ctx, s, a.ID, "host-5432", target.ClusterID, "forbidden")
	dbFault(t, err, "ENDPOINT")
	_, err = dst.Restore(ctx, s, a.ID, target.ID, a.ClusterID, "forbidden")
	dbFault(t, err, "TARGET")
	other := s
	other.Project = "other"
	if l, err := dst.Archives(other); err != nil || len(l) != 0 {
		t.Fatal("another project's dump exposed")
	}
	_, err = dst.DestinationEndpoints(ctx, other, a.ID)
	dbFault(t, err, "SELECTION")
	const existing = "production_data"
	sql(to, "postgres", "CREATE DATABASE "+existing)
	sql(to, existing, "CREATE TABLE keep(v int); INSERT INTO keep VALUES (17)")
	_, err = dst.Restore(ctx, s, a.ID, target.ID, target.ClusterID, existing)
	dbFault(t, err, "NOT_EMPTY")
	if sql(to, existing, "SELECT v FROM keep") != "17" {
		t.Fatal("existing target changed")
	}
	sql(to, "postgres", "CREATE DATABASE connected")
	client, err := dst.session(ctx, target.Endpoint, "connected", true)
	if err != nil {
		t.Fatal(err)
	}
	if err = client.send("SELECT 1;"); err != nil {
		t.Fatal(err)
	}
	if _, err = client.line(); err != nil {
		t.Fatal(err)
	}
	_, err = dst.Restore(ctx, s, a.ID, target.ID, target.ClusterID, "connected")
	client.close()
	dbFault(t, err, "NOT_EMPTY")
	const result = "restored 'app'"
	r, err := dst.Restore(ctx, s, a.ID, target.ID, target.ClusterID, result)
	if err != nil {
		t.Fatal("restore", err)
	}
	if r.Contents != a.Contents || sql(to, result, "SELECT n||':'||encode(payload,'hex') FROM ledger") != "before:00ff00" || sql(to, result, "SELECT last_value FROM ledger_id_seq") != "42" || sql(to, result, "SELECT encode(lo_get(991001),'hex')") != "00ccff" {
		t.Fatal("restored fixture contents differ")
	}
	if sql(to, "postgres", "SELECT count(*) FROM pg_database WHERE datname='unrelated'") != "0" {
		t.Fatal("restored unselected database")
	}
	// Recreate the durable state seen if SSH disconnects after PostgreSQL
	// commits but before the verified receipt is published.
	xid := sql(to, result, "SELECT xmin FROM pg_class WHERE oid='ledger'::regclass")
	record := filepath.Join(dst.Config.StateDir, archiveDir, "restore-"+sum([]any{s, target.ClusterID, r.OID, result, a.ID})+".json")
	if err = saveRecord(record, restoreRecord{Result: r, Transaction: xid}); err != nil {
		t.Fatal(err)
	}
	if _, err = dst.Restore(ctx, s, a.ID, target.ID, target.ClusterID, result); err != nil {
		t.Fatal("retry", err)
	}
	sql(to, result, "UPDATE ledger SET n='drift'")
	_, err = dst.Restore(ctx, s, a.ID, target.ID, target.ClusterID, result)
	dbFault(t, err, "READBACK")
	if sql(from, name, "SELECT count(*) FROM ledger") != "2" || sql(from, "postgres", "SELECT pg_postmaster_start_time()") != before || sql(to, "postgres", "SELECT pg_postmaster_start_time()") != untouched {
		t.Fatal("source writes or server uptime changed")
	}
	t.Run("fenced project cutover and reverse writes", func(t *testing.T) {
		const original = "cut_app"
		const restored = "cut_compose"
		sql(from, "postgres", "CREATE DATABASE "+original)
		sql(from, "postgres", "CREATE DATABASE cut_other")
		sql(from, original, "CREATE TABLE orders(id bigserial PRIMARY KEY, value text); INSERT INTO orders(value) VALUES ('before');")
		catalog, err := src.Catalog(ctx, s, ep)
		if err != nil {
			t.Fatal(err)
		}
		token := ""
		for _, item := range catalog.Databases {
			if item.Name == original {
				token = item.Token
			}
		}
		var archive bytes.Buffer
		if err = src.Export(ctx, s, ep, token, &archive); err != nil {
			t.Fatal(err)
		}
		copy, err := dst.Stage(ctx, s, ep, token, &archive)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = dst.Restore(ctx, s, copy.ID, target.ID, target.ClusterID, restored); err != nil {
			t.Fatal(err)
		}
		choice := SyncTarget{copy.ID, target.ID, target.ClusterID, restored}
		if _, err = dst.PlanSync(ctx, s, choice); err != nil {
			t.Fatal(err)
		}
		b, err := dst.CutBinding(ctx, s, choice)
		if err != nil {
			t.Fatal(err)
		}
		req := CutRequest{b, 1}
		for _, h := range []Host{dst, src} {
			if err = h.CutGate(ctx, s, req, "bind"); err != nil {
				t.Fatal("bind", err)
			}
		}
		if err = dst.CutGate(ctx, s, req, "freeze"); err != nil {
			t.Fatal("freeze destination", err)
		}
		owner, err := src.session(ctx, Endpoint{ID: ep}, original, false)
		if err != nil {
			t.Fatal(err)
		}
		defer owner.close()
		if v, x := owner.one("BEGIN; INSERT INTO public.orders(value) VALUES (repeat('x',180000)); SELECT 'open';"); v != "open" || x != nil {
			t.Fatal(x)
		}
		wait := make(chan error, 1)
		go func() { wait <- src.CutGate(ctx, s, req, "freeze") }()
		fenced := false
		for until := time.Now().Add(10 * time.Second); time.Now().Before(until); {
			if sql(from, "template1", "SELECT datallowconn FROM pg_database WHERE datname='cut_app'") == "f" {
				fenced = true
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		if !fenced {
			t.Fatal("new source connections were not fenced")
		}
		if v, x := owner.one("COMMIT; SELECT 'saved';"); v != "saved" || x != nil {
			t.Fatal("inflight transaction did not finish", x)
		}
		if x := owner.finish(); x != nil {
			t.Fatal(x)
		}
		if err = <-wait; err != nil {
			t.Fatal("freeze source", err)
		}
		sql(from, "cut_other", "CREATE TABLE cut_unrelated(x int); INSERT INTO cut_unrelated VALUES(9);")
		transfer := func(a, z Host) {
			t.Helper()
			q, x := z.CutPlan(ctx, s, req)
			if x != nil {
				t.Fatal("plan", x)
			}
			var payload bytes.Buffer
			if x = a.CutExport(ctx, s, req, q, &payload); x != nil {
				t.Fatal("export", x)
			}
			if _, x = z.CutApply(ctx, s, req, bytes.NewReader(payload.Bytes()[:payload.Len()-12])); x == nil {
				t.Fatal("partial stream accepted")
			}
			reply, x := z.CutApply(ctx, s, req, &payload)
			if x != nil {
				t.Fatal("apply", x)
			}
			verified, x := a.CutCheck(ctx, s, req)
			if x != nil || verified.State != reply.State {
				t.Fatal("verify", x)
			}
		}
		// A disconnected helper can leave only its private alias temporarily
		// admitting superusers. Resuming must reseal that alias first.
		sql(from, "template1", "ALTER DATABASE "+quoteIdent("dy_cut_data_"+b.ID)+" ALLOW_CONNECTIONS true")
		if err = src.CutGate(ctx, s, req, "frozen"); err != nil {
			t.Fatal("recover frozen source", err)
		}
		if _, err = dst.CutPlan(ctx, s, CutRequest{b, 2}); err == nil {
			t.Fatal("different cutover generation accepted")
		}
		transfer(src, dst)
		if err = dst.CutGate(ctx, s, req, "promote"); err != nil {
			t.Fatal("promote", err)
		}
		if got := sql(to, restored, "SELECT max(length(value)) FROM orders"); got != "180000" {
			t.Fatal("missing final source write", got)
		}
		closed := func(id, name string) {
			t.Helper()
			if exec.CommandContext(ctx, docker, "exec", id, "psql", "-XAtq", "-U", "postgres", "-d", name, "-c", "SELECT 1").Run() == nil {
				t.Fatal("public database still accepts clients", name)
			}
		}
		closed(from, original)
		sql(to, restored, "UPDATE orders SET value='changed' WHERE id=1; DELETE FROM orders WHERE id=2; INSERT INTO orders(value) VALUES('after DNS');")
		if err = dst.CutGate(ctx, s, req, "refreeze"); err != nil {
			t.Fatal("refreeze", err)
		}
		if err = src.CutGate(ctx, s, req, "reverse-target"); err != nil {
			t.Fatal("bind reverse receiver", err)
		}
		if _, err = dst.CutPlan(ctx, s, req); err == nil {
			t.Fatal("late forward plan accepted during rollback")
		}
		transfer(dst, src)
		if err = src.CutGate(ctx, s, req, "reopen"); err != nil {
			t.Fatal("reopen", err)
		}
		if got := sql(from, original, "SELECT string_agg(value,',' ORDER BY id) FROM orders"); got != "changed,after DNS" {
			t.Fatal("rollback lost new writes", got)
		}
		closed(to, restored)
		if err = dst.CutGate(ctx, s, req, "promote"); err == nil {
			t.Fatal("late promotion accepted after rollback")
		}
		if sql(from, "cut_other", "SELECT x FROM cut_unrelated") != "9" || sql(from, "template1", "SELECT pg_postmaster_start_time()") != before {
			t.Fatal("unrelated database or postmaster changed")
		}
	})

	t.Run("browse and synchronize live changes", func(t *testing.T) {
		bc, err := src.BrowseCatalog(ctx, ep)
		if err != nil {
			t.Fatal(err)
		}
		var bt string
		for _, db := range bc.Databases {
			if db.Name == name {
				bt = db.Token
			}
		}
		tabs, err := src.BrowseTables(ctx, ep, bt)
		if err != nil || len(tabs) != 2 {
			t.Fatalf("tables %v %v", tabs, err)
		}
		pg, err := src.BrowseRows(ctx, ep, bt, tabs[1].OID, 0, 0)
		if err != nil || len(pg.Rows) != 2 || !pg.Columns[0].Key || pg.Rows[1].Cells[2].Value != nil {
			t.Fatalf("page %+v %v", pg, err)
		}
		if _, err = src.BrowseRows(ctx, ep, token, tabs[1].OID, 0, 0); err == nil {
			t.Fatal("accepted migration token in browser")
		}
		detail, err := src.BrowseCell(ctx, ep, bt, tabs[1].OID, pg.Rows[1].Version, 1, 0)
		if err != nil || detail.Value == nil || *detail.Value != "after snapshot" {
			t.Fatalf("cell %+v %v", detail, err)
		}
		const staging = "sync_target"
		rr, err := dst.Restore(ctx, s, a.ID, target.ID, target.ClusterID, staging)
		if err != nil {
			t.Fatal(err)
		}
		choice := SyncTarget{a.ID, target.ID, target.ClusterID, staging}
		// Exercise compatibility with a verified 0.7.47 restore receipt.
		journal := filepath.Join(dst.Config.StateDir, archiveDir, "restore-"+sum([]any{s, target.ClusterID, rr.OID, staging, a.ID})+".json.sync")
		if err = os.Remove(journal); err != nil {
			t.Fatal(err)
		}
		q, err := dst.PlanSync(ctx, s, choice)
		if err != nil {
			t.Fatal("initial plan", err)
		}
		if q.OID != rr.OID {
			t.Fatal("wrong target")
		}
		sql(from, name, `BEGIN; DELETE FROM ledger WHERE id=1; UPDATE ledger SET n='changed' WHERE id=100; INSERT INTO ledger(n) VALUES (E'line\n' || repeat('x',100000)),(NULL); SELECT lo_put(991001,3072,decode('ab','hex')); SELECT lo_create(991002); COMMIT;`)
		if _, err = src.BrowseCell(ctx, ep, bt, tabs[1].OID, pg.Rows[1].Version, 1, 0); err == nil {
			t.Fatal("stale row version accepted")
		}
		fresh, err := src.BrowseRows(ctx, ep, bt, tabs[1].OID, 0, 0)
		if err != nil || !fresh.Rows[0].Cells[1].Clipped {
			t.Fatalf("long value preview %v", err)
		}
		detail, err = src.BrowseCell(ctx, ep, bt, tabs[1].OID, fresh.Rows[0].Version, 1, 4096)
		if err != nil || !detail.More || detail.Value == nil || len(*detail.Value) != 4096 {
			t.Fatalf("long value chunk %v", err)
		}
		var buf afterHeader
		buf.action = func() { sql(from, name, `INSERT INTO "empty table" VALUES (42)`) }
		if err = src.SyncExport(ctx, s, q, &buf); err != nil {
			t.Fatal("export", err)
		}
		payload := buf.Bytes()
		_, err = dst.ApplySync(ctx, s, choice, bytes.NewReader(payload[:len(payload)-15]))
		if err == nil {
			t.Fatal("accepted incomplete transfer")
		}
		if sql(to, staging, "SELECT n FROM ledger") != "before" {
			t.Fatal("failed transfer changed destination")
		}
		applied, err := dst.ApplySync(ctx, s, choice, bytes.NewReader(payload))
		if err != nil {
			t.Fatal("apply", err)
		}
		if applied.Changed != 1 || applied.Rows != 3 || applied.LargeObjects != 2 || sql(to, staging, "SELECT last_value FROM ledger_id_seq") != "44" || sql(to, staging, "SELECT encode(lo_get(991001,3072,1),'hex')") != "ab" {
			t.Fatalf("first catch-up %+v", applied)
		}
		persisted, err := dst.session(ctx, target.Endpoint, staging, false)
		if err != nil {
			t.Fatal(err)
		}
		if err = persisted.send("BEGIN;"); err != nil {
			t.Fatal(err)
		}
		if err = updateSequence(persisted, sequence{"public", "ledger_id_seq", 999, true}); err != nil {
			t.Fatal(err)
		}
		if n, x := persisted.one("ROLLBACK; SELECT last_value FROM public.ledger_id_seq;"); x != nil || n != "44" {
			t.Fatalf("sequence rollback %q %v", n, x)
		}
		persisted.close()
		committedXID := sql(to, staging, "SELECT xmin FROM ledger LIMIT 1")
		if err = saveSync(journal, syncJournal{Previous: sum(q.Base), Next: applied.State, Transaction: committedXID}); err != nil {
			t.Fatal(err)
		}
		check, err := src.SyncCheck(ctx, s, q)
		if err != nil || check.State == applied.State {
			t.Fatal("newer source write missed", err)
		}
		q, err = dst.PlanSync(ctx, s, choice)
		if err != nil {
			t.Fatal("second plan", err)
		}
		sql(from, name, `TRUNCATE ledger; SELECT lo_unlink(991001); SELECT setval('ledger_id_seq',3,false);`)
		var second bytes.Buffer
		if err = src.SyncExport(ctx, s, q, &second); err != nil {
			t.Fatal(err)
		}
		last, err := dst.ApplySync(ctx, s, choice, &second)
		if err != nil {
			t.Fatal(err)
		}
		check, err = src.SyncCheck(ctx, s, q)
		if err != nil || check.State != last.State || last.Rows != 1 || last.LargeObjects != 1 || sql(to, staging, "SELECT last_value,is_called FROM ledger_id_seq") != "3|f" {
			t.Fatalf("final checkpoint %+v %+v %v", last, check, err)
		}
		if _, err = dst.ApplySync(ctx, s, choice, bytes.NewReader(payload)); err == nil {
			t.Fatal("replayed stale checkpoint")
		}
		stable, err := dst.PlanSync(ctx, s, choice)
		if err != nil {
			t.Fatal(err)
		}
		var nochange bytes.Buffer
		if err = src.SyncExport(ctx, s, stable, &nochange); err != nil {
			t.Fatal(err)
		}
		result, err := dst.ApplySync(ctx, s, choice, &nochange)
		if err != nil || result.Changed != 0 || result.State != last.State {
			t.Fatalf("idempotent sync %v", err)
		}
		sql(from, name, "ALTER TABLE ledger ADD COLUMN new_column text")
		if err = src.SyncExport(ctx, s, stable, &nochange); err == nil {
			t.Fatal("accepted schema drift")
		}
		sql(from, name, "ALTER TABLE ledger DROP COLUMN new_column")
		cl, err := dst.session(ctx, target.Endpoint, staging, true)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = cl.one("SELECT 1;"); err != nil {
			t.Fatal(err)
		}
		_, err = dst.PlanSync(ctx, s, choice)
		cl.close()
		dbFault(t, err, "SYNC_CLIENTS")
		sql(to, staging, `INSERT INTO "empty table" VALUES (911)`)
		_, err = dst.PlanSync(ctx, s, choice)
		dbFault(t, err, "SYNC_DRIFT")
		if sql(to, staging, `SELECT count(*) FROM "empty table"`) != "2" || before != sql(from, "postgres", "SELECT pg_postmaster_start_time()") || untouched != sql(to, "postgres", "SELECT pg_postmaster_start_time()") {
			t.Fatal("data or uptime changed")
		}
	})
	t.Run("relational data and competing plans", func(t *testing.T) {
		const db = "relational_fixture"
		sql(from, "postgres", "CREATE DATABASE "+db)
		sql(from, db, `CREATE TABLE parent(id int GENERATED ALWAYS AS IDENTITY PRIMARY KEY, txt text, display text GENERATED ALWAYS AS (upper(txt)) STORED);
CREATE TABLE child(id int REFERENCES parent ON DELETE CASCADE, note text);
CREATE TABLE audit(id int);
CREATE FUNCTION record_insert() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN INSERT INTO public.audit VALUES (NEW.id); RETURN NEW; END $$;
CREATE TRIGGER record_insert AFTER INSERT ON parent FOR EACH ROW EXECUTE FUNCTION record_insert();
CREATE TABLE readings(n int) PARTITION BY RANGE(n); CREATE TABLE early PARTITION OF readings FOR VALUES FROM (0) TO (1000);
CREATE SEQUENCE "odd' sequence" CACHE 4; SELECT nextval('"odd'' sequence"'); INSERT INTO parent(txt) VALUES ('old');
INSERT INTO child VALUES(1,'duplicate'),(1,'duplicate'); CREATE MATERIALIZED VIEW summary AS SELECT count(*) AS n FROM parent;`)
		cat, err := src.Catalog(ctx, s, ep)
		if err != nil {
			t.Fatal(err)
		}
		var token string
		for _, d := range cat.Databases {
			if d.Name == db {
				token = d.Token
			}
		}
		var dump bytes.Buffer
		if err = src.Export(ctx, s, ep, token, &dump); err != nil {
			t.Fatal(err)
		}
		archive, err := dst.Stage(ctx, s, ep, token, &dump)
		if err != nil {
			t.Fatal(err)
		}
		choice := SyncTarget{archive.ID, target.ID, target.ClusterID, db}
		if _, err = dst.Restore(ctx, s, archive.ID, target.ID, target.ClusterID, db); err != nil {
			t.Fatal(err)
		}
		old, err := dst.PlanSync(ctx, s, choice)
		if err != nil {
			t.Fatal("old plan", err)
		}
		current, err := dst.PlanSync(ctx, s, choice)
		if err != nil {
			t.Fatal(err)
		}
		sql(from, db, `BEGIN; DELETE FROM parent WHERE id=1; INSERT INTO parent(txt) VALUES ('new'),('later'); INSERT INTO child VALUES(2,'same'),(2,'same'); INSERT INTO readings VALUES (8),(8); SELECT nextval('"odd'' sequence"'); COMMIT;`)
		var payload bytes.Buffer
		if err = src.SyncExport(ctx, s, old, &payload); err != nil {
			t.Fatal(err)
		}
		if _, err = dst.ApplySync(ctx, s, choice, &payload); err == nil {
			t.Fatal("superseded plan applied")
		}
		// A rejected header intentionally leaves the rest of its transport unread.
		payload.Reset()
		if err = src.SyncExport(ctx, s, current, &payload); err != nil {
			t.Fatal(err)
		}
		applied, err := dst.ApplySync(ctx, s, choice, &payload)
		if err != nil {
			t.Fatal(err)
		}
		if applied.Changed != 4 || sql(to, db, "SELECT count(*) FROM child") != "2" || sql(to, db, "SELECT count(*) FROM audit") != "3" || sql(to, db, "SELECT display FROM parent WHERE id=2") != "NEW" || sql(to, db, "SELECT count(*) FROM readings") != "2" {
			t.Fatalf("relational verification %+v", applied)
		}
		next, err := dst.PlanSync(ctx, s, choice)
		if err != nil {
			t.Fatal(err)
		}
		sql(from, db, "REFRESH MATERIALIZED VIEW summary")
		err = src.SyncExport(ctx, s, next, &payload)
		dbFault(t, err, "SYNC_UNSUPPORTED")
		sql(to, db, `SELECT nextval('"odd'' sequence"')`)
		_, err = dst.PlanSync(ctx, s, choice)
		dbFault(t, err, "SYNC_DRIFT")
		sql(from, db, `CREATE ROLE fixture_limited_reader; GRANT SELECT ON parent TO fixture_limited_reader; ALTER TABLE parent ENABLE ROW LEVEL SECURITY; CREATE POLICY own ON parent FOR SELECT TO fixture_limited_reader USING (id<0)`)
		reader, err := src.session(ctx, Endpoint{ID: ep}, db, true)
		if err != nil {
			t.Fatal(err)
		}
		defer reader.close()
		if err = reader.send("BEGIN READ ONLY; SET LOCAL ROLE fixture_limited_reader;" + canonicalSQL); err != nil {
			t.Fatal(err)
		}
		if _, err = reader.one("SELECT count(*) FROM public.parent;"); err == nil {
			t.Fatal("a filtered source table was treated as a complete snapshot")
		}
	})
	t.Run("browse pages, identifiers and composite keys", func(t *testing.T) {
		sql(from, "unrelated", `CREATE SCHEMA "space schema"; CREATE TABLE "space schema"."people's table" ("Key" int, "other key" int, "note" text, PRIMARY KEY("other key","Key"), FOREIGN KEY("other key","Key") REFERENCES "space schema"."people's table"("other key","Key")); INSERT INTO "space schema"."people's table" SELECT n,1,NULL FROM generate_series(1,56) n`)
		cols := []string{}
		for i := 0; i < 35; i++ {
			cols = append(cols, fmt.Sprintf("c%d int", i))
		}
		sql(from, "unrelated", "CREATE TABLE wide("+strings.Join(cols, ",")+"); INSERT INTO wide(c34) VALUES (34)")
		cat, err := src.BrowseCatalog(ctx, ep)
		if err != nil {
			t.Fatal(err)
		}
		var db string
		for _, d := range cat.Databases {
			if d.Name == "unrelated" {
				db = d.Token
			}
		}
		list, err := src.BrowseTables(ctx, ep, db)
		if err != nil || len(list) != 2 {
			t.Fatal(err)
		}
		for _, r := range list {
			if r.Name == "wide" {
				page, err := src.BrowseRows(ctx, ep, db, r.OID, 0, 32)
				if err != nil || page.TotalColumns != 35 || len(page.Columns) != 3 || *page.Rows[0].Cells[2].Value != "34" {
					t.Fatal("wide page", err)
				}
			} else {
				first, err := src.BrowseRows(ctx, ep, db, r.OID, 0, 0)
				if err != nil || !first.More || len(first.Rows) != 50 || !first.Columns[0].Key || !first.Columns[1].Key || !first.Columns[0].Foreign || !first.Columns[1].Foreign {
					t.Fatal("first page", err)
				}
				last, err := src.BrowseRows(ctx, ep, db, r.OID, 50, 0)
				if err != nil || last.More || len(last.Rows) != 6 || *last.Rows[0].Cells[0].Value != "51" {
					t.Fatal("last page", err)
				}
			}
		}
	})
	f, err := os.OpenFile(filepath.Join(dst.Config.StateDir, archiveDir, a.ID, "archive.dump"), os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteAt([]byte{255}, 8)
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	_, err = dst.Restore(ctx, s, a.ID, target.ID, target.ClusterID, "damaged")
	dbFault(t, err, "VERIFY")
	if sql(to, "postgres", "SELECT count(*) FROM pg_database WHERE datname='damaged'") != "0" {
		t.Fatal("corrupt dump reached destination SQL")
	}
	// An unapplied policy role causes pg_restore to fail after creating tables.
	sql(from, name, "CREATE ROLE fixture_policy_role; CREATE POLICY role_dep ON ledger FOR SELECT TO fixture_policy_role USING (true)")
	var bad bytes.Buffer
	if err = src.Export(ctx, s, ep, token, &bad); err != nil {
		t.Fatal(err)
	}
	badArchive, err := dst.Stage(ctx, s, ep, token, &bad)
	if err != nil {
		t.Fatal(err)
	}
	_, err = dst.Restore(ctx, s, badArchive.ID, target.ID, target.ClusterID, "retry_db")
	dbFault(t, err, "RESTORE")
	if sql(to, "retry_db", "SELECT count(*) FROM pg_tables WHERE schemaname='public'") != "0" {
		t.Fatal("partial SQL restore was committed")
	}
	sql(to, "postgres", "CREATE ROLE fixture_policy_role")
	if _, err = dst.Restore(ctx, s, badArchive.ID, target.ID, target.ClusterID, "retry_db"); err != nil {
		t.Fatal("retry after rollback", err)
	}
	// Terminate only the disposable target backend while it is building an
	// index, after the archive's table data and large objects have been read.
	sql(from, name, "INSERT INTO ledger(id,n) VALUES (5000,'fixture index input')")
	sql(from, name, `CREATE FUNCTION fixture_index(i bigint) RETURNS bigint LANGUAGE plpgsql IMMUTABLE AS $$ BEGIN IF current_setting('fixture.block_index',true)='on' THEN PERFORM pg_sleep(30); END IF; RETURN i; END $$; CREATE INDEX fixture_slow ON ledger(fixture_index(id));`)
	sql(to, "postgres", "CREATE DATABASE interrupted_db")
	sql(to, "postgres", "ALTER DATABASE interrupted_db SET fixture.block_index='on'")
	var interrupted bytes.Buffer
	if err = src.Export(ctx, s, ep, token, &interrupted); err != nil {
		t.Fatal(err)
	}
	next, err := dst.Stage(ctx, s, ep, token, &interrupted)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := dst.Restore(ctx, s, next.ID, target.ID, target.ClusterID, "interrupted_db")
		done <- err
	}()
	killed := false
	for range 100 {
		if sql(to, "postgres", `SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname='interrupted_db' AND application_name='dockyard-migrator' AND wait_event='PgSleep'`) == "t" {
			killed = true
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !killed {
		t.Fatal("fixture missed the in-progress restore")
	}
	if err = <-done; err == nil {
		t.Fatal("reported a verified interrupted restore")
	}
	if sql(to, "interrupted_db", "SELECT count(*) FROM pg_tables WHERE schemaname='public'") != "0" || sql(to, "interrupted_db", "SELECT count(*) FROM pg_largeobject_metadata") != "0" {
		t.Fatal("interrupted transaction left data or large objects")
	}
	sql(to, "postgres", "ALTER DATABASE interrupted_db RESET fixture.block_index")
	if _, err = dst.Restore(ctx, s, next.ID, target.ID, target.ClusterID, "interrupted_db"); err != nil {
		t.Fatal("retry after disconnection", err)
	}

}
