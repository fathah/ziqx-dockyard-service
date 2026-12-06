// A cutover is scoped to one previously restored logical database. Local
// journals survive Desktop or SSH interruptions. The two VPSes keep their own
// cluster identities and never rely on DNS to decide who may accept writes.
package pgcopy

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/ziqx/ziqx-dockyard-service/internal/secure"
)

type CutBinding struct {
	ID        string     `json:"id"`
	Archive   Archive    `json:"archive"`
	Target    SyncTarget `json:"target"`
	TargetOID uint32     `json:"target_oid"`
}
type cutGate struct {
	Binding                 CutBinding
	Endpoint, Cluster, Name string
	OID, Marker             uint32
	Limit                   int
	Step                    uint64
}
type cutLocal struct {
	g          cutGate
	root, path string
	lock       *os.File
	admin      *sqlSession
}

func cutID() (string, error) {
	var id [16]byte
	_, err := rand.Read(id[:])
	return hex.EncodeToString(id[:]), err
}
func cutWrite(path string, v any) error {
	b, err := json.Marshal(v)
	if err != nil || secure.Atomic(path, b, 0600) != nil {
		return fail("RECEIPT")
	}
	return nil
}
func cutRead(path string, v any) error {
	f, err := privateFile(path)
	if err != nil {
		return err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 65537))
	if err != nil || len(b) > 65536 || secure.Decode(b, v) != nil {
		return fail("RECEIPT")
	}
	return nil
}
func (h Host) cutRoot(s Selection) (string, error) {
	if !s.Valid() || h.Config.ServerID != s.Source && h.Config.ServerID != s.Destination {
		return "", fail("IDENTITY")
	}
	dir := filepath.Join(h.Config.StateDir, "migration-cutovers")
	if err := os.Mkdir(dir, 0700); err == nil {
		if err = syncDirectory(h.Config.StateDir); err != nil {
			return "", err
		}
	} else if !errors.Is(err, os.ErrExist) {
		return "", err
	}
	return dir, privateDir(dir)
}
func cutLock(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		f.Close()
		return nil, fail("BUSY")
	}
	return f, nil
}
func (b CutBinding) valid(s Selection) bool {
	return idRX.MatchString(b.ID) && b.Archive.valid(s) && b.Target.Dump == b.Archive.ID && numberRX.MatchString(b.Target.Cluster) && b.Target.Cluster != b.Archive.ClusterID && validName(b.Target.Database) && !strings.HasPrefix(b.Target.Database, "dy_cut_") && !strings.HasPrefix(b.Archive.Database, "dy_cut_") && !slices.Contains([]string{"template0", "template1"}, b.Target.Database) && b.TargetOID != 0 && strings.HasPrefix(b.Target.Endpoint, "docker-") && hashRX.MatchString(strings.TrimPrefix(b.Target.Endpoint, "docker-"))
}

// Bind a new handoff to the exact restore receipt before opening maintenance.
func (h Host) CutBinding(ctx context.Context, s Selection, t SyncTarget) (CutBinding, error) {
	var b CutBinding
	a, err := h.archive(s, t.Dump)
	if err != nil {
		return b, err
	}
	eps, err := h.targets(ctx, a.Header)
	if err != nil {
		return b, err
	}
	e, err := selectEndpoint(eps, t.Endpoint)
	if err != nil {
		return b, err
	}
	c, err := h.destinationCluster(ctx, e)
	if err != nil || c.ID != t.Cluster || c.ID == a.ClusterID || c.Recovery {
		return b, fail("TARGET")
	}
	d, err := h.dbInfo(ctx, e, t.Database)
	if err != nil || d.OID == 0 || !d.Allowed || d.Template || d.Locale != a.LocaleInfo {
		return b, fail("SYNC_RESTORE")
	}
	id, err := cutID()
	if err != nil {
		return b, err
	}
	b = CutBinding{ID: id, Archive: a, Target: t, TargetOID: d.OID}
	if !b.valid(s) {
		return b, fail("SELECTION")
	}
	admin, err := h.session(ctx, e, "template1", true)
	if err != nil {
		return b, err
	}
	defer admin.close()
	_, err = h.cutRestorePath(s, b, admin)
	return b, err
}
func (h Host) cutRestorePath(s Selection, b CutBinding, p *sqlSession) (string, error) {
	root, err := h.root(s, false)
	if err != nil {
		return "", err
	}
	t, a := b.Target, b.Archive
	path := filepath.Join(root, "restore-"+sum([]any{s, t.Cluster, b.TargetOID, t.Database, t.Dump})+".json")
	ok, err := acknowledged(p, path, Restored{Dump: a.ID, Digest: a.SHA256, Database: t.Database, Endpoint: t.Endpoint, OID: b.TargetOID, ClusterID: t.Cluster, Contents: a.Contents})
	if err != nil || !ok {
		return "", fail("SYNC_RESTORE")
	}
	return path + ".sync", nil
}
func (c *cutLocal) close() {
	if c.admin != nil {
		c.admin.close()
	}
	c.lock.Close()
}
func (c *cutLocal) alias() string  { return "dy_cut_data_" + c.g.Binding.ID }
func (c *cutLocal) marker() string { return "dy_cut_hold_" + c.g.Binding.ID }

type cutDB struct {
	OID            uint32
	Name           string
	Open, Template bool
	Limit          int
	Owner          uint32
}

func (c *cutLocal) databases() ([]cutDB, error) {
	g := c.g
	line, err := c.admin.one(fmt.Sprintf(`SELECT coalesce(json_agg(json_build_object('OID',oid::bigint,'Name',datname,'Open',datallowconn,'Template',datistemplate,'Limit',datconnlimit,'Owner',datdba::bigint)),'[]') FROM pg_database WHERE oid IN (%d,%d) OR datname IN (%s,%s,%s);`, g.OID, g.Marker, literal(g.Name), literal(c.alias()), literal(c.marker())))
	var dbs []cutDB
	if err != nil || json.Unmarshal([]byte(line), &dbs) != nil {
		return nil, fail("CUT_IDENTITY")
	}
	return dbs, nil
}
func findCutDB(dbs []cutDB, id uint32) cutDB {
	for _, d := range dbs {
		if d.OID == id {
			return d
		}
	}
	return cutDB{}
}
func (c *cutLocal) topology() (cutDB, cutDB, error) {
	dbs, err := c.databases()
	if err != nil {
		return cutDB{}, cutDB{}, err
	}
	g := c.g
	d, m := findCutDB(dbs, g.OID), findCutDB(dbs, g.Marker)
	if len(dbs) != 2 || d.OID == 0 || d.Template || m.OID == 0 || m.Template || m.Open || m.Limit != 0 || !((d.Name == g.Name && m.Name == c.marker()) || (d.Name == c.alias() && m.Name == g.Name)) {
		return d, m, fail("CUT_IDENTITY")
	}
	return d, m, nil
}
func (c *cutLocal) exec(sql string) error {
	v, err := c.admin.one(sql + " SELECT 'OK';")
	if err != nil || v != "OK" {
		return fail("CUT_FENCE")
	}
	return nil
}

// Only the locally verified source database or the recorded restore on the
// destination can be bound. Subsequent operations check cluster ID and OIDs
// through template1, which remains available when the selected DB is postgres.
func (h Host) cutLocal(ctx context.Context, s Selection, b CutBinding, create bool) (ret *cutLocal, err error) {
	if !b.valid(s) {
		return nil, fail("SELECTION")
	}
	root, err := h.cutRoot(s)
	if err != nil {
		return nil, err
	}
	e, cluster, name, oid := Endpoint{ID: b.Target.Endpoint}, b.Target.Cluster, b.Target.Database, b.TargetOID
	if h.Config.ServerID == s.Source {
		pr, x := h.project(s)
		if x != nil || pr != b.Archive.ProjectIdentity {
			return nil, fail("PROJECT")
		}
		e.ID, cluster, name, oid = b.Archive.Endpoint, b.Archive.ClusterID, b.Archive.Database, 0
	} else {
		a, x := h.archive(s, b.Archive.ID)
		if x != nil || a != b.Archive {
			return nil, fail("SELECTION")
		}
		eps, x := h.targets(ctx, a.Header)
		if x != nil {
			return nil, x
		}
		if _, x = selectEndpoint(eps, e.ID); x != nil {
			return nil, x
		}
	}
	key := sum([]string{cluster, name})
	lock, err := cutLock(filepath.Join(root, key+".lock"))
	if err != nil {
		return nil, err
	}
	c := &cutLocal{root: root, path: filepath.Join(root, key+".gate"), lock: lock}
	defer func() {
		if err != nil {
			c.close()
		}
	}()
	c.admin, err = h.pgSession(ctx, e, "template1", false, true)
	if err != nil {
		return nil, err
	}
	ok, x := c.admin.one("SET synchronous_commit=on; SELECT (pg_control_system()).system_identifier::text=" + literal(cluster) + " AND NOT pg_is_in_recovery() AND (SELECT rolsuper FROM pg_roles WHERE rolname=current_user);")
	if x != nil || ok != "t" {
		return nil, fail("CUT_PRIVILEGE")
	}
	err = cutRead(c.path, &c.g)
	if err == nil {
		if c.g.Binding != b || c.g.Cluster != cluster || c.g.Name != name || c.g.Endpoint != e.ID || c.g.OID == 0 || oid != 0 && oid != c.g.OID {
			return nil, fail("CUT_CONFLICT")
		}
		return c, nil
	}
	if !errors.Is(err, os.ErrNotExist) || !create {
		return nil, fail("CUT_IDENTITY")
	}
	c.g = cutGate{Binding: b, Endpoint: e.ID, Cluster: cluster, Name: name, OID: oid}
	dbs, err := c.databases()
	if err != nil {
		return nil, err
	}
	if len(dbs) != 1 || dbs[0].Name != name || !dbs[0].Open || dbs[0].Template || dbs[0].Limit < -1 || oid != 0 && dbs[0].OID != oid {
		return nil, fail("CUT_IDENTITY")
	}
	c.g.OID, c.g.Limit = dbs[0].OID, dbs[0].Limit
	if h.Config.ServerID == s.Source && sum([]any{s, e.ID, cluster, c.g.OID, name}) != b.Archive.Token {
		return nil, fail("CUT_IDENTITY")
	}
	// Check storage/restore provenance before creating any maintenance marker.
	if h.Config.ServerID == s.Destination {
		if _, err = h.destinationCluster(ctx, e); err != nil {
			return nil, err
		}
		if _, x := h.cutRestorePath(s, b, c.admin); x != nil {
			return nil, x
		}
	}
	if err = cutWrite(c.path, c.g); err != nil {
		return nil, err
	}
	return c, nil
}
func (c *cutLocal) prepareMarker() error {
	if c.g.Marker != 0 {
		_, _, err := c.topology()
		return err
	}
	dbs, err := c.databases()
	if err != nil {
		return err
	}
	d := findCutDB(dbs, c.g.OID)
	if d.Name != c.g.Name || !d.Open || d.Template {
		return fail("CUT_IDENTITY")
	}
	if len(dbs) == 1 {
		if err = c.exec("CREATE DATABASE " + quoteIdent(c.marker()) + " TEMPLATE template0 ALLOW_CONNECTIONS false CONNECTION LIMIT 0;"); err != nil {
			return err
		}
		dbs, err = c.databases()
		if err != nil {
			return err
		}
	}
	for _, m := range dbs {
		if len(dbs) == 2 && m.Name == c.marker() && !m.Open && m.Limit == 0 && !m.Template && m.OID != d.OID {
			c.g.Marker = m.OID
			return cutWrite(c.path, c.g)
		}
	}
	return fail("CUT_IDENTITY")
}

// Close the door to new connections before waiting for clients to finish.
// Active and prepared transactions must resolve. Idle pooled connections can
// reconnect after maintenance. Never terminate an in-progress transaction to
// make a cutover pass.
func (c *cutLocal) drain(ctx context.Context) error {
	oid := strconv.FormatUint(uint64(c.g.OID), 10)
	deadline := time.Now().Add(45 * time.Second)
	for {
		q := `DO $$ BEGIN PERFORM pg_stat_clear_snapshot(); END $$; SELECT json_build_array(
 (SELECT count(*) FROM pg_stat_activity WHERE datid=` + oid + `),
 (SELECT count(*) FROM pg_prepared_xacts WHERE database=(SELECT datname FROM pg_database WHERE oid=` + oid + `))); `
		line, err := c.admin.one(q)
		var n []int
		if err != nil || json.Unmarshal([]byte(line), &n) != nil || len(n) != 2 {
			return fail("CUT_DRAIN")
		}
		if n[0] == 0 && n[1] == 0 {
			return nil
		}
		if time.Now().After(deadline) {
			return fail("CUT_DRAIN")
		}
		// PostgreSQL cannot atomically test an active backend's state and kill
		// it. Allow its existing connection to finish naturally in all cases.
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(300 * time.Millisecond):
		}
	}
}
func (c *cutLocal) freeze(ctx context.Context) error {
	if err := c.prepareMarker(); err != nil {
		return err
	}
	d, _, err := c.topology()
	if err != nil {
		return err
	}
	if d.Open {
		if err = c.exec("ALTER DATABASE " + quoteIdent(d.Name) + " ALLOW_CONNECTIONS false;"); err != nil {
			return err
		}
	}
	if err = c.drain(ctx); err != nil {
		return err
	}
	if d.Name == c.g.Name {
		return c.exec("BEGIN; ALTER DATABASE " + quoteIdent(d.Name) + " RENAME TO " + quoteIdent(c.alias()) + "; ALTER DATABASE " + quoteIdent(c.alias()) + " CONNECTION LIMIT 0; ALTER DATABASE " + quoteIdent(c.marker()) + " RENAME TO " + quoteIdent(c.g.Name) + "; COMMIT;")
	}
	return nil
}
func (c *cutLocal) release(ctx context.Context) error {
	d, _, err := c.topology()
	if err != nil {
		return err
	}
	if d.Name == c.g.Name && d.Open && d.Limit == c.g.Limit {
		return nil
	}
	if d.Open {
		return fail("CUT_FENCE")
	}
	if d.Name == c.alias() {
		if err = c.drain(ctx); err != nil {
			return err
		}
	}
	sql := "BEGIN; "
	if d.Name == c.alias() {
		sql += "ALTER DATABASE " + quoteIdent(c.g.Name) + " RENAME TO " + quoteIdent(c.marker()) + "; ALTER DATABASE " + quoteIdent(c.alias()) + " RENAME TO " + quoteIdent(c.g.Name) + "; "
	}
	if err = c.exec(sql + "ALTER DATABASE " + quoteIdent(c.g.Name) + " CONNECTION LIMIT " + strconv.Itoa(c.g.Limit) + " ALLOW_CONNECTIONS true; COMMIT;"); err != nil {
		return err
	}
	d, _, err = c.topology()
	if err != nil || d.Name != c.g.Name || !d.Open || d.Limit != c.g.Limit {
		return fail("CUT_FENCE")
	}
	return nil
}
func (h Host) cutSession(ctx context.Context, c *cutLocal, ro bool) (*sqlSession, error) {
	d, _, err := c.topology()
	if err != nil || d.Name != c.alias() || d.Limit != 0 {
		return nil, fail("CUT_FENCE")
	}
	if err = c.exec("ALTER DATABASE " + quoteIdent(c.alias()) + " ALLOW_CONNECTIONS true;"); err != nil {
		return nil, err
	}
	p, x := h.pgSession(ctx, Endpoint{ID: c.g.Endpoint}, c.alias(), ro, true)
	pid := ""
	if x == nil {
		pid, x = p.one(fmt.Sprintf("SELECT CASE WHEN (pg_control_system()).system_identifier::text=%s AND (SELECT oid FROM pg_database WHERE datname=current_database())=%d THEN pg_backend_pid() ELSE 0 END;", literal(c.g.Cluster), c.g.OID))
	}
	err = c.exec("ALTER DATABASE " + quoteIdent(c.alias()) + " ALLOW_CONNECTIONS false;")
	if err == nil && x == nil && numberRX.MatchString(pid) && pid != "0" {
		ok, e := c.admin.one(fmt.Sprintf("SELECT NOT EXISTS(SELECT FROM pg_stat_activity WHERE datid=%d AND pid<>%s) AND NOT EXISTS(SELECT FROM pg_prepared_xacts WHERE database=%s);", c.g.OID, pid, literal(c.alias())))
		if e == nil && ok == "t" {
			return p, nil
		}
	}
	if p != nil {
		p.close()
	}
	return nil, fail("CUT_FENCE")
}

type CutRequest struct {
	Binding CutBinding `json:"binding"`
	Cycle   uint32     `json:"cycle"`
}

func (c *cutLocal) dataStep(cycle uint32, reverse bool) bool {
	order := uint64(2)
	if reverse {
		order = 4
	}
	return cycle > 0 && c.g.Step == uint64(cycle)*10+order
}

// When SSH closes mid-admission only the private, superuser-only name can
// still be open. Seal it again before comparing databases or changing roles.
func (c *cutLocal) ensureFrozen(ctx context.Context) error {
	d, _, err := c.topology()
	if err != nil || d.Name != c.alias() || d.Limit != 0 {
		return fail("CUT_FENCE")
	}
	if d.Open {
		if err = c.exec("ALTER DATABASE " + quoteIdent(c.alias()) + " ALLOW_CONNECTIONS false;"); err != nil {
			return err
		}
	}
	return c.drain(ctx)
}
func (h Host) CutGate(ctx context.Context, s Selection, req CutRequest, op string) error {
	b := req.Binding
	if req.Cycle == 0 {
		return fail("CUT_PHASE")
	}
	c, err := h.cutLocal(ctx, s, b, op == "bind")
	if err != nil {
		return err
	}
	defer c.close()
	if op == "frozen" {
		if c.g.Step/10 != uint64(req.Cycle) {
			return fail("CUT_PHASE")
		}
		return c.ensureFrozen(ctx)
	}
	order := map[string]uint64{"bind": 1, "freeze": 2, "promote": 3, "refreeze": 4, "reverse-target": 4, "reopen": 5}[op]
	if order == 0 || (op == "promote" || op == "refreeze") && h.Config.ServerID != s.Destination || (op == "reopen" || op == "reverse-target") && h.Config.ServerID != s.Source {
		return fail("CUT_PHASE")
	}
	step := uint64(req.Cycle)*10 + order
	if step < c.g.Step {
		return fail("CUT_PHASE")
	}
	if step > c.g.Step {
		c.g.Step = step
		if err = cutWrite(c.path, c.g); err != nil {
			return err
		}
	}
	switch op {
	case "bind":
		return c.prepareMarker()
	case "freeze", "refreeze":
		return c.freeze(ctx)
	case "reverse-target":
		return c.ensureFrozen(ctx)
	case "reopen", "promote":
		return c.release(ctx)
	}
	return fail("CUT_PHASE")
}
func readCutLine(r *bufio.Reader, v any) error {
	line, err := r.ReadSlice('\n')
	if err != nil || len(line) > 65536 || secure.Decode(line, v) != nil {
		return fail("SELECTION")
	}
	return nil
}
