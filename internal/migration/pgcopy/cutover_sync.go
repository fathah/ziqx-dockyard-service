package pgcopy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"path/filepath"

	"github.com/ziqx/ziqx-dockyard-service/internal/migration/wire"
)

func (c *cutLocal) target() SyncTarget {
	return SyncTarget{Dump: c.g.Binding.Archive.ID, Endpoint: c.g.Endpoint, Cluster: c.g.Cluster, Database: c.g.Name}
}
func (h Host) cutReceiver(ctx context.Context, s Selection, req CutRequest, apply bool) (d *destSync, c *cutLocal, err error) {
	b := req.Binding
	c, err = h.cutLocal(ctx, s, b, false)
	if err != nil {
		return nil, nil, err
	}
	client := c
	defer func() {
		if err != nil {
			client.close()
		}
	}()
	// A delayed transfer may belong to an earlier handoff of this database.
	if !c.dataStep(req.Cycle, h.Config.ServerID == s.Source) {
		return nil, nil, fail("CUT_PHASE")
	}
	p, err := h.cutSession(ctx, c, !apply)
	if err != nil {
		return nil, nil, err
	}
	defer func() {
		if err != nil {
			p.close()
		}
	}()
	path := c.path + ".sync"
	if h.Config.ServerID == s.Destination {
		path, err = h.cutRestorePath(s, b, p)
		if err != nil {
			return nil, nil, err
		}
	}
	base, err := baseline(p, path)
	if err != nil {
		return nil, nil, err
	}
	// Requiring a previously verified online sync also establishes the complete
	// baseline for archives created by older helpers.
	if !hashRX.MatchString(base.Previous) {
		return nil, nil, fail("CUT_BASELINE")
	}
	if apply && base.Ticket == "" {
		return nil, nil, fail("SYNC_PLAN")
	}
	begin := "BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY;"
	if apply {
		begin = "BEGIN; SET LOCAL synchronous_commit=on; SET LOCAL session_replication_role=replica;"
	}
	if err = p.send(begin); err != nil {
		return nil, nil, err
	}
	v, err := stateOf(p)
	if err != nil {
		return nil, nil, err
	}
	if !base.Established {
		if h.Config.ServerID != s.Destination {
			return nil, nil, fail("CUT_BASELINE")
		}
		root, x := h.root(s, false)
		if x != nil {
			return nil, nil, x
		}
		if x = h.archivedSequences(ctx, Endpoint{ID: c.g.Endpoint}, root, b.Archive, v.Sequences, p); x != nil {
			return nil, nil, x
		}
	}
	if sum(v) != base.Previous {
		return nil, nil, fail("SYNC_DRIFT")
	}
	return &destSync{session: p, path: path, plan: SyncPlan{Archive: b.Archive, Target: c.target(), OID: c.g.OID, Base: v, Ticket: base.Ticket}}, c, nil
}
func (h Host) CutPlan(ctx context.Context, s Selection, req CutRequest) (SyncPlan, error) {
	d, c, err := h.cutReceiver(ctx, s, req, false)
	if err != nil {
		return SyncPlan{}, err
	}
	defer c.close()
	defer d.session.close()
	d.plan.Ticket, err = cutID()
	if err != nil {
		return SyncPlan{}, err
	}
	err = saveSync(d.path, syncJournal{Previous: sum(d.plan.Base), Ticket: d.plan.Ticket, Established: true})
	return d.plan, err
}

// With the public name closed, the migrator must use its one admitted session
// for both the manifest and COPY. Never buffer a whole row or a whole table.
func cutRows(p *sqlSession, q string, out io.Writer) error {
	if err := p.send("COPY (" + q + ") TO STDOUT; SELECT 'DY_CUT_END';"); err != nil {
		return err
	}
	w := wire.Writer{Output: out}
	start := true
	for {
		b, err := p.raw.ReadSlice('\n')
		if err != nil && err != bufio.ErrBufferFull {
			return fail("SYNC_EXPORT")
		}
		if start && bytes.Equal(b, []byte("DY_CUT_END\n")) {
			return wire.End(out)
		}
		if start && !bytes.HasPrefix(b, []byte("1\t")) {
			return fail("SYNC_EXPORT")
		}
		if _, x := w.Write(b); x != nil {
			return x
		}
		start = err == nil
	}
}
func (h Host) cutSnapshot(ctx context.Context, s Selection, req CutRequest, exporting bool) (p *sqlSession, c *cutLocal, pt Checkpoint, v inventory, err error) {
	b := req.Binding
	c, err = h.cutLocal(ctx, s, b, false)
	if err != nil {
		return
	}
	if req.Cycle == 0 || c.g.Step/10 != uint64(req.Cycle) || exporting && !c.dataStep(req.Cycle, h.Config.ServerID == s.Destination) {
		c.close()
		err = fail("CUT_PHASE")
		return
	}
	p, err = h.cutSession(ctx, c, true)
	if err != nil {
		c.close()
		return
	}
	defer func() {
		if err != nil {
			p.close()
			c.close()
		}
	}()
	line, err := p.one("BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY; SELECT json_build_object('captured',statement_timestamp(),'snapshot',pg_export_snapshot(),'source_bytes',pg_database_size(current_database()));")
	if err != nil || json.Unmarshal([]byte(line), &pt) != nil || !snapshotID.MatchString(pt.Snapshot) {
		err = fail("CUT_FENCE")
		return
	}
	v, err = stateOf(p)
	if err != nil {
		return
	}
	pt.State = sum(v)
	return
}
func (h Host) CutCheck(ctx context.Context, s Selection, req CutRequest) (Checkpoint, error) {
	p, c, pt, _, err := h.cutSnapshot(ctx, s, req, false)
	if err != nil {
		return pt, err
	}
	defer c.close()
	defer p.close()
	return pt, p.finish()
}
func (h Host) CutExport(ctx context.Context, s Selection, req CutRequest, q SyncPlan, out io.Writer) error {
	b := req.Binding
	if q.Archive != b.Archive || !idRX.MatchString(q.Ticket) || q.Target.Dump != b.Archive.ID || q.OID == 0 {
		return fail("SELECTION")
	}
	if h.Config.ServerID == s.Source {
		if q.Target != b.Target || q.OID != b.TargetOID {
			return fail("SELECTION")
		}
	} else if q.Target.Cluster != b.Archive.ClusterID || q.Target.Endpoint != b.Archive.Endpoint || q.Target.Database != b.Archive.Database || sum([]any{s, q.Target.Endpoint, q.Target.Cluster, q.OID, q.Target.Database}) != b.Archive.Token {
		return fail("SELECTION")
	}
	p, c, pt, v, err := h.cutSnapshot(ctx, s, req, true)
	if err != nil {
		return err
	}
	defer c.close()
	defer p.close()
	// Persist what was left behind, so a reverse transfer cannot overwrite an
	// independent change on the former primary.
	path := c.path + ".sync"
	if h.Config.ServerID == s.Destination {
		path, err = h.cutRestorePath(s, b, p)
		if err != nil {
			return err
		}
	}
	if err = saveSync(path, syncJournal{Previous: pt.State, Established: true}); err != nil {
		return err
	}
	return writeSync(q, pt, v, out, func(query string, w io.Writer) error { return cutRows(p, query, w) }, p.finish)
}
func (h Host) CutApply(ctx context.Context, s Selection, req CutRequest, in io.Reader) (SyncResult, error) {
	d, c, err := h.cutReceiver(ctx, s, req, true)
	if err != nil {
		return SyncResult{}, err
	}
	defer c.close()
	defer d.session.close()
	return applyChanges(d, c.target(), in, func(n int64) error {
		path, err := c.admin.one("SHOW data_directory;")
		if err != nil || !filepath.IsAbs(path) {
			return fail("SPACE")
		}
		if _, host := hostPort(c.g.Endpoint); host {
			return space(path, uint64(n)+uint64(n)/2)
		}
		return h.dockerSpace(ctx, Endpoint{ID: c.g.Endpoint}, path, n)
	})
}
func (h Host) CutOperation(ctx context.Context, s Selection, op string, in io.Reader, out io.Writer) error {
	raw := bufio.NewReaderSize(in, 65537)
	var req CutRequest
	if err := readCutLine(raw, &req); err != nil {
		return err
	}
	b := req.Binding
	var value any
	var err error
	switch op {
	case "state":
		var c *cutLocal
		b := req.Binding
		c, err = h.cutLocal(ctx, s, b, false)
		if err == nil {
			defer c.close()
			if req.Cycle == 0 || c.g.Step/10 != uint64(req.Cycle) {
				return fail("CUT_PHASE")
			}
			var d cutDB
			d, _, err = c.topology()
			value = map[string]any{"public": d.Name == c.g.Name && d.Open, "step": c.g.Step}
		}
	case "bind", "freeze", "promote", "refreeze", "reverse-target", "reopen", "frozen":
		err = h.CutGate(ctx, s, req, op)
		value = true
	case "plan":
		value, err = h.CutPlan(ctx, s, req)
	case "apply":
		value, err = h.CutApply(ctx, s, req, raw)
	case "check":
		value, err = h.CutCheck(ctx, s, req)
	case "export":
		q, x := ReadPlan(raw)
		if x != nil {
			return x
		}
		return h.CutExport(ctx, s, req, q, out)
	case "project":
		value, err = h.CutProject(ctx, s, b, false)
	case "health":
		value, err = h.CutProject(ctx, s, b, true)
	default:
		return fail("SELECTION")
	}
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(value)
}
