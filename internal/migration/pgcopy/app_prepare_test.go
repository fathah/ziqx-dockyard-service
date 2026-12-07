package pgcopy

import (
	"encoding/json"
	"testing"
)

func TestAppCreateDryRunScope(t *testing.T) {
	creating := `{"id":"Container shop-web-1","status":"Working","text":"Creating"}`
	created := `{"id":"Container shop-web-1","status":"Done","text":"Created"}`
	if !onlyAppCreate([]byte(creating+"\n"+created), "shop-web-1") {
		t.Fatal("single stopped container creation was refused")
	}
	for _, progress := range []string{
		"", creating, created + "\ninvalid",
		created + `{"id":"Container shop-db-1","status":"Done","text":"Created"}`,
		`{"id":"Network shop_default","status":"Done","text":"Removed"}` + created,
		`{"id":"Volume shop_data","status":"Working","text":"Creating"}` + created,
		created + `{"id":"Container shop-web-1","status":"Done","text":"Started"}`,
	} {
		if onlyAppCreate([]byte(progress), "shop-web-1") {
			t.Errorf("accepted out-of-scope or incomplete plan: %q", progress)
		}
	}
}

func TestAppWithUnpreparedStorageIsNotOffered(t *testing.T) {
	f := setupFiles{resolved: map[string]json.RawMessage{"app": json.RawMessage(`{"image":"app:release","environment":{}}`)}}
	service := map[string]json.RawMessage{"image": json.RawMessage(`"app:release"`)}
	if safeAppImage(f, "app", service) != "app:release" {
		t.Fatal("empty environment should match omitted environment")
	}
	service["volumes"] = json.RawMessage(`[{"type":"volume","source":"files","target":"/uploads"}]`)
	if safeAppImage(f, "app", service) != "" {
		t.Fatal("offered an app that requires an unprepared volume")
	}
}
