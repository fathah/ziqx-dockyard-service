package inventory

import (
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"github.com/ziqx/ziqx-dockyard-service/internal/model"
)

type cpuSample struct{ total, idle uint64 }

func readCPU() cpuSample {
	data, err := os.ReadFile("/proc/stat")
	if err != nil {
		return cpuSample{}
	}
	line, _, _ := strings.Cut(string(data), "\n")
	fields := strings.Fields(line)
	if len(fields) < 5 || fields[0] != "cpu" {
		return cpuSample{}
	}
	var sample cpuSample
	// guest and guest_nice are already included in user and nice.
	for i, field := range fields[1:min(len(fields), 9)] {
		value, err := strconv.ParseUint(field, 10, 64)
		if err != nil {
			return cpuSample{}
		}
		sample.total += value
		if i == 3 || i == 4 {
			sample.idle += value
		}
	}
	return sample
}

func hostResources(start cpuSample, path string) *model.HostResources {
	result := &model.HostResources{Cores: runtime.NumCPU()}
	end := readCPU()
	if start.total > 0 && end.total > start.total && end.idle >= start.idle {
		total, idle := end.total-start.total, end.idle-start.idle
		if idle <= total {
			percent := int(100 * (total - idle) / total)
			result.CPUPercent = &percent
		}
	}
	data, _ := os.ReadFile("/proc/meminfo")
	var total, available uint64
	var hasAvailable bool
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 3 || fields[2] != "kB" {
			continue
		}
		n, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			continue
		}
		switch fields[0] {
		case "MemTotal:":
			total = n
		case "MemAvailable:":
			available, hasAvailable = n, true
		}
	}
	if total > 0 && hasAvailable && available <= total {
		result.MemoryBytes = total * 1024
		result.MemoryPercent = int(100 * (total - available) / total)
	}
	var disk syscall.Statfs_t
	if syscall.Statfs(path, &disk) == nil && disk.Blocks > 0 {
		result.DiskBytes = disk.Blocks * uint64(disk.Bsize)
		result.DiskPercent = int(100 * (disk.Blocks - disk.Bfree) / disk.Blocks)
	}
	return result
}
