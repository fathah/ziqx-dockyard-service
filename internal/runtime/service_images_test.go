package runtime

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/ziqx/ziqx-dockyard-service/internal/process"
)

func TestRegistryImageIDMatchesPlatformConfigNotManifestDigest(t *testing.T) {
	current := "sha256:" + strings.Repeat("1", 64)
	next := "sha256:" + strings.Repeat("2", 64)
	manifest := func(os, arch, variant, id, format string) map[string]any {
		return map[string]any{"Descriptor": map[string]any{"digest": "sha256:" + strings.Repeat("f", 64), "platform": map[string]string{"os": os, "architecture": arch, "variant": variant}}, format: map[string]any{"config": map[string]string{"digest": id}}}
	}
	tests := []struct {
		name                    string
		value                   any
		os, arch, variant, want string
	}{
		{"multi arch", []any{manifest("linux", "arm64", "v8", current, "OCIManifest"), manifest("unknown", "unknown", "", next, "OCIManifest"), manifest("linux", "amd64", "", next, "SchemaV2Manifest")}, "linux", "amd64", "", next},
		{"oci single", manifest("linux", "arm64", "v8", current, "OCIManifest"), "linux", "arm64", "", current},
		{"arm variant", []any{manifest("linux", "arm", "v6", current, "OCIManifest"), manifest("linux", "arm", "v7", next, "OCIManifest")}, "linux", "arm", "v7", next},
		{"wrong platform", manifest("linux", "arm64", "", next, "OCIManifest"), "linux", "amd64", "", ""},
		{"ambiguous", []any{manifest("linux", "amd64", "", current, "OCIManifest"), manifest("linux", "amd64", "", next, "OCIManifest")}, "linux", "amd64", "", ""},
		{"invalid config", manifest("linux", "amd64", "", "bad", "OCIManifest"), "linux", "amd64", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw, _ := json.Marshal(tt.value)
			current := serviceImageIdentity{platform: imagePlatform{OS: tt.os, Architecture: tt.arch, Variant: tt.variant}}
			got, err := current.registryDigest(raw)
			if got != tt.want || (err != nil) != (tt.want == "") {
				t.Fatal(got, err)
			}
		})
	}
}

func TestImageCheckUsesRunningPlatformManifestWithContainerd(t *testing.T) {
	d, p, base := runtimeServiceFixture(t)
	base.doc = strings.ReplaceAll(base.doc, "example/app:latest", "ghcr.io/example/app:latest")
	rel, err := d.PrepareNative(context.Background(), p, "services: supplied", "")
	if err != nil {
		t.Fatal(err)
	}
	p.Slots["blue"] = rel
	indexID := "sha256:" + strings.Repeat("1", 64)
	manifestID := "sha256:" + strings.Repeat("2", 64)
	configID := "sha256:" + strings.Repeat("3", 64)
	oldManifest := "sha256:" + strings.Repeat("4", 64)
	arm := imagePlatform{OS: "linux", Architecture: "arm64", Variant: "v8"}
	c := base.containers["web"]
	c.Image = indexID
	const manifestType = "application/vnd.oci.image.manifest.v1+json"
	raw, err := json.Marshal([]any{
		map[string]any{"Descriptor": imageDescriptor{MediaType: manifestType, Digest: manifestID, Platform: arm}, "OCIManifest": map[string]any{"config": map[string]string{"digest": configID}}},
		map[string]any{"Descriptor": imageDescriptor{MediaType: manifestType, Digest: oldManifest, Platform: imagePlatform{OS: "linux", Architecture: "amd64"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	d.Runner = &imageCheckRunner{serviceRunner: base, manifest: raw}
	for _, tt := range []struct{ name, digest, want string }{
		{"identical platform manifest", manifestID, "current"},
		{"old platform manifest", oldManifest, "available"},
		{"unresolved running manifest", "", "unknown"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c.ImageManifestDescriptor = imageDescriptor{MediaType: manifestType, Digest: tt.digest, Platform: arm}
			base.containers["web"] = c
			statuses, err := d.CheckServiceImages(context.Background(), p)
			if err != nil || len(statuses) != 1 || statuses[0].Status != tt.want || statuses[0].CurrentImage != tt.digest {
				t.Fatal(statuses, err)
			}
			if tt.want != "unknown" && statuses[0].LatestImage != manifestID {
				t.Fatal("expected a platform manifest digest", statuses)
			}
		})
	}
}

func TestPreparedServiceImageNeverRepullsMutableTag(t *testing.T) {
	d, p, runner := runtimeServiceFixture(t)
	plan, err := d.PlanServiceUpdate(context.Background(), p, "web", "seamless", 3000, 0, "")
	if err != nil {
		t.Fatal(err)
	}
	image, err := d.PrepareServiceImage(context.Background(), p, "web")
	if err != nil {
		t.Fatal(err)
	}
	plan.PreparedImage = image
	runner.calls = nil
	changed, err := d.PullServiceUpdate(context.Background(), p, &plan)
	if err != nil || !changed || plan.Instance.Release.Image != image {
		t.Fatal(changed, err, plan)
	}
	for _, args := range runner.calls {
		if args[0] == "compose" && args[9] == "pull" {
			t.Fatal("prepared image pulled twice", args)
		}
		if args[0] == "image" && args[len(args)-1] != image {
			t.Fatal("inspected mutable tag instead of prepared digest", args)
		}
	}
	// Image removal/replacement must fail without falling back to a new tag.
	runner.image = "sha256:" + strings.Repeat("3", 64)
	if _, err = d.PullServiceUpdate(context.Background(), p, &plan); err == nil {
		t.Fatal("lost prepared image accepted")
	}
}

type imageCheckRunner struct {
	*serviceRunner
	manifest     []byte
	imageInspect []byte
	fail         bool
	onManifest   func()
}

func (r *imageCheckRunner) Run(ctx context.Context, binary, dir string, args []string) (process.Result, error) {
	if args[0] == "manifest" {
		r.calls = append(r.calls, args)
		if r.onManifest != nil {
			r.onManifest()
		}
		if r.fail {
			return process.Result{}, context.DeadlineExceeded
		}
		return process.Result{Output: r.manifest}, nil
	}
	if args[0] == "image" {
		r.calls = append(r.calls, args)
		if r.imageInspect != nil {
			return process.Result{Output: r.imageInspect}, nil
		}
		b, _ := json.Marshal([]any{map[string]any{"Id": args[len(args)-1], "Os": "linux", "Architecture": "amd64"}})
		return process.Result{Output: b}, nil
	}
	return r.serviceRunner.Run(ctx, binary, dir, args)
}

func TestImageIdentityWithoutContainerManifest(t *testing.T) {
	d, p, base := runtimeServiceFixture(t)
	c := base.containers["web"]
	runner := &imageCheckRunner{serviceRunner: base}
	d.Runner = runner
	for _, tt := range []struct {
		name, mediaType                 string
		repoDigest, byManifest, unknown bool
	}{
		{name: "classic config ID"},
		{name: "single manifest target", mediaType: "application/vnd.oci.image.manifest.v1+json", byManifest: true},
		{name: "unresolved index", mediaType: "application/vnd.oci.image.index.v1+json", unknown: true},
		{name: "older API with repository digest as image ID", repoDigest: true, unknown: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			img := map[string]any{"Id": c.Image, "Os": "linux", "Architecture": "amd64"}
			if tt.mediaType != "" {
				img["Descriptor"] = imageDescriptor{MediaType: tt.mediaType, Digest: c.Image}
			}
			if tt.repoDigest {
				img["RepoDigests"] = []string{"ghcr.io/example/app@" + c.Image}
			}
			runner.imageInspect, _ = json.Marshal([]any{img})
			got, err := d.runningImageIdentity(context.Background(), p, c)
			if (err != nil) != tt.unknown || !tt.unknown && (got.digest != c.Image || got.byManifest != tt.byManifest) {
				t.Fatal(got, err)
			}
		})
	}
}
func TestImageCheckReadsRegistryWithoutPullingOrChangingContainers(t *testing.T) {
	d, p, base := runtimeServiceFixture(t)
	base.doc = strings.ReplaceAll(base.doc, "example/app:latest", "ghcr.io/example/app:latest")
	r, err := d.PrepareNative(context.Background(), p, "services: supplied", "TOKEN=keep$secret\n")
	if err != nil {
		t.Fatal(err)
	}
	r.ID = "rel-ghcr"
	p.Slots["blue"] = r
	runner := &imageCheckRunner{serviceRunner: base, manifest: []byte(`{"Descriptor":{"platform":{"os":"linux","architecture":"amd64"}},"OCIManifest":{"config":{"digest":"sha256:` + strings.Repeat("2", 64) + `"}}}`)}
	d.Runner = runner
	base.calls = nil
	statuses, err := d.CheckServiceImages(context.Background(), p)
	if err != nil || len(statuses) != 1 || statuses[0].Status != "available" {
		t.Fatal(statuses, err)
	}
	for _, args := range runner.calls {
		if args[0] == "compose" && args[9] != "ps" {
			t.Fatal("check changed Docker state", args)
		}
	}
	runner.manifest = []byte(strings.ReplaceAll(string(runner.manifest), strings.Repeat("2", 64), strings.Repeat("1", 64)))
	statuses, err = d.CheckServiceImages(context.Background(), p)
	if err != nil || statuses[0].Status != "current" {
		t.Fatal(statuses, err)
	}
	// A direct VPS replacement does not change the saved project snapshot.
	// Discard the old comparison if it finishes after that replacement.
	runner.manifest = []byte(strings.ReplaceAll(string(runner.manifest), strings.Repeat("1", 64), strings.Repeat("2", 64)))
	runner.onManifest = func() {
		c := base.containers["web"]
		c.ID = strings.Repeat("b", 64)
		c.Image = "sha256:" + strings.Repeat("2", 64)
		base.containers["web"] = c
	}
	statuses, err = d.CheckServiceImages(context.Background(), p)
	if err != nil || statuses[0].Status != "unknown" || statuses[0].Error != "SERVICE_IMAGE_CHANGED" || statuses[0].CurrentImage != "" {
		t.Fatal("comparison crossed a container replacement", statuses, err)
	}
	runner.onManifest = nil
	statuses, err = d.CheckServiceImages(context.Background(), p)
	if err != nil || statuses[0].Status != "current" || statuses[0].CurrentImage != statuses[0].LatestImage {
		t.Fatal("updated container still reports an available image", statuses, err)
	}
	runner.fail = true
	statuses, err = d.CheckServiceImages(context.Background(), p)
	if err != nil || statuses[0].Status != "unknown" || statuses[0].Error != "REGISTRY_CHECK_FAILED" {
		t.Fatal("registry failure reported current", statuses, err)
	}
}

func TestImageCheckComparesEachServiceSharingATag(t *testing.T) {
	d, p, base := runtimeServiceFixture(t)
	var doc map[string]any
	if err := json.Unmarshal([]byte(base.doc), &doc); err != nil {
		t.Fatal(err)
	}
	services := object(doc["services"])
	web := object(services["web"])
	web["image"] = "ghcr.io/example/app:latest"
	services["worker"] = map[string]any{"image": web["image"], "networks": map[string]any{"default": map[string]any{}}}
	raw, _ := json.Marshal(doc)
	base.doc = string(raw)
	rel, err := d.PrepareNative(context.Background(), p, "services: supplied", "")
	if err != nil {
		t.Fatal(err)
	}
	rel.ID = "shared-tag"
	p.Slots["blue"] = rel
	worker := cloneReplica(base.containers["web"])
	worker.ID = strings.Repeat("b", 64)
	worker.Config.Labels["com.docker.compose.service"] = "worker"
	base.containers["worker"] = worker
	c := base.containers["web"]
	c.Image = "sha256:" + strings.Repeat("2", 64)
	base.containers["web"] = c
	d.Runner = &imageCheckRunner{serviceRunner: base, manifest: []byte(`{"Descriptor":{"platform":{"os":"linux","architecture":"amd64"}},"OCIManifest":{"config":{"digest":"sha256:` + strings.Repeat("2", 64) + `"}}}`)}
	base.calls = nil
	statuses, err := d.CheckServiceImages(context.Background(), p)
	if err != nil || len(statuses) != 2 || statuses[0].Service != "web" || statuses[0].Status != "current" || statuses[1].Service != "worker" || statuses[1].Status != "available" {
		t.Fatal("shared tag lost per-service identity", statuses, err)
	}
	manifests := 0
	for _, call := range base.calls {
		if call[0] == "manifest" {
			manifests++
		}
	}
	if manifests != 1 {
		t.Fatal("shared tag triggered duplicate registry requests", manifests)
	}
}
