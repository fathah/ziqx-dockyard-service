package inventory

import (
	"cmp"
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/ziqx/ziqx-dockyard-service/internal/model"
)

const processLimit = 20

type processStat struct {
	name              string
	ticks, start, rss uint64
}

// Read only the short kernel name and counters, never argv or the environment.
func parseProcessStat(data string) (processStat, bool) {
	// Field 2 (comm) can itself contain spaces, parentheses and newlines.
	left, right := strings.IndexByte(data, '('), strings.LastIndexByte(data, ')')
	if left < 0 || right <= left {
		return processStat{}, false
	}
	fields := strings.Fields(data[right+1:]) // Starts at field 3 (state).
	if len(fields) < 22 || fields[0] == "Z" {
		return processStat{}, false
	}
	user, err1 := strconv.ParseUint(fields[14-3], 10, 64)
	system, err2 := strconv.ParseUint(fields[15-3], 10, 64)
	start, err3 := strconv.ParseUint(fields[22-3], 10, 64)
	pages, err4 := strconv.ParseUint(fields[24-3], 10, 64)
	if err1 != nil || err2 != nil || err3 != nil || err4 != nil {
		return processStat{}, false
	}
	name := strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return ' '
		}
		return r
	}, data[left+1:right])
	return processStat{strings.TrimSpace(name), user + system, start, pages * uint64(os.Getpagesize())}, true
}

func processTable(ctx context.Context, root string) (map[int]processStat, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	table := make(map[int]processStat)
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid < 1 || !entry.IsDir() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(root, entry.Name(), "stat"))
		if err != nil {
			continue // Exits between enumeration and read are normal.
		}
		if stat, ok := parseProcessStat(string(data)); ok {
			table[pid] = stat
		}
	}
	if len(table) == 0 {
		return nil, errors.New("process counters unavailable")
	}
	return table, nil
}

func rankProcesses(before, after map[int]processStat, totalTicks uint64) model.ProcessSnapshot {
	cpu, memory := []model.ProcessUsage{}, []model.ProcessUsage{}
	for pid, current := range after {
		old, ok := before[pid]
		// A PID can be recycled between reads. Only compare the same process.
		if !ok || old.start != current.start || old.ticks > current.ticks {
			continue
		}
		share := 100 * float64(current.ticks-old.ticks) / float64(totalTicks)
		row := model.ProcessUsage{PID: pid, Name: current.name, CPUPercent: min(100, share), MemoryBytes: current.rss}
		if row.CPUPercent > 0 {
			cpu = append(cpu, row)
		}
		if row.MemoryBytes > 0 {
			memory = append(memory, row)
		}
	}
	slices.SortFunc(cpu, func(a, b model.ProcessUsage) int {
		return cmp.Or(cmp.Compare(b.CPUPercent, a.CPUPercent), cmp.Compare(a.PID, b.PID))
	})
	slices.SortFunc(memory, func(a, b model.ProcessUsage) int {
		return cmp.Or(cmp.Compare(b.MemoryBytes, a.MemoryBytes), cmp.Compare(a.PID, b.PID))
	})
	return model.ProcessSnapshot{
		SampledAt: time.Now().UTC(),
		CPU:       cpu[:min(processLimit, len(cpu))],
		Memory:    memory[:min(processLimit, len(memory))],
	}
}

// Processes measures the share of all host CPU time, on the same scale as the
// dashboard. Both rankings come from one interval so switching is instantaneous.
func (s Scanner) Processes(ctx context.Context) (model.ProcessSnapshot, error) {
	start := readCPU()
	before, err := processTable(ctx, "/proc")
	if err != nil {
		return model.ProcessSnapshot{}, err
	}
	select {
	case <-ctx.Done():
		return model.ProcessSnapshot{}, ctx.Err()
	case <-time.After(time.Second):
	}
	end := readCPU()
	if start.total == 0 || end.total <= start.total {
		return model.ProcessSnapshot{}, errors.New("CPU counters unavailable")
	}
	after, err := processTable(ctx, "/proc")
	if err != nil {
		return model.ProcessSnapshot{}, err
	}
	result := rankProcesses(before, after, end.total-start.total)
	s.labelContainers(ctx, "/proc", result)
	return result, nil
}

// Accept Docker's cgroupfs and systemd paths. Never send raw cgroup paths.
var dockerGroup = regexp.MustCompile(`/(?:docker/|docker-)([0-9a-f]{64})(?:\.scope)?(?:/|\n|$)`)

// Container labels help distinguish processes like "node" in different apps.
// An unavailable Docker daemon must not prevent inspecting host processes.
func (s Scanner) labelContainers(ctx context.Context, root string, snapshot model.ProcessSnapshot) {
	groups := make(map[string][]*model.ProcessUsage)
	for _, rows := range [][]model.ProcessUsage{snapshot.CPU, snapshot.Memory} {
		for i := range rows {
			group, err := os.ReadFile(filepath.Join(root, strconv.Itoa(rows[i].PID), "cgroup"))
			if err == nil {
				if match := dockerGroup.FindSubmatch(group); match != nil {
					id := string(match[1])
					groups[id] = append(groups[id], &rows[i])
				}
			}
		}
	}
	if len(groups) == 0 || s.Runner == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	r, err := s.Runner.Run(ctx, s.Config.DockerBinary, s.Config.ProjectsRoot,
		[]string{"ps", "--no-trunc", "--format", "{{.ID}} {{.Names}}"})
	if err != nil || r.Truncated {
		return
	}
	for _, line := range strings.Split(string(r.Output), "\n") {
		id, name, ok := strings.Cut(line, " ")
		if ok && servicePattern.MatchString(name) {
			for _, row := range groups[id] {
				row.Container = name
			}
		}
	}
}
