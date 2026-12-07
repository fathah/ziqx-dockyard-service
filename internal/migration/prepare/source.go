package prepare

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/ziqx/ziqx-dockyard-service/internal/config"
	"github.com/ziqx/ziqx-dockyard-service/internal/model"
	"github.com/ziqx/ziqx-dockyard-service/internal/runtime"
	"github.com/ziqx/ziqx-dockyard-service/internal/secure"
	"github.com/ziqx/ziqx-dockyard-service/internal/state"
	"go.yaml.in/yaml/v3"
)

var envRevision = regexp.MustCompile(`^env-[0-9a-f]{32}$`)

type collector struct {
	*Bundle
	root      *os.Root
	dir, meta string
	parsed    map[string]bool
}

func Export(c config.Config, store *state.Store, s Selection) (*Bundle, error) {
	if !s.Valid() || c.ServerID != s.Source {
		return nil, model.Fail("MIGRATION_IDENTITY")
	}
	p, err := store.Project(s.Project)
	if err != nil {
		return nil, err
	}
	r, ok := p.Current()
	if !ok || !p.NativeCompose() || p.State != "running" || p.ID != s.Project {
		return nil, model.Fail("MIGRATION_RUNNING_COMPOSE_REQUIRED")
	}
	if busy, err := store.Busy(p.ID); err != nil || busy {
		return nil, model.Fail("PROJECT_BUSY")
	}
	dir := runtime.ProjectWorkingDirectory(c, p)
	folder := filepath.Base(dir)
	if !config.ID.MatchString(folder) || filepath.Dir(dir) != c.ProjectsRoot {
		return nil, model.Fail("MIGRATION_FILE_UNSAFE")
	}
	base, err := os.OpenRoot(c.ProjectsRoot)
	if err != nil {
		return nil, err
	}
	defer base.Close()
	st, err := base.Lstat(folder)
	if err != nil || !st.IsDir() {
		return nil, model.Fail("MIGRATION_FILE_UNSAFE")
	}
	root, err := base.OpenRoot(folder)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	st2, err := root.Stat(".")
	if err != nil || !os.SameFile(st, st2) {
		return nil, model.Fail("MIGRATION_SOURCE_CHANGED")
	}
	meta, err := filepath.Rel(dir, runtime.ProjectDirectory(c, p))
	if err != nil || meta != "." && meta != ".dockyard" {
		return nil, model.Fail("MIGRATION_FILE_UNSAFE")
	}
	b := &Bundle{Manifest: Manifest{Selection: s, Version: 1, Folder: folder, Release: r.ID, Instance: s.Service, Files: map[string]string{}}, Files: map[string][]byte{}}
	x := collector{Bundle: b, root: root, dir: dir, meta: meta, parsed: map[string]bool{}}
	if err = x.release("active", r, s.Service, true); err != nil {
		return nil, err
	}
	if instance, ok := p.ServiceInstances[s.Service]; ok {
		b.Manifest.Instance = instance.Name
		if err = x.release("instance", instance.Release, instance.Name, false); err != nil {
			return nil, err
		}
	}
	if err = x.draft(); err != nil {
		return nil, err
	}
	if err = x.working(p); err != nil {
		return nil, err
	}
	again, err := store.Project(p.ID)
	if err != nil {
		return nil, err
	}
	busy, err := store.Busy(p.ID)
	if err != nil || busy || !reflect.DeepEqual(again, p) {
		return nil, model.Fail("MIGRATION_SOURCE_CHANGED")
	}
	b.Digest = b.Manifest.digest()
	return b, nil
}

func (x *collector) release(group string, r model.Release, name string, source bool) error {
	if !config.ServiceName.MatchString(name) || !strings.HasPrefix(r.Compose, "cmp-") || !digestPattern.MatchString(strings.TrimPrefix(r.Compose, "cmp-")) || !envRevision.MatchString(r.Environment) {
		return model.Fail("MIGRATION_RELEASE_CHANGED")
	}
	compiled, err := readFile(x.root, filepath.Join(x.meta, "compose", r.Compose+".yml"), maxFile)
	var doc struct {
		Services map[string]json.RawMessage `json:"services"`
		Source   string                     `json:"x-dockyard-source-sha256"`
		Main     string                     `json:"x-dockyard-env-sha256"`
		Named    *string                    `json:"x-dockyard-env-files-sha256"`
	}
	if err != nil || "cmp-"+sum(compiled) != r.Compose || json.Unmarshal(compiled, &doc) != nil || doc.Services[name] == nil {
		return model.Fail("MIGRATION_RELEASE_CHANGED")
	}
	if err = x.add(group+"/resolved.json", compiled); err != nil {
		return err
	}
	env := filepath.Join(x.meta, "env", r.Environment)
	main, err := readFile(x.root, env+".env", 64<<10)
	if err != nil || sum(main) != doc.Main {
		return model.Fail("MIGRATION_ENV_CHANGED")
	}
	if err = x.add(group+"/.env", main); err != nil {
		return err
	}
	files := map[string]string{}
	d, err := openEntry(x.root, env+".files", true)
	if err == nil {
		names, err := d.Readdirnames(17)
		d.Close()
		if err != nil && err != io.EOF || len(names) > 16 {
			return model.Fail("MIGRATION_ENV_CHANGED")
		}
		for _, n := range names {
			if !runtime.ValidEnvFilename(n) {
				return model.Fail("MIGRATION_ENV_CHANGED")
			}
			data, err := readFile(x.root, filepath.Join(env+".files", n), 64<<10)
			if err != nil {
				return err
			}
			files[n] = string(data)
			if err = x.add(group+"/"+n, data); err != nil {
				return err
			}
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	encoded, _ := json.Marshal(files)
	if runtime.ValidateEnvFiles(string(main), files) != nil || doc.Named != nil && sum(encoded) != *doc.Named || doc.Named == nil && len(files) > 0 {
		return model.Fail("MIGRATION_ENV_CHANGED")
	}
	if source {
		data, err := readFile(x.root, filepath.Join(x.meta, "source", r.Compose+".yml"), 64<<10)
		if err != nil || sum(data) != doc.Source {
			return model.Fail("MIGRATION_RELEASE_CHANGED")
		}
		return x.compose(group, "compose.yml", ".", data)
	}
	return nil
}

func (x *collector) draft() error {
	dir := filepath.Join(x.meta, "draft")
	raw, ok, err := optional(x.root, filepath.Join(dir, "draft.json"), 1<<20)
	if err != nil {
		return err
	}
	var draft struct {
		Version int               `json:"version"`
		Compose string            `json:"compose_yaml"`
		Main    string            `json:"env_file"`
		Files   map[string]string `json:"env_files"`
	}
	if ok {
		if err := secure.Decode(raw, &draft); err != nil || draft.Version != 1 {
			return model.Fail("MIGRATION_DRAFT_INVALID")
		}
	} else {
		c, hasC, e := optional(x.root, filepath.Join(dir, "compose.yml"), 64<<10)
		if e != nil {
			return e
		}
		m, hasM, e := optional(x.root, filepath.Join(dir, ".env"), 64<<10)
		if e != nil {
			return e
		}
		f, hasF, e := optional(x.root, filepath.Join(dir, ".env-files.json"), 1<<20)
		if e != nil {
			return e
		}
		if !hasC && !hasM && !hasF {
			return nil
		}
		if !hasC || !hasM || hasF && secure.Decode(f, &draft.Files) != nil {
			return model.Fail("MIGRATION_DRAFT_INVALID")
		}
		draft.Compose, draft.Main = string(c), string(m)
	}
	if len(draft.Compose) > 64<<10 || runtime.ValidateEnvFiles(draft.Main, draft.Files) != nil {
		return model.Fail("MIGRATION_DRAFT_INVALID")
	}
	if err = x.add("draft/.env", []byte(draft.Main)); err != nil {
		return err
	}
	for name, v := range draft.Files {
		if err = x.add("draft/"+name, []byte(v)); err != nil {
			return err
		}
	}
	return x.compose("draft", "compose.yml", ".", []byte(draft.Compose))
}

func (x *collector) working(p model.Project) error {
	dir, err := x.root.Open(".")
	if err != nil {
		return err
	}
	names, err := dir.Readdirnames(4097)
	dir.Close()
	if err != nil && err != io.EOF || len(names) > 4096 {
		return model.Fail("MIGRATION_LIMIT")
	}
	var composes []string
	if p.Adoption != nil {
		for _, file := range p.Adoption.ConfigFiles {
			n, err := ProjectReference(x.dir, ".", file)
			if err != nil {
				return err
			}
			composes = append(composes, n)
		}
	}
	for _, name := range names {
		switch {
		case name == ".env", strings.HasPrefix(name, ".env."), strings.HasSuffix(name, ".env") && (x.meta != "." || name != "blue.env" && name != "green.env"):
			data, err := readFile(x.root, name, 64<<10)
			if err != nil {
				return err
			}
			if err = x.add("working/"+name, data); err != nil {
				return err
			}
		case (strings.HasPrefix(name, "compose.") || strings.HasPrefix(name, "docker-compose.")) && (strings.HasSuffix(name, ".yml") || strings.HasSuffix(name, ".yaml")):
			composes = append(composes, name)
		}
	}
	slices.Sort(composes)
	for _, name := range slices.Compact(composes) {
		data, err := readFile(x.root, name, 64<<10)
		if err != nil {
			return err
		}
		// Dockyard selects the working directory explicitly for adopted stacks,
		// including when an override lives in a subdirectory.
		if err = x.compose("working", name, ".", data); err != nil {
			return err
		}
	}
	return nil
}

// ProjectReference returns the project-relative path of a literal Compose
// reference. It never opens the referenced file.
func ProjectReference(directory, base, ref string) (string, error) {
	bad := model.Fail("MIGRATION_REFERENCE_UNSUPPORTED")
	if ref == "" || strings.ContainsAny(ref, "$~\\") {
		return "", bad
	}
	if filepath.IsAbs(ref) {
		rel, err := filepath.Rel(directory, ref)
		if err != nil {
			return "", bad
		}
		ref = rel
	} else {
		ref = filepath.Join(base, ref)
	}
	if !validPath(ref) || strings.HasPrefix(ref, ".dockyard/") {
		return "", bad
	}
	return ref, nil
}

func (x *collector) compose(group, name, base string, data []byte) error {
	key := group + "/" + name
	if err := x.add(key, data); err != nil {
		return err
	}
	visit := key + ":" + base
	if x.parsed[visit] {
		return nil
	}
	x.parsed[visit] = true
	var doc struct {
		Include  any                              `yaml:"include"`
		Configs  map[string]struct{ File string } `yaml:"configs"`
		Secrets  map[string]struct{ File string } `yaml:"secrets"`
		Services map[string]struct {
			Env     any `yaml:"env_file"`
			Extends any `yaml:"extends"`
		} `yaml:"services"`
	}
	decoder := yaml.NewDecoder(strings.NewReader(string(data)))
	var extra any
	if decoder.Decode(&doc) != nil || decoder.Decode(&extra) != io.EOF {
		return model.Fail("MIGRATION_COMPOSE_INVALID")
	}
	dependency := func(ref string, required bool, kind string) error {
		rel, err := ProjectReference(x.dir, base, ref)
		if err != nil {
			return err
		}
		if group == "active" && filepath.IsAbs(ref) {
			x.Manifest.SourceDirectory = x.dir
		}
		if _, exists := x.Files[group+"/"+rel]; exists && kind == "env" && (rel == ".env" || runtime.ValidEnvFilename(rel)) {
			return nil
		}
		limit := 64 << 10
		if kind == "resource" {
			limit = maxFile
		}
		b, ok, err := optional(x.root, rel, limit)
		if err != nil {
			return err
		}
		if !ok {
			if !required {
				return nil
			}
			return model.Fail("MIGRATION_REFERENCE_MISSING")
		}
		if kind == "include" {
			subdir := filepath.Dir(rel)
			if subdir != "." {
				env := filepath.Join(subdir, ".env")
				implicit, ok, err := optional(x.root, env, 64<<10)
				if err != nil {
					return err
				}
				if ok {
					if err = x.add(group+"/"+env, implicit); err != nil {
						return err
					}
				}
			}
			return x.compose(group, rel, subdir, b)
		}
		if kind == "extends" {
			// Compose versions can rebase paths in extended files. For an
			// external directory, avoid certifying an ambiguous env_file.
			if filepath.Dir(rel) != base {
				return model.Fail("MIGRATION_REFERENCE_UNSUPPORTED")
			}
			return x.compose(group, rel, base, b)
		}
		return x.add(group+"/"+rel, b)
	}
	// Long-form include can change the project directory and interpolation
	// environment. Reject it until those semantics can be reproduced exactly.
	for _, raw := range list(doc.Include) {
		ref, ok := raw.(string)
		if !ok {
			return model.Fail("MIGRATION_REFERENCE_UNSUPPORTED")
		}
		if err := dependency(ref, true, "include"); err != nil {
			return err
		}
	}
	for _, resources := range []map[string]struct{ File string }{doc.Configs, doc.Secrets} {
		for _, def := range resources {
			if def.File != "" {
				if err := dependency(def.File, true, "resource"); err != nil {
					return err
				}
			}
		}
	}
	for _, svc := range doc.Services {
		if ext, ok := svc.Extends.(map[string]any); ok && ext["file"] != nil {
			ref, _ := ext["file"].(string)
			if err := dependency(ref, true, "extends"); err != nil {
				return err
			}
		}
		for _, raw := range list(svc.Env) {
			ref, _ := raw.(string)
			required := true
			if obj, ok := raw.(map[string]any); ok {
				ref, _ = obj["path"].(string)
				if v, present := obj["required"]; present {
					var valid bool
					required, valid = v.(bool)
					if !valid {
						return model.Fail("MIGRATION_REFERENCE_UNSUPPORTED")
					}
				}
			}
			if err := dependency(ref, required, "env"); err != nil {
				return err
			}
		}
	}
	return nil
}

func list(v any) []any {
	if v == nil {
		return nil
	}
	if entries, ok := v.([]any); ok {
		return entries
	}
	return []any{v}
}
