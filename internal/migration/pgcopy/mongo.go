// MongoDB copies share the project ownership and Compose setup checks used for PostgreSQL.
package pgcopy

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"io"
	"os/exec"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/ziqx/ziqx-dockyard-service/internal/config"
	"github.com/ziqx/ziqx-dockyard-service/internal/migration/prepare"
	"github.com/ziqx/ziqx-dockyard-service/internal/migration/wire"
)

//go:embed mongo_inspect.js
var mongoScript string

//go:embed mongo_tools.sh
var mongoTools string

type MongoOrigin struct {
	Selection
	ProjectIdentity
	Service   string `json:"service"`
	Container string `json:"container"`
	Major     int    `json:"major"`
}
type MongoCatalog struct {
	MongoOrigin
	Databases []string `json:"databases"`
}
type MongoContents struct {
	Collections int64  `json:"collections"`
	Documents   int64  `json:"documents"`
	Indexes     int64  `json:"indexes"`
	Digest      string `json:"digest"`
}
type MongoRequest struct {
	prepare.Selection
	Digest, Mongo, SourceDB, TargetDB string
}

func (q MongoRequest) pair() Selection { return Selection{q.Source, q.Destination, q.Project} }

var mongoName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,63}$`)

func usableMongoName(name string) bool {
	return mongoName.MatchString(name) && !slices.Contains([]string{"admin", "config", "local"}, strings.ToLower(name)) && !strings.HasPrefix(strings.ToLower(name), "dockyard_tmp_")
}
func mongoImage(image string) bool {
	repo, _, _ := strings.Cut(image, "@")
	return strings.Split(path.Base(repo), ":")[0] == "mongo"
}

func (h Host) mongoContainer(ctx context.Context, t projectTarget, service string) (string, error) {
	all, err := h.containers(ctx)
	if err != nil {
		return "", err
	}
	owned, err := h.ownedContainers(t, all)
	if err != nil {
		return "", err
	}
	id := ""
	for _, c := range owned {
		if c.Labels["com.docker.compose.service"] != service {
			continue
		}
		if id != "" || !mongoImage(c.Image) || !hashRX.MatchString(c.ID) {
			return "", fail("MONGO_SERVICE")
		}
		id = c.ID
	}
	return id, nil
}
func (h Host) mongoInspect(ctx context.Context, id, mode, db, temp string, out any) error {
	if !hashRX.MatchString(id) {
		return fail("MONGO_SERVICE")
	}
	cmd := h.docker(ctx, "exec", "-e", "DY_MONGO_MODE="+mode, "-e", "DY_MONGO_DB="+db, "-e", "DY_MONGO_TEMP="+temp, id, "mongosh", "--nodb", "--norc", "--quiet", "--eval", mongoScript)
	data, err := output(cmd, "", 1<<20)
	if err != nil {
		return fail("MONGO_CONNECT")
	}
	if bytes.Contains(data, []byte(`"dockyardError"`)) {
		var detail struct{ DockyardError string }
		if json.Unmarshal(data, &detail) == nil {
			switch detail.DockyardError {
			case "schema":
				return fail("MONGO_SCHEMA")
			case "conflict":
				return fail("MONGO_CONFLICT")
			case "verify":
				return fail("MONGO_VERIFY")
			case "starting":
				return fail("MONGO_WAIT")
			}
		}
	}
	if json.Unmarshal(data, out) != nil {
		return fail("MONGO_CONNECT")
	}
	return nil
}
func (h Host) MongoCatalog(ctx context.Context, s Selection, service string) (MongoCatalog, error) {
	var result MongoCatalog
	if !config.ServiceName.MatchString(service) {
		return result, fail("MONGO_SERVICE")
	}
	p, err := h.project(s)
	if err != nil {
		return result, err
	}
	t, err := h.projectTarget(Header{Selection: s, ProjectIdentity: p})
	if err != nil {
		return result, err
	}
	id, err := h.mongoContainer(ctx, t, service)
	if err != nil {
		return result, err
	}
	if id == "" {
		return result, fail("MONGO_SERVICE")
	}
	var list struct {
		Major     int
		Databases []string
	}
	if err = h.mongoInspect(ctx, id, "catalog", "", "", &list); err != nil {
		return result, err
	}
	if list.Major < 1 {
		return result, fail("MONGO_CONNECT")
	}
	result.MongoOrigin = MongoOrigin{s, p, service, id, list.Major}
	result.Databases = []string{}
	for _, name := range list.Databases {
		if usableMongoName(name) {
			result.Databases = append(result.Databases, name)
		}
	}
	slices.Sort(result.Databases)
	return result, nil
}
func (q MongoRequest) valid(o MongoOrigin) bool {
	return q.Selection.Valid() && q.pair() == o.Selection && hashRX.MatchString(q.Digest) && usableMongoName(q.SourceDB) && usableMongoName(q.TargetDB) && config.ServiceName.MatchString(q.Mongo) && q.Mongo == o.Service && hashRX.MatchString(o.Container) && o.Major > 0 && config.ID.MatchString(o.Folder) && config.ServiceName.MatchString(o.ComposeFile) && (path.Ext(o.ComposeFile) == ".yml" || path.Ext(o.ComposeFile) == ".yaml")
}
func (h Host) mongoTool(ctx context.Context, id string, args ...string) *exec.Cmd {
	return h.docker(ctx, append([]string{"exec", "-i", id, "sh", "-eu", "-c", mongoTools, "dockyard"}, args...)...)
}
func (h Host) mongoContents(ctx context.Context, id, name string) (MongoContents, error) {
	var c MongoContents
	err := h.mongoInspect(ctx, id, "contents", name, "", &c)
	if err == nil && (c.Documents < 0 || c.Collections < 0 || c.Indexes < 0 || !hashRX.MatchString(c.Digest)) {
		err = fail("MONGO_VERIFY")
	}
	return c, err
}

type MongoSeal struct {
	MongoContents
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}

func (h Host) MongoExport(ctx context.Context, q MongoRequest, container string, w io.Writer) error {
	cat, err := h.MongoCatalog(ctx, q.pair(), q.Mongo)
	if err != nil {
		return err
	}
	if !q.valid(cat.MongoOrigin) || cat.Container != container || !slices.Contains(cat.Databases, q.SourceDB) {
		return fail("MONGO_SELECTION")
	}
	pack, err := prepare.Export(h.Config, h.Store, q.Selection)
	if err != nil {
		return err
	}
	if pack.Digest != q.Digest {
		return fail("MONGO_CHANGED")
	}
	before, err := h.mongoContents(ctx, container, q.SourceDB)
	if err != nil {
		return err
	}
	if err = json.NewEncoder(w).Encode(cat.MongoOrigin); err != nil {
		return err
	}
	hash := sha256.New()
	counter := &mongoCountWriter{w: io.MultiWriter(wire.Writer{Output: w}, hash)}
	cmd := h.mongoTool(ctx, container, "mongodump", "--db", q.SourceDB, "--archive", "--gzip")
	cmd.Stdout = counter
	if cmd.Run() != nil {
		return fail("MONGO_DUMP")
	}
	after, err := h.mongoContents(ctx, container, q.SourceDB)
	if err != nil {
		return err
	}
	if before != after {
		return fail("MONGO_CHANGED")
	}
	if err = wire.End(w); err != nil {
		return err
	}
	return json.NewEncoder(w).Encode(MongoSeal{before, counter.n, hex.EncodeToString(hash.Sum(nil))})
}

type mongoCountWriter struct {
	w io.Writer
	n int64
}

func (c *mongoCountWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}
