// Package prepare stages configuration only. It has no Docker, routing, or job adapter.
package prepare

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"

	"github.com/ziqx/ziqx-dockyard-service/internal/config"
	"github.com/ziqx/ziqx-dockyard-service/internal/model"
)

const MaxWire = 12 << 20
const maxFiles = 192
const maxFile = 2 << 20
const maxTotal = 8 << 20

var digestPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
var pathPart = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,128}$`)

type Selection struct {
	Source      string `json:"source"`
	Destination string `json:"destination"`
	Project     string `json:"project"`
	Service     string `json:"service"`
}

func (s Selection) Valid() bool {
	return config.ID.MatchString(s.Source) && config.ID.MatchString(s.Destination) && s.Source != s.Destination && config.ID.MatchString(s.Project) && config.ServiceName.MatchString(s.Service)
}

type Manifest struct {
	Selection
	Version int    `json:"version"`
	Folder  string `json:"folder"`
	// Set when an active env_file uses an absolute source path. Older bundles
	// and releases that only use relative paths keep their original digest.
	SourceDirectory string            `json:"source_directory,omitempty"`
	Release         string            `json:"release"`
	Instance        string            `json:"instance"`
	Files           map[string]string `json:"files"`
}

type Bundle struct {
	Manifest Manifest          `json:"manifest"`
	Digest   string            `json:"digest"`
	Files    map[string][]byte `json:"files"`
}

type Receipt struct {
	Selection
	Digest  string   `json:"digest"`
	Release string   `json:"release"`
	Files   []string `json:"files"`
}

func sum(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func (m Manifest) digest() string { b, _ := json.Marshal(m); return sum(b) }

func (m Manifest) receipt() Receipt {
	names := make([]string, 0, len(m.Files))
	for name := range m.Files {
		names = append(names, name)
	}
	slices.Sort(names)
	return Receipt{m.Selection, m.digest(), m.Release, names}
}

func validPath(name string) bool {
	if !fs.ValidPath(name) || name == "." || len(name) > 512 {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if !pathPart.MatchString(part) {
			return false
		}
	}
	return true
}

func (b *Bundle) add(name string, data []byte) error {
	if !validPath(name) || len(data) > maxFile {
		return model.Fail("MIGRATION_FILE_UNSAFE")
	}
	if prev, ok := b.Manifest.Files[name]; ok {
		if prev != sum(data) {
			return model.Fail("MIGRATION_SOURCE_CHANGED")
		}
		return nil
	}
	total := len(data)
	for _, v := range b.Files {
		total += len(v)
	}
	if len(b.Files) >= maxFiles || total > maxTotal {
		return model.Fail("MIGRATION_LIMIT")
	}
	b.Files[name], b.Manifest.Files[name] = data, sum(data)
	return nil
}

// All reads are rooted at the selected folder. Reject links, special files,
// hard links and replacement between inspection and opening.
func openEntry(root *os.Root, name string, dir bool) (*os.File, error) {
	if !validPath(name) {
		return nil, model.Fail("MIGRATION_FILE_UNSAFE")
	}
	for parent := filepath.Dir(name); parent != "."; parent = filepath.Dir(parent) {
		info, err := root.Lstat(parent)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			return nil, model.Fail("MIGRATION_FILE_UNSAFE")
		}
	}
	st, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if dir && !st.IsDir() || !dir && (!st.Mode().IsRegular() || st.Sys().(*syscall.Stat_t).Nlink != 1) {
		return nil, model.Fail("MIGRATION_FILE_UNSAFE")
	}
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	opened, err := f.Stat()
	if err != nil || !os.SameFile(st, opened) {
		f.Close()
		return nil, model.Fail("MIGRATION_SOURCE_CHANGED")
	}
	return f, nil
}

func readFile(root *os.Root, name string, limit int) ([]byte, error) {
	f, err := openEntry(root, name, false)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(data) > limit {
		return nil, model.Fail("MIGRATION_LIMIT")
	}
	return data, nil
}

func optional(root *os.Root, name string, limit int) ([]byte, bool, error) {
	data, err := readFile(root, name, limit)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	return data, err == nil, err
}
