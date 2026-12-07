// Package volumes copies service-owned local Docker volumes into detached staging volumes.
package volumes

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"regexp"
	"syscall"
	"time"

	"github.com/ziqx/ziqx-dockyard-service/internal/config"
	"github.com/ziqx/ziqx-dockyard-service/internal/model"
)

//go:embed worker.py
var worker string

const image = "docker.io/library/python:3.12-slim-bookworm@sha256:44cf1793efa7c7a476bb0f2cff81443f4a072c90c1cb127e2924933daa3e8c64"

var volumeName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,254}$`)
var hashPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

type engine struct{ config.Config }

func (e engine) command(ctx context.Context, in io.Reader, out io.Writer, args ...string) error {
	cmd := exec.CommandContext(ctx, e.DockerBinary, args...)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "LANG=C", "HOME=/nonexistent", "DOCKER_HOST=unix:///var/run/docker.sock", "DOCKER_CONFIG=" + e.DockerConfig}
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 5 * time.Second
	cmd.Stdin, cmd.Stdout = in, out
	return cmd.Run()
}

type limited struct {
	bytes.Buffer
	max int
}

func (b *limited) Write(p []byte) (int, error) {
	if len(p) > b.max-b.Len() {
		return 0, model.Fail("MIGRATION_LIMIT")
	}
	return b.Buffer.Write(p)
}

// Hide bytes.Buffer.ReadFrom so command output always passes the bound.
type writer struct{ io.Writer }

func (e engine) output(ctx context.Context, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	b := limited{max: 4 << 20}
	if err := e.command(ctx, nil, writer{&b}, args...); err != nil {
		return nil, model.Fail("DOCKER_UNAVAILABLE")
	}
	return b.Bytes(), nil
}

type volumeInfo struct {
	Name, Driver, Scope, CreatedAt, Mountpoint string
	Options, Labels                            map[string]string
}

func (e engine) inspect(ctx context.Context, name string) (volumeInfo, error) {
	var info volumeInfo
	b, err := e.output(ctx, "volume", "inspect", "--format", "{{json .}}", name)
	if err != nil || json.Unmarshal(b, &info) != nil || info.Name != name {
		return info, model.Fail("MIGRATION_VOLUME_IDENTITY")
	}
	return info, nil
}

func (e engine) runWorker(ctx context.Context, name, mode string, in io.Reader, out io.Writer, extra ...string) error {
	if !volumeName.MatchString(name) {
		return model.Fail("MIGRATION_VOLUME_IDENTITY")
	}
	mount := "type=volume,src=" + name + ",dst=/data,volume-nocopy"
	return e.runMountedWorker(ctx, mount, mode, in, out, extra...)
}

func (e engine) runMountedWorker(ctx context.Context, mount, mode string, in io.Reader, out io.Writer, extra ...string) error {
	args := []string{"run", "--rm", "--init", "--interactive", "--log-driver=none", "--network=none", "--read-only", "--security-opt=no-new-privileges", "--cap-drop=ALL", "--cap-add=DAC_OVERRIDE", "--pids-limit=32", "--memory=256m", "--cpus=0.5"}
	if mode == "restore" {
		args = append(args, "--cap-add=CHOWN", "--cap-add=FOWNER", "--cap-add=FSETID")
	} else {
		mount += ",readonly"
	}
	args = append(args, "--mount", mount, "--entrypoint=/usr/local/bin/python3", image, "-I", "-B", "-c", worker, mode)
	args = append(args, extra...)
	err := e.command(ctx, in, out, args...)
	if err == nil {
		return nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		switch exit.ExitCode() {
		case 1:
			if mode == "export" {
				return model.Fail("MIGRATION_SOURCE_CHANGED")
			}
		case 41:
			return model.Fail("MIGRATION_SOURCE_CHANGED")
		case 42:
			return model.Fail("MIGRATION_POSTGRES_PROTECTED")
		case 47:
			return model.Fail("MIGRATION_MONGO_PROTECTED")
		case 43:
			return model.Fail("MIGRATION_VOLUME_UNSUPPORTED")
		case 44:
			return model.Fail("MIGRATION_VOLUME_IDENTITY")
		case 45:
			return model.Fail("MIGRATION_VOLUME_SPACE")
		}
	}
	return model.Fail("MIGRATION_VOLUME_WORKER_FAILED")
}

type Tree struct {
	Digest  string `json:"digest"`
	Witness string `json:"witness"`
	Bytes   int64  `json:"bytes"`
	Entries int64  `json:"entries"`
}

func (t Tree) valid() bool {
	return hashPattern.MatchString(t.Digest) && hashPattern.MatchString(t.Witness) && t.Bytes >= 0 && t.Entries > 0
}
func (t Tree) matches(v Tree) bool {
	return t.Digest == v.Digest && t.Bytes == v.Bytes && t.Entries == v.Entries
}
func (e engine) scan(ctx context.Context, name string) (Tree, error) {
	var tree Tree
	b := limited{max: 1024}
	if err := e.runWorker(ctx, name, "scan", nil, writer{&b}); err != nil {
		return tree, err
	}
	if json.Unmarshal(b.Bytes(), &tree) != nil || !tree.valid() {
		return tree, model.Fail("MIGRATION_VERIFY_FAILED")
	}
	return tree, nil
}
