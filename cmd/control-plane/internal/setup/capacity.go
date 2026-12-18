// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package setup

import (
	"context"
	"fmt"
	"math"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/capacity"
)

// Expected event rate (TPS) at installation: the wizard asks "how many events per second do you expect?", computes and recommends the environment (worker, ClickHouse, Vector, disk) using
// coefficients measured in the lab, and fills in the resource fields. After installation, Settings -> Benchmark measures this machine's actual speed and compares it with the target.
// The calculation is shared between internal/capacity and scripts/loadtest/sizing.py (same model.json).

const maxExpectedTPS = 1_000_000

// CapacitySpec is the expected load asked at installation (optional: ExpectedTPS 0 = not specified).
type CapacitySpec struct {
	ExpectedTPS int    `json:"expected_tps"`
	IngestPath  string `json:"ingest_path,omitempty"` // syslog | kafka
	SQLProfile  string `json:"sql_profile,omitempty"` // simple | heavy
}

func (c *CapacitySpec) normalize() error {
	if c.ExpectedTPS < 0 || c.ExpectedTPS > maxExpectedTPS {
		return fmt.Errorf("expected events per second must be between 1 and %d (or empty)", maxExpectedTPS)
	}
	c.IngestPath = strings.ToLower(strings.TrimSpace(c.IngestPath))
	c.SQLProfile = strings.ToLower(strings.TrimSpace(c.SQLProfile))
	if c.ExpectedTPS == 0 {
		// Without a target, the path and SQL type have no meaning: the plan summary and .env stay clean.
		c.IngestPath, c.SQLProfile = "", ""
		return nil
	}
	if c.IngestPath == "" {
		c.IngestPath = capacity.PathSyslog
	}
	if c.SQLProfile == "" {
		c.SQLProfile = capacity.MixSimple
	}
	if c.IngestPath != capacity.PathSyslog && c.IngestPath != capacity.PathKafka {
		return fmt.Errorf("invalid ingest path %q (expected syslog or kafka)", c.IngestPath)
	}
	if c.SQLProfile != capacity.MixSimple && c.SQLProfile != capacity.MixHeavy {
		return fmt.Errorf("invalid SQL profile %q (expected simple or heavy)", c.SQLProfile)
	}
	return nil
}

// ResourceSuggestion is the counterpart of the recommendation to be put into the wizard fields (Kubernetes-style quantities: same patterns as plan.Resources).
type ResourceSuggestion struct {
	WorkerCPU             string `json:"worker_cpu"`
	WorkerMemory          string `json:"worker_memory"`
	ClickHouseCPU         string `json:"clickhouse_cpu"`
	ClickHouseMemory      string `json:"clickhouse_memory"`
	VectorCPU             string `json:"vector_cpu,omitempty"`
	VectorMemory          string `json:"vector_memory,omitempty"`
	ClickHouseStorageSize string `json:"clickhouse_storage_size"`
}

// HostResources are this machine's resources (meaningful only on a single-host installation: the wizard runs on the target machine).
type HostResources struct {
	CPUs      int     `json:"cpus"`
	MemoryGiB float64 `json:"memory_gib"` // 0: could not be read
}

// CapacityFit tells whether the recommended total fits on this machine.
type CapacityFit struct {
	// Level: ok (recommended total fits) | tight (minimum fits, recommended does not) | insufficient (not even the minimum fits) | unknown
	Level         string  `json:"level"`
	HostCPUs      int     `json:"host_cpus"`
	HostMemoryGiB float64 `json:"host_memory_gib"`
	NeedCPU       float64 `json:"need_cpu"`
	NeedMemoryGiB float64 `json:"need_memory_gib"`
	MinCPU        float64 `json:"min_cpu"`
	MinMemoryGiB  float64 `json:"min_memory_gib"`
}

// CapacitySuggestion is the GET /api/capacity/recommend response.
type CapacitySuggestion struct {
	Plan      capacity.Plan      `json:"plan"`
	Resources ResourceSuggestion `json:"resources"`
	Host      *HostResources     `json:"host,omitempty"`
	Fit       *CapacityFit       `json:"fit,omitempty"`
	// ScaleOutCommands: if a single worker is not enough for the target, the commands to run after installation (scaling is not automatic yet).
	ScaleOutCommands []string `json:"scale_out_commands,omitempty"`
	Notes            []string `json:"notes,omitempty"`
}

// cpuQuantity: 2 -> "2", 1.25 -> "1300m" (rounded up to 100m), at least "100m".
func cpuQuantity(cores float64) string {
	milli := int(math.Ceil(cores*10-1e-9)) * 100
	if milli < 100 {
		milli = 100
	}
	if milli%1000 == 0 {
		return strconv.Itoa(milli / 1000)
	}
	return strconv.Itoa(milli) + "m"
}

// memoryQuantity: 4 -> "4Gi", 0.25 -> "256Mi" (at least 128Mi; rounded up to MiB if not a whole GiB).
func memoryQuantity(gib float64) string {
	mib := int(math.Ceil(gib*1024 - 1e-9))
	if mib < 128 {
		mib = 128
	}
	if mib%1024 == 0 {
		return strconv.Itoa(mib/1024) + "Gi"
	}
	return strconv.Itoa(mib) + "Mi"
}

// storageQuantity: bytes -> "N Gi" (at least 10Gi), or "N Ti" above 1 TiB (rounded up).
func storageQuantity(bytes float64) string {
	gi := int(math.Ceil(bytes / (1 << 30)))
	if gi < 10 {
		gi = 10
	}
	if gi > 1024 {
		return strconv.Itoa(int(math.Ceil(float64(gi)/1024))) + "Ti"
	}
	return strconv.Itoa(gi) + "Gi"
}

// quantityFromComposeCPU: converts a compose CPU value ("1.5") to a plan quantity ("1500m"); "" if it cannot be parsed.
func quantityFromComposeCPU(v string) string {
	f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
	if err != nil || f <= 0 {
		return ""
	}
	return cpuQuantity(f)
}

// quantityFromComposeMemory: converts a compose memory value ("12G", "512M") to a plan quantity ("12Gi", "512Mi"); "" if it cannot be parsed.
func quantityFromComposeMemory(v string) string {
	v = strings.TrimSpace(v)
	for _, u := range []struct{ from, to string }{{"T", "Ti"}, {"G", "Gi"}, {"M", "Mi"}} {
		if strings.HasSuffix(v, u.from) {
			if n := strings.TrimSuffix(v, u.from); n != "" && strings.Trim(n, "0123456789") == "" && n[0] != '0' {
				return n + u.to
			}
		}
	}
	return ""
}

// ResourcesFromPlan converts the capacity plan into wizard fields. The resource limits come from the plan's compose .env recommendation (plan.Env): the .env values
// recommended by Settings -> Benchmark and the fields filled in by the wizard are the same numbers (single source of truth). The Vector limit is per instance.
func ResourcesFromPlan(p capacity.Plan) ResourceSuggestion {
	pick := func(envKey, fallback string, conv func(string) string) string {
		if v := conv(p.Env[envKey]); v != "" {
			return v
		}
		return fallback
	}
	r := ResourceSuggestion{
		WorkerCPU:             pick("WORKER_CPUS", cpuQuantity(p.Worker.CPUEach), quantityFromComposeCPU),
		WorkerMemory:          pick("WORKER_MEMORY", memoryQuantity(p.Worker.RAMGiBEach), quantityFromComposeMemory),
		ClickHouseCPU:         pick("CLICKHOUSE_CPUS", cpuQuantity(p.ClickHouse.CPURecommended), quantityFromComposeCPU),
		ClickHouseMemory:      pick("CLICKHOUSE_MEMORY", memoryQuantity(p.ClickHouse.RAMRecommendedGiB), quantityFromComposeMemory),
		ClickHouseStorageSize: storageQuantity(p.ClickHouse.DiskTotalBytes),
	}
	if p.Vector != nil {
		r.VectorCPU = pick("VECTOR_CPUS", cpuQuantity(p.Vector.CPULimitEach), quantityFromComposeCPU)
		r.VectorMemory = pick("VECTOR_MEMORY", memoryQuantity(p.Vector.RAMGiBEach), quantityFromComposeMemory)
	}
	return r
}

// DetectHostResources reads this machine's CPU and memory amounts (memory: Linux /proc/meminfo, macOS sysctl; 0 if it cannot be read).
func DetectHostResources() HostResources {
	h := HostResources{CPUs: runtime.NumCPU()}
	switch runtime.GOOS {
	case "linux":
		if b, err := os.ReadFile("/proc/meminfo"); err == nil {
			for _, line := range strings.Split(string(b), "\n") {
				if strings.HasPrefix(line, "MemTotal:") {
					if f := strings.Fields(line); len(f) >= 2 {
						if kb, err := strconv.ParseFloat(f[1], 64); err == nil {
							h.MemoryGiB = math.Round(kb/1024/1024*10) / 10
						}
					}
					break
				}
			}
		}
	case "darwin":
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if out, err := exec.CommandContext(ctx, "sysctl", "-n", "hw.memsize").Output(); err == nil {
			if n, err := strconv.ParseFloat(strings.TrimSpace(string(out)), 64); err == nil {
				h.MemoryGiB = math.Round(n/(1<<30)*10) / 10
			}
		}
	}
	return h
}

func fitOf(plan capacity.Plan, host *HostResources) *CapacityFit {
	if host == nil {
		return nil
	}
	f := &CapacityFit{HostCPUs: host.CPUs, HostMemoryGiB: host.MemoryGiB,
		NeedCPU: plan.HostTotal.CPU, NeedMemoryGiB: plan.HostTotal.RAMGiB, MinCPU: plan.HostMin.CPU, MinMemoryGiB: plan.HostMin.RAMGiB}
	if host.CPUs <= 0 || host.MemoryGiB <= 0 {
		f.Level = "unknown"
		return f
	}
	cpu, mem := float64(host.CPUs), host.MemoryGiB
	switch {
	case cpu >= plan.HostTotal.CPU && mem >= plan.HostTotal.RAMGiB:
		f.Level = "ok"
	case cpu >= plan.HostMin.CPU && mem >= plan.HostMin.RAMGiB:
		f.Level = "tight"
	default:
		f.Level = "insufficient"
	}
	return f
}

// BuildCapacitySuggestion produces, from the input, the recommended environment, the wizard field values, whether it fits on the machine and (if needed) the scale-out commands.
func BuildCapacitySuggestion(in capacity.Input, host *HostResources) CapacitySuggestion {
	plan := capacity.Recommend(in)
	s := CapacitySuggestion{Plan: plan, Resources: ResourcesFromPlan(plan), Host: host, Fit: fitOf(plan, host)}
	if plan.Worker.Replicas > 1 {
		s.ScaleOutCommands = []string{
			fmt.Sprintf("docker compose exec redpanda rpk topic add-partitions raw-db-logs -n %d", plan.Worker.Partitions-1),
			fmt.Sprintf("docker compose up -d --scale worker=%d worker", plan.Worker.Replicas),
		}
		s.Notes = append(s.Notes, fmt.Sprintf("One worker sustains about %.0f events/s on the measured hardware; %.0f events/s needs %d worker copies and %d Kafka partitions. "+
			"Running several copies is a manual step after installation (commands below; see docs/PERFORMANCE.md).", plan.Worker.PerWorkerEPS, in.EPS, plan.Worker.Replicas, plan.Worker.Partitions))
	}
	if plan.Vector != nil && plan.Vector.Instances > 1 {
		s.Notes = append(s.Notes, fmt.Sprintf("The syslog path needs %d Vector instances behind a TCP load balancer: one instance parses about %.0f lines/s.", plan.Vector.Instances, capacityVectorEPS()))
	}
	if plan.Confidence == capacity.ConfidenceExtrapolated {
		s.Notes = append(s.Notes, "This rate is beyond the range measured in the lab: treat the recommendation as an estimate and verify it with System and Cluster → Capacity after installation.")
	}
	return s
}

// capacityVectorEPS is the parsing ceiling of one Vector instance (model coefficient).
func capacityVectorEPS() float64 {
	if c, ok := capacity.Constants()["vector_parse_eps"]; ok {
		return c.Value
	}
	return 0
}
