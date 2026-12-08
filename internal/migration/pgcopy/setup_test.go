package pgcopy

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestProjectNameInSetupEnv(t *testing.T) {
	for _, assignment := range []string{"COMPOSE_PROJECT_NAME=source", " export 'COMPOSE_PROJECT_NAME' = source", `"COMPOSE_PROJECT_NAME"="source"`} {
		if hasSetupEnvControl([]byte(assignment + "\r\nAPP_ENV=prod\n")) {
			t.Fatal("rejected project name with an explicit destination namespace")
		}
		for _, other := range []string{"DOCKER_HOST=x", "COMPOSE_FILE=x", "export COMPOSE_PROJECT_NAME_EXTRA=x", "'BUILDX_CONFIG'=x"} {
			if !hasSetupEnvControl([]byte(assignment+"\n"+other)) || !hasSetupEnvControl([]byte(other+"\n"+assignment)) {
				t.Fatal("accepted another CLI control", other)
			}
		}
	}
}

func TestSetupUsesOnlyStagedEnvironmentReferences(t *testing.T) {
	const root = "/source/projects/site"
	files := map[string][]byte{".env": {}, "config/prod.env": {}}
	compose := func(refs string) []byte {
		return []byte("name: site\nservices:\n  app:\n    image: example/web\n    environment: {APP_LITERAL: /source/projects/site/.env}\n    env_file: " + refs + "\n")
	}
	input := compose("[/source/projects/site/.env, {path: /source/projects/site/config/prod.env, format: raw}, {path: /source/projects/site/optional.env, required: false}]")
	name, review, err := portableSetupCompose(input, files, root, "docker-compose.yml", map[string]bool{})
	if err != nil || name != "site" {
		t.Fatal(name, err)
	}
	var model struct {
		Services map[string]struct {
			Env         []any `yaml:"env_file"`
			Environment map[string]string
		}
	}
	if err := yaml.Unmarshal(review, &model); err != nil {
		t.Fatal(err)
	}
	app := model.Services["app"]
	if len(app.Env) != 3 || app.Env[0] != ".env" || app.Env[1].(map[string]any)["path"] != "config/prod.env" || app.Env[1].(map[string]any)["format"] != "raw" || app.Env[2].(map[string]any)["required"] != false || app.Environment["APP_LITERAL"] != root+"/.env" {
		t.Fatal("rebasing changed the environment rules")
	}
	if _, projected, err := portableSetupCompose(compose("./config/prod.env"), files, root, "compose.yml", map[string]bool{}); err != nil || projected != nil {
		t.Fatal("relative configuration should be used verbatim", err)
	}
	for _, tc := range []struct{ ref, code string }{
		{"/other/site/.env", "SETUP_FILE_PATH"},
		{"/source/projects/site-other/.env", "SETUP_FILE_PATH"},
		{"{path: /other/.env, required: false}", "SETUP_FILE_PATH"},
		{"../site/.env", "SETUP_FILE_PATH"},
		{"'${ENV_FILE}'", "SETUP_FILE_PATH"},
		{".dockyard/key.env", "SETUP_FILE_PATH"},
		{"resolved.json", "SETUP_FILE_PATH"},
		{"{path: missing.env}", "SETUP_ENV_FILE"},
		{"{path: missing.env, required: 'no'}", "SETUP_COMPOSE_PARSE"},
	} {
		_, _, err := portableSetupCompose(compose(tc.ref), files, root, "compose.yml", map[string]bool{})
		dbFault(t, err, tc.code)
	}
}

func TestSetupReviewsAPrivateProjectionAndPreservesMatchingDestinationFiles(t *testing.T) {
	live, review := t.TempDir(), t.TempDir()
	original := []byte("services: {app: {env_file: " + live + "/config/app.env}}\n")
	files := map[string][]byte{"config/app.env": []byte("VALUE='line one\nline two'\r\n")}
	_, portable, err := portableSetupCompose(original, files, live, "compose.yml", map[string]bool{})
	if err != nil {
		t.Fatal(err)
	}
	files["compose.yml"] = original
	f := setupFiles{file: "compose.yml", dir: live, owner: "fixture", files: files, reviewCompose: portable, dirs: map[string]bool{"config": true}}
	for _, dir := range []string{review, live} {
		if err := f.writeFiles(dir); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(filepath.Join(dir, f.file))
		if err != nil || (dir == live && !bytes.Equal(b, original)) || (dir == review && strings.Contains(string(b), live)) {
			t.Fatal("incorrect Compose materialization", err)
		}
	}
	if err := os.Chmod(live, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(live, setupMarker), []byte(f.owner), 0600); err != nil {
		t.Fatal(err)
	}
	if existing, err := f.checkFolder(); err != nil || !existing {
		t.Fatal("expected a resumable folder with a nested environment", err)
	}
	if err := os.Symlink(review, filepath.Join(live, "config", "unexpected")); err != nil {
		t.Fatal(err)
	}
	_, err = f.checkFolder()
	dbFault(t, err, "SETUP_FOLDER")
}

// This is the normalized Compose model, including default null command fields
// produced by Compose v5. Setup must check both storage and effective credentials.
func TestDatabaseSetupOnlyApprovesAnIsolatedComposeDatabase(t *testing.T) {
	const image = "postgres:16-alpine"
	const environment = `{"POSTGRES_USER":"app","POSTGRES_PASSWORD":"fixture-only"}`
	fixture := func() (setupFiles, setupModel) {
		f := setupFiles{name: "sample", owner: "fixture", resolved: map[string]json.RawMessage{"db": json.RawMessage(`{"image":"postgres:16-alpine","environment":` + environment + `}`)}}
		m := setupModel{Services: map[string]map[string]json.RawMessage{"db": {
			"image": json.RawMessage(`"postgres:16-alpine"`), "environment": json.RawMessage(environment),
			"command": json.RawMessage("null"), "entrypoint": json.RawMessage("null"),
			"volumes": json.RawMessage(`[{"type":"volume","source":"data","target":"/var/lib/postgresql/data"}]`),
		}}, Volumes: map[string]composeResource{"data": {Name: "sample_data"}}, Networks: map[string]composeResource{"default": {Name: "sample_default"}}}
		return f, m
	}
	f, m := fixture()
	m.Services["db"]["pull_policy"] = json.RawMessage(`"always"`)
	m.Services["db"]["security_opt"] = json.RawMessage(`["no-new-privileges:true"]`)
	plan, err := setupOptions(f, m, "a")
	if err != nil || len(plan.Options) != 1 || plan.Options[0].Image != image || plan.Options[0].Volume != "sample_data" {
		t.Fatal(plan, err)
	}
	other, err := setupOptions(f, m, "b")
	if err != nil || other.Options[0].Token == plan.Options[0].Token {
		t.Fatal("setup approval reused across snapshots")
	}
	tests := []struct {
		name, reason string
		edit         func(setupModel)
	}{
		{"build pull policy", "SETUP_PULL_POLICY", func(m setupModel) { m.Services["db"]["pull_policy"] = json.RawMessage(`"build"`) }},
		{"custom security profile", "SETUP_SERVICE", func(m setupModel) { m.Services["db"]["security_opt"] = json.RawMessage(`["seccomp:unconfined"]`) }},
		{"host mount", "SETUP_VOLUME", func(m setupModel) {
			m.Services["db"]["volumes"] = json.RawMessage(`[{"type":"bind","source":"/docker/db","target":"/var/lib/postgresql/data"}]`)
		}},
		{"external data volume", "SETUP_VOLUME", func(m setupModel) { m.Volumes["data"] = composeResource{Name: "shared", External: true} }},
		{"shared with sibling", "SETUP_VOLUME", func(m setupModel) {
			m.Services["web"] = map[string]json.RawMessage{"volumes": m.Services["db"]["volumes"]}
		}},
		{"volume driver options", "SETUP_VOLUME", func(m setupModel) {
			m.Volumes["data"] = composeResource{Name: "sample_data", Options: map[string]any{"type": "nfs"}}
		}},
		{"host network", "SETUP_SERVICE", func(m setupModel) { m.Services["db"]["network_mode"] = json.RawMessage(`"host"`) }},
		{"public database port", "SETUP_PORT", func(m setupModel) {
			m.Services["db"]["ports"] = json.RawMessage(`[{"target":5432,"published":"5432"}]`)
		}},
		{"different credentials", "SETUP_ENV", func(m setupModel) { m.Services["db"]["environment"] = json.RawMessage(`{"POSTGRES_PASSWORD":"other"}`) }},
		{"custom entrypoint", "SETUP_SERVICE", func(m setupModel) { m.Services["db"]["entrypoint"] = json.RawMessage(`["start-custom"]`) }},
		{"external network", "SETUP_NETWORK", func(m setupModel) { m.Networks["default"] = composeResource{Name: "other", External: true} }},
		{"unrelated image", "SETUP_NO_SERVICE", func(m setupModel) { m.Services["db"]["image"] = json.RawMessage(`"other.example/postgres:16"`) }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			f, m := fixture()
			test.edit(m)
			_, err := setupOptions(f, m, "a")
			dbFault(t, err, test.reason)
		})
	}
}
