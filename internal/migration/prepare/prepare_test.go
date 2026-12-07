package prepare

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/ziqx/ziqx-dockyard-service/internal/config"
	"github.com/ziqx/ziqx-dockyard-service/internal/model"
	"github.com/ziqx/ziqx-dockyard-service/internal/runtime"
	"github.com/ziqx/ziqx-dockyard-service/internal/state"
)

func put(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}

func fixture(t *testing.T) (config.Config, *state.Store, Selection, string, model.Project) {
	t.Helper()
	dir := t.TempDir()
	c := config.Config{ServerID: "old", ProjectsRoot: filepath.Join(dir, "projects"), StateDir: filepath.Join(dir, "state")}
	db, err := state.Open(c.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	s := Selection{"old", "new", "site", "web"}
	working := filepath.Join(c.ProjectsRoot, "original")
	p := model.Project{ID: "site", State: "running", Mode: "compose", Active: "blue", StorageFolder: "original", Adoption: &model.Adoption{SourceName: "original", ConfigFiles: []string{filepath.Join(working, "stack.yml")}}}
	meta := runtime.ProjectDirectory(c, p)
	source := []byte("# exact bytes\r\ninclude: [pieces/app.yaml]\r\nservices:\r\n  web:\r\n    image: example/web\r\n    env_file: [" + filepath.Join(working, ".env.web") + ", config/secrets.env]\r\n  worker:\r\n    image: example/worker\r\n")
	source = append(source, []byte("configs: {lb: {file: ./haproxy.cfg}}\r\nsecrets: {firebase: {file: ./firebase-admin.json}}\r\n")...)
	put(t, filepath.Join(working, "haproxy.cfg"), []byte("fixture bindings"))
	put(t, filepath.Join(working, "firebase-admin.json"), []byte("fixture credentials"))
	createRelease := func(name, letter, main string, named map[string]string) model.Release {
		r := model.Release{ID: "release-" + letter, Environment: "env-" + strings.Repeat(letter, 32)}
		files, _ := json.Marshal(named)
		b, _ := json.Marshal(map[string]any{"services": map[string]any{name: map[string]any{"environment": map[string]string{"SECRET": "compiled-value"}}}, "x-dockyard-env-sha256": sum([]byte(main)), "x-dockyard-env-files-sha256": sum(files), "x-dockyard-source-sha256": sum(source)})
		r.Compose = "cmp-" + sum(b)
		put(t, filepath.Join(meta, "compose", r.Compose+".yml"), b)
		put(t, filepath.Join(meta, "env", r.Environment+".env"), []byte(main))
		for n, v := range named {
			put(t, filepath.Join(meta, "env", r.Environment+".files", n), []byte(v))
		}
		return r
	}
	base := createRelease("web", "a", "MAIN=active\r\n", map[string]string{".env.web": "TOKEN=live\n"})
	updated := createRelease("web-v2", "b", "MAIN=instance\n", map[string]string{".env.web": ""})
	p.Slots = map[string]model.Release{"blue": base}
	p.ServiceInstances = map[string]model.ServiceInstance{"web": {Name: "web-v2", Release: updated}}
	raw, _ := json.Marshal(p)
	if _, err = db.DB.Exec("INSERT INTO projects(id,data) VALUES(?,?)", p.ID, raw); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(meta, "source", base.Compose+".yml"), source)
	for name, value := range map[string]string{"stack.yml": string(source), ".env": "MAIN=working\n", ".env.web": "TOKEN=mirror\n", ".env.extra": "", "config/secrets.env": "MULTI='first\nsecond'\r\n", "pieces/app.yaml": "services: {api: {image: example/app}}\n", "pieces/.env": "INCLUDE=1\n", "db-volume/PG_VERSION": "16", "objects/blob": "opaque"} {
		put(t, filepath.Join(working, name), []byte(value))
	}
	if _, err = runtime.SaveDraft(c, p, "services: {web: {image: next}}\n", "MAIN=draft\n", map[string]string{".env.web": "DRAFT=true\n"}); err != nil {
		t.Fatal(err)
	}
	return c, db, s, working, p
}

func tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	m := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, e := os.ReadFile(path)
		if e == nil {
			m[path] = sum(b)
		}
		return e
	})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestServiceRoundTripWithoutWorkloadChanges(t *testing.T) {
	c, db, s, working, _ := fixture(t)
	before := tree(t, working)
	if _, err := db.DB.Exec("PRAGMA query_only=ON"); err != nil {
		t.Fatal(err)
	}
	b, err := Export(c, db, s)
	if err != nil {
		t.Fatal(err)
	}
	if b.Manifest.SourceDirectory != working {
		t.Fatal("the active release's absolute environment references lost their project directory")
	}
	check := map[string]string{"active/.env": "MAIN=active\r\n", "active/.env.web": "TOKEN=live\n", "working/.env.web": "TOKEN=mirror\n", "working/.env.extra": "", "instance/.env": "MAIN=instance\n", "instance/.env.web": "", "draft/.env": "MAIN=draft\n", "draft/.env.web": "DRAFT=true\n", "active/config/secrets.env": "MULTI='first\nsecond'\r\n", "working/pieces/.env": "INCLUDE=1\n", "active/pieces/.env": "INCLUDE=1\n"}
	check["active/haproxy.cfg"] = "fixture bindings"
	check["working/firebase-admin.json"] = "fixture credentials"
	for n, want := range check {
		v, ok := b.Files[n]
		if !ok || string(v) != want {
			t.Fatalf("missing or incorrect bytes in %s", n)
		}
	}
	for name := range b.Files {
		if strings.Contains(name, "db-volume") || strings.Contains(name, "objects/") {
			t.Fatal("read workload data")
		}
	}
	if !bytes.Equal(b.Files["active/compose.yml"], b.Files["working/stack.yml"]) {
		t.Fatal("editable Compose changed")
	}
	dest := t.TempDir()
	live := filepath.Join(dest, "projects", "original", "compose.yml")
	put(t, live, []byte("live destination project"))
	target := filepath.Join(dest, "state")
	if err = os.Mkdir(target, 0700); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := Stage(target, "new", s, b)
			if err != nil || !reflect.DeepEqual(r, b.Receipt()) {
				t.Errorf("concurrent staging failed: %v", err)
			}
		}()
	}
	wg.Wait()
	r, err := Verify(target, "new", s, b.Digest)
	if err != nil {
		t.Fatal(err)
	}
	safe, _ := json.Marshal(r)
	if bytes.Contains(safe, []byte("TOKEN=")) || bytes.Contains(safe, []byte("compiled-value")) {
		t.Fatal("receipt contains secrets")
	}
	for n, raw := range b.Files {
		copy, err := os.ReadFile(filepath.Join(target, stageName, b.Digest, n))
		if err != nil || !bytes.Equal(copy, raw) {
			t.Fatalf("staged file mismatch %s", n)
		}
	}
	if got, err := os.ReadFile(live); err != nil || string(got) != "live destination project" || !reflect.DeepEqual(tree(t, working), before) {
		t.Fatal("live files changed")
	}
	entries, _ := os.ReadDir(filepath.Join(target, stageName))
	if len(entries) != 1 {
		t.Fatal("retry created extra snapshots")
	}
	put(t, filepath.Join(working, ".env"), []byte("MAIN=changed"))
	next, err := Export(c, db, s)
	if err != nil || next.Digest == r.Digest {
		t.Fatal("source drift went undetected", err)
	}
	if _, err = Verify(target, "new", s, next.Digest); err == nil {
		t.Fatal("stale snapshot verified against changed source")
	}
	if _, err = Stage(target, "new", s, next); err != nil {
		t.Fatal(err)
	}
	if _, err = Verify(target, "new", s, r.Digest); err != nil {
		t.Fatal("earlier snapshot was overwritten")
	}
}

func TestStageRejectsTamperingAndConfusedTargets(t *testing.T) {
	c, db, s, _, _ := fixture(t)
	b, err := Export(c, db, s)
	if err != nil {
		t.Fatal(err)
	}
	target := t.TempDir()
	if _, err = Stage(target, "old", s, b); err == nil {
		t.Fatal("accepted reversed host")
	}
	wrong := s
	wrong.Service = "worker"
	if _, err = Stage(target, "new", wrong, b); err == nil {
		t.Fatal("accepted wrong service")
	}
	data := b.Files["draft/.env"]
	delete(b.Files, "draft/.env")
	if _, err = Stage(target, "new", s, b); err == nil {
		t.Fatal("accepted missing file")
	}
	b.Files["draft/.env"] = data
	pristine := b.Digest
	b.Manifest.Files["working/../../escape"] = sum(nil)
	b.Files["working/../../escape"] = nil
	b.Digest = b.Manifest.digest()
	if _, err = Stage(target, "new", s, b); err == nil {
		t.Fatal("accepted traversal")
	}
	delete(b.Manifest.Files, "working/../../escape")
	delete(b.Files, "working/../../escape")
	b.Digest = pristine
	if items, _ := os.ReadDir(target); len(items) != 0 {
		t.Fatal("invalid packages created staging files")
	}
	if _, err = Stage(target, "new", s, b); err != nil {
		t.Fatal(err)
	}
	badFile := filepath.Join(target, stageName, b.Digest, "draft/.env")
	put(t, badFile, []byte("tampered"))
	if _, err = Verify(target, "new", s, b.Digest); err == nil {
		t.Fatal("accepted corrupt stage")
	}
	if _, err = Stage(target, "new", s, b); err == nil {
		t.Fatal("silently overwrote corrupt stage")
	}
	if got, _ := os.ReadFile(badFile); string(got) != "tampered" {
		t.Fatal("damaged stage overwritten")
	}
}

func TestExportRefusesIncompleteOrUnsafeSources(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(*testing.T, string, config.Config, model.Project)
	}{
		{"missing referenced environment", func(t *testing.T, w string, _ config.Config, _ model.Project) {
			os.Remove(filepath.Join(w, "config/secrets.env"))
		}},
		{"linked directory", func(t *testing.T, w string, _ config.Config, _ model.Project) {
			os.Rename(filepath.Join(w, "config"), filepath.Join(w, "real"))
			os.Symlink("real", filepath.Join(w, "config"))
		}},
		{"linked .env", func(t *testing.T, w string, _ config.Config, _ model.Project) {
			os.Remove(filepath.Join(w, ".env"))
			os.Symlink("/dev/null", filepath.Join(w, ".env"))
		}},
		{"dynamic draft reference", func(t *testing.T, _ string, c config.Config, p model.Project) {
			_, err := runtime.SaveDraft(c, p, "services: {web: {env_file: '${WHICH}'}}", "", nil)
			if err != nil {
				t.Fatal(err)
			}
		}},
		{"external draft reference", func(t *testing.T, _ string, c config.Config, p model.Project) {
			_, err := runtime.SaveDraft(c, p, "services: {web: {env_file: /etc/passwd}}", "", nil)
			if err != nil {
				t.Fatal(err)
			}
		}},
		{"mismatched release environment", func(t *testing.T, _ string, c config.Config, p model.Project) {
			r, _ := p.Current()
			put(t, runtime.EnvironmentPath(c, p, r.Environment), []byte("different"))
		}},
		{"unsafe raw named file", func(t *testing.T, w string, _ config.Config, _ model.Project) {
			os.Symlink("../site", filepath.Join(w, ".env.link"))
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			c, db, s, w, p := fixture(t)
			test.change(t, w, c, p)
			if _, err := Export(c, db, s); err == nil {
				t.Fatal("partial export succeeded")
			}
		})
	}
}
