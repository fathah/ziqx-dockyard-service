package pgcopy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ziqx/ziqx-dockyard-service/internal/config"
	"github.com/ziqx/ziqx-dockyard-service/internal/migration/wire"
)

func TestStageRequiresSourceCompletionAndMatchingArchive(t *testing.T) {
	s := Selection{"old", "new", "site"}
	payload := []byte("PGDMPfixture")
	h := Header{Selection: s, ProjectIdentity: ProjectIdentity{Folder: "site", ComposeFile: "compose.yml"},
		ID: strings.Repeat("a", 32), Endpoint: "host-5432", Token: strings.Repeat("b", 64), Origin: "core", ClusterID: "1234",
		Version: 160001, Database: "catalog", SourceBytes: int64(len(payload)), Captured: time.Now().UTC()}
	digest := sha256.Sum256(payload)
	seal := Seal{Bytes: int64(len(payload)), SHA256: hex.EncodeToString(digest[:]), Contents: Contents{DataHash: strings.Repeat("c", 64)}}
	seal.Binding = sum([]any{h, seal.Contents, seal.Bytes, seal.SHA256})
	var b bytes.Buffer
	json.NewEncoder(&b).Encode(h)
	w := wire.Writer{Output: &b}
	w.Write(payload)
	wire.End(&b)
	incomplete := bytes.Clone(b.Bytes())
	json.NewEncoder(&b).Encode(seal)
	host := Host{Config: config.Config{ServerID: "new", StateDir: t.TempDir()}}
	ctx := context.Background()
	for _, input := range [][]byte{incomplete, bytes.Replace(b.Bytes(), []byte("PGDMP"), []byte("PGxxx"), 1), append(bytes.Clone(b.Bytes()), '!')} {
		if _, err := host.Stage(ctx, s, h.Endpoint, h.Token, bytes.NewReader(input)); err == nil {
			t.Fatal("accepted incomplete or corrupt input")
		}
		if list, err := host.Archives(s); err != nil || len(list) != 0 {
			t.Fatal("unverified dump became visible", err)
		}
	}
	a, err := host.Stage(ctx, s, h.Endpoint, h.Token, bytes.NewReader(b.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	if a.Header != h || a.Seal != seal {
		t.Fatal("receipt differs from source")
	}
	_, err = host.Stage(ctx, s, h.Endpoint, h.Token, bytes.NewReader(b.Bytes()))
	dbFault(t, err, "CONFLICT")
	path := filepath.Join(host.Config.StateDir, archiveDir, h.ID, "archive.dump")
	stored, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(stored, payload) {
		t.Fatal("published dump overwritten")
	}
	for _, other := range []Selection{{"old", "new", "other"}, {"third", "new", "site"}} {
		list, err := host.Archives(other)
		if err != nil || len(list) != 0 {
			t.Fatal("archive escaped its selection", err)
		}
	}
}
