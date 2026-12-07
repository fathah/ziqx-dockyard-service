package pgcopy

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"syscall"

	"github.com/ziqx/ziqx-dockyard-service/internal/migration/wire"
	"github.com/ziqx/ziqx-dockyard-service/internal/secure"
)

const archiveDir = "migration-database-dumps"

func syncDirectory(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}
func privateDir(path string) error {
	s, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !s.IsDir() || s.Mode().Perm() != 0700 || s.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return fail("STORAGE")
	}
	return nil
}
func (h Host) root(s Selection, create bool) (string, error) {
	if !s.Valid() || s.Destination != h.Config.ServerID {
		return "", fail("IDENTITY")
	}
	dir := filepath.Join(h.Config.StateDir, archiveDir)
	if create {
		if err := os.Mkdir(dir, 0700); err == nil {
			if err = syncDirectory(h.Config.StateDir); err != nil {
				return "", err
			}
		} else if !errors.Is(err, fs.ErrExist) {
			return "", err
		}
	}
	return dir, privateDir(dir)
}
func privateFile(path string) (*os.File, error) {
	return regularFile(path, true)
}

func regularFile(path string, requirePrivate bool) (*os.File, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || requirePrivate && (st.Mode().Perm() != 0600 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid())) {
		f.Close()
		return nil, fail("STORAGE")
	}
	return f, nil
}
func readReceipt(root, id string) (Archive, error) {
	var a Archive
	if !idRX.MatchString(id) {
		return a, fail("SELECTION")
	}
	dir := filepath.Join(root, id)
	if err := privateDir(dir); err != nil {
		return a, err
	}
	f, err := privateFile(filepath.Join(dir, "receipt.json"))
	if err != nil {
		return a, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 16385))
	if err != nil || len(b) > 16384 || secure.Decode(b, &a) != nil || a.ID != id || !a.valid(a.Selection) {
		return a, fail("VERIFY")
	}
	return a, nil
}
func (h Host) archive(s Selection, id string) (Archive, error) {
	root, err := h.root(s, false)
	if err != nil {
		return Archive{}, fail("STORAGE")
	}
	a, err := readReceipt(root, id)
	if err != nil || a.Selection != s {
		return Archive{}, fail("SELECTION")
	}
	return a, nil
}
func (h Host) Archives(s Selection) ([]Archive, error) {
	list := []Archive{}
	root, err := h.root(s, false)
	if errors.Is(err, fs.ErrNotExist) {
		return list, nil
	}
	if err != nil {
		return nil, err
	}
	files, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		if !idRX.MatchString(f.Name()) {
			continue
		}
		a, err := readReceipt(root, f.Name())
		if err != nil {
			return nil, err
		}
		if a.Selection == s {
			list = append(list, a)
		}
	}
	slices.SortFunc(list, func(a, b Archive) int { return b.Captured.Compare(a.Captured) })
	return list, nil
}
func enough(available, total, needed uint64) bool {
	reserve := max(uint64(256<<20), total/20)
	return available >= reserve && available-reserve >= needed
}
func space(path string, needed uint64) error {
	var st syscall.Statfs_t
	if syscall.Statfs(path, &st) != nil || !enough(uint64(st.Bavail)*uint64(st.Bsize), uint64(st.Blocks)*uint64(st.Bsize), needed) {
		return fail("SPACE")
	}
	return nil
}

// The private directory lock serializes writers. Only these two names can exist
// in an unfinished transfer. A published archive is never a cleanup candidate.
func clearPending(root string) error {
	p := filepath.Join(root, ".incoming")
	if err := privateDir(p); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	for _, n := range []string{"archive.dump", "receipt.json"} {
		if err := os.Remove(filepath.Join(p, n)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return os.Remove(p)
}
func (h Host) Stage(ctx context.Context, s Selection, endpoint, token string, in io.Reader) (Archive, error) {
	var a Archive
	root, err := h.root(s, true)
	if err != nil {
		return a, err
	}
	r := bufio.NewReaderSize(in, 16384)
	head, err := r.ReadSlice('\n')
	if err != nil || secure.Decode(head, &a.Header) != nil || a.Selection != s || a.Endpoint != endpoint || a.Token != token || !hashRX.MatchString(token) || !idRX.MatchString(a.ID) || !validName(a.Database) || a.SourceBytes < 0 {
		return a, fail("VERIFY")
	}
	lock, err := os.Open(root)
	if err != nil {
		return a, err
	}
	defer lock.Close()
	if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return a, fail("BUSY")
	}
	if err = clearPending(root); err != nil {
		return a, err
	}
	final := filepath.Join(root, a.ID)
	if _, err = os.Lstat(final); !errors.Is(err, fs.ErrNotExist) {
		return a, fail("CONFLICT")
	}
	if err = space(root, uint64(a.SourceBytes)); err != nil {
		return a, err
	}
	p := filepath.Join(root, ".incoming")
	if err = os.Mkdir(p, 0700); err != nil {
		return a, err
	}
	defer clearPending(root)
	path := filepath.Join(p, "archive.dump")
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return a, err
	}
	defer f.Close()
	frames := wire.NewReader(r)
	hash := sha256.New()
	buffer := make([]byte, 64<<10)
	var size int64
	var nextCheck int64
	for {
		if err = ctx.Err(); err != nil {
			return a, err
		}
		n, readErr := frames.Read(buffer)
		if n > 0 {
			if size >= nextCheck {
				if err = space(root, 8<<20); err != nil {
					return a, err
				}
				nextCheck = size + 8<<20
			}
			if _, err = f.Write(buffer[:n]); err != nil {
				return a, fail("STORAGE")
			}
			hash.Write(buffer[:n])
			size += int64(n)
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return a, fail("INCOMPLETE")
		}
	}
	footer, err := r.ReadSlice('\n')
	if err != nil || secure.Decode(footer, &a.Seal) != nil || a.Bytes != size || a.SHA256 != hex.EncodeToString(hash.Sum(nil)) || !a.valid(s) {
		return a, fail("INCOMPLETE")
	}
	if _, err = r.ReadByte(); err != io.EOF {
		return a, fail("INCOMPLETE")
	}
	var magic [5]byte
	if _, err = f.ReadAt(magic[:], 0); err != nil || string(magic[:]) != "PGDMP" {
		return a, fail("VERIFY")
	}
	if err = f.Sync(); err != nil {
		return a, err
	}
	// Check the actual staged file before publishing the receipt.
	if err = verifyFile(ctx, f, a); err != nil {
		return a, err
	}
	// The directory itself is published atomically. Keep even a killed
	// writer's partial receipt at a known name for the next transfer.
	receipt, err := os.OpenFile(filepath.Join(p, "receipt.json"), os.O_CREATE|os.O_EXCL|os.O_WRONLY|os.O_SYNC, 0600)
	if err != nil {
		return a, err
	}
	err = json.NewEncoder(receipt).Encode(a)
	closeErr := receipt.Close()
	if err != nil {
		return a, err
	}
	if closeErr != nil {
		return a, closeErr
	}
	if err = syncDirectory(p); err != nil {
		return a, err
	}
	if err = os.Rename(p, final); err != nil {
		return a, err
	}
	return a, lock.Sync()
}
func verifyFile(ctx context.Context, f *os.File, a Archive) error {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	h := sha256.New()
	var size int64
	buf := make([]byte, 128<<10)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, err := f.Read(buf)
		h.Write(buf[:n])
		size += int64(n)
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
	}
	if size != a.Bytes || hex.EncodeToString(h.Sum(nil)) != a.SHA256 {
		return fail("VERIFY")
	}
	_, err := f.Seek(0, io.SeekStart)
	return err
}
