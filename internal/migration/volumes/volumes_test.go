package volumes

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/json"
	wirepkg "github.com/ziqx/ziqx-dockyard-service/internal/migration/wire"
	"io"
	"strings"
	"testing"
)

func TestOnlyPrivateNamedComposeVolumesQualify(t *testing.T) {
	var d document
	if err := json.Unmarshal([]byte(`{"volumes":{"private":{},"db":{"external":true},"both":{"name":"shared"},"aliased":{"external":true,"name":"shared"}},"services":{"web":{"volumes":[{"type":"volume","source":"private","target":"/app"},{"type":"volume","source":"both","target":"/shared"},{"type":"volume","source":"db","target":"/db"}]},"another":{"volumes":[{"type":"volume","source":"aliased","target":"/other"}]}}}`), &d); err != nil {
		t.Fatal(err)
	}
	for _, q := range []struct{ name, target, reason string }{
		{"ns_private", "/app", ""}, {"unowned", "/app", "unowned"}, {"db", "/db", "external_or_custom"}, {"shared", "/shared", "shared"}, {"anonymous", "/unused", "anonymous_or_unowned"},
	} {
		_, reason := d.owner("web", q.name, "ns", []string{q.target})
		if reason != q.reason {
			t.Fatalf("%s: %s", q.name, reason)
		}
	}
	var users []consumer
	if err := json.Unmarshal([]byte(`[{"ID":"own","Mounts":[{"Type":"volume","Name":"vol","Source":"/volumes/vol/_data"}]},{"ID":"foreign","Mounts":[{"Type":"bind","Source":"/volumes/vol/_data/db"}]}]`), &users); err != nil {
		t.Fatal(err)
	}
	info := volumeInfo{Name: "vol", Mountpoint: "/volumes/vol/_data"}
	if !exclusive(info, []string{"own"}, users[:1]) || exclusive(info, []string{"own"}, users) {
		t.Fatal("did not distinguish a private volume from a shared bind alias")
	}
}
func TestTransferRequiresSourceCompletionAfterWholeArchive(t *testing.T) {
	body := []byte(strings.Repeat("payload", 24000))
	var wire bytes.Buffer
	if _, err := (wirepkg.Writer{Output: &wire}).Write(body); err != nil {
		t.Fatal(err)
	}
	binary.Write(&wire, binary.BigEndian, uint32(0))
	s := Snapshot{}
	wire.WriteString(digest(s))
	all := wire.Bytes()
	for _, n := range []int{0, 4, 5, len(body) / 2, len(all) - 64, len(all) - 1, len(all)} {
		r := newArchive(bufio.NewReader(bytes.NewReader(all[:n])))
		data, err := io.ReadAll(r)
		valid := err == nil && r.completed(s) == nil && bytes.Equal(data, body)
		if valid != (n == len(all)) {
			t.Fatalf("unexpected verification for %d bytes", n)
		}
	}
}
