package pgcopy

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/ziqx/ziqx-dockyard-service/internal/migration/wire"
	"github.com/ziqx/ziqx-dockyard-service/internal/secure"
)

type MongoPlan struct {
	Service string `json:"service"`
	Folder  string `json:"folder"`
	Volume  string `json:"volume,omitempty"`
	Create  bool   `json:"create"`
	Token   string `json:"token"`
}
type mongoDestination struct {
	target    projectTarget
	container string
	files     setupFiles
	option    SetupOption
	existing  bool
}

func (h Host) mongoPlan(ctx context.Context, q MongoRequest, o MongoOrigin) (MongoPlan, mongoDestination, error) {
	var p MongoPlan
	var d mongoDestination
	if h.Config.ServerID != q.Destination || !q.valid(o) {
		return p, d, fail("MONGO_SELECTION")
	}
	head := Header{Selection: o.Selection, ProjectIdentity: o.ProjectIdentity}
	target, err := h.projectTarget(head)
	if err != nil {
		return p, d, err
	}
	d.target = target
	id, err := h.mongoContainer(ctx, target, q.Mongo)
	if err != nil {
		return p, d, err
	}
	p.Folder, p.Service, d.container = target.dir, q.Mongo, id
	if id != "" {
		var cat struct {
			Major     int
			Databases []string
		}
		if err = h.mongoInspect(ctx, id, "catalog", "", "", &cat); err != nil {
			return p, d, err
		}
		if cat.Major != o.Major {
			return p, d, fail("MONGO_VERSION")
		}
		p.Token = sum([]any{q, o, id})
		return p, d, nil
	}
	f, err := h.stagedSetupFiles(q.pair(), head, q.Service, q.Digest)
	if err != nil {
		return p, d, err
	}
	existing, err := f.checkFolder()
	if err != nil {
		return p, d, err
	}
	tmp, err := os.MkdirTemp(h.Config.StateDir, ".review-mongo-")
	if err != nil {
		return p, d, err
	}
	defer os.RemoveAll(tmp)
	if err = f.writeFiles(tmp); err != nil {
		return p, d, err
	}
	m, err := h.resolveSetup(ctx, f, tmp, "--profile", "*")
	if err != nil {
		return p, d, err
	}
	if err = checkSetupDeclarations(f, m); err != nil {
		return p, d, err
	}
	opt, err := databaseServiceOption(f, m, q.Mongo, sum(o), true)
	if err != nil {
		return p, d, err
	}
	if err = h.setupResources(ctx, f, m, opt, existing); err != nil {
		return p, d, err
	}
	d.files, d.option, d.existing = f, opt, existing
	p.Create, p.Volume, p.Token = true, opt.Volume, sum([]any{q, o, opt.Token})
	return p, d, nil
}
func (h Host) MongoPlan(ctx context.Context, q MongoRequest, o MongoOrigin) (MongoPlan, error) {
	p, _, err := h.mongoPlan(ctx, q, o)
	return p, err
}
func (h Host) startMongo(ctx context.Context, q MongoRequest, d mongoDestination, o MongoOrigin) (string, error) {
	if d.container != "" {
		return d.container, nil
	}
	identity, err := json.Marshal(o.ProjectIdentity)
	if err != nil {
		return "", err
	}
	if err = secure.Atomic(filepath.Join(h.Config.StateDir, ".mongo-setup-"+d.files.owner), identity, 0600); err != nil {
		return "", err
	}
	if err := h.startDatabaseService(ctx, d.files, d.option, sum(o), d.existing, true); err != nil {
		return "", err
	}
	wait, cancel := context.WithTimeout(ctx, 75*time.Second)
	defer cancel()
	for {
		id, err := h.mongoContainer(wait, d.target, q.Mongo)
		if err == nil && id != "" {
			var cat struct{ Major int }
			if h.mongoInspect(wait, id, "catalog", "", "", &cat) == nil {
				if cat.Major != o.Major {
					return "", fail("MONGO_VERSION")
				}
				return id, nil
			}
		}
		select {
		case <-wait.Done():
			return "", fail("MONGO_WAIT")
		case <-time.After(time.Second):
		}
	}
}
func readMongoLine(r *bufio.Reader, dst any) error {
	b, err := r.ReadSlice('\n')
	if err != nil || secure.Decode(b, dst) != nil {
		return fail("MONGO_VERIFY")
	}
	return nil
}
func receiveMongoArchive(ctx context.Context, root string, file *os.File, r *bufio.Reader) (MongoSeal, error) {
	var seal MongoSeal
	frames := wire.NewReader(r)
	hash := sha256.New()
	out := io.MultiWriter(file, hash)
	buffer := make([]byte, 64<<10)
	var size int64
	for {
		if err := ctx.Err(); err != nil {
			return seal, err
		}
		if size%(8<<20) < int64(len(buffer)) {
			if err := space(root, 8<<20); err != nil {
				return seal, err
			}
		}
		n, err := frames.Read(buffer)
		if n > 0 {
			if _, e := out.Write(buffer[:n]); e != nil {
				return seal, fail("STORAGE")
			}
			size += int64(n)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return seal, fail("MONGO_VERIFY")
		}
	}
	if err := readMongoLine(r, &seal); err != nil {
		return seal, err
	}
	if _, err := r.ReadByte(); err != io.EOF || size == 0 || size != seal.Bytes || seal.SHA256 != hex.EncodeToString(hash.Sum(nil)) || !hashRX.MatchString(seal.Digest) || seal.Collections < 1 || seal.Documents < 0 || seal.Indexes < 0 {
		return seal, fail("MONGO_VERIFY")
	}
	_, err := file.Seek(0, 0)
	return seal, err
}

type MongoResult struct {
	MongoContents
	Database string `json:"database"`
	Service  string `json:"service"`
}

func (h Host) MongoImport(ctx context.Context, q MongoRequest, token string, in io.Reader) (MongoResult, error) {
	var result MongoResult
	r := bufio.NewReaderSize(in, 16384)
	var origin MongoOrigin
	if err := readMongoLine(r, &origin); err != nil {
		return result, err
	}
	if !q.valid(origin) || q.Destination != h.Config.ServerID {
		return result, fail("MONGO_SELECTION")
	}
	lock, err := os.Open(h.Config.StateDir)
	if err != nil {
		return result, err
	}
	defer lock.Close()
	if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return result, fail("SETUP_BUSY")
	}
	plan, dest, err := h.mongoPlan(ctx, q, origin)
	if err != nil {
		return result, err
	}
	if plan.Token != token {
		return result, fail("MONGO_CHANGED")
	}
	archive, err := os.CreateTemp(h.Config.StateDir, ".incoming-mongo-")
	if err != nil {
		return result, err
	}
	defer os.Remove(archive.Name())
	defer archive.Close()
	seal, err := receiveMongoArchive(ctx, h.Config.StateDir, archive, r)
	if err != nil {
		return result, err
	}
	id, err := h.startMongo(ctx, q, dest, origin)
	if err != nil {
		return result, err
	}
	before, err := h.mongoContents(ctx, id, q.TargetDB)
	if err != nil {
		return result, err
	}
	result = MongoResult{seal.MongoContents, q.TargetDB, q.Mongo}
	if before == seal.MongoContents {
		return result, nil
	}
	// A retry can finish publishing matching collections after an interruption.
	// Other existing databases are never merged into or overwritten.
	journal := filepath.Join(h.Config.StateDir, ".mongo-copy-"+sum([]string{id, q.TargetDB}))
	binding := sum([]any{origin, q.SourceDB, q.TargetDB, seal.MongoContents})
	record, err := os.ReadFile(journal)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return result, err
	}
	if before.Collections != 0 && string(record) != binding {
		return result, fail("MONGO_CONFLICT")
	}

	var random [16]byte
	if _, err = rand.Read(random[:]); err != nil {
		return result, err
	}
	temp := "dockyard_tmp_" + hex.EncodeToString(random[:])
	var cat struct{ Databases []string }
	if err = h.mongoInspect(ctx, id, "catalog", "", "", &cat); err != nil {
		return result, err
	}
	if slices.Contains(cat.Databases, temp) {
		return result, fail("MONGO_CONFLICT")
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		var ok bool
		_ = h.mongoInspect(cleanup, id, "clean", temp, "", &ok)
	}()
	restore := h.mongoTool(ctx, id, "mongorestore", "--archive", "--gzip", "--stopOnError", "--maintainInsertionOrder", "--nsInclude="+q.SourceDB+".*", "--nsFrom="+q.SourceDB+".*", "--nsTo="+temp+".*")
	restore.Stdin = archive
	if restore.Run() != nil {
		return result, fail("MONGO_RESTORE")
	}
	staged, err := h.mongoContents(ctx, id, temp)
	if err != nil {
		return result, err
	}
	if staged != seal.MongoContents {
		return result, fail("MONGO_VERIFY")
	}
	// Recheck after the private restore. A concurrent writer may have created a destination collection.
	now, err := h.mongoContents(ctx, id, q.TargetDB)
	if err != nil {
		return result, err
	}
	if now != before {
		return result, fail("MONGO_CONFLICT")
	}
	if err = secure.Atomic(journal, []byte(binding), 0600); err != nil {
		return result, err
	}
	var published bool
	if err = h.mongoInspect(ctx, id, "publish", q.TargetDB, temp, &published); err != nil {
		return result, err
	}
	final, err := h.mongoContents(ctx, id, q.TargetDB)
	if err != nil {
		return result, err
	}
	if !published || final != seal.MongoContents {
		return result, fail("MONGO_VERIFY")
	}
	return result, nil
}
func ReadMongoOrigin(in io.Reader) (MongoOrigin, error) {
	var o MongoOrigin
	b, err := io.ReadAll(io.LimitReader(in, 16385))
	if err != nil || len(b) > 16384 || json.Unmarshal(b, &o) != nil {
		return o, fail("MONGO_SELECTION")
	}
	return o, nil
}
