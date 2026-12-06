package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"github.com/ziqx/ziqx-dockyard-service/internal/buildinfo"
	"github.com/ziqx/ziqx-dockyard-service/internal/config"
	"github.com/ziqx/ziqx-dockyard-service/internal/migration"
	"github.com/ziqx/ziqx-dockyard-service/internal/process"
	adapter "github.com/ziqx/ziqx-dockyard-service/internal/runtime"
	"github.com/ziqx/ziqx-dockyard-service/internal/state"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	path := flag.String("config", "/etc/dockyard/config.json", "root-owned Dockyard policy file")
	project := flag.String("source-project", "", "inspect the project's active release and mounts")
	folder := flag.String("destination-folder", "", "check the destination folder and inventory")
	request := preparationFlags()
	version := flag.Bool("version", false, "print the build version")
	versionJSON := flag.Bool("version-json", false, "print machine-readable build metadata")
	flag.Parse()
	if *version || *versionJSON {
		return buildinfo.Print(os.Stdout, *versionJSON)
	}
	if request.operation != "" {
		if flag.NArg() != 0 || *project != "" || *folder != "" {
			return errors.New("MIGRATION_REQUEST_INVALID")
		}
		return request.run(*path, os.Stdin, os.Stdout)
	}
	if flag.NArg() != 0 || (*project == "") == (*folder == "") {
		return errors.New("choose -source-project or -destination-folder")
	}
	if runtime.GOOS != "linux" || os.Geteuid() != 0 {
		return errors.New("migration inspection requires Linux and root access")
	}
	c, err := config.Load(*path)
	if err != nil {
		return fmt.Errorf("read Dockyard configuration: %w", err)
	}
	store, err := state.OpenReadOnly(c.StateDir)
	if err != nil {
		return fmt.Errorf("open Dockyard state: %w", err)
	}
	defer store.Close()
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	if *folder != "" {
		report, err := migration.InspectDestination(c, store, *folder)
		if err != nil {
			return err
		}
		return encoder.Encode(report)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	runner := process.Exec{Timeout: time.Duration(c.CommandSeconds) * time.Second, Limit: 2 << 20, DockerConfig: c.DockerConfig, RuntimeDockerConfig: filepath.Join(c.StateDir, "docker")}
	docker := adapter.Docker{Config: c, Runner: runner, Store: store}
	report, err := migration.InspectSource(ctx, c, store, docker, *project)
	if err != nil {
		return err
	}
	return encoder.Encode(report)
}
