package volumes

import (
	"bufio"
	"context"
	"encoding/json"
	"github.com/ziqx/ziqx-dockyard-service/internal/migration/wire"
	"io"

	"github.com/ziqx/ziqx-dockyard-service/internal/model"
	"github.com/ziqx/ziqx-dockyard-service/internal/runtime"
)

type Snapshot struct {
	Request
	Token string `json:"token"`
	Name  string `json:"name"`
	Tree
}

func (s Snapshot) valid(q Request, token string) bool {
	return s.Request == q && s.Token == token && hashPattern.MatchString(token) && volumeName.MatchString(s.Name) && s.Tree.valid()
}

// A zero-length frame ends the archive. The separate completion token is written
// only after tar exited successfully and both source data and ownership were rechecked.
type archiveReader struct {
	*wire.Reader
	input *bufio.Reader
}

func newArchive(r *bufio.Reader) *archiveReader { return &archiveReader{wire.NewReader(r), r} }
func (r *archiveReader) completed(s Snapshot) error {
	if _, err := io.Copy(io.Discard, r); err != nil {
		return model.Fail("MIGRATION_TRANSFER_INCOMPLETE")
	}
	var sum [64]byte
	if _, err := io.ReadFull(r.input, sum[:]); err != nil || string(sum[:]) != digest(s) {
		return model.Fail("MIGRATION_TRANSFER_INCOMPLETE")
	}
	if _, err := r.input.ReadByte(); err != io.EOF {
		return model.Fail("MIGRATION_TRANSFER_INCOMPLETE")
	}
	return nil
}

func Source(ctx context.Context, d runtime.Docker, q Request, token string, out io.Writer, export bool) error {
	name, err := resolve(ctx, d, q, token)
	if err != nil {
		return err
	}
	e := engine{d.Config}
	tree, err := e.scan(ctx, name)
	if err != nil {
		return err
	}
	s := Snapshot{q, token, name, tree}
	if !export {
		if _, err = resolve(ctx, d, q, token); err != nil {
			return err
		}
		return json.NewEncoder(out).Encode(s)
	}
	if err = json.NewEncoder(out).Encode(s); err != nil {
		return err
	}
	if err = e.runWorker(ctx, name, "export", nil, wire.Writer{Output: out}); err != nil {
		return err
	}
	if err = wire.End(out); err != nil {
		return err
	}
	check, err := e.scan(ctx, name)
	if err != nil {
		return err
	}
	if check != tree {
		return model.Fail("MIGRATION_SOURCE_CHANGED")
	}
	if _, err = resolve(ctx, d, q, token); err != nil {
		return err
	}
	_, err = io.WriteString(out, digest(s))
	return err
}
