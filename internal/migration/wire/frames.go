// Package wire frames large archives on pinned SSH streams. A zero frame
// separates archive bytes from the independent source completion record.
package wire

import (
	"bufio"
	"encoding/binary"
	"errors"
	"io"

	"github.com/ziqx/ziqx-dockyard-service/internal/model"
)

const chunkSize = 64 << 10

type Writer struct{ Output io.Writer }

func (f Writer) Write(p []byte) (int, error) {
	total := 0
	for len(p) > 0 {
		n := min(len(p), chunkSize)
		if err := binary.Write(f.Output, binary.BigEndian, uint32(n)); err != nil {
			return total, err
		}
		written, err := f.Output.Write(p[:n])
		total += written
		if err != nil {
			return total, err
		}
		if written != n {
			return total, io.ErrShortWrite
		}
		p = p[n:]
	}
	return total, nil
}

type Reader struct {
	input     *bufio.Reader
	remaining uint32
	done      bool
}

func (r *Reader) Read(p []byte) (int, error) {
	if r.done {
		return 0, io.EOF
	}
	if r.remaining == 0 {
		if err := binary.Read(r.input, binary.BigEndian, &r.remaining); err != nil {
			return 0, io.ErrUnexpectedEOF
		}
		if r.remaining > chunkSize {
			return 0, model.Fail("MIGRATION_VERIFY_FAILED")
		}
		if r.remaining == 0 {
			r.done = true
			return 0, io.EOF
		}
	}
	n, err := r.input.Read(p[:min(len(p), int(r.remaining))])
	r.remaining -= uint32(n)
	if errors.Is(err, io.EOF) {
		err = io.ErrUnexpectedEOF
	}
	return n, err
}

func NewReader(r *bufio.Reader) *Reader { return &Reader{input: r} }
func End(w io.Writer) error             { return binary.Write(w, binary.BigEndian, uint32(0)) }
