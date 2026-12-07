package pgcopy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/ziqx/ziqx-dockyard-service/internal/config"
	"github.com/ziqx/ziqx-dockyard-service/internal/migration/prepare"
	"github.com/ziqx/ziqx-dockyard-service/internal/migration/volumes"
	"github.com/ziqx/ziqx-dockyard-service/internal/migration/wire"
	"github.com/ziqx/ziqx-dockyard-service/internal/model"
	dy "github.com/ziqx/ziqx-dockyard-service/internal/runtime"
	"github.com/ziqx/ziqx-dockyard-service/internal/secure"
)

type FolderSnapshot struct {
	prepare.Selection
	ProjectIdentity
	volumes.Tree
	Release      string `json:"release"`
	ConfigDigest string `json:"config_digest"`
}
type FolderReceipt struct {
	FolderSnapshot
	Backup      string `json:"backup"`
	ProjectPath string `json:"project_path"`
	Installed   bool   `json:"installed"`
	Reason      string `json:"reason,omitempty"`
}

// A working tree can be copied even if a saved release has Compose references
// that the database setup helper cannot resolve independently.
const workingTree = "folder"

func (h Host) FolderConfiguration(s prepare.Selection, release string) (prepare.Receipt, error) {
	r, _, err := h.folderSource(s, release)
	return r, err
}

func (h Host) folderSource(s prepare.Selection, release string) (prepare.Receipt, ProjectIdentity, error) {
	var result prepare.Receipt
	var identity ProjectIdentity
	if !s.Valid() || s.Source != h.Config.ServerID {
		return result, identity, model.Fail("MIGRATION_IDENTITY")
	}
	p, err := h.Store.Project(s.Project)
	if err != nil {
		return result, identity, err
	}
	current, ok := p.Current()
	if !ok || !p.NativeCompose() || p.ID != s.Project || current.ID != release {
		return result, identity, model.Fail("MIGRATION_RELEASE_CHANGED")
	}
	if busy, err := h.Store.Busy(s.Project); err != nil || busy {
		return result, identity, model.Fail("PROJECT_BUSY")
	}
	dir := dy.ProjectWorkingDirectory(h.Config, p)
	folder := filepath.Base(dir)
	if filepath.Dir(dir) != h.Config.ProjectsRoot || !config.ID.MatchString(folder) {
		return result, identity, model.Fail("MIGRATION_FILE_UNSAFE")
	}
	result = prepare.Receipt{Selection: s, Release: release, Digest: workingTree, Files: []string{}}
	identity = ProjectIdentity{Folder: folder, ComposeFile: "compose.yml", App: p.AppID, Environment: p.Environment}
	if p.Adoption != nil && len(p.Adoption.ConfigFiles) > 0 {
		files := p.Adoption.ConfigFiles
		if len(files) != 1 || filepath.Dir(files[0]) != dir || !config.ServiceName.MatchString(filepath.Base(files[0])) {
			// Keep override files and their directory structure exactly as deployed.
			return result, identity, nil
		}
		identity.ComposeFile = filepath.Base(files[0])
	}
	pack, err := prepare.Export(h.Config, h.Store, s)
	if err == nil {
		return pack.Receipt(), identity, nil
	}
	switch err.Error() {
	case "MIGRATION_REFERENCE_UNSUPPORTED", "MIGRATION_REFERENCE_MISSING", "MIGRATION_COMPOSE_INVALID", "MIGRATION_DRAFT_INVALID", "MIGRATION_LIMIT", "MIGRATION_RUNNING_COMPOSE_REQUIRED", "MIGRATION_FILE_UNSAFE", "MIGRATION_ENV_CHANGED", "MIGRATION_RELEASE_CHANGED":
		return result, identity, nil
	}
	return result, identity, err
}

func (h Host) FolderScan(ctx context.Context, s prepare.Selection, release, digest string) (FolderSnapshot, error) {
	var snap FolderSnapshot
	cfg, p, err := h.folderSource(s, release)
	if err != nil {
		return snap, err
	}
	if cfg.Digest != digest || cfg.Release != release {
		return snap, model.Fail("MIGRATION_SOURCE_CHANGED")
	}
	dir := filepath.Join(h.Config.ProjectsRoot, p.Folder)
	tree, err := volumes.ScanFolder(ctx, h.Config, dir)
	if err != nil {
		return snap, err
	}
	return FolderSnapshot{s, p, tree, release, digest}, nil
}

func (h Host) FolderExport(ctx context.Context, s prepare.Selection, release, digest string, w io.Writer) error {
	snap, err := h.FolderScan(ctx, s, release, digest)
	if err != nil {
		return err
	}
	if err = json.NewEncoder(w).Encode(snap); err != nil {
		return err
	}
	dir := filepath.Join(h.Config.ProjectsRoot, snap.Folder)
	if err = volumes.ExportFolder(ctx, h.Config, dir, wire.Writer{Output: w}); err != nil {
		return err
	}
	check, err := h.FolderScan(ctx, s, release, digest)
	if err != nil {
		return err
	}
	if check != snap {
		return model.Fail("MIGRATION_SOURCE_CHANGED")
	}
	if err = wire.End(w); err != nil {
		return err
	}
	return json.NewEncoder(w).Encode(sum(snap))
}
func folderRecord(stateDir, owner string) string {
	return filepath.Join(stateDir, ".project-folder-"+owner)
}
func readFolderRecord(stateDir, owner string) (FolderReceipt, error) {
	var result FolderReceipt
	f, err := privateFile(folderRecord(stateDir, owner))
	if err != nil {
		return result, err
	}
	defer f.Close()
	err = json.NewDecoder(io.LimitReader(f, 8192)).Decode(&result)
	return result, err
}
func folderMatches(a, b volumes.Tree) bool {
	return a.Digest == b.Digest && a.Bytes == b.Bytes && a.Entries == b.Entries
}

func (h Host) folderDestination(s prepare.Selection, release, digest string, snap FolderSnapshot) (FolderReceipt, string, error) {
	out := FolderReceipt{FolderSnapshot: snap}
	if !s.Valid() || s.Destination != h.Config.ServerID || snap.Selection != s || snap.ConfigDigest != digest || snap.Release != release || release == "" || !config.ID.MatchString(snap.Folder) || !config.ServiceName.MatchString(snap.ComposeFile) || !hashRX.MatchString(snap.Tree.Digest) || !hashRX.MatchString(snap.Witness) || snap.Entries < 1 || snap.Bytes < 0 {
		return out, "", model.Fail("MIGRATION_VERIFY_FAILED")
	}
	if digest != workingTree {
		m, _, err := prepare.ActiveFiles(h.Config.StateDir, h.Config.ServerID, s, digest)
		if err != nil {
			return out, "", err
		}
		if m.Folder != snap.Folder || m.Release != release {
			return out, "", model.Fail("MIGRATION_VERIFY_FAILED")
		}
	}
	owner := sum([]string{s.Source, s.Destination, s.Project, snap.Folder, digest})
	out.ProjectPath = filepath.Join(h.Config.ProjectsRoot, snap.Folder)
	out.Backup = filepath.Join(h.Config.StateDir, "migration-project-folders", sum([]string{owner, snap.Tree.Digest}), "contents")
	return out, owner, nil
}

func (h Host) FolderVerify(ctx context.Context, s prepare.Selection, release, digest string, snap FolderSnapshot) (FolderReceipt, error) {
	out, owner, err := h.folderDestination(s, release, digest, snap)
	if err != nil {
		return out, err
	}
	if _, err = os.Lstat(out.Backup); os.IsNotExist(err) {
		return out, model.Fail("MIGRATION_FOLDER_MISSING")
	}
	check, err := volumes.ScanFolder(ctx, h.Config, out.Backup)
	if err != nil {
		return out, err
	}
	if !folderMatches(check, snap.Tree) {
		return out, model.Fail("MIGRATION_VERIFY_FAILED")
	}
	out.Installed = h.folderInstalled(out, owner)
	if !out.Installed {
		out.Reason = "backup_only"
	}
	return out, nil
}

func (h Host) folderInstalled(out FolderReceipt, owner string) bool {
	rec, err := readFolderRecord(h.Config.StateDir, owner)
	return err == nil && rec.Backup == out.Backup && rec.ProjectPath == out.ProjectPath && rec.Installed && folderHasOwner(out.ProjectPath, owner)
}

func (h Host) FolderReceive(ctx context.Context, s prepare.Selection, release, digest string, in io.Reader) (FolderReceipt, error) {
	var out FolderReceipt
	r := bufio.NewReaderSize(in, 16384)
	line, err := r.ReadSlice('\n')
	if err != nil || secure.Decode(line, &out.FolderSnapshot) != nil {
		return out, model.Fail("MIGRATION_VERIFY_FAILED")
	}
	out, owner, err := h.folderDestination(s, release, digest, out.FolderSnapshot)
	if err != nil {
		return out, err
	}
	root := filepath.Join(h.Config.StateDir, "migration-project-folders")
	if err = os.Mkdir(root, 0700); err != nil && !os.IsExist(err) {
		return out, err
	}
	if err = privateDir(root); err != nil {
		return out, err
	}
	lock, err := os.Open(h.Config.StateDir)
	if err != nil {
		return out, err
	}
	defer lock.Close()
	if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return out, fail("SETUP_BUSY")
	}
	tmp, err := os.MkdirTemp(root, ".incoming-")
	if err != nil {
		return out, err
	}
	defer os.RemoveAll(tmp)
	tree := filepath.Join(tmp, "contents")
	if err = os.Mkdir(tree, 0700); err != nil {
		return out, err
	}
	frames := wire.NewReader(r)
	if err = volumes.RestoreFolder(ctx, h.Config, tree, out.Tree, frames); err != nil {
		return out, err
	}
	if _, err = io.Copy(io.Discard, frames); err != nil {
		return out, err
	}
	footer, err := r.ReadSlice('\n')
	var seal string
	if err != nil || json.Unmarshal(footer, &seal) != nil || seal != sum(out.FolderSnapshot) {
		return out, model.Fail("MIGRATION_TRANSFER_INCOMPLETE")
	}
	if _, err = r.ReadByte(); err != io.EOF {
		return out, model.Fail("MIGRATION_TRANSFER_INCOMPLETE")
	}
	check, err := volumes.ScanFolder(ctx, h.Config, tree)
	if err != nil {
		return out, err
	}
	if !folderMatches(out.Tree, check) {
		return out, model.Fail("MIGRATION_VERIFY_FAILED")
	}
	saved := filepath.Dir(out.Backup)
	if err = os.Rename(tmp, saved); err != nil {
		existing, e := volumes.ScanFolder(ctx, h.Config, filepath.Join(saved, "contents"))
		if e != nil || !folderMatches(existing, out.Tree) {
			return out, err
		}
	}
	if err = syncDirectory(root); err != nil {
		return out, err
	}
	return h.publishFolder(ctx, out, owner)
}

// Keep the byte-for-byte backup in private storage. The runnable copy gets its
// verified Compose/environment files and the destination's own management metadata.
func (h Host) publishFolder(ctx context.Context, out FolderReceipt, owner string) (FolderReceipt, error) {
	if _, err := os.Lstat(out.ProjectPath); err == nil {
		out.Installed = h.folderInstalled(out, owner)
		if !out.Installed {
			out.Reason = "existing"
		}
		return out, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return out, err
	}
	pair := Selection{out.Source, out.Destination, out.Project}
	head := Header{Selection: pair, ProjectIdentity: out.ProjectIdentity}
	t, err := h.projectTarget(head)
	if err != nil || t.project != "" || t.dir != out.ProjectPath {
		// A registered project or an ambiguous identity needs its existing files.
		out.Reason = "existing"
		return out, nil
	}
	if space(h.Config.ProjectsRoot, uint64(out.Bytes)+uint64(out.Entries)*4096) != nil {
		out.Reason = "space"
		return out, nil
	}
	var f setupFiles
	if out.ConfigDigest != workingTree {
		if projected, e := h.stagedSetupFiles(pair, head, out.Service, out.ConfigDigest); e == nil {
			f = projected
		}
	}
	tmp, err := os.MkdirTemp(h.Config.ProjectsRoot, ".incoming-project-")
	if err != nil {
		return out, err
	}
	defer os.RemoveAll(tmp)
	// Use a private parent so even a permissive source root cannot expose secrets mid-copy.
	work := filepath.Join(tmp, "project")
	if err = command(ctx, "/bin/cp", "-a", out.Backup, work).Run(); err != nil {
		return out, model.Fail("MIGRATION_FOLDER_INSTALL")
	}
	if err = os.Chown(work, os.Geteuid(), os.Getegid()); err != nil {
		return out, err
	}
	if err = os.Chmod(work, 0700); err != nil {
		return out, err
	}
	handle, err := os.OpenRoot(work)
	if err != nil {
		return out, err
	}
	defer handle.Close()
	// Preserve the source tracker in the backup. Adoption creates a new tracker on this host.
	for _, name := range []string{".dockyard", setupMarker} {
		if err = os.RemoveAll(filepath.Join(work, name)); err != nil {
			return out, err
		}
	}
	for name, want := range f.files {
		for parent := filepath.Dir(name); parent != "."; parent = filepath.Dir(parent) {
			st, e := handle.Lstat(parent)
			if e == nil && !st.IsDir() {
				return out, fail("SETUP_FILE_PATH")
			}
			if e != nil && !os.IsNotExist(e) {
				return out, e
			}
		}
		if st, e := handle.Lstat(name); e == nil && st.IsDir() {
			return out, fail("SETUP_FILE_PATH")
		}
		if f.resources[name] {
			// Compose bind-mounts file-backed configs and secrets with their original permissions.
			file, e := regularFile(filepath.Join(work, name), false)
			if e != nil {
				return out, model.Fail("MIGRATION_SOURCE_CHANGED")
			}
			data, e := io.ReadAll(io.LimitReader(file, int64(len(want))+1))
			file.Close()
			if e != nil || !bytes.Equal(data, want) {
				return out, model.Fail("MIGRATION_SOURCE_CHANGED")
			}
			continue
		}
		if err = handle.Remove(name); err != nil && !os.IsNotExist(err) {
			return out, err
		}
	}
	for parent := range f.dirs {
		if st, e := handle.Lstat(parent); e == nil && st.IsDir() {
			if err = os.Chown(filepath.Join(work, parent), os.Geteuid(), os.Getegid()); err != nil {
				return out, err
			}
			if err = os.Chmod(filepath.Join(work, parent), 0700); err != nil {
				return out, err
			}
		}
	}
	// Use destination path semantics when projecting reviewed absolute references.
	files := f
	files.dir = work
	if err = files.writeFiles(work); err != nil {
		return out, err
	}
	if err = secure.Atomic(filepath.Join(work, setupMarker), []byte(owner), 0600); err != nil {
		return out, err
	}
	out.Installed = true
	data, err := json.Marshal(out)
	if err != nil {
		return out, err
	}
	if err = secure.Atomic(folderRecord(h.Config.StateDir, owner), data, 0600); err != nil {
		return out, err
	}
	// Both paths are on the destination projects filesystem. GNU mv on Ubuntu
	// uses a no-replace rename here, including when a competing directory is empty.
	if err = command(ctx, "/bin/mv", "--no-clobber", "--no-target-directory", "--", work, out.ProjectPath).Run(); err != nil {
		return out, model.Fail("MIGRATION_FOLDER_INSTALL")
	}
	if _, err = os.Lstat(work); err == nil {
		out.Installed = false
		out.Reason = "existing"
		return out, nil
	} else if !os.IsNotExist(err) {
		return out, err
	}
	return out, syncDirectory(h.Config.ProjectsRoot)
}
func (f setupFiles) fullFolder() bool {
	rec, err := readFolderRecord(f.stateDir, f.owner)
	return err == nil && rec.Installed && rec.ProjectPath == f.dir && strings.HasPrefix(rec.Backup, filepath.Join(f.stateDir, "migration-project-folders")+string(os.PathSeparator))
}

func folderHasOwner(dir, owner string) bool {
	f, err := privateFile(filepath.Join(dir, setupMarker))
	if err != nil {
		return false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 65))
	return err == nil && string(data) == owner
}
