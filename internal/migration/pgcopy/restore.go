package pgcopy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/ziqx/ziqx-dockyard-service/internal/secure"
)

type Restored struct {
	Dump      string `json:"dump"`
	Digest    string `json:"digest"`
	Database  string `json:"database"`
	Endpoint  string `json:"endpoint"`
	OID       uint32 `json:"oid"`
	ClusterID string `json:"cluster_id"`
	Contents
}
type dbInfo struct {
	OID      uint32
	Locale   Locale
	Template bool
	Allowed  bool
}

func (h Host) dbInfo(ctx context.Context, e Endpoint, name string) (dbInfo, error) {
	var d dbInfo
	b, err := h.sql(ctx, e, "postgres", `SELECT json_build_object('oid',d.oid::bigint,'locale',`+localeExpr+`,'template',d.datistemplate,'allowed',d.datallowconn) FROM pg_database d WHERE datname=`+literal(name)+";", true)
	if err != nil {
		return d, err
	}
	if len(strings.TrimSpace(string(b))) == 0 {
		return d, nil
	}
	if json.Unmarshal(b, &d) != nil || d.OID == 0 {
		return d, fail("QUERY")
	}
	return d, nil
}
func createSQL(name string, l Locale, version int) (string, error) {
	query := "CREATE DATABASE " + quoteIdent(name) + " TEMPLATE template0 ENCODING " + literal(l.Encoding) + " LC_COLLATE " + literal(l.Collate) + " LC_CTYPE " + literal(l.CType)
	switch l.Provider {
	case "c":
		if version >= 150000 {
			query += " LOCALE_PROVIDER libc"
		}
	case "i":
		if version < 150000 {
			return "", fail("LOCALE")
		}
		query += " LOCALE_PROVIDER icu ICU_LOCALE " + literal(l.Locale)
		if l.Rules != "" {
			if version < 160000 {
				return "", fail("LOCALE")
			}
			query += " ICU_RULES " + literal(l.Rules)
		}
	case "b":
		if version < 170000 {
			return "", fail("LOCALE")
		}
		query += " LOCALE_PROVIDER builtin BUILTIN_LOCALE " + literal(l.Locale)
	default:
		return "", fail("LOCALE")
	}
	return query + ";", nil
}

const emptyDB = `NOT EXISTS(SELECT FROM pg_namespace WHERE nspname NOT IN ('public','information_schema') AND nspname !~ '^pg_')
AND NOT EXISTS(SELECT FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname !~ '^pg_' AND n.nspname <> 'information_schema')
AND NOT EXISTS(SELECT FROM pg_proc p JOIN pg_namespace n ON n.oid=p.pronamespace WHERE n.nspname !~ '^pg_' AND n.nspname <> 'information_schema')
AND NOT EXISTS(SELECT FROM pg_type t JOIN pg_namespace n ON n.oid=t.typnamespace WHERE n.nspname !~ '^pg_' AND n.nspname <> 'information_schema')
AND NOT EXISTS(SELECT FROM pg_largeobject_metadata)
AND NOT EXISTS(SELECT FROM pg_extension WHERE extname <> 'plpgsql')
AND NOT EXISTS(SELECT FROM pg_event_trigger) AND NOT EXISTS(SELECT FROM pg_publication)
AND NOT EXISTS(SELECT FROM pg_subscription WHERE subdbid=(SELECT oid FROM pg_database WHERE datname=current_database()))`

func (h Host) disk(ctx context.Context, e Endpoint, n int64) error {
	path, err := h.sql(ctx, e, "postgres", "SHOW data_directory;", true)
	if err != nil {
		return err
	}
	dir := strings.TrimSpace(string(path))
	if !filepath.IsAbs(dir) {
		return fail("SPACE")
	}
	return h.dockerSpace(ctx, e, dir, n)
}
func (h Host) dockerSpace(ctx context.Context, e Endpoint, dir string, n int64) error {
	raw, err := output(h.docker(ctx, "exec", strings.TrimPrefix(e.ID, "docker-"), "df", "-Pk", dir), "", 16384)
	if err != nil {
		return fail("SPACE")
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	fields := strings.Fields(lines[len(lines)-1])
	if len(fields) < 6 {
		return fail("SPACE")
	}
	total, e1 := strconv.ParseUint(fields[1], 10, 64)
	avail, e2 := strconv.ParseUint(fields[3], 10, 64)
	if e1 != nil || e2 != nil || !enough(avail*1024, total*1024, uint64(n)+uint64(n)/2) {
		return fail("SPACE")
	}
	return nil
}
func readback(p *sqlSession, a Archive, baselinePath string) error {
	if err := p.send("BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY;"); err != nil {
		return err
	}
	var c Contents
	var baseline string
	// A fresh restore can pin its full schema, sequences and large-object IDs as
	// well as the legacy row fingerprint. Retrying Restore must never adopt drift.
	var err error
	if baselinePath != "" {
		v, err := stateOf(p)
		if err != nil {
			return err
		}
		c = v.Contents
		baseline = sum(v)
	} else {
		if err = p.send(countsSQL); err != nil {
			return err
		}
		c, err = counts(p.rows)
		if err != nil {
			return err
		}
	}
	if c != a.Contents {
		return fail("READBACK")
	}
	if err = p.send("COMMIT;"); err != nil {
		return err
	}
	if baseline != "" {
		return saveSync(baselinePath, syncJournal{Previous: baseline})
	}
	return nil
}

func (h Host) Restore(ctx context.Context, s Selection, id, endpoint, cluster, name string) (Restored, error) {
	var result Restored
	if !validName(name) || name == "template0" || name == "template1" || !numberRX.MatchString(cluster) {
		return result, fail("NAME")
	}
	a, err := h.archive(s, id)
	if err != nil {
		return result, err
	}
	eps, err := h.targets(ctx, a.Header)
	if err != nil {
		return result, err
	}
	e, err := selectEndpoint(eps, endpoint)
	if err != nil {
		return result, err
	}
	c, err := h.destinationCluster(ctx, e)
	if err != nil {
		return result, err
	}
	if c.ID != cluster || c.ID == a.ClusterID || c.Recovery || c.Version/10000 < a.Version/10000 {
		return result, fail("TARGET")
	}
	root, err := h.root(s, false)
	if err != nil {
		return result, err
	}
	// Serialize restores, including new-name checks and acknowledgements. A crash
	// releases this lock. A retry can never replace a populated application DB.
	lock, err := os.OpenFile(filepath.Join(root, ".restore-lock"), os.O_RDWR|os.O_CREATE, 0600)
	if err != nil {
		return result, err
	}
	defer lock.Close()
	if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return result, fail("BUSY")
	}
	f, err := privateFile(filepath.Join(root, a.ID, "archive.dump"))
	if err != nil {
		return result, err
	}
	defer f.Close()
	if err = verifyFile(ctx, f, a); err != nil {
		return result, err
	}
	d, err := h.dbInfo(ctx, e, name)
	if err != nil {
		return result, err
	}
	if d.OID == 0 {
		if err = h.disk(ctx, e, a.SourceBytes); err != nil {
			return result, err
		}
		sql, err := createSQL(name, a.LocaleInfo, c.Version)
		if err != nil {
			return result, err
		}
		// This session proves its cluster before it can create the specified name.
		guard := "SELECT ((pg_control_system()).system_identifier::text=" + literal(cluster) + " AND NOT pg_is_in_recovery()) AS expected \\gset\n\\if :expected\n" + sql + "\n\\else\nSELECT 1/0;\n\\endif\n"
		if _, err = h.sql(ctx, e, "postgres", guard, false); err != nil {
			return result, fail("CREATE")
		}
		d, err = h.dbInfo(ctx, e, name)
		if err != nil {
			return result, err
		}
	}
	if d.OID == 0 || d.Template || !d.Allowed || d.Locale != a.LocaleInfo {
		return result, fail("LOCALE")
	}
	// Hold a real connection to the validated database throughout restore.
	// Ordinary concurrent DROP DATABASE / RENAME cannot retarget the restore.
	guard, err := h.session(ctx, e, name, false)
	if err != nil {
		return result, err
	}
	defer guard.close()
	check := fmt.Sprintf(`SELECT ((pg_control_system()).system_identifier::text=%s AND NOT pg_is_in_recovery() AND (SELECT oid FROM pg_database WHERE datname=current_database())=%d::oid AND pg_try_advisory_lock(19471824,901))::text;`, literal(cluster), d.OID)
	if err = guard.send(check); err != nil {
		return result, err
	}
	line, err := guard.line()
	if err != nil || line != "true" {
		return result, fail("TARGET")
	}
	result = Restored{Dump: id, Digest: a.SHA256, Database: name, Endpoint: e.ID, OID: d.OID, ClusterID: cluster, Contents: a.Contents}
	record := filepath.Join(root, "restore-"+sum([]any{s, cluster, d.OID, name, id})+".json")
	committed, err := acknowledged(guard, record, result)
	if err != nil {
		return result, err
	}
	if !committed {
		if err = guard.send("BEGIN; SET LOCAL synchronous_commit=on;\nSELECT (" + emptyDB + ")::text, " + noClients + ";"); err != nil {
			return result, err
		}
		line, err = guard.line()
		if err != nil || line != "true|t" {
			return result, fail("NOT_EMPTY")
		}
		if err = h.disk(ctx, e, a.SourceBytes); err != nil {
			return result, err
		}
		if err = h.applyArchive(ctx, guard, e, f, record, result); err != nil {
			return result, err
		}
	}
	// Use a separate reader for the optional detailed checkpoint. PostgreSQL
	// closes psql on a catalog error. The original verification still works
	// for databases whose objects the incremental sync cannot represent.
	checked := false
	if !committed {
		if reader, readErr := h.session(ctx, e, name, true); readErr == nil {
			readErr = readback(reader, a, record+".sync")
			if readErr == nil {
				readErr = reader.finish()
			}
			reader.close()
			checked = readErr == nil
		}
	}
	if !checked {
		if err = readback(guard, a, ""); err != nil {
			return result, err
		}
	}
	if err = guard.finish(); err != nil {
		return result, fail("READBACK")
	}
	if err = saveRecord(record, restoreRecord{Result: result, Verified: true}); err != nil {
		return result, err
	}
	return result, nil
}

const noClients = `NOT EXISTS(SELECT FROM pg_stat_activity WHERE datname=current_database() AND pid<>pg_backend_pid() AND backend_type='client backend')`

type restoreRecord struct {
	Result      Restored `json:"result"`
	Transaction string   `json:"transaction,omitempty"`
	Verified    bool     `json:"verified,omitempty"`
}

func saveRecord(path string, r restoreRecord) error {
	b, err := json.Marshal(r)
	if err != nil || secure.Atomic(path, b, 0600) != nil {
		return fail("RECEIPT")
	}
	return nil
}

// Record the transaction ID before COMMIT. A new SSH session can distinguish
// a lost acknowledgement from a rollback, including for a completely empty dump.
func acknowledged(p *sqlSession, path string, want Restored) (bool, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	var r restoreRecord
	if err != nil || secure.Decode(b, &r) != nil {
		return false, fail("RECEIPT")
	}
	// A restarted Compose service may have a new container ID but the same
	// independently verified PostgreSQL system identifier and database OID.
	r.Result.Endpoint = want.Endpoint
	if r.Result != want {
		return false, fail("VERIFY")
	}
	if r.Verified {
		return true, nil
	}
	if !numberRX.MatchString(r.Transaction) {
		return false, fail("RECEIPT")
	}
	if err = p.send("SELECT txid_status(" + r.Transaction + "::bigint);"); err != nil {
		return false, err
	}
	status, err := p.line()
	if err != nil {
		return false, err
	}
	switch status {
	case "committed":
		return true, nil
	case "aborted":
		return false, nil
	case "in progress":
		return false, fail("BUSY")
	default:
		return false, fail("RECEIPT")
	}
}
func (h Host) applyArchive(ctx context.Context, p *sqlSession, e Endpoint, f *os.File, path string, result Restored) error {
	// The first BEGIN pins a transaction ID for recovery. pg_restore's own
	// --single-transaction is essential: without it the large-object section
	// can emit an intermediate COMMIT. Its BEGIN reuses the open transaction.
	if err := p.send("SELECT txid_current();"); err != nil {
		return err
	}
	xid, err := p.line()
	if err != nil || !numberRX.MatchString(xid) {
		return fail("RESTORE")
	}
	if err = saveRecord(path, restoreRecord{Result: result, Transaction: xid}); err != nil {
		return err
	}
	cmd, err := h.client(ctx, e, false, "pg_restore", "--single-transaction", "--exit-on-error", "--no-owner", "--no-privileges", "--no-tablespaces", "--file=-")
	if err != nil {
		return err
	}
	if err = p.send(`\o /dev/null`); err != nil {
		return err
	}
	cmd.Stdin = f
	cmd.Stdout = p.in
	if err = cmd.Run(); err != nil {
		return fail("RESTORE")
	}
	// psql uses ON_ERROR_STOP. Only the successful archive COMMIT can make
	// this transaction visible as committed. An interrupted transaction rolls
	// back when the pinned database connection closes.
	if err = p.send("\n\\o\nSELECT pg_catalog.txid_status(" + xid + "::bigint);"); err != nil {
		return fail("RESTORE")
	}
	status, err := p.line()
	if err != nil || status != "committed" {
		return fail("RESTORE")
	}
	return nil
}
func (h Host) DestinationEndpoints(ctx context.Context, s Selection, id string) ([]Target, error) {
	a, err := h.archive(s, id)
	if err != nil {
		return nil, err
	}
	return h.Targets(ctx, a.Header)
}
