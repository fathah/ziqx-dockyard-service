package pgcopy

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/ziqx/ziqx-dockyard-service/internal/migration/wire"
	"github.com/ziqx/ziqx-dockyard-service/internal/secure"
)

const planLimit = 8 << 20

type SyncTarget struct{ Dump, Endpoint, Cluster, Database string }
type SyncPlan struct {
	Archive Archive
	Target  SyncTarget
	OID     uint32
	Base    inventory
	Ticket  string
}
type Checkpoint struct {
	State       string    `json:"state"`
	Captured    time.Time `json:"captured"`
	Snapshot    string    `json:"snapshot"`
	SourceBytes int64     `json:"source_bytes"`
}
type SyncResult struct {
	Checkpoint
	Dump     string `json:"dump"`
	Endpoint string `json:"endpoint"`
	Cluster  string `json:"cluster"`
	Database string `json:"database"`
	OID      uint32 `json:"oid"`
	Changed  int    `json:"changed"`
	Contents
}
type syncHeader struct {
	Checkpoint
	Plan    string
	Changed int
}
type syncSeal struct {
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
}
type syncJournal struct {
	Previous, Next, Transaction string
	Ticket                      string `json:"ticket,omitempty"`
	Established                 bool   `json:"established,omitempty"`
}
type destSync struct {
	session *sqlSession
	lock    *os.File
	path    string
	plan    SyncPlan
}

func (d *destSync) close() { d.session.close(); d.lock.Close() }

func ReadPlan(r io.Reader) (SyncPlan, error) {
	var q SyncPlan
	b, err := io.ReadAll(io.LimitReader(r, planLimit+1))
	if err != nil || len(b) > planLimit || secure.Decode(b, &q) != nil {
		return q, fail("VERIFY")
	}
	return q, nil
}
func (h Host) syncSource(ctx context.Context, s Selection, q SyncPlan) (Endpoint, *sqlSession, Checkpoint, inventory, error) {
	var point Checkpoint
	var v inventory
	a := q.Archive
	pr, err := h.project(s)
	if err != nil || !a.valid(s) || a.ProjectIdentity != pr || q.Target.Dump != a.ID || q.Target.Cluster == a.ClusterID || q.OID == 0 {
		return Endpoint{}, nil, point, v, fail("SELECTION")
	}
	e, c, d, err := h.database(ctx, s, a.Endpoint, a.Token)
	if err != nil || c.ID != a.ClusterID || c.Recovery || d.Name != a.Database {
		return e, nil, point, v, fail("SELECTION")
	}
	p, err := h.session(ctx, e, d.Name, true)
	if err != nil {
		return e, nil, point, v, err
	}
	// statement_timestamp is the start of the statement that takes the first
	// MVCC snapshot. A WAL address alone would not identify its visible rows.
	line, err := p.one(fmt.Sprintf(`BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY;
 SELECT json_build_object('captured',statement_timestamp(),'snapshot',pg_export_snapshot(),'source_bytes',pg_database_size(current_database())) WHERE (pg_control_system()).system_identifier::text=%s AND (SELECT oid FROM pg_database WHERE datname=current_database())=%d AND NOT pg_is_in_recovery(); SELECT 'END';`, literal(c.ID), d.OID))
	if err != nil || json.Unmarshal([]byte(line), &point) != nil || !snapshotID.MatchString(point.Snapshot) {
		p.close()
		return e, nil, point, v, fail("SELECTION")
	}
	if line, err = p.line(); err != nil || line != "END" {
		p.close()
		return e, nil, point, v, fail("VERIFY")
	}
	v, err = stateOf(p)
	if err != nil {
		p.close()
		return e, nil, point, v, err
	}
	point.State = sum(v)
	return e, p, point, v, nil
}
func (h Host) SyncCheck(ctx context.Context, s Selection, q SyncPlan) (Checkpoint, error) {
	_, p, c, _, err := h.syncSource(ctx, s, q)
	if err != nil {
		return c, err
	}
	defer p.close()
	return c, p.finish()
}

const largeQuery = `SELECT m.oid::bigint AS id,l.pageno::bigint*(current_setting('block_size')::bigint/4) AS off,l.data AS data FROM pg_largeobject_metadata m LEFT JOIN pg_largeobject l ON m.oid=l.loid`

func (h Host) exportRows(ctx context.Context, e Endpoint, db, snapshot, query string, out io.Writer) error {
	cmd, err := h.psql(ctx, e, db, true)
	if err != nil {
		return err
	}
	cmd.Stdin = strings.NewReader("BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY; SET TRANSACTION SNAPSHOT " + literal(snapshot) + ";" + canonicalSQL + "COPY (" + query + ") TO STDOUT; COMMIT;\n")
	cmd.Stdout = wire.Writer{Output: out}
	if err = cmd.Run(); err != nil {
		return fail("SYNC_EXPORT")
	}
	return wire.End(out)
}
func (h Host) SyncExport(ctx context.Context, s Selection, q SyncPlan, out io.Writer) error {
	e, p, c, v, err := h.syncSource(ctx, s, q)
	if err != nil {
		return err
	}
	defer p.close()
	return writeSync(q, c, v, out, func(query string, w io.Writer) error {
		return h.exportRows(ctx, e, q.Archive.Database, c.Snapshot, query, w)
	}, p.finish)
}
func writeSync(q SyncPlan, c Checkpoint, v inventory, out io.Writer, copyRows func(string, io.Writer) error, finish func() error) error {
	changed, err := changedTables(q.Base, v)
	if err != nil {
		return err
	}
	header := syncHeader{Checkpoint: c, Plan: sum(q), Changed: len(changed)}
	if err = json.NewEncoder(out).Encode(header); err != nil {
		return err
	}
	hash := sha256.New()
	n := byteCounter{}
	body := io.MultiWriter(wire.Writer{Output: out}, hash, &n)
	// Inner frames delimit a bounded manifest and then one COPY per changed relation.
	b, err := json.Marshal(v)
	if err != nil || len(b) > planLimit {
		return fail("LIMIT")
	}
	if _, err = (wire.Writer{Output: body}).Write(b); err != nil {
		return err
	}
	if err = wire.End(body); err != nil {
		return err
	}
	for _, r := range changed {
		if err = copyRows("SELECT 1,"+columnList(r)+" FROM ONLY "+r.qualified(), body); err != nil {
			return err
		}
	}
	if q.Base.Large != v.Large {
		if err = copyRows("SELECT 1,l.* FROM ("+largeQuery+") l", body); err != nil {
			return err
		}
	}
	if err = finish(); err != nil {
		return fail("SYNC_EXPORT")
	}
	if err = wire.End(out); err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(syncSeal{n.n, hex.EncodeToString(hash.Sum(nil))})
}

var tocBlob = regexp.MustCompile(`^[0-9]+; [0-9]+ [0-9]+ BLOB - ([0-9]+) `)

func (h Host) legacyLargeIDs(ctx context.Context, e Endpoint, root string, a Archive, p *sqlSession) error {
	f, err := privateFile(filepath.Join(root, a.ID, "archive.dump"))
	if err != nil {
		return err
	}
	defer f.Close()
	if err = verifyFile(ctx, f, a); err != nil {
		return err
	}
	cmd, err := h.client(ctx, e, true, "pg_restore", "--list")
	if err != nil {
		return err
	}
	cmd.Stdin = f
	buf := bounded{limit: planLimit}
	cmd.Stdout = &buf
	if cmd.Run() != nil {
		return fail("SYNC_BASELINE")
	}
	var ids []uint32
	for _, line := range strings.Split(buf.b.String(), "\n") {
		if m := tocBlob.FindStringSubmatch(line); len(m) == 2 {
			u, x := strconv.ParseUint(m[1], 10, 32)
			if x != nil {
				return fail("SYNC_BASELINE")
			}
			ids = append(ids, uint32(u))
		}
	}
	if int64(len(ids)) != a.LargeObjects {
		return fail("SYNC_BASELINE")
	}
	slices.Sort(ids)
	hsh := sha256.New()
	for i, id := range ids {
		if i > 0 {
			io.WriteString(hsh, ",")
		}
		fmt.Fprint(hsh, id)
	}
	live, err := p.one(`SELECT encode(sha256(convert_to(string_agg(oid::text,',' ORDER BY oid),'UTF8')),'hex') FROM pg_largeobject_metadata;`)
	if err != nil || live != hex.EncodeToString(hsh.Sum(nil)) {
		return fail("SYNC_DRIFT")
	}
	return nil
}

var tocSequence = regexp.MustCompile(`(?m)^([0-9]+); [0-9]+ [0-9]+ SEQUENCE SET `)
var setValue = regexp.MustCompile(`(?m)^SELECT pg_catalog\.setval\(((?:E)?'(?:''|[^'])*'), (-?[0-9]+), (true|false)\);$`)

// Supply pg_restore a private descriptor containing only numeric TOC entry IDs.
// Its standard input remains the archive. This avoids transmitting or expanding
// a whole archive once per sequence on databases with many serial columns.
const sequenceRestore = `exec 3<<DOCKYARD_TOC
$1
DOCKYARD_TOC
exec pg_restore --data-only --use-list=/dev/fd/3 --file=-
`

func (h Host) archivedSequences(ctx context.Context, e Endpoint, root string, a Archive, seqs []sequence, p *sqlSession) error {
	if len(seqs) == 0 {
		return nil
	}
	f, err := privateFile(filepath.Join(root, a.ID, "archive.dump"))
	if err != nil {
		return err
	}
	defer f.Close()
	if err = verifyFile(ctx, f, a); err != nil {
		return err
	}
	read := func(tool string, args ...string) (string, error) {
		if _, err := f.Seek(0, 0); err != nil {
			return "", err
		}
		cmd, err := h.client(ctx, e, true, tool, args...)
		if err != nil {
			return "", err
		}
		buf := bounded{limit: planLimit}
		cmd.Stdin = f
		cmd.Stdout = &buf
		if err = cmd.Run(); err != nil {
			return "", fail("SYNC_BASELINE")
		}
		return buf.b.String(), nil
	}
	toc, err := read("pg_restore", "--list")
	if err != nil {
		return err
	}
	entries := tocSequence.FindAllStringSubmatch(toc, -1)
	if len(entries) != len(seqs) {
		return fail("SYNC_DRIFT")
	}
	ids := make([]string, 0, len(entries))
	for _, m := range entries {
		ids = append(ids, m[1]+";")
	}
	selected, err := read("sh", "-c", sequenceRestore, "dockyard", strings.Join(ids, "\n"))
	if err != nil {
		return err
	}
	want := make(map[[2]string]sequence, len(seqs))
	for _, s := range seqs {
		want[[2]string{s.Schema, s.Name}] = s
	}
	for _, m := range setValue.FindAllStringSubmatch(selected, -1) {
		quoted, esc := strings.CutPrefix(m[1], "E")
		name := strings.ReplaceAll(quoted[1:len(quoted)-1], "''", "'")
		if esc {
			name = strings.ReplaceAll(name, `\\`, `\`)
		}
		line, err := p.one("SELECT to_json(parse_ident(" + literal(name) + "));")
		var parts []string
		if err != nil || json.Unmarshal([]byte(line), &parts) != nil || len(parts) != 2 {
			return fail("SYNC_BASELINE")
		}
		k := [2]string{parts[0], parts[1]}
		s, ok := want[k]
		if !ok || strconv.FormatInt(s.Value, 10) != m[2] || strconv.FormatBool(s.Called) != m[3] {
			return fail("SYNC_DRIFT")
		}
		delete(want, k)
	}
	if len(want) != 0 {
		return fail("SYNC_BASELINE")
	}
	return nil
}
func saveSync(path string, j syncJournal) error {
	b, err := json.Marshal(j)
	if err != nil || secure.Atomic(path, b, 0600) != nil {
		return fail("RECEIPT")
	}
	return nil
}
func baseline(p *sqlSession, path string) (syncJournal, error) {
	var j syncJournal
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return j, nil
	}
	if err != nil || secure.Decode(b, &j) != nil || !hashRX.MatchString(j.Previous) || (j.Ticket != "" && !idRX.MatchString(j.Ticket)) {
		return j, fail("RECEIPT")
	}
	if j.Transaction == "" {
		return j, nil
	}
	if !numberRX.MatchString(j.Transaction) || !hashRX.MatchString(j.Next) {
		return j, fail("RECEIPT")
	}
	status, err := p.one("SELECT txid_status(" + j.Transaction + "::bigint);")
	if err != nil {
		return j, err
	}
	switch status {
	case "committed":
		return syncJournal{Previous: j.Next, Established: true}, nil
	case "aborted":
		return syncJournal{Previous: j.Previous, Ticket: j.Ticket, Established: true}, nil
	default:
		return j, fail("BUSY")
	}
}
func (h Host) openSync(ctx context.Context, s Selection, t SyncTarget, apply bool) (ret *destSync, err error) {
	a, err := h.archive(s, t.Dump)
	if err != nil {
		return nil, err
	}
	if !validName(t.Database) || t.Database == "template0" || t.Database == "template1" {
		return nil, fail("NAME")
	}
	eps, err := h.targets(ctx, a.Header)
	if err != nil {
		return nil, err
	}
	e, err := selectEndpoint(eps, t.Endpoint)
	if err != nil {
		return nil, err
	}
	c, err := h.destinationCluster(ctx, e)
	if err != nil || c.ID != t.Cluster || c.ID == a.ClusterID || c.Recovery || c.Version/10000 < a.Version/10000 {
		return nil, fail("TARGET")
	}
	d, err := h.dbInfo(ctx, e, t.Database)
	if err != nil || d.OID == 0 || d.Template || !d.Allowed || d.Locale != a.LocaleInfo {
		return nil, fail("SYNC_RESTORE")
	}
	root, err := h.root(s, false)
	if err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(filepath.Join(root, ".restore-lock"), os.O_RDWR|os.O_CREATE, 0600)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			lock.Close()
		}
	}()
	if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return nil, fail("BUSY")
	}
	path := filepath.Join(root, "restore-"+sum([]any{s, c.ID, d.OID, t.Database, a.ID})+".json")
	expected := Restored{Dump: a.ID, Digest: a.SHA256, Database: t.Database, Endpoint: e.ID, OID: d.OID, ClusterID: c.ID, Contents: a.Contents}
	p, err := h.session(ctx, e, t.Database, !apply)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			p.close()
		}
	}()
	guard := fmt.Sprintf("SELECT (pg_control_system()).system_identifier::text=%s AND (SELECT oid FROM pg_database WHERE datname=current_database())=%d AND NOT pg_is_in_recovery() AND pg_try_advisory_lock(19471824,901);", literal(c.ID), d.OID)
	if ok, x := p.one(guard); x != nil || ok != "t" {
		return nil, fail("TARGET")
	}
	ok, err := acknowledged(p, path, expected)
	if err != nil || !ok {
		return nil, fail("SYNC_RESTORE")
	}
	base, err := baseline(p, path+".sync")
	if err != nil {
		return nil, err
	}
	if apply {
		if base.Ticket == "" {
			return nil, fail("SYNC_PLAN")
		}
		// READ COMMITTED acquires write-excluding locks before reading the baseline.
		// A writer that commits before the locks is included in the drift check.
		if err = p.send("BEGIN; SET LOCAL synchronous_commit=on; SET LOCAL lock_timeout='1s'; SET LOCAL session_replication_role=replica;"); err != nil {
			return nil, err
		}
		if ok, x := p.one(supportedSQL); x != nil || ok != "t" {
			return nil, fail("SYNC_UNSUPPORTED")
		}
		if err = p.send(`LOCK TABLE pg_catalog.pg_largeobject_metadata,pg_catalog.pg_largeobject IN SHARE ROW EXCLUSIVE MODE NOWAIT;
SELECT format('ALTER SEQUENCE %I.%I CACHE %s;',n.nspname,c.relname,s.seqcache) FROM pg_sequence s JOIN pg_class c ON c.oid=s.seqrelid JOIN pg_namespace n ON n.oid=c.relnamespace WHERE ` + userRelation + ` ORDER BY c.oid
\gexec
`); err != nil {
			return nil, err
		}
		if err = p.send(`SELECT format('LOCK TABLE ONLY %I.%I IN EXCLUSIVE MODE NOWAIT;',n.nspname,c.relname) FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE ` + userRelation + ` AND c.relkind IN ('r','p') ORDER BY c.oid
\gexec
`); err != nil {
			return nil, err
		}
	} else if err = p.send("BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY;"); err != nil {
		return nil, err
	}
	if line, x := p.one("SELECT " + noClients + ";"); x != nil || line != "t" {
		return nil, fail("SYNC_CLIENTS")
	}
	v, err := stateOf(p)
	if err != nil {
		return nil, err
	}
	if base.Previous == "" {
		// With multiple large objects the old receipt records only their OID
		// sum. Independently confirm membership from the verified custom archive.
		if v.Contents.LargeObjects > 1 {
			if err = h.legacyLargeIDs(ctx, e, root, a, p); err != nil {
				return nil, err
			}
		}
		if v.Contents != a.Contents {
			return nil, fail("SYNC_DRIFT")
		}
	} else if sum(v) != base.Previous {
		return nil, fail("SYNC_DRIFT")
	}
	if !base.Established {
		if err = h.archivedSequences(ctx, e, root, a, v.Sequences, p); err != nil {
			return nil, err
		}
	}
	return &destSync{p, lock, path + ".sync", SyncPlan{Archive: a, Target: t, OID: d.OID, Base: v, Ticket: base.Ticket}}, nil
}
func (h Host) PlanSync(ctx context.Context, s Selection, t SyncTarget) (SyncPlan, error) {
	d, err := h.openSync(ctx, s, t, false)
	if err != nil {
		return SyncPlan{}, err
	}
	defer d.close()
	// Pin the initial integrity baseline for every retry of this restore.
	// A newer plan supersedes an older in-flight transfer, even if the data
	// changed and later returned to its earlier value.
	var token [16]byte
	if _, err = rand.Read(token[:]); err != nil {
		return SyncPlan{}, err
	}
	d.plan.Ticket = hex.EncodeToString(token[:])
	if err = saveSync(d.path, syncJournal{Previous: sum(d.plan.Base), Ticket: d.plan.Ticket, Established: true}); err != nil {
		return SyncPlan{}, err
	}
	return d.plan, nil
}

// A prefix placed on every source COPY line ensures no row can end COPY or
// become a psql command. ReadSlice streams rows larger than the buffer.
func copyGuarded(dst io.Writer, src io.Reader) error {
	r := bufio.NewReaderSize(src, 65536)
	start := true
	for {
		b, err := r.ReadSlice('\n')
		if len(b) > 0 {
			if start && !bytes.HasPrefix(b, []byte("1\t")) {
				return fail("INCOMPLETE")
			}
			if bytes.IndexByte(b, '\r') >= 0 || bytes.IndexByte(b, 0) >= 0 {
				return fail("INCOMPLETE")
			}
			if _, x := dst.Write(b); x != nil {
				return x
			}
			start = b[len(b)-1] == '\n'
		}
		if err == io.EOF {
			if !start {
				return fail("INCOMPLETE")
			}
			return nil
		}
		if err != nil && err != bufio.ErrBufferFull {
			return err
		}
	}
}
func stageRows(p *sqlSession, input *bufio.Reader, r relation) error {
	cols := columnList(r)
	q := r.qualified()
	// A private scratch table has unique synthetic column names even if the
	// application already has a column called "guard".
	aliases := make([]string, len(r.Columns))
	for i := range aliases {
		aliases[i] = fmt.Sprintf("v%d", i)
	}
	if err := p.send("CREATE TEMP TABLE dy_sync_rows(guard," + strings.Join(aliases, ",") + ") ON COMMIT DROP AS SELECT 1," + cols + " FROM ONLY " + q + " WITH NO DATA; COPY pg_temp.dy_sync_rows FROM STDIN;"); err != nil {
		return err
	}
	if err := copyGuarded(p.in, wire.NewReader(input)); err != nil {
		return err
	}
	return p.send("\\.\nDELETE FROM ONLY " + q + "; INSERT INTO " + q + " (" + cols + ") OVERRIDING SYSTEM VALUE SELECT " + strings.Join(aliases, ",") + " FROM pg_temp.dy_sync_rows; DROP TABLE pg_temp.dy_sync_rows;")
}
func stageLarge(p *sqlSession, input *bufio.Reader) error {
	if err := p.send("CREATE TEMP TABLE dy_sync_large(guard int,id oid,off bigint,data bytea) ON COMMIT DROP; COPY pg_temp.dy_sync_large FROM STDIN;"); err != nil {
		return err
	}
	if err := copyGuarded(p.in, wire.NewReader(input)); err != nil {
		return err
	}
	return p.send(`\.
CREATE INDEX ON pg_temp.dy_sync_large(id);
DO $body$ DECLARE r record; fd integer; BEGIN
 -- Only the restore login's unmodified large-object metadata may be rebuilt.
 IF EXISTS(SELECT FROM pg_largeobject_metadata WHERE lomowner<>(SELECT oid FROM pg_roles WHERE rolname=current_user) OR lomacl IS NOT NULL) THEN RAISE EXCEPTION 'large object grants changed'; END IF;
 FOR r IN SELECT oid FROM pg_largeobject_metadata LOOP PERFORM lo_unlink(r.oid); END LOOP;
 FOR r IN SELECT DISTINCT id FROM pg_temp.dy_sync_large LOOP PERFORM lo_create(r.id); END LOOP;
 FOR r IN SELECT id,off,data FROM pg_temp.dy_sync_large WHERE data IS NOT NULL ORDER BY id,off LOOP
 IF octet_length(r.data)>0 THEN PERFORM lo_put(r.id,r.off,r.data);
 ELSE fd:=lo_open(r.id,131072); PERFORM lo_truncate64(fd,r.off); PERFORM lo_close(fd); END IF;
 END LOOP;
END $body$;`)
}
func (h Host) ApplySync(ctx context.Context, s Selection, t SyncTarget, in io.Reader) (SyncResult, error) {
	d, err := h.openSync(ctx, s, t, true)
	if err != nil {
		return SyncResult{}, err
	}
	defer d.close()
	return applyChanges(d, t, in, func(size int64) error { return h.disk(ctx, Endpoint{ID: t.Endpoint}, size) })
}
func applyChanges(d *destSync, t SyncTarget, in io.Reader, checkSpace func(int64) error) (SyncResult, error) {
	var result SyncResult
	raw := bufio.NewReaderSize(in, 16384)
	line, err := raw.ReadSlice('\n')
	var head syncHeader
	if err != nil || secure.Decode(line, &head) != nil || !hashRX.MatchString(head.State) || !snapshotID.MatchString(head.Snapshot) || head.Captured.IsZero() || head.SourceBytes < 0 {
		return result, fail("INCOMPLETE")
	}
	p := d.session
	q := d.plan
	if head.Plan != sum(q) {
		return result, fail("SYNC_DRIFT")
	}
	hash := sha256.New()
	n := byteCounter{}
	body := bufio.NewReader(io.TeeReader(wire.NewReader(raw), io.MultiWriter(hash, &n)))
	b, err := io.ReadAll(io.LimitReader(wire.NewReader(body), planLimit+1))
	var next inventory
	if err != nil || len(b) > planLimit || secure.Decode(b, &next) != nil || sum(next) != head.State {
		return result, fail("VERIFY")
	}
	changed, err := changedTables(q.Base, next)
	if err != nil {
		return result, err
	}
	if len(changed) != head.Changed {
		return result, fail("VERIFY")
	}
	if len(changed) > 0 || q.Base.Large != next.Large {
		if err = checkSpace(max(q.Archive.SourceBytes, head.SourceBytes)); err != nil {
			return result, err
		}
	}
	for _, r := range changed {
		if err = stageRows(p, body, r); err != nil {
			return result, err
		}
	}
	if q.Base.Large != next.Large {
		if err = stageLarge(p, body); err != nil {
			return result, err
		}
	}
	if _, err = body.ReadByte(); err != io.EOF {
		return result, fail("INCOMPLETE")
	}
	line, err = raw.ReadSlice('\n')
	var seal syncSeal
	if err != nil || secure.Decode(line, &seal) != nil || seal.Bytes != n.n || seal.SHA256 != hex.EncodeToString(hash.Sum(nil)) {
		return result, fail("INCOMPLETE")
	}
	if _, err = raw.ReadByte(); err != io.EOF {
		return result, fail("INCOMPLETE")
	}
	for i, s := range next.Sequences {
		if s != q.Base.Sequences[i] {
			if err = updateSequence(p, s); err != nil {
				return result, err
			}
		}
	}
	read, err := stateOf(p)
	if err != nil || sum(read) != head.State {
		return result, fail("READBACK")
	}
	if err = p.send("DO $$ BEGIN PERFORM pg_stat_clear_snapshot(); END $$;"); err != nil {
		return result, err
	}
	if ok, x := p.one("SELECT " + noClients + ";"); x != nil || ok != "t" {
		return result, fail("SYNC_CLIENTS")
	}
	xid, err := p.one("SELECT txid_current();")
	if err != nil || !numberRX.MatchString(xid) {
		return result, fail("SYNC_APPLY")
	}
	if err = saveSync(d.path, syncJournal{Previous: sum(q.Base), Next: head.State, Transaction: xid, Ticket: q.Ticket, Established: true}); err != nil {
		return result, err
	}
	committed, err := p.one("COMMIT; SELECT txid_status(" + xid + "::bigint);")
	if err != nil || committed != "committed" {
		return result, fail("RECEIPT")
	}
	// Reopen a snapshot after COMMIT. Return a verification receipt only for
	// committed, independently readable data. A lost reply still has the xid
	// journal, so a retry can recover the successful commit.
	if err = p.send("BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY;"); err != nil {
		return result, fail("SYNC_COMMITTED_VERIFY")
	}
	observed, err := stateOf(p)
	if err != nil || sum(observed) != head.State {
		return result, fail("SYNC_COMMITTED_VERIFY")
	}
	if idle, readErr := p.one("SELECT " + noClients + ";"); readErr != nil || idle != "t" {
		return result, fail("SYNC_COMMITTED_VERIFY")
	}
	if err = p.send("COMMIT;"); err != nil {
		return result, fail("SYNC_COMMITTED_VERIFY")
	}
	if err = p.finish(); err != nil {
		return result, fail("RECEIPT")
	}
	if err = saveSync(d.path, syncJournal{Previous: head.State, Established: true}); err != nil {
		return result, err
	}
	return SyncResult{head.Checkpoint, t.Dump, t.Endpoint, t.Cluster, t.Database, q.OID, len(changed), read.Contents}, nil
}
