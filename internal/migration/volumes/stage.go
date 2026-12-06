package volumes

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/ziqx/ziqx-dockyard-service/internal/config"
	"github.com/ziqx/ziqx-dockyard-service/internal/model"
	"github.com/ziqx/ziqx-dockyard-service/internal/secure"
)

const stageLabel = "com.ziqx.dockyard.volume-stage"
const nonceLabel = "com.ziqx.dockyard.volume-nonce"

type location struct {
	Name     string   `json:"name"`
	Nonce    string   `json:"nonce"`
	Snapshot Snapshot `json:"snapshot"`
}
type Receipt struct {
	Snapshot
	Staged string `json:"staged"`
}

func (s Snapshot) stageKey() string { return digest([]any{s.Request, s.Token, s.Name, s.Digest}) }

func newLocation(s Snapshot) (location, error) {
	var random [32]byte
	if _, err := rand.Read(random[:]); err != nil {
		return location{}, err
	}
	nonce := hex.EncodeToString(random[:])
	return location{"dockyard-stage-" + nonce[:32], nonce, s}, nil
}
func loadLocation(file string) (location, error) {
	var target location
	data, err := os.ReadFile(file)
	if err != nil {
		return target, err
	}
	if json.Unmarshal(data, &target) != nil || !target.Snapshot.Valid() || !target.Snapshot.valid(target.Snapshot.Request, target.Snapshot.Token) || !hashPattern.MatchString(target.Nonce) || target.Name != "dockyard-stage-"+target.Nonce[:32] {
		return target, model.Fail("MIGRATION_STAGE_UNSAFE")
	}
	return target, nil
}
func saveLocation(file string, l location) error {
	data, _ := json.Marshal(l)
	return secure.Atomic(file, data, 0600)
}

func (e engine) detached(ctx context.Context, key string, l location) error {
	v, err := e.inspect(ctx, l.Name)
	if err != nil || key != l.Snapshot.stageKey() || v.Driver != "local" || v.Scope != "local" || len(v.Options) != 0 || v.Labels[stageLabel] != key || v.Labels[nonceLabel] != l.Nonce || !filepath.IsAbs(v.Mountpoint) {
		return model.Fail("MIGRATION_VOLUME_IDENTITY")
	}
	all, err := e.consumers(ctx)
	if err != nil {
		return err
	}
	for _, c := range all {
		for _, m := range c.Mounts {
			if m.Name == l.Name || overlaps(m.Source, v.Mountpoint) {
				return model.Fail("MIGRATION_VOLUME_ATTACHED")
			}
		}
	}
	return nil
}
func (e engine) exists(ctx context.Context, l location) (bool, error) {
	b, err := e.output(ctx, "volume", "ls", "--quiet", "--filter", "name="+l.Name)
	return slices.Contains(strings.Fields(string(b)), l.Name), err
}
func (e engine) discardPending(ctx context.Context, pending string) error {
	l, err := loadLocation(pending)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	exists, err := e.exists(ctx, l)
	if err != nil {
		return err
	}
	if exists {
		if err = e.detached(ctx, l.Snapshot.stageKey(), l); err != nil {
			return err
		}
		// Never force removal. Docker refuses if a container attached since inspection.
		if _, err = e.output(ctx, "volume", "rm", l.Name); err != nil {
			return err
		}
	}
	return os.Remove(pending)
}
func (e engine) verify(ctx context.Context, key string, l location, s Snapshot) error {
	if err := e.detached(ctx, key, l); err != nil {
		return err
	}
	actual, err := e.scan(ctx, l.Name)
	if err != nil {
		return err
	}
	if !actual.matches(s.Tree) {
		return model.Fail("MIGRATION_VOLUME_MISMATCH")
	}
	return e.detached(ctx, key, l)
}
func Destination(ctx context.Context, c config.Config, q Request, token string, in io.Reader, out io.Writer, copyVolume bool) error {
	if !q.Valid() || q.Destination != c.ServerID || !hashPattern.MatchString(token) {
		return model.Fail("MIGRATION_IDENTITY")
	}
	reader := bufio.NewReaderSize(in, 8192)
	header, err := reader.ReadSlice('\n')
	var s Snapshot
	if err != nil || secure.Decode(header, &s) != nil || !s.valid(q, token) {
		return model.Fail("MIGRATION_VERIFY_FAILED")
	}
	if !copyVolume {
		if _, err := reader.ReadByte(); err != io.EOF {
			return model.Fail("MIGRATION_VERIFY_FAILED")
		}
	}
	archive := newArchive(reader)
	key := s.stageKey()
	root := filepath.Join(c.StateDir, "migration-volume-staging")
	if copyVolume {
		if err = os.Mkdir(root, 0700); err == nil {
			parent, openErr := os.Open(c.StateDir)
			if openErr != nil {
				return openErr
			}
			err = parent.Sync()
			parent.Close()
			if err != nil {
				return err
			}
		} else if !errors.Is(err, fs.ErrExist) {
			return err
		}
	}
	st, err := os.Lstat(root)
	if errors.Is(err, fs.ErrNotExist) {
		return model.Fail("MIGRATION_STAGE_MISSING")
	}
	if err != nil || !st.IsDir() || st.Mode().Perm() != 0700 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return model.Fail("MIGRATION_STAGE_UNSAFE")
	}
	lock, err := os.Open(root)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return model.Fail("MIGRATION_VOLUME_BUSY")
	}
	file := filepath.Join(root, key+".verified")
	pending := filepath.Join(root, token+".pending")
	e := engine{c}
	l, err := loadLocation(file)
	if err == nil {
		exists, lookupErr := e.exists(ctx, l)
		if lookupErr != nil {
			return lookupErr
		}
		if exists {
			err = e.verify(ctx, key, l, s)
		} else {
			err = model.Fail("MIGRATION_STAGE_MISSING")
		}

		if err == nil {
			if copyVolume {
				if err = archive.completed(s); err != nil {
					return err
				}
			}
			return json.NewEncoder(out).Encode(Receipt{s, l.Name})
		}
		// An explicit retry may stage a new independent copy after corruption.
		// Keep the previous volume and its record until the replacement verifies.
		var failure *model.Fault
		if !copyVolume || !errors.As(err, &failure) {
			return err
		}
		switch failure.Code {
		case "MIGRATION_VOLUME_MISMATCH", "MIGRATION_VOLUME_ATTACHED", "MIGRATION_STAGE_MISSING", "MIGRATION_VOLUME_UNSUPPORTED", "MIGRATION_POSTGRES_PROTECTED":
			// The earlier volume stays intact. Restore into a new volume below.
		default:
			return err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if !copyVolume {
		return model.Fail("MIGRATION_STAGE_MISSING")
	}
	if err = e.discardPending(ctx, pending); err != nil {
		return err
	}
	l, err = newLocation(s)
	if err != nil {
		return err
	}
	exists, err := e.exists(ctx, l)
	if err != nil || exists {
		return model.Fail("MIGRATION_VOLUME_IDENTITY")
	}
	if err = saveLocation(pending, l); err != nil {
		return err
	}
	published := false
	defer func() {
		if !published {
			clean, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			_ = e.discardPending(clean, pending)
		}
	}()
	result, err := e.output(ctx, "volume", "create", "--driver=local", "--label", stageLabel+"="+key, "--label", nonceLabel+"="+l.Nonce, l.Name)
	if err != nil || string(bytes.TrimSpace(result)) != l.Name {
		return model.Fail("MIGRATION_VOLUME_IDENTITY")
	}
	if err = e.detached(ctx, key, l); err != nil {
		return err
	}
	if err = e.runWorker(ctx, l.Name, "restore", archive, io.Discard, strconv.FormatInt(s.Bytes, 10), strconv.FormatInt(s.Entries, 10)); err != nil {
		return err
	}
	if err = archive.completed(s); err != nil {
		return err
	}
	if err = e.verify(ctx, key, l, s); err != nil {
		return err
	}
	// Rename the pending journal itself. Crash recovery can never remove a
	// successfully published staging volume, even across a process restart.
	if err = os.Rename(pending, file); err != nil {
		return err
	}
	published = true
	if err = lock.Sync(); err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(Receipt{s, l.Name})
}
