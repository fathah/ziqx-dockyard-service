package pgcopy

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
)

// Desktop holds this source-side lock over an independent SSH channel for
// the entire transition, including the remote calls. A disconnect releases
// the lock. Each side additionally rejects stale gate generations.
type CutRecord struct {
	Binding CutBinding      `json:"binding"`
	Phase   string          `json:"phase"`
	Cycle   uint32          `json:"cycle"`
	From    CutProject      `json:"from"`
	To      CutProject      `json:"to"`
	Review  json.RawMessage `json:"review"`
	State   string          `json:"state"`
}
type cutUpdate struct {
	Expected string    `json:"expected"`
	Record   CutRecord `json:"record"`
}

var cutSteps = map[string][]string{
	"":                   {"binding"},
	"binding":            {"freeze_destination", "rolled_back"},
	"freeze_destination": {"freeze_source", "cancelling"},
	"freeze_source":      {"sync", "cancelling"},
	"sync":               {"promote", "cancelling"},
	"promote":            {"review_dns", "rollback_freeze"},
	"review_dns":         {"switch_dns", "rollback_freeze"},
	"switch_dns":         {"live", "rollback_freeze"},
	"live":               {"rollback_freeze"},
	"rollback_freeze":    {"reverse_sync"},
	"reverse_sync":       {"open_source"},
	"open_source":        {"review_rollback"},
	"review_rollback":    {"rollback_dns", "rolled_back"},
	"rollback_dns":       {"rolled_back"},
	"cancelling":         {"rolled_back"},
	"rolled_back":        {"binding"},
}

func validTransition(old *CutRecord, next CutRecord, s Selection, expected string) bool {
	from := ""
	if old != nil {
		from = old.Phase
	}
	ok := false
	for _, p := range cutSteps[from] {
		ok = ok || p == next.Phase
	}
	if !ok || from != expected || !next.Binding.valid(s) || next.From.Project != s.Project || next.To.Project == "" || len(next.Review) == 0 || !json.Valid(next.Review) {
		return false
	}
	if old == nil {
		return next.Cycle == 1 && next.State == ""
	}
	cycle := old.Cycle
	if from == "rolled_back" {
		cycle++
		if cycle == 0 {
			return false
		}
	}
	if next.Cycle != cycle || old.Binding != next.Binding || sum(old.From) != sum(next.From) || sum(old.To) != sum(next.To) || !bytes.Equal(compactJSON(old.Review), compactJSON(next.Review)) {
		return false
	}
	if next.Phase == "promote" || next.Phase == "open_source" {
		return hashRX.MatchString(next.State)
	}
	if from == "rolled_back" {
		return next.State == ""
	}
	return next.State == old.State
}
func compactJSON(v json.RawMessage) []byte {
	var b bytes.Buffer
	_ = json.Compact(&b, v)
	return b.Bytes()
}
func (h Host) CutControl(s Selection, in io.Reader, out io.Writer, status bool) error {
	if h.Config.ServerID != s.Source {
		return fail("IDENTITY")
	}
	root, err := h.cutRoot(s)
	if err != nil {
		return err
	}
	path := filepath.Join(root, "project-"+s.Project)
	if !status {
		lock, x := cutLock(path + ".lock")
		if x != nil {
			return x
		}
		defer lock.Close()
	}
	var rec CutRecord
	var current *CutRecord
	if err = cutRead(path+".json", &rec); err == nil {
		if !rec.Binding.valid(s) {
			return fail("CUT_CONFLICT")
		}
		current = &rec
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	enc := json.NewEncoder(out)
	if err = enc.Encode(current); err != nil || status {
		return err
	}
	r := bufio.NewReaderSize(in, 65537)
	for {
		line, x := r.ReadSlice('\n')
		if x == io.EOF && len(line) == 0 {
			return nil
		}
		var update cutUpdate
		if x != nil || len(line) > 65536 || json.Unmarshal(line, &update) != nil || !validTransition(current, update.Record, s, update.Expected) {
			return fail("CUT_PHASE")
		}
		if err = cutWrite(path+".json", update.Record); err != nil {
			return err
		}
		rec = update.Record
		current = &rec
		if err = enc.Encode(current); err != nil {
			return err
		}
	}
}
