package runtime

import (
	"context"
	"encoding/json"
	"sort"
	"strings"

	"github.com/ziqx/ziqx-dockyard-service/internal/config"
	"github.com/ziqx/ziqx-dockyard-service/internal/model"
)

type ImageStatus struct {
	Service      string `json:"service"`
	Image        string `json:"image"`
	Status       string `json:"status"`
	CurrentImage string `json:"current_image,omitempty"`
	LatestImage  string `json:"latest_image,omitempty"`
	Error        string `json:"error,omitempty"`
}

func imageDigest(s string) bool {
	return len(s) == 71 && strings.HasPrefix(s, "sha256:") && strings.Trim(s[7:], "0123456789abcdef") == ""
}

type imagePlatform struct {
	OS           string `json:"os"`
	Architecture string `json:"architecture"`
	Variant      string `json:"variant,omitempty"`
}

type imageDescriptor struct {
	MediaType string        `json:"mediaType"`
	Digest    string        `json:"digest"`
	Platform  imagePlatform `json:"platform"`
}

type serviceImageIdentity struct {
	platform   imagePlatform
	digest     string
	byManifest bool
}

func (d Docker) runningImageIdentity(ctx context.Context, p model.Project, c Container) (serviceImageIdentity, error) {
	unknown := model.Fail("IMAGE_IDENTITY_UNKNOWN")
	if !imageDigest(c.Image) {
		return serviceImageIdentity{}, unknown
	}
	// The containerd image store can use a multi-platform index as the image
	// ID. The container identifies the platform manifest it actually ran.
	if m := c.ImageManifestDescriptor; m != (imageDescriptor{}) {
		if !imageDigest(m.Digest) || m.Platform.OS == "" || m.Platform.Architecture == "" {
			return serviceImageIdentity{}, unknown
		}
		return serviceImageIdentity{platform: m.Platform, digest: m.Digest, byManifest: true}, nil
	}
	result, err := d.Runner.Run(ctx, d.Config.DockerBinary, projectDir(d.Config, p), []string{"image", "inspect", c.Image})
	var images []struct {
		imagePlatform
		ID          string
		Descriptor  imageDescriptor
		RepoDigests []string
	}
	if err != nil || result.Truncated || json.Unmarshal(result.Output, &images) != nil || len(images) != 1 {
		return serviceImageIdentity{}, unknown
	}
	img := images[0]
	if img.ID != c.Image || img.OS == "" || img.Architecture == "" {
		return serviceImageIdentity{}, unknown
	}
	identity := serviceImageIdentity{platform: img.imagePlatform, digest: c.Image}
	if img.Descriptor.Digest == c.Image {
		switch img.Descriptor.MediaType {
		case "application/vnd.oci.image.manifest.v1+json", "application/vnd.docker.distribution.manifest.v2+json":
			identity.byManifest = true
		default:
			return serviceImageIdentity{}, unknown
		}
	} else {
		// Older APIs may omit descriptors. A known repository digest cannot
		// be used as the config ID of a classic Docker image.
		for _, ref := range img.RepoDigests {
			if strings.HasSuffix(ref, "@"+c.Image) {
				return serviceImageIdentity{}, unknown
			}
		}
	}
	return identity, nil
}

func runningSameImage(replica, first Container) bool {
	return replica.State.Running && replica.Image == first.Image &&
		replica.ImageManifestDescriptor == first.ImageManifestDescriptor
}

func (d Docker) serviceImages(p model.Project) (model.Release, map[string]string, error) {
	r, ok := p.Current()
	if !ok || !p.NativeCompose() {
		return r, nil, model.Fail("SERVICE_UPDATE_UNAVAILABLE")
	}
	_, b, err := nativeRelease(d.Config, p, r)
	if err != nil {
		return r, nil, err
	}
	var doc map[string]any
	if json.Unmarshal(b, &doc) != nil {
		return r, nil, model.Fail("COMPOSE_CONFIG_DIVERGED")
	}
	images := map[string]string{}
	for name, raw := range object(doc["services"]) {
		if image, ok := object(raw)["image"].(string); ok && image != "" {
			images[name] = strings.ReplaceAll(image, "$$", "$")
		}
	}
	return r, images, nil
}

// Checks registry metadata only. Immutable digest references cannot acquire an update.
func (d Docker) CheckServiceImages(ctx context.Context, p model.Project) ([]ImageStatus, error) {
	r, refs, err := d.serviceImages(p)
	if err != nil {
		return nil, err
	}
	names := []string{}
	for name, ref := range refs {
		if strings.HasPrefix(ref, "ghcr.io/") {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	statuses := make([]ImageStatus, 0, len(names))
	// Services using the same image/platform share a registry request.
	manifests := map[string][]byte{}
	for _, name := range names {
		status := ImageStatus{Service: name, Image: refs[name], Status: "unknown"}
		if strings.Contains(refs[name], "@sha256:") {
			status.Status = "pinned"
			statuses = append(statuses, status)
			continue
		}
		previous, ok := p.ServiceInstances[name]
		if !ok {
			previous = model.ServiceInstance{Name: name, Release: r}
		}
		containers, e := d.inspectServiceContainers(ctx, p, previous)
		if e != nil {
			status.Error = "SERVICE_NOT_RUNNING"
			statuses = append(statuses, status)
			continue
		}
		c := containers[0]
		consistent := true
		for _, replica := range containers {
			consistent = consistent && runningSameImage(replica, c)
		}
		if !consistent {
			status.Error = "SERVICE_REPLICAS_CHANGED"
			statuses = append(statuses, status)
			continue
		}
		current, e := d.runningImageIdentity(ctx, p, c)
		if e != nil {
			status.Error = "IMAGE_IDENTITY_UNKNOWN"
			statuses = append(statuses, status)
			continue
		}
		status.CurrentImage = current.digest
		raw, found := manifests[refs[name]]
		if !found {
			result, e := d.Runner.Run(ctx, d.Config.DockerBinary, projectDir(d.Config, p), []string{"manifest", "inspect", "--verbose", refs[name]})
			if e != nil || result.Truncated {
				status.Error = "REGISTRY_CHECK_FAILED"
				statuses = append(statuses, status)
				continue
			}
			raw = result.Output
			manifests[refs[name]] = raw
		}
		latest, e := current.registryDigest(raw)
		if e != nil {
			status.Error = "REGISTRY_CHECK_FAILED"
		} else {
			// Registry requests can outlive a container replacement. Never attach
			// the old comparison to the new running group when that happens.
			after, inspectErr := d.inspectServiceContainers(ctx, p, previous)
			stable := inspectErr == nil && len(after) == len(containers)
			if stable {
				for i, replica := range after {
					stable = stable && replica.ID == containers[i].ID && runningSameImage(replica, c)
				}
			}
			if !stable {
				status.CurrentImage = ""
				status.Error = "SERVICE_IMAGE_CHANGED"
				statuses = append(statuses, status)
				continue
			}
			status.LatestImage = latest
			status.Status = "current"
			if latest != current.digest {
				status.Status = "available"
			}
		}
		statuses = append(statuses, status)
	}
	return statuses, nil
}

// Docker's verbose output may be a single manifest or a multi-platform array.
// Select the same platform and the same kind of digest as the running image.
func (current serviceImageIdentity) registryDigest(raw []byte) (string, error) {
	type manifest struct {
		Descriptor       imageDescriptor
		SchemaV2Manifest struct {
			Config struct {
				Digest string `json:"digest"`
			} `json:"config"`
		}
		OCIManifest struct {
			Config struct {
				Digest string `json:"digest"`
			} `json:"config"`
		}
	}
	var list []manifest
	if json.Unmarshal(raw, &list) != nil {
		var single manifest
		if json.Unmarshal(raw, &single) != nil {
			return "", model.Fail("REGISTRY_CHECK_FAILED")
		}
		list = []manifest{single}
	}
	matches := []string{}
	for _, m := range list {
		if m.Descriptor.Platform.normalized() != current.platform.normalized() {
			continue
		}
		id := m.SchemaV2Manifest.Config.Digest
		if id == "" {
			id = m.OCIManifest.Config.Digest
		}
		if current.byManifest {
			id = m.Descriptor.Digest
		}
		if imageDigest(id) {
			matches = append(matches, id)
		}
	}
	if len(matches) != 1 {
		return "", model.Fail("REGISTRY_CHECK_FAILED")
	}
	return matches[0], nil
}

func (p imagePlatform) normalized() imagePlatform {
	if p.Architecture == "arm64" && p.Variant == "v8" {
		p.Variant = ""
	}
	return p
}

// Downloads only the selected service. No containers or routes are changed.
func (d Docker) PrepareServiceImage(ctx context.Context, p model.Project, service string) (string, error) {
	if !config.ServiceName.MatchString(service) || p.State != "running" || p.ZeroDowntime {
		return "", model.Fail("SERVICE_UPDATE_UNAVAILABLE")
	}
	r, refs, err := d.serviceImages(p)
	if err != nil {
		return "", err
	}
	image, ok := refs[service]
	if !ok {
		return "", model.Fail("SERVICE_IMAGE_REQUIRED")
	}
	if _, err = d.serviceCommand(ctx, p, model.ServiceInstance{Name: service, Release: r}, "pull", service); err != nil {
		return "", model.Fail("IMAGE_PULL_FAILED")
	}
	result, err := d.Runner.Run(ctx, d.Config.DockerBinary, projectDir(d.Config, p), []string{"image", "inspect", image})
	var images []struct {
		ID string `json:"Id"`
	}
	if err != nil || result.Truncated || json.Unmarshal(result.Output, &images) != nil || len(images) != 1 || !imageDigest(images[0].ID) {
		return "", model.Fail("IMAGE_IDENTITY_UNKNOWN")
	}
	return images[0].ID, nil
}
