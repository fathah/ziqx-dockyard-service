package pgcopy

import (
	"bytes"
	"io"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ziqx/ziqx-dockyard-service/internal/migration/prepare"
	"go.yaml.in/yaml/v3"
)

func reservedSetupPath(path string) bool {
	for _, part := range strings.Split(path, "/") {
		if strings.HasPrefix(part, ".dockyard") {
			return true
		}
	}
	return false
}

// Adoption saves Compose's normalized model, which can include absolute
// env_file paths even when the author wrote ".env". Resolve them against the
// exporter’s verified project directory, never the destination filesystem.
// A nil projection means the original Compose can also be used for review.
func portableSetupCompose(raw []byte, files map[string][]byte, sourceDir, composeFile string, resources map[string]bool) (string, []byte, error) {
	var doc map[string]any
	decoder := yaml.NewDecoder(bytes.NewReader(raw))
	var extra any
	if decoder.Decode(&doc) != nil || decoder.Decode(&extra) != io.EOF {
		return "", nil, fail("SETUP_COMPOSE_PARSE")
	}
	services, ok := doc["services"].(map[string]any)
	if !ok || len(services) == 0 {
		return "", nil, fail("SETUP_COMPOSE_PARSE")
	}
	name, ok := doc["name"].(string)
	if doc["name"] != nil && !ok {
		return "", nil, fail("SETUP_PROJECT_NAME")
	}
	if doc["include"] != nil || doc["models"] != nil {
		return "", nil, fail("SETUP_AUXILIARY")
	}
	changed := false
	for _, kind := range []string{"configs", "secrets"} {
		if doc[kind] == nil {
			continue
		}
		declarations, ok := doc[kind].(map[string]any)
		if !ok {
			return "", nil, fail("SETUP_AUXILIARY")
		}
		for _, value := range declarations {
			def, ok := value.(map[string]any)
			ref, hasFile := def["file"].(string)
			if !ok || !hasFile {
				return "", nil, fail("SETUP_AUXILIARY")
			}
			for key := range def {
				if key != "file" && key != "name" {
					return "", nil, fail("SETUP_AUXILIARY")
				}
			}
			rel, err := prepare.ProjectReference(sourceDir, ".", ref)
			if err != nil || reservedSetupPath(rel) || rel == composeFile || rel == "resolved.json" {
				return "", nil, fail("SETUP_FILE_PATH")
			}
			if _, exists := files[rel]; !exists {
				return "", nil, fail("SETUP_ENV_FILE")
			}
			resources[rel] = true
			if filepath.IsAbs(ref) {
				def["file"], changed = rel, true
			}
		}
	}
	for _, v := range services {
		svc, ok := v.(map[string]any)
		if !ok {
			return "", nil, fail("SETUP_COMPOSE_PARSE")
		}
		if svc["extends"] != nil || svc["provider"] != nil || svc["label_file"] != nil || svc["credential_spec"] != nil {
			return "", nil, fail("SETUP_AUXILIARY")
		}
		if svc["env_file"] == nil {
			continue
		}
		entries, list := svc["env_file"].([]any)
		if !list {
			entries = []any{svc["env_file"]}
		}
		for i, entry := range entries {
			object, long := entry.(map[string]any)
			path, _ := entry.(string)
			required := true
			if long {
				path, _ = object["path"].(string)
				if flag, exists := object["required"]; exists {
					if required, ok = flag.(bool); !ok {
						return "", nil, fail("SETUP_COMPOSE_PARSE")
					}
				}
			}
			rel, err := prepare.ProjectReference(sourceDir, ".", path)
			if err != nil || reservedSetupPath(rel) || rel == composeFile || rel == "resolved.json" || slices.Contains(strings.Split(path, "/"), "..") {
				return "", nil, fail("SETUP_FILE_PATH")
			}
			if _, exists := files[rel]; !exists && required {
				return "", nil, fail("SETUP_ENV_FILE")
			}
			if filepath.IsAbs(path) {
				if long {
					object["path"] = rel
				} else {
					entries[i] = rel
				}
				changed = true
			}
		}
		if !list {
			svc["env_file"] = entries[0]
		}
	}
	if !changed {
		return name, nil, nil
	}
	portable, err := yaml.Marshal(doc)
	if err != nil {
		return "", nil, fail("SETUP_COMPOSE_PARSE")
	}
	return name, portable, nil
}
