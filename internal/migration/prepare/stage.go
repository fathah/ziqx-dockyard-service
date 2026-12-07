package prepare

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/ziqx/ziqx-dockyard-service/internal/model"
	"github.com/ziqx/ziqx-dockyard-service/internal/secure"
)

func (m Manifest) validate(s Selection, digest string) error {
	if !s.Valid() || m.Selection != s || m.Version != 1 || m.digest() != digest || !digestPattern.MatchString(digest) || !validPath(m.Folder) || strings.Contains(m.Folder, "/") || m.Release == "" || len(m.Release) > 128 || len(m.Files) > maxFiles {
		return model.Fail("MIGRATION_VERIFY_FAILED")
	}
	if d := m.SourceDirectory; d != "" && (!filepath.IsAbs(d) || filepath.Clean(d) != d || filepath.Base(d) != m.Folder) {
		return model.Fail("MIGRATION_VERIFY_FAILED")
	}
	for name, hash := range m.Files {
		group, _, ok := strings.Cut(name, "/")
		if !validPath(name) || !ok || group != "active" && group != "instance" && group != "working" && group != "draft" || !digestPattern.MatchString(hash) {
			return model.Fail("MIGRATION_VERIFY_FAILED")
		}
	}
	for _, name := range []string{"active/compose.yml", "active/.env", "active/resolved.json"} {
		if _, ok := m.Files[name]; !ok {
			return model.Fail("MIGRATION_VERIFY_FAILED")
		}
	}
	return nil
}

func privateDir(path string) error {
	st, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !st.IsDir() || st.Mode().Perm() != 0700 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return model.Fail("MIGRATION_STAGE_UNSAFE")
	}
	return nil
}

func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

const stageName = "migration-staging"

func Stage(stateDir, server string, s Selection, b *Bundle) (Receipt, error) {
	if s.Destination != server || !s.Valid() {
		return Receipt{}, model.Fail("MIGRATION_IDENTITY")
	}
	m := b.Manifest
	if err := m.validate(s, b.Digest); err != nil {
		return Receipt{}, err
	}
	if len(b.Files) != len(m.Files) {
		return Receipt{}, model.Fail("MIGRATION_VERIFY_FAILED")
	}
	total := 0
	for name, data := range b.Files {
		total += len(data)
		if len(data) > maxFile || total > maxTotal || m.Files[name] != sum(data) {
			return Receipt{}, model.Fail("MIGRATION_VERIFY_FAILED")
		}
	}
	root := filepath.Join(stateDir, stageName)
	if err := os.Mkdir(root, 0700); err != nil && !errors.Is(err, fs.ErrExist) {
		return Receipt{}, err
	}
	if err := privateDir(root); err != nil {
		return Receipt{}, err
	}
	if err := syncDir(stateDir); err != nil {
		return Receipt{}, err
	}
	// Serialize final publication (including retries) on this private directory.
	lock, err := os.Open(root)
	if err != nil {
		return Receipt{}, err
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return Receipt{}, err
	}
	final := filepath.Join(root, b.Digest)
	if _, err = os.Lstat(final); err == nil {
		return Verify(stateDir, server, s, b.Digest)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return Receipt{}, err
	}
	tmp, err := os.MkdirTemp(root, ".pending-")
	if err != nil {
		return Receipt{}, err
	}
	defer os.RemoveAll(tmp)
	for name, data := range b.Files {
		path := filepath.Join(tmp, name)
		if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return Receipt{}, err
		}
		if err = secure.Atomic(path, data, 0600); err != nil {
			return Receipt{}, err
		}
	}
	manifest, _ := json.Marshal(m)
	if err = secure.Atomic(filepath.Join(tmp, "manifest.json"), manifest, 0600); err != nil {
		return Receipt{}, err
	}
	if _, err = verifyDirectory(tmp, s, b.Digest); err != nil {
		return Receipt{}, err
	}
	if err = filepath.WalkDir(tmp, func(path string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			return syncDir(path)
		}
		return err
	}); err != nil {
		return Receipt{}, err
	}
	if err = os.Rename(tmp, final); err != nil {
		return Receipt{}, err
	}
	if err = syncDir(root); err != nil {
		return Receipt{}, err
	}
	return Verify(stateDir, server, s, b.Digest)
}

func Verify(stateDir, server string, s Selection, digest string) (Receipt, error) {
	if !s.Valid() || s.Destination != server || !digestPattern.MatchString(digest) {
		return Receipt{}, model.Fail("MIGRATION_IDENTITY")
	}
	dir := filepath.Join(stateDir, stageName)
	if err := privateDir(dir); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return Receipt{}, model.Fail("MIGRATION_STAGE_MISSING")
		}
		return Receipt{}, err
	}
	path := filepath.Join(dir, digest)
	if err := privateDir(path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return Receipt{}, model.Fail("MIGRATION_STAGE_MISSING")
		}
		return Receipt{}, err
	}
	return verifyDirectory(path, s, digest)
}

func verifyDirectory(path string, s Selection, digest string) (Receipt, error) {
	bad := model.Fail("MIGRATION_VERIFY_FAILED")
	root, err := os.OpenRoot(path)
	if err != nil {
		return Receipt{}, bad
	}
	defer root.Close()
	meta, err := readFile(root, "manifest.json", 128<<10)
	var m Manifest
	if err != nil || secure.Decode(meta, &m) != nil || m.validate(s, digest) != nil {
		return Receipt{}, bad
	}
	seen, total := 0, 0
	err = fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return bad
		}
		st, err := d.Info()
		if err != nil || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
			return bad
		}
		if d.IsDir() {
			if st.Mode().Perm() != 0700 {
				return bad
			}
			return nil
		}
		if st.Mode().Perm() != 0600 || !st.Mode().IsRegular() {
			return bad
		}
		if name == "manifest.json" {
			return nil
		}
		want, ok := m.Files[name]
		if !ok {
			return bad
		}
		bytes, err := readFile(root, name, maxFile)
		total += len(bytes)
		if err != nil || total > maxTotal || sum(bytes) != want {
			return bad
		}
		seen++
		return nil
	})
	if err != nil || seen != len(m.Files) {
		return Receipt{}, bad
	}
	return m.receipt(), nil
}

func (b *Bundle) Receipt() Receipt { return b.Manifest.receipt() }

// StagedProjects reads manifest metadata only. ActiveFiles verifies the selected
// bundle before any of its contents can be used. Only valid receipts are
// candidates for the destination folder's separate ownership check.
func StagedProjects(stateDir, server, folder string) ([]Receipt, error) {
	dir := filepath.Join(stateDir, stageName)
	if err := privateDir(dir); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var matches []Receipt
	for _, entry := range entries {
		if !digestPattern.MatchString(entry.Name()) {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		if err := privateDir(path); err != nil {
			continue
		}
		root, err := os.OpenRoot(path)
		if err != nil {
			continue
		}
		raw, err := readFile(root, "manifest.json", 128<<10)
		root.Close()
		var m Manifest
		if err == nil && secure.Decode(raw, &m) == nil && m.Destination == server && m.Folder == folder && m.validate(m.Selection, entry.Name()) == nil {
			matches = append(matches, m.receipt())
		}
	}
	return matches, nil
}

// ActiveFiles returns only the verified release and its project-local dependencies.
// Drafts and working-tree edits must never be used to start a destination service.
func ActiveFiles(stateDir, server string, s Selection, digest string) (Manifest, map[string][]byte, error) {
	if _, err := Verify(stateDir, server, s, digest); err != nil {
		return Manifest{}, nil, err
	}
	root, err := os.OpenRoot(filepath.Join(stateDir, stageName, digest))
	if err != nil {
		return Manifest{}, nil, err
	}
	defer root.Close()
	var m Manifest
	meta, err := readFile(root, "manifest.json", 128<<10)
	if err != nil || secure.Decode(meta, &m) != nil || m.validate(s, digest) != nil {
		return Manifest{}, nil, model.Fail("MIGRATION_VERIFY_FAILED")
	}
	files := map[string][]byte{}
	for path, hash := range m.Files {
		name, active := strings.CutPrefix(path, "active/")
		if !active {
			continue
		}
		data, err := readFile(root, path, maxFile)
		if err != nil || sum(data) != hash {
			return Manifest{}, nil, model.Fail("MIGRATION_VERIFY_FAILED")
		}
		files[name] = data
	}
	return m, files, nil
}
