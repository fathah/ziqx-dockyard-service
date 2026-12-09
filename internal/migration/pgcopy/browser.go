package pgcopy

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

const PageSize = 50

type Table struct {
	Schema string `json:"schema"`
	Name   string `json:"name"`
	OID    uint32 `json:"oid"`
}
type Column struct {
	Name    string `json:"name"`
	Type    string `json:"type"`
	Key     bool   `json:"key"`
	Foreign bool   `json:"foreign,omitempty"`
}
type Cell struct {
	Value   *string `json:"value"`
	Clipped bool    `json:"clipped"`
}
type BrowseRow struct {
	Cells   []Cell `json:"cells"`
	Version string `json:"version"`
}
type Page struct {
	Table        Table       `json:"table"`
	Columns      []Column    `json:"columns"`
	Rows         []BrowseRow `json:"rows"`
	Offset       int         `json:"offset"`
	More         bool        `json:"more"`
	ColumnOffset int         `json:"column_offset"`
	TotalColumns int         `json:"total_columns"`
}

func (h Host) BrowseCatalog(ctx context.Context, endpoint string) (Catalog, error) {
	return h.catalog(ctx, h.Config.ServerID, endpoint)
}

const userRelation = `n.nspname !~ '^pg_' AND n.nspname <> 'information_schema'`

func (h Host) browseSession(ctx context.Context, id, token string) (*sqlSession, error) {
	e, c, d, err := h.database(ctx, h.Config.ServerID, id, token)
	if err != nil {
		return nil, err
	}
	p, err := h.session(ctx, e, d.Name, true)
	if err != nil {
		return nil, err
	}
	query := fmt.Sprintf("BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY; SET LOCAL statement_timeout='8s'; SET LOCAL lock_timeout='500ms'; SELECT (pg_control_system()).system_identifier::text=%s AND (SELECT oid FROM pg_database WHERE datname=current_database())=%d::oid;", literal(c.ID), d.OID)
	if err = p.send(query); err == nil {
		var v string
		v, err = p.line()
		if err == nil && v == "t" {
			return p, nil
		}
	}
	p.close()
	return nil, fail("SELECTION")
}
func (h Host) BrowseTables(ctx context.Context, id, db string) ([]Table, error) {
	p, err := h.browseSession(ctx, id, db)
	if err != nil {
		return nil, err
	}
	defer p.close()
	if err = p.send(`SELECT json_build_object('oid',c.oid::bigint,'schema',n.nspname,'name',c.relname)
FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE ` + userRelation + ` AND c.relkind IN ('r','p','m') AND (c.relkind<>'m' OR c.relispopulated)
ORDER BY n.nspname::text COLLATE "C", c.relname::text COLLATE "C"; SELECT 'END';`); err != nil {
		return nil, err
	}
	list := []Table{}
	for {
		line, err := p.line()
		if err != nil {
			return nil, fail("BROWSE")
		}
		if line == "END" {
			return list, p.finish()
		}
		var t Table
		if len(list) >= 12000 || json.Unmarshal([]byte(line), &t) != nil {
			return nil, fail("LIMIT")
		}
		list = append(list, t)
	}
}
func (h Host) BrowseRows(ctx context.Context, id, db string, oid uint32, offset, columnOffset int) (Page, error) {
	out := Page{Offset: offset, ColumnOffset: columnOffset, Rows: []BrowseRow{}}
	if oid == 0 || offset < 0 || offset > 2147483647-PageSize || offset%PageSize != 0 || columnOffset < 0 || columnOffset > 1600 || columnOffset%32 != 0 {
		return out, fail("SELECTION")
	}
	p, err := h.browseSession(ctx, id, db)
	if err != nil {
		return out, err
	}
	defer p.close()
	out.Table, out.Columns, err = resolveTable(p, oid)
	if err != nil {
		return out, err
	}
	qualified := quoteIdent(out.Table.Schema) + "." + quoteIdent(out.Table.Name)
	var cells, order []string
	for i, c := range out.Columns {
		ref := "r." + quoteIdent(c.Name)
		if c.Key {
			order = append(order, ref)
		}
		if i < columnOffset || i >= columnOffset+32 {
			continue
		}
		cells = append(cells, "json_build_object('value',left("+ref+"::text,256),'clipped',coalesce(length("+ref+"::text)>256,false))")
	}
	out.TotalColumns = len(out.Columns)
	if columnOffset > 0 && columnOffset >= out.TotalColumns {
		return Page{}, fail("SELECTION")
	}
	out.Columns = out.Columns[columnOffset:min(columnOffset+32, out.TotalColumns)]
	// A parent and an inherited child can have the same primary key.
	order = append(order, "r.tableoid", "r.ctid")
	query := "SELECT json_build_object('cells',json_build_array(" + strings.Join(cells, ",") + "),'version',r.tableoid::text||'.'||replace(trim(both '()' from r.ctid::text),',','.')||'.'||r.xmin::text) FROM " + qualified + " AS r WHERE " + literal(qualified) + "::regclass::oid=" + strconv.FormatUint(uint64(oid), 10) + " ORDER BY " + strings.Join(order, ",") + " LIMIT 51 OFFSET " + strconv.Itoa(offset) + "; SELECT 'END';"
	if err = p.send(query); err != nil {
		return out, err
	}
	for {
		line, err := p.line()
		if err != nil {
			return Page{}, fail("BROWSE")
		}
		if line == "END" {
			return out, p.finish()
		}
		var row BrowseRow
		if json.Unmarshal([]byte(line), &row) != nil || len(row.Cells) != len(out.Columns) || !versionRX.MatchString(row.Version) {
			return Page{}, fail("BROWSE")
		}
		if len(out.Rows) < PageSize {
			out.Rows = append(out.Rows, row)
		} else {
			out.More = true
		}
	}
}

func resolveTable(p *sqlSession, oid uint32) (Table, []Column, error) {
	var table Table
	var columns []Column
	query := fmt.Sprintf(`SELECT json_build_object('oid',c.oid::bigint,'schema',n.nspname,'name',c.relname)
FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE c.oid=%d AND `+userRelation+` AND c.relkind IN ('r','p','m') AND (c.relkind<>'m' OR c.relispopulated);
SELECT 'END';`, oid)
	if err := p.send(query); err != nil {
		return table, nil, err
	}
	line, err := p.line()
	if err != nil || json.Unmarshal([]byte(line), &table) != nil || table.OID != oid {
		return table, nil, fail("SELECTION")
	}
	if line, err = p.line(); err != nil || line != "END" {
		return table, nil, fail("BROWSE")
	}

	// Bind the resolved name again at execution. Never accept an identifier or SQL from the browser.
	if err = p.send(fmt.Sprintf(`SELECT coalesce(json_agg(json_build_object('name',a.attname,'type',format_type(a.atttypid,a.atttypmod),'key',EXISTS(SELECT FROM pg_index ix WHERE ix.indrelid=a.attrelid AND ix.indisprimary AND a.attnum=ANY((ix.indkey::smallint[])[0:ix.indnkeyatts-1])),
'foreign',EXISTS(SELECT FROM pg_constraint fk WHERE fk.conrelid=a.attrelid AND fk.contype='f' AND a.attnum=ANY(fk.conkey))) ORDER BY a.attnum),'[]') FROM pg_attribute a WHERE a.attrelid=%d AND a.attnum>0 AND NOT a.attisdropped;`, oid)); err != nil {
		return table, nil, err
	}
	line, err = p.line()
	if err != nil || json.Unmarshal([]byte(line), &columns) != nil {
		return table, nil, fail("BROWSE")
	}
	return table, columns, nil
}

var versionRX = regexp.MustCompile(`^([0-9]{1,10})\.([0-9]{1,10})\.([0-9]{1,5})\.([0-9]{1,10})$`)

type CellDetail struct {
	Column Column  `json:"column"`
	Value  *string `json:"value"`
	More   bool    `json:"more"`
}

func (h Host) BrowseCell(ctx context.Context, id, db string, oid uint32, version string, column, offset int) (CellDetail, error) {
	var out CellDetail
	parts := versionRX.FindStringSubmatch(version)
	if oid == 0 || len(parts) != 5 || offset < 0 || offset > 2147483647-4097 || offset%4096 != 0 || column < 0 || column >= 1600 {
		return out, fail("SELECTION")
	}
	p, err := h.browseSession(ctx, id, db)
	if err != nil {
		return out, err
	}
	defer p.close()
	t, cols, err := resolveTable(p, oid)
	if err != nil {
		return out, err
	}
	if column >= len(cols) {
		return out, fail("SELECTION")
	}
	out.Column = cols[column]
	q := quoteIdent(t.Schema) + "." + quoteIdent(t.Name)
	v := "r." + quoteIdent(out.Column.Name) + "::text"
	query := fmt.Sprintf("SELECT json_build_object('value',substr(%s,%d,4096),'more',coalesce(length(%s)>%d,false)) FROM %s r WHERE %s::regclass::oid=%d AND r.tableoid=%s::oid AND r.ctid=%s::tid AND r.xmin::text=%s; SELECT 'END';", v, offset+1, v, offset+4096, q, literal(q), oid, parts[1], literal("("+parts[2]+","+parts[3]+")"), literal(parts[4]))
	line, err := p.one(query)
	if err != nil || line == "END" || json.Unmarshal([]byte(line), &out) != nil {
		return out, fail("ROW_CHANGED")
	}
	if line, err = p.line(); err != nil || line != "END" {
		return out, fail("BROWSE")
	}
	return out, p.finish()
}
