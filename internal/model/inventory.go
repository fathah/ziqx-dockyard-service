package model

import "time"

// Observed metadata grants no Docker/Caddy ownership or deployment authority.
type ExistingService struct {
	Name           string `json:"name"`
	Image          string `json:"image,omitempty"`
	PublishedPorts []int  `json:"published_ports"`
}
type ExistingProject struct {
	ID           string            `json:"id"`
	Name         string            `json:"name"`
	Environment  string            `json:"environment"`
	Managed      bool              `json:"managed"`
	Present      bool              `json:"present"`
	ComposeFiles []string          `json:"compose_files"`
	Services     []ExistingService `json:"services"`
	Warnings     []string          `json:"warnings"`
}
type ExistingSite struct {
	HostMatcher string   `json:"host_matcher"`
	Upstreams   []string `json:"upstreams"`
	ProjectIDs  []string `json:"project_ids"`
}
type HostResources struct {
	Cores         int    `json:"cores"`
	CPUPercent    *int   `json:"cpu_percent,omitempty"`
	MemoryBytes   uint64 `json:"memory_bytes,omitempty"`
	MemoryPercent int    `json:"memory_percent"`
	DiskBytes     uint64 `json:"disk_bytes,omitempty"`
	DiskPercent   int    `json:"disk_percent"`
}

// ProcessSnapshot is an on-demand reading, never part of the stored inventory.
type ProcessSnapshot struct {
	SampledAt time.Time      `json:"sampled_at"`
	CPU       []ProcessUsage `json:"cpu"`
	Memory    []ProcessUsage `json:"memory"`
}

type ProcessUsage struct {
	PID         int     `json:"pid"`
	Name        string  `json:"name"`
	Container   string  `json:"container,omitempty"`
	CPUPercent  float64 `json:"cpu_percent"`
	MemoryBytes uint64  `json:"memory_bytes"`
}

type ContainerInventory struct {
	ProjectIssues map[string]string   `json:"project_issues,omitempty"`
	Running       int                 `json:"running"`
	Restarting    int                 `json:"restarting"`
	Exited        int                 `json:"exited"`
	Unhealthy     int                 `json:"unhealthy"`
	ByProject     map[string][]string `json:"by_project"`
}
type Inventory struct {
	Resources          *HostResources      `json:"resources,omitempty"`
	Containers         *ContainerInventory `json:"containers,omitempty"`
	LastSyncAt         *time.Time          `json:"last_sync_at,omitempty"`
	ProjectsObservedAt *time.Time          `json:"projects_observed_at,omitempty"`
	CaddyObservedAt    *time.Time          `json:"caddy_observed_at,omitempty"`
	DockerObservedAt   *time.Time          `json:"docker_observed_at,omitempty"`
	Projects           []ExistingProject   `json:"projects"`
	Sites              []ExistingSite      `json:"sites"`
	ReservedPorts      []int               `json:"reserved_ports"`
	Warnings           []string            `json:"warnings"`
}
