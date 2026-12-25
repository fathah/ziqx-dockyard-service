package inventory

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ziqx/ziqx-dockyard-service/internal/model"
	"github.com/ziqx/ziqx-dockyard-service/internal/process"
)

func TestProcessTableReadsOnlyValidCounters(t *testing.T) {
	root := t.TempDir()
	for pid, data := range map[string]string{
		"19": "19 (worker )\n(a)) S 1 2 3 4 5 6 7 8 9 10 17 13 0 0 0 0 0 0 123 456 789 100",
		"20": "20 (gone) Z 1 2",
		"21": "21 (bad) S 1 2 3 4 5 6 7 8 9 10 17 invalid 0 0 0 0 0 0 123 456 789",
		"22": "",
	} {
		dir := filepath.Join(root, pid)
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if data != "" {
			if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	table, err := processTable(context.Background(), root)
	want := processStat{name: "worker ) (a)", ticks: 30, start: 123, rss: 789 * uint64(os.Getpagesize())}
	if err != nil || len(table) != 1 || table[19] != want {
		t.Fatal("invalid process sample", table, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := processTable(ctx, root); err != context.Canceled {
		t.Fatal("scan did not stop on cancel", err)
	}
}

func TestProcessRankingsUseHostTimeAndStablePIDs(t *testing.T) {
	before := map[int]processStat{
		1: {ticks: 500}, 2: {ticks: 200}, 3: {ticks: 70},
		4: {start: 17}, 5: {ticks: 900}, 6: {ticks: 2},
	}
	after := map[int]processStat{
		1: {ticks: 500, rss: 100}, 2: {ticks: 250, rss: 300}, 3: {ticks: 170, rss: 80},
		4: {start: 19, ticks: 999, rss: 1024}, // PID reused
		5: {ticks: 10, rss: 400},              // Counter regressed
		7: {ticks: 300},                       // Newly started
	}
	s := rankProcesses(before, after, 400)
	if len(s.CPU) != 2 || s.CPU[0].PID != 3 || s.CPU[0].CPUPercent != 25 || s.CPU[1].CPUPercent != 12.5 ||
		len(s.Memory) != 3 || s.Memory[0].PID != 2 || s.Memory[1].PID != 1 || s.Memory[2].PID != 3 {
		t.Fatal("incorrect rankings", s)
	}
	for pid := 1; pid <= 100; pid++ {
		before[pid] = processStat{}
		after[pid] = processStat{ticks: 1, rss: uint64(pid)}
	}
	s = rankProcesses(before, after, 400)
	if len(s.CPU) != processLimit || len(s.Memory) != processLimit || s.CPU[0].PID != 1 || s.Memory[0].PID != 100 {
		t.Fatal("lost leaders or unstable tie order", s)
	}
}

type processContainerRunner struct{ id string }

func (r processContainerRunner) Run(_ context.Context, _, _ string, args []string) (process.Result, error) {
	if strings.Join(args, " ") != "ps --no-trunc --format {{.ID}} {{.Names}}" {
		return process.Result{}, fmt.Errorf("unexpected docker command %q", args)
	}
	return process.Result{Output: []byte(r.id + " accounts-worker-1\n")}, nil
}

func TestProcessContainerNames(t *testing.T) {
	id := strings.Repeat("a", 64)
	root := t.TempDir()
	for pid, group := range map[string]string{
		"11": "0::/system.slice/docker-" + id + ".scope\n",
		"12": "5:cpu:/docker/" + id + "/child\n",
		"13": "0::/system.slice/other.service\n",
	} {
		dir := filepath.Join(root, pid)
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "cgroup"), []byte(group), 0600); err != nil {
			t.Fatal(err)
		}
	}
	s := model.ProcessSnapshot{
		CPU:    []model.ProcessUsage{{PID: 11}, {PID: 13}},
		Memory: []model.ProcessUsage{{PID: 12}, {PID: 11}},
	}
	Scanner{Runner: processContainerRunner{id}}.labelContainers(context.Background(), root, s)
	if s.CPU[0].Container != "accounts-worker-1" || s.Memory[0].Container != "accounts-worker-1" ||
		s.Memory[1].Container != "accounts-worker-1" || s.CPU[1].Container != "" {
		t.Fatal(s)
	}
}

func TestLinuxProcessSample(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("requires Linux procfs")
	}
	s, err := (Scanner{}).Processes(context.Background())
	if err != nil || len(s.Memory) == 0 || s.SampledAt.IsZero() {
		t.Fatal("no live process sample", err)
	}
	for i, row := range s.CPU {
		if row.CPUPercent <= 0 || row.CPUPercent > 100 || i > 0 && row.CPUPercent > s.CPU[i-1].CPUPercent {
			t.Fatal("invalid CPU share or order")
		}
	}
}
