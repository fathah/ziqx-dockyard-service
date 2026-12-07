package pgcopy

import (
	"bytes"
	"context"
	"io"
	"path/filepath"
	"reflect"
	"strings"

	"go.yaml.in/yaml/v3"
)

// A prepared app may need the service-level .env that the source runtime
// attached to its release. Accept only an explicitly reviewed Compose rewrite.
const maxPreparedCompose = 4 << 20

func (f setupFiles) appReceipt() string {
	return filepath.Join(f.stateDir, ".prepared-app-"+f.owner)
}

func (f setupFiles) matchesAppCompose(data []byte) bool {
	if f.stateDir == "" || len(data) > maxPreparedCompose {
		return false
	}
	file, err := privateFile(f.appReceipt())
	if err != nil {
		return false
	}
	defer file.Close()
	b, err := io.ReadAll(io.LimitReader(file, 130))
	previous, next, ok := strings.Cut(string(b), "\n")
	return err == nil && ok && hashRX.MatchString(previous) && hashRX.MatchString(next) && (sum(data) == previous || sum(data) == next)
}

func (f setupFiles) currentCompose() ([]byte, error) {
	file, err := privateFile(filepath.Join(f.dir, f.file))
	if err != nil {
		return nil, fail("SETUP_FOLDER")
	}
	defer file.Close()
	b, err := io.ReadAll(io.LimitReader(file, maxPreparedCompose+1))
	if err != nil || len(b) > maxPreparedCompose || !bytes.Equal(b, f.files[f.file]) && !f.matchesAppCompose(b) {
		return nil, fail("SETUP_FOLDER")
	}
	return b, nil
}

func withProjectEnv(raw []byte, service string) ([]byte, error) {
	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	services, _ := doc["services"].(map[string]any)
	svc, _ := services[service].(map[string]any)
	if svc == nil || svc["env_file"] != nil {
		return nil, fail("APP_CHANGED")
	}
	svc["env_file"] = ".env"
	return yaml.Marshal(doc)
}

func (h Host) reviewProjectEnv(ctx context.Context, f setupFiles, service string, before setupModel) ([]byte, string) {
	if _, ok := f.files[".env"]; !ok {
		return nil, ""
	}
	raw, err := f.currentCompose()
	if err != nil {
		return nil, ""
	}
	candidate, err := withProjectEnv(raw, service)
	if err != nil || len(candidate) > maxPreparedCompose {
		return nil, ""
	}
	args := f.args(f.dir)
	args[len(args)-1] = "-"
	after, err := h.readSetupModel(ctx, args, string(candidate))
	if err != nil || after.Services[service] == nil {
		return nil, ""
	}
	image, reason := reviewApp(f, service, after.Services[service])
	if reason != "" {
		return nil, ""
	}
	// Apart from the one verified environment the complete resolved model must agree.
	if original, ok := before.Services[service]["environment"]; ok {
		after.Services[service]["environment"] = original
	} else {
		delete(after.Services[service], "environment")
	}
	if !reflect.DeepEqual(before, after) {
		return nil, ""
	}
	return candidate, image
}
