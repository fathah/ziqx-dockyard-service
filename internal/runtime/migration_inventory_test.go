package runtime

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestMigrationMountsExcludeSecretsAndDeduplicateReplicas(t *testing.T) {
	var c Container
	data := `{
		"Config": {"Env":["SECRET=do-not-return"],"Labels":{"com.docker.compose.service":"dy-update-app"}},
		"State": {"Running":true},
		"Mounts": [
			{"Type":"volume","Name":"app-data","Destination":"/data","RW":true},
			{"Type":"bind","Source":"/private/source","Destination":"/config","RW":false},
			{"Type":"tmpfs","Destination":"/tmp","RW":true}
		]
	}`
	if err := json.Unmarshal([]byte(data), &c); err != nil {
		t.Fatal(err)
	}
	mounts, err := summarizeMigrationMounts([]Container{c, c}, map[string]string{"dy-update-app": "app"})
	if err != nil || len(mounts) != 2 || mounts[0].Type != "bind" || mounts[1].Service != "app" || mounts[1].Volume != "app-data" || !mounts[1].Writable {
		t.Fatalf("unexpected mount report: %+v %v", mounts, err)
	}
	b, err := json.Marshal(mounts)
	if err != nil || strings.Contains(string(b), "do-not-return") || strings.Contains(string(b), "/private/source") {
		t.Fatalf("unexpected private data in mount report: %s %v", b, err)
	}
	if _, err := summarizeMigrationMounts([]Container{c}, map[string]string{"dy-update-app": "app", "db": "db"}); err == nil {
		t.Fatal("missing expected database service was treated as a complete inventory")
	}
}

func TestMigrationMountInspectionVerifiesActiveEnvironment(t *testing.T) {
	d, p, runner := recoveryFixture(t)
	p.State = "running"
	if err := json.Unmarshal([]byte(`[{"Type":"volume","Name":"app-data","Destination":"/data","RW":true}]`), &runner.containers[0].Mounts); err != nil {
		t.Fatal(err)
	}
	mounts, err := d.MigrationMounts(context.Background(), p)
	if err != nil || len(mounts) != 1 || mounts[0].Volume != "app-data" || runner.reads != 1 {
		t.Fatalf("could not inspect verified project: %+v %v", mounts, err)
	}
	if err := os.WriteFile(envPath(d.Config, p, p.Slots[p.Active].Environment), []byte("TOKEN=changed\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := d.MigrationMounts(context.Background(), p); err == nil || runner.reads != 1 {
		t.Fatal("mount inventory was attempted with a changed active environment")
	}
}
