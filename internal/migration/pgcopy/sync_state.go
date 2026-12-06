package pgcopy

import (
	"encoding/json"
	"fmt"
	"strings"
)

// One consistent view of user rows plus a separate sample of sequence allocation
// state (PostgreSQL sequences are outside MVCC). Values never enter the manifest.
type relation struct {
	Schema  string
	Name    string
	Kind    string
	Columns []string
	Shape   string
	Digest  string
}

func (r relation) qualified() string { return quoteIdent(r.Schema) + "." + quoteIdent(r.Name) }

type sequence struct {
	Schema, Name string
	Value        int64
	Called       bool
}
type inventory struct {
	Contents  Contents
	Relations []relation
	Sequences []sequence
	Large     string
	Schema    string
}

func (p *sqlSession) one(query string) (string, error) {
	if err := p.send(query); err != nil {
		return "", err
	}
	return p.line()
}

const schemaSQL = `
WITH ns AS (SELECT oid,nspname FROM pg_namespace WHERE nspname !~ '^pg_' AND nspname<>'information_schema'),
objects AS (
 SELECT json_build_array('constraint',n.nspname,c.relname,x.conname,pg_get_constraintdef(x.oid))::text AS item FROM pg_constraint x JOIN pg_class c ON c.oid=x.conrelid JOIN ns n ON n.oid=c.relnamespace
 UNION ALL SELECT json_build_array('index',n.nspname,pg_get_indexdef(i.indexrelid))::text FROM pg_index i JOIN pg_class c ON c.oid=i.indrelid JOIN ns n ON n.oid=c.relnamespace
 UNION ALL SELECT json_build_array('trigger',n.nspname,c.relname,t.tgenabled,pg_get_triggerdef(t.oid))::text FROM pg_trigger t JOIN pg_class c ON c.oid=t.tgrelid JOIN ns n ON n.oid=c.relnamespace WHERE NOT t.tgisinternal
 UNION ALL SELECT json_build_array('view',n.nspname,c.relname,c.relkind,pg_get_viewdef(c.oid))::text FROM pg_class c JOIN ns n ON n.oid=c.relnamespace WHERE c.relkind IN ('v','m')
 UNION ALL SELECT json_build_array('function',n.nspname,pg_get_functiondef(p.oid))::text FROM pg_proc p JOIN ns n ON n.oid=p.pronamespace WHERE p.prokind IN ('f','p','w')
 UNION ALL SELECT json_build_array('enum',n.nspname,t.typname,array_agg(e.enumlabel ORDER BY e.enumsortorder))::text FROM pg_type t JOIN ns n ON n.oid=t.typnamespace JOIN pg_enum e ON e.enumtypid=t.oid GROUP BY n.nspname,t.typname
 UNION ALL SELECT json_build_array('sequence',n.nspname,c.relname,s.seqtypid::regtype::text,s.seqstart,s.seqincrement,s.seqmax,s.seqmin,s.seqcache,s.seqcycle)::text FROM pg_sequence s JOIN pg_class c ON c.oid=s.seqrelid JOIN ns n ON n.oid=c.relnamespace
 UNION ALL SELECT json_build_array('extension',e.extname,e.extversion)::text FROM pg_extension e
 UNION ALL SELECT json_build_array('policy',schemaname,tablename,policyname,permissive,roles,cmd,qual,with_check)::text FROM pg_policies
 UNION ALL SELECT json_build_array('partition',i.inhrelid::regclass::text,i.inhparent::regclass::text,i.inhseqno)::text FROM pg_inherits i JOIN pg_class c ON c.oid=i.inhrelid JOIN ns n ON n.oid=c.relnamespace
)
SELECT encode(sha256(convert_to(coalesce(string_agg(item,E'\n' ORDER BY item COLLATE "C"),''),'UTF8')),'hex') FROM objects;
SELECT json_build_object('Schema',n.nspname,'Name',c.relname,'Kind',c.relkind,'Columns',
 coalesce((SELECT json_agg(a.attname ORDER BY a.attnum) FROM pg_attribute a WHERE a.attrelid=c.oid AND a.attnum>0 AND NOT a.attisdropped AND a.attgenerated=''),'[]'),
 'Shape',md5(json_build_array(c.relkind,c.relpersistence,c.relispopulated,c.relrowsecurity,c.relforcerowsecurity,pg_get_expr(c.relpartbound,c.oid),pg_get_partkeydef(c.oid),
 (SELECT json_agg(json_build_array(a.attname,format_type(a.atttypid,a.atttypmod),a.attidentity,a.attgenerated,a.attnotnull,a.attcollation::regcollation::text,pg_get_expr(d.adbin,d.adrelid)) ORDER BY a.attnum)
 FROM pg_attribute a LEFT JOIN pg_attrdef d ON d.adrelid=a.attrelid AND d.adnum=a.attnum WHERE a.attrelid=c.oid AND a.attnum>0 AND NOT a.attisdropped))::text))
FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE ` + userRelation + ` AND c.relkind IN ('r','p','m') ORDER BY n.nspname::text COLLATE "C",c.relname::text COLLATE "C";
SELECT 'END';
SELECT format('SELECT json_build_object(''Schema'',%L,''Name'',%L,''Value'',last_value,''Called'',is_called) FROM %I.%I;',n.nspname,c.relname,n.nspname,c.relname)
FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE ` + userRelation + ` AND c.relkind='S' ORDER BY n.nspname::text COLLATE "C",c.relname::text COLLATE "C"
\gexec
SELECT 'END';
`

// These can introduce external writes, or apply application triggers/rules a
// second time even with session_replication_role=replica.
const supportedSQL = `SELECT NOT EXISTS(SELECT FROM pg_foreign_table)
AND NOT EXISTS(SELECT FROM pg_subscription WHERE subdbid=(SELECT oid FROM pg_database WHERE datname=current_database()))
AND NOT EXISTS(SELECT FROM pg_trigger WHERE NOT tgisinternal AND tgenabled IN ('A','R'))
AND NOT EXISTS(SELECT FROM pg_rewrite WHERE rulename<>'_RETURN' AND ev_enabled IN ('A','R'))
AND NOT EXISTS(SELECT FROM pg_event_trigger WHERE evtenabled IN ('A','R'));`

func readItems[T any](p *sqlSession, dest *[]T) error {
	for {
		line, err := p.line()
		if err != nil {
			return err
		}
		if line == "END" {
			return nil
		}
		var v T
		if len(*dest) >= 12000 || json.Unmarshal([]byte(line), &v) != nil {
			return fail("LIMIT")
		}
		*dest = append(*dest, v)
	}
}
func stateOf(p *sqlSession) (inventory, error) {
	var v inventory
	ok, err := p.one(canonicalSQL + supportedSQL)
	if err != nil || ok != "t" {
		return v, fail("SYNC_UNSUPPORTED")
	}
	if v.Schema, err = p.one(schemaSQL); err != nil || !hashRX.MatchString(v.Schema) {
		return v, fail("SYNC_SCHEMA")
	}
	if err = readItems(p, &v.Relations); err != nil {
		return v, err
	}
	if err = readItems(p, &v.Sequences); err != nil {
		return v, err
	}
	if err = p.send(countsSQL); err != nil {
		return v, err
	}
	digests := map[[2]string]string{}
	v.Contents, err = scanCounts(p.rows, func(ns, name, digest string) {
		if ns == "" {
			v.Large = digest
		} else {
			digests[[2]string{ns, name}] = digest
		}
	})
	if err != nil {
		return v, err
	}
	for i, r := range v.Relations {
		v.Relations[i].Digest = digests[[2]string{r.Schema, r.Name}]
	}
	// Distinguish empty large objects with different OIDs, including equal OID sums.
	ids, err := p.one(`SELECT encode(sha256(convert_to(coalesce(string_agg(oid::text,',' ORDER BY oid),''),'UTF8')),'hex') FROM pg_largeobject_metadata;`)
	if err != nil || !hashRX.MatchString(ids) {
		return v, fail("VERIFY")
	}
	v.Large = sum([]string{v.Large, ids})
	return v, nil
}
func changedTables(old, next inventory) ([]relation, error) {
	if old.Schema != next.Schema || len(old.Relations) != len(next.Relations) || len(old.Sequences) != len(next.Sequences) {
		return nil, fail("SYNC_SCHEMA")
	}
	for i, s := range old.Sequences {
		n := next.Sequences[i]
		if s.Schema != n.Schema || s.Name != n.Name {
			return nil, fail("SYNC_SCHEMA")
		}
	}
	var changed []relation
	for i, r := range old.Relations {
		n := next.Relations[i]
		if r.Schema != n.Schema || r.Name != n.Name || r.Shape != n.Shape || r.Kind != n.Kind || sum(r.Columns) != sum(n.Columns) {
			return nil, fail("SYNC_SCHEMA")
		}
		if r.Digest != n.Digest {
			if r.Kind != "r" || len(r.Columns) == 0 {
				return nil, fail("SYNC_UNSUPPORTED")
			}
			changed = append(changed, r)
		}
	}
	return changed, nil
}
func columnList(r relation) string {
	names := make([]string, len(r.Columns))
	for i, c := range r.Columns {
		names[i] = quoteIdent(c)
	}
	return strings.Join(names, ",")
}
func updateSequence(p *sqlSession, s sequence) error {
	q := quoteIdent(s.Schema) + "." + quoteIdent(s.Name)
	// RESTART replaces sequence storage transactionally. A failed verification
	// therefore rolls back both last_value and is_called, including cached ranges.
	if err := p.send(fmt.Sprintf("ALTER SEQUENCE %s RESTART WITH %d;", q, s.Value)); err != nil {
		return err
	}
	if s.Called {
		// A nextval with CACHE > 1 would reserve additional values. setval on the
		// replacement storage sets the exact sampled value and does not allocate a cache.
		line, err := p.one(fmt.Sprintf("SELECT setval(%s::regclass,%d,true);", literal(q), s.Value))
		if err != nil || line != fmt.Sprint(s.Value) {
			return fail("SYNC_APPLY")
		}
	}
	return nil
}
