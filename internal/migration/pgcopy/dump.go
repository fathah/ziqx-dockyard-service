package pgcopy

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"time"

	"github.com/ziqx/ziqx-dockyard-service/internal/migration/wire"
)

type Locale struct {
	Encoding string `json:"encoding"`
	Collate  string `json:"collate"`
	CType    string `json:"ctype"`
	Provider string `json:"provider"`
	Locale   string `json:"locale"`
	Rules    string `json:"rules"`
}
type Header struct {
	Selection
	ProjectIdentity
	LocaleInfo  Locale    `json:"locale_info"`
	ID          string    `json:"id"`
	Endpoint    string    `json:"endpoint"`
	Origin      string    `json:"origin"`
	Token       string    `json:"token"`
	Database    string    `json:"database"`
	ClusterID   string    `json:"cluster_id"`
	Version     int       `json:"version"`
	Captured    time.Time `json:"captured"`
	SourceBytes int64     `json:"source_bytes"`
}
type Contents struct {
	Tables       int64  `json:"tables"`
	Rows         int64  `json:"rows"`
	LargeObjects int64  `json:"large_objects"`
	LargeBytes   int64  `json:"large_bytes"`
	DataHash     string `json:"data_hash"`
}
type Seal struct {
	Contents
	Bytes   int64  `json:"bytes"`
	SHA256  string `json:"sha256"`
	Binding string `json:"binding"`
}
type Archive struct {
	Header
	Seal
}

func (a Archive) valid(s Selection) bool {
	h := a.Header
	return h.Selection == s && s.Valid() && idRX.MatchString(h.ID) && hashRX.MatchString(h.Token) && validName(h.Database) && numberRX.MatchString(h.ClusterID) && h.SourceBytes >= 0 && a.Bytes > 0 && hashRX.MatchString(a.SHA256) && hashRX.MatchString(a.DataHash) && a.Tables >= 0 && a.Rows >= 0 && a.LargeObjects >= 0 && a.LargeBytes >= 0 && a.Binding == sum([]any{h, a.Contents, a.Bytes, a.SHA256})
}

// Verify logical row values without sorting whole tables. Two independent
// parts of each SHA-256 are added as arbitrary-precision integers so physical
// row order and query plans do not influence the result.
const canonicalSQL = `
SET LOCAL row_security=off;
SET LOCAL TimeZone='UTC';
SET LOCAL DateStyle='ISO, YMD';
SET LOCAL IntervalStyle='iso_8601';
SET LOCAL extra_float_digits=3;
SET LOCAL bytea_output='hex';
SET LOCAL max_parallel_workers_per_gather=0;
`
const countsSQL = canonicalSQL + `
SELECT format($query$SELECT json_build_array('table',%L,%L,count(*)::bigint,
coalesce(sum(('x'||substr(h,1,16))::bit(64)::bigint),0)::text,coalesce(sum(('x'||substr(h,17,16))::bit(64)::bigint),0)::text)
FROM (SELECT encode(sha256(convert_to(row_to_json(r)::text,'UTF8')),'hex') AS h FROM ONLY %I.%I AS r) AS rows$query$,
n.nspname,c.relname,n.nspname,c.relname)
FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
WHERE (c.relkind='r' OR (c.relkind='m' AND c.relispopulated)) AND n.nspname !~ '^pg_' AND n.nspname <> 'information_schema'
ORDER BY n.nspname::text COLLATE "C", c.relname::text COLLATE "C"
\gexec
SELECT json_build_array('large',(SELECT count(*) FROM pg_largeobject_metadata),coalesce(sum(bytes),0),
coalesce(sum(('x'||substr(h,1,16))::bit(64)::bigint),0)::text,coalesce(sum(('x'||substr(h,17,16))::bit(64)::bigint),0)::text,
(SELECT coalesce(sum(oid::bigint),0)::text FROM pg_largeobject_metadata))
FROM (SELECT octet_length(data) AS bytes, encode(sha256(convert_to(loid::text||':'||pageno::text||':','UTF8')||data),'hex') AS h FROM pg_largeobject) pages;
SELECT 'DOCKYARD_COUNTS_END';
`

func counts(scan *bufio.Scanner) (Contents, error) {
	return scanCounts(scan, nil)
}

func scanCounts(scan *bufio.Scanner, observe func(string, string, string)) (Contents, error) {
	var result Contents
	h := sha256.New()
	large := false
	for scan.Scan() {
		if scan.Text() == "DOCKYARD_COUNTS_END" && large {
			result.DataHash = hex.EncodeToString(h.Sum(nil))
			return result, nil
		}
		var row []json.RawMessage
		if json.Unmarshal(scan.Bytes(), &row) != nil || len(row) != 6 || large {
			return result, fail("VERIFY")
		}
		var kind string
		if json.Unmarshal(row[0], &kind) != nil {
			return result, fail("VERIFY")
		}
		switch kind {
		case "table":
			var count int64
			if json.Unmarshal(row[3], &count) != nil || count < 0 {
				return result, fail("VERIFY")
			}
			result.Tables++
			result.Rows += count
		case "large":
			if json.Unmarshal(row[1], &result.LargeObjects) != nil || json.Unmarshal(row[2], &result.LargeBytes) != nil {
				return result, fail("VERIFY")
			}
			large = true
		default:
			return result, fail("VERIFY")
		}
		b, _ := json.Marshal(row)
		if observe != nil {
			var schema, name string
			if kind == "table" {
				if json.Unmarshal(row[1], &schema) != nil || json.Unmarshal(row[2], &name) != nil {
					return result, fail("VERIFY")
				}
			}
			hash := sha256.Sum256(b)
			observe(schema, name, hex.EncodeToString(hash[:]))
		}
		fmt.Fprintln(h, string(b))
	}
	return result, fail("VERIFY")
}

type sqlSession struct {
	cmd      *exec.Cmd
	in       io.WriteCloser
	rows     *bufio.Scanner
	raw      *bufio.Reader
	cancel   context.CancelFunc
	finished bool
}

func (h Host) session(ctx context.Context, e Endpoint, db string, ro bool) (*sqlSession, error) {
	return h.pgSession(ctx, e, db, ro, false)
}
func (h Host) pgSession(ctx context.Context, e Endpoint, db string, ro, cutover bool) (*sqlSession, error) {
	ctx, cancel := context.WithCancel(ctx)
	cmd, err := h.pgClient(ctx, e, ro, cutover, "psql", "-X", "--no-password", "-qAt", "-v", "ON_ERROR_STOP=1", "--dbname="+databaseArg(db))
	if err != nil {
		cancel()
		return nil, err
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		in.Close()
		cancel()
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		in.Close()
		cancel()
		return nil, fail("CONNECT")
	}
	raw := bufio.NewReaderSize(stdout, 64<<10)
	sc := bufio.NewScanner(raw)
	sc.Buffer(make([]byte, 4096), 1<<20)
	return &sqlSession{cmd: cmd, in: in, rows: sc, raw: raw, cancel: cancel}, nil
}
func (p *sqlSession) send(sql string) error { _, err := io.WriteString(p.in, sql+"\n"); return err }
func (p *sqlSession) close() {
	if !p.finished {
		// Deliver EOF to psql before stopping the local docker exec client.
		// PostgreSQL then rolls back any open transaction and releases its
		// session locks before the next verification opens a connection.
		stop := time.AfterFunc(2*time.Second, p.cancel)
		_ = p.in.Close()
		_ = p.cmd.Wait()
		stop.Stop()
		p.finished = true
	}
	p.cancel()
}
func (p *sqlSession) finish() error { p.in.Close(); p.finished = true; return p.cmd.Wait() }
func (p *sqlSession) line() (string, error) {
	if !p.rows.Scan() {
		return "", fail("QUERY")
	}
	return p.rows.Text(), nil
}

const localeExpr = `json_build_object('encoding',pg_encoding_to_char(d.encoding),'collate',d.datcollate,'ctype',d.datctype,
'provider',coalesce(to_jsonb(d)->>'datlocprovider','c'),'locale',coalesce(to_jsonb(d)->>'datlocale',to_jsonb(d)->>'daticulocale',''),'rules',coalesce(to_jsonb(d)->>'daticurules',''))`

var snapshotID = regexp.MustCompile(`^[0-9A-Fa-f-]{1,96}$`)

type byteCounter struct{ n int64 }

func (c *byteCounter) Write(p []byte) (int, error) { c.n += int64(len(p)); return len(p), nil }

func (h Host) Export(ctx context.Context, s Selection, epID, token string, out io.Writer) error {
	p, err := h.project(s)
	if err != nil {
		return err
	}
	cat, err := h.Catalog(ctx, s, epID)
	if err != nil {
		return err
	}
	if cat.Recovery {
		return fail("READ_ONLY")
	}
	var selected Database
	for _, d := range cat.Databases {
		if d.Token == token {
			selected = d
		}
	}
	if selected.OID == 0 {
		return fail("SELECTION")
	}
	all, err := h.Sources(ctx, s)
	if err != nil {
		return err
	}
	e, err := selectEndpoint(all, epID)
	if err != nil {
		return err
	}
	session, err := h.session(ctx, e, selected.Name, true)
	if err != nil {
		return err
	}
	defer session.close()
	// Foreign table data lives on another server. Active subscriptions can bring
	// writers to a staged database. Neither can be represented by this file copy.
	sql := `BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY;
SELECT json_build_object('snapshot',pg_export_snapshot(),'oid',d.oid::bigint,'cluster',(pg_control_system()).system_identifier::text,'locale',` + localeExpr + `,'size',pg_database_size(d.oid),'external',EXISTS(SELECT FROM pg_foreign_table) OR EXISTS(SELECT FROM pg_subscription WHERE subdbid=d.oid))
FROM pg_database d WHERE d.datname=current_database();`
	if err = session.send(sql); err != nil {
		return err
	}
	line, err := session.line()
	var info struct {
		Snapshot, Cluster string
		OID               uint32
		Locale            Locale
		Size              int64
		External          bool
	}
	if err != nil || json.Unmarshal([]byte(line), &info) != nil || !snapshotID.MatchString(info.Snapshot) || info.OID != selected.OID || info.Cluster != cat.ID {
		return fail("SELECTION")
	}
	if info.External {
		return fail("EXTERNAL")
	}
	var id [16]byte
	if _, err = rand.Read(id[:]); err != nil {
		return err
	}
	head := Header{Selection: s, ProjectIdentity: p, LocaleInfo: info.Locale, ID: hex.EncodeToString(id[:]), Endpoint: epID, Origin: e.Name, Token: token, Database: selected.Name, ClusterID: cat.ID, Version: cat.Version, Captured: time.Now().UTC(), SourceBytes: info.Size}
	if err = json.NewEncoder(out).Encode(head); err != nil {
		return err
	}
	cmd, err := h.client(ctx, e, true, "pg_dump", "--no-password", "--format=custom", "--lock-wait-timeout=5s", "--snapshot="+info.Snapshot, "--dbname="+databaseArg(selected.Name))
	if err != nil {
		return err
	}
	hash := sha256.New()
	n := byteCounter{}
	cmd.Stdout = io.MultiWriter(wire.Writer{Output: out}, hash, &n)
	if err = cmd.Run(); err != nil {
		return fail("DUMP")
	}
	if err = wire.End(out); err != nil {
		return err
	}
	if err = session.send(countsSQL); err != nil {
		return err
	}
	contents, err := counts(session.rows)
	if err != nil {
		return err
	}
	if err = session.send("COMMIT;"); err != nil {
		return err
	}
	if err = session.finish(); err != nil {
		return fail("DUMP")
	}
	seal := Seal{Contents: contents, Bytes: n.n, SHA256: hex.EncodeToString(hash.Sum(nil))}
	seal.Binding = sum([]any{head, contents, seal.Bytes, seal.SHA256})
	return json.NewEncoder(out).Encode(seal)
}
func DecodeName(encoded string) (string, error) {
	b, err := hex.DecodeString(encoded)
	name := string(b)
	if err != nil || !validName(name) || name == "template0" || name == "template1" {
		return "", fail("NAME")
	}
	return name, nil
}

// Backup writes the resolved database name followed by a standard pg_restore archive.
func (h Host) Backup(ctx context.Context, endpoint, token string, out io.Writer) error {
	if h.browse == nil {
		return fail("PROJECT")
	}
	e, cluster, db, err := h.database(ctx, h.Config.ServerID, endpoint, token)
	if err != nil {
		return err
	}
	p, err := h.session(ctx, e, db.Name, true)
	if err != nil {
		return err
	}
	defer p.close()
	// Bind pg_dump to a snapshot of the same catalog entry the user selected.
	sql := fmt.Sprintf("BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY; SELECT pg_export_snapshot() FROM pg_database WHERE datname=current_database() AND oid=%d AND (pg_control_system()).system_identifier::text=%s; SELECT 'END';", db.OID, literal(cluster.ID))
	if err = p.send(sql); err != nil {
		return err
	}
	snapshot, err := p.line()
	if err != nil || !snapshotID.MatchString(snapshot) {
		return fail("SELECTION")
	}
	cmd, err := h.client(ctx, e, true, "pg_dump", "--no-password", "--format=custom", "--lock-wait-timeout=5s", "--snapshot="+snapshot, "--dbname="+databaseArg(db.Name))
	if err != nil {
		return err
	}
	if err = json.NewEncoder(out).Encode(db.Name); err != nil {
		return err
	}
	cmd.Stdout = out
	if err = cmd.Run(); err != nil {
		return fail("DUMP")
	}
	return nil
}
