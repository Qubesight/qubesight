// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"math"
	"net"
	"net/url"
	"os"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/capacity"
	"github.com/qubesight/control-plane/internal/worker"
)

// Settings > Benchmark: the "current environment" assessment. If the recommendation says only "what is needed for the target" the user has to work out the difference from what they have;
// this file collects the current environment (worker replica count and CPU/RAM limits, ClickHouse, Vector, Redpanda, the machine), computes how many events/s the pipeline can carry as it is
// (and which layer is the bottleneck) and lists per component which component's CPU/RAM or replica count must be increased to reach the target.
//
// The sources of the "now" values: for the worker the cgroup limit the worker read during the measurement (if none the .env limit), for ClickHouse/Vector/Redpanda the limits in .env
// (docker-compose.yml passes them to the control-plane as LIMIT_*; they are absent on non-compose installations and appear "unknown"), for the replica count the service name's DNS record
// (compose returns an address for each replica of the scaled service), for the machine the value read in the measurement (if none the machine the control-plane itself sees).

var (
	// Replaceable in tests: DNS resolution and the control-plane's own machine information.
	benchLookupHost = func(ctx context.Context, host string) ([]string, error) {
		return net.DefaultResolver.LookupHost(ctx, host)
	}
	benchOwnHost = func() (int, float64) {
		return runtime.NumCPU(), math.Round(float64(worker.HostMemoryBytes())/(1<<30)*10) / 10
	}
)

var composeSizeRe = regexp.MustCompile(`^([0-9]+(?:\.[0-9]+)?)\s*([kKmMgGtT])[bB]?$`)

// parseComposeGiB: a compose memory value ("12G", "512M", "2T") -> GiB; 0 if it cannot be parsed.
func parseComposeGiB(v string) float64 {
	m := composeSizeRe.FindStringSubmatch(strings.TrimSpace(v))
	if m == nil {
		return 0
	}
	n, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		return 0
	}
	switch strings.ToLower(m[2]) {
	case "t":
		return n * 1024
	case "g":
		return n
	case "m":
		return n / 1024
	default: // k
		return n / (1024 * 1024)
	}
}

// parseComposeCPUs: a compose CPU value ("1.5") -> cores; 0 if it cannot be parsed.
func parseComposeCPUs(v string) float64 {
	f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
	if err != nil || f <= 0 || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0
	}
	return f
}

func round2f(x float64) float64 { return math.Round(x*100) / 100 }

// serviceReplicas: the number of distinct IPv4 addresses in the service name's DNS record (the running replica count in compose); 1 ("assumed") if it cannot be resolved or an IP was given.
func serviceReplicas(host string) (int, string) {
	host = strings.TrimSpace(host)
	if host == "" || net.ParseIP(host) != nil {
		return 1, "assumed"
	}
	// So that the page is not held up by DNS: the resolution waits at most 2 s (the recommendation is computed at every page open and target change).
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	addrs, err := benchLookupHost(ctx, host)
	if err != nil || len(addrs) == 0 {
		return 1, "assumed"
	}
	v4, all := map[string]bool{}, map[string]bool{}
	for _, a := range addrs {
		all[a] = true
		if ip := net.ParseIP(a); ip != nil && ip.To4() != nil {
			v4[a] = true
		}
	}
	if len(v4) > 0 {
		return len(v4), "dns"
	}
	return len(all), "dns"
}

// benchNow is the current environment's resources per component (0 = unknown); the Src fields say where the value came from.
type benchNow struct {
	WorkerReplicas  int
	ReplicasSrc     string
	WorkerCPU       float64
	WorkerGiB       float64
	WorkerSrc       string
	CHCPU           float64
	CHGiB           float64
	CHSrc           string
	CHDiskFree      float64 // bayt
	VectorInstances int
	VectorCPU       float64
	VectorGiB       float64
	VectorSrc       string
	RedpandaCPU     float64
	RedpandaGiB     float64
	RedpandaSrc     string
	HostCPUs        int
	HostGiB         float64
	HostSrc         string
}

func latestEnvironment(runs []worker.BenchStatus) *worker.BenchEnvironment {
	for _, r := range runs {
		if r.Environment != nil {
			return r.Environment
		}
	}
	return nil
}

func envLimit(component string) (cpu, gib float64) {
	return parseComposeCPUs(os.Getenv("LIMIT_" + component + "_CPUS")), parseComposeGiB(os.Getenv("LIMIT_" + component + "_MEMORY"))
}

// currentNow collects the current environment from the environment information of past runs and the LIMIT_* variables.
func currentNow(runs []worker.BenchStatus) benchNow {
	env := latestEnvironment(runs)
	var n benchNow

	if u, err := url.Parse(os.Getenv("WORKER_URL")); err == nil {
		n.WorkerReplicas, n.ReplicasSrc = serviceReplicas(u.Hostname())
	} else {
		n.WorkerReplicas, n.ReplicasSrc = 1, "assumed"
	}

	// Worker: the real cgroup limit read in the measurement; if none the .env limit.
	cfgCPU, cfgGiB := envLimit("WORKER")
	switch {
	case env != nil && (env.WorkerCPULimit > 0 || env.WorkerMemoryLimit > 0):
		n.WorkerCPU, n.WorkerGiB, n.WorkerSrc = env.WorkerCPULimit, float64(env.WorkerMemoryLimit)/(1<<30), "benchmark"
		if n.WorkerCPU <= 0 {
			n.WorkerCPU = cfgCPU
		}
		if n.WorkerGiB <= 0 {
			n.WorkerGiB = cfgGiB
		}
	case cfgCPU > 0 || cfgGiB > 0:
		n.WorkerCPU, n.WorkerGiB, n.WorkerSrc = cfgCPU, cfgGiB, "env"
	}

	// ClickHouse: the .env limit; if none the values ClickHouse saw in the measurement (the CPU may be the machine total).
	if cpu, gib := envLimit("CLICKHOUSE"); cpu > 0 || gib > 0 {
		n.CHCPU, n.CHGiB, n.CHSrc = cpu, gib, "env"
	} else if env != nil && (env.ClickHouseCPUs > 0 || env.ClickHouseMemoryBytes > 0) {
		n.CHCPU, n.CHGiB, n.CHSrc = float64(env.ClickHouseCPUs), float64(env.ClickHouseMemoryBytes)/(1<<30), "benchmark"
	}
	if env != nil {
		n.CHDiskFree = float64(env.DiskFreeBytes)
	}

	// Vector and Redpanda: only the .env limits (compose); the instance count from DNS.
	if cpu, gib := envLimit("VECTOR"); cpu > 0 || gib > 0 {
		n.VectorCPU, n.VectorGiB, n.VectorSrc = cpu, gib, "env"
		n.VectorInstances, _ = serviceReplicas("vector")
	}
	if cpu, gib := envLimit("REDPANDA"); cpu > 0 || gib > 0 {
		n.RedpandaCPU, n.RedpandaGiB, n.RedpandaSrc = cpu, gib, "env"
	}

	// Machine: what the worker saw in the measurement; if none the control-plane's own machine.
	if env != nil && env.NumCPU > 0 {
		n.HostCPUs, n.HostGiB, n.HostSrc = env.NumCPU, math.Round(float64(env.HostMemoryBytes)/(1<<30)*10)/10, "benchmark"
	}
	if n.HostSrc == "" || n.HostGiB <= 0 {
		cpus, gib := benchOwnHost()
		if n.HostSrc == "" {
			n.HostCPUs, n.HostSrc = cpus, "control-plane"
		}
		if n.HostGiB <= 0 {
			n.HostGiB = gib
		}
	}
	return n
}

// benchCurrent is the pipeline's capacity as it is.
type benchCurrent struct {
	WorkerReplicas  int     `json:"worker_replicas"`
	WorkerEPS       float64 `json:"worker_eps"` // the current capacity of the worker layer (measurement x pipeline coefficient x replicas; with many replicas by the model's efficiency); 0: no measurement
	VectorInstances int     `json:"vector_instances"`
	VectorEPS       float64 `json:"vector_eps"`   // the estimated capacity of the Vector layer on the syslog path (0: not applicable/unknown)
	PipelineEPS     float64 `json:"pipeline_eps"` // en dar katman; 0: bilinmiyor
	Bottleneck      string  `json:"bottleneck"`   // worker | vector | "" (bilinmiyor)
	HostCPUs        int     `json:"host_cpus"`
	HostMemoryGiB   float64 `json:"host_memory_gib"`
	HostSource      string  `json:"host_source"`
}

// vectorCapacityAt is the estimated parsing capacity of a single Vector instance at the given CPU limit: the model's measured per-core cost (vector_parse_cpu_per_keps) x
// 0.8 (consistent with the ~1,063 lines/s measured at 0.5 CPU; the throttling margin) and the per-instance ceiling (vector_parse_eps).
func vectorCapacityAt(cpu float64) float64 {
	k := capacity.Constants()
	perK := k["vector_parse_cpu_per_keps"].Value
	if perK <= 0 || cpu <= 0 {
		return 0
	}
	return math.Min(k["vector_parse_eps"].Value, 0.8*cpu/perK*1000)
}

func buildCurrent(n benchNow, measured *benchMeasured, path string) benchCurrent {
	c := benchCurrent{WorkerReplicas: n.WorkerReplicas, VectorInstances: n.VectorInstances, HostCPUs: n.HostCPUs, HostMemoryGiB: n.HostGiB, HostSource: n.HostSrc}
	if measured != nil && measured.EffectiveWorkerEPS > 0 {
		r := n.WorkerReplicas
		if r < 1 {
			r = 1
		}
		c.WorkerEPS = measured.EffectiveWorkerEPS
		if r > 1 {
			c.WorkerEPS = measured.EffectiveWorkerEPS * float64(r) * capacity.Constants()["worker_scale_eff"].Value
		}
		c.WorkerEPS = math.Round(c.WorkerEPS*10) / 10
	}
	if path == capacity.PathSyslog && n.VectorCPU > 0 {
		inst := n.VectorInstances
		if inst < 1 {
			inst = 1
		}
		c.VectorEPS = math.Round(vectorCapacityAt(n.VectorCPU)*float64(inst)*10) / 10
	}
	switch {
	case c.WorkerEPS > 0 && c.VectorEPS > 0 && c.VectorEPS < c.WorkerEPS:
		c.PipelineEPS, c.Bottleneck = c.VectorEPS, "vector"
	case c.WorkerEPS > 0:
		c.PipelineEPS, c.Bottleneck = c.WorkerEPS, "worker"
	}
	return c
}

// benchGap is the now / required comparison for a resource of a component.
type benchGap struct {
	Component string  `json:"component"`     // worker | clickhouse | vector | redpanda | host
	Resource  string  `json:"resource"`      // replicas | cpu | ram | disk
	Unit      string  `json:"unit"`          // count | cores | gib | bytes
	Now       float64 `json:"now"`           // 0: bilinmiyor
	Need      float64 `json:"need"`          // required for the target (recommended)
	Min       float64 `json:"min,omitempty"` // in rows whose minimum is known (machine, Redpanda memory): the minimum
	Status    string  `json:"status"`        // ok | tight (a minimum exists, no recommended; only resources whose minimum is known) | increase | unknown
	Delta     float64 `json:"delta"`         // the amount to increase (required - now); 0 in ok/unknown
	Key       string  `json:"key,omitempty"` // the .env key to change
	Source    string  `json:"source"`        // the source of the "now" value: benchmark | env | dns | assumed | control-plane
}

func makeGap(component, resource, unit, key string, now, need float64, src string) benchGap {
	g := benchGap{Component: component, Resource: resource, Unit: unit, Key: key, Now: now, Need: need, Source: src}
	if unit != "bytes" && unit != "count" {
		g.Now, g.Need = round2f(now), round2f(need)
	}
	switch {
	case now <= 0:
		g.Status = "unknown"
	case now+1e-9 >= need:
		g.Status = "ok"
	default:
		g.Status = "increase"
		g.Delta = need - now
		if unit != "bytes" && unit != "count" {
			g.Delta = round2f(g.Delta)
		}
	}
	return g
}

// benchGaps compares the required values in the plan with the current environment per component. The required values are the same as those in plan.Env (consistent with the ".env values" block).
func benchGaps(plan capacity.Plan, n benchNow) []benchGap {
	need := func(key string, fallback float64, parse func(string) float64) float64 {
		if v := parse(plan.Env[key]); v > 0 {
			return v
		}
		return fallback
	}
	var out []benchGap
	out = append(out,
		makeGap("worker", "replicas", "count", "", float64(n.WorkerReplicas), float64(plan.Worker.Replicas), n.ReplicasSrc),
		makeGap("worker", "cpu", "cores", "WORKER_CPUS", n.WorkerCPU, need("WORKER_CPUS", plan.Worker.CPUEach, parseComposeCPUs), n.WorkerSrc),
		makeGap("worker", "ram", "gib", "WORKER_MEMORY", n.WorkerGiB, need("WORKER_MEMORY", plan.Worker.RAMGiBEach, parseComposeGiB), n.WorkerSrc),
		makeGap("clickhouse", "cpu", "cores", "CLICKHOUSE_CPUS", n.CHCPU, need("CLICKHOUSE_CPUS", plan.ClickHouse.CPURecommended, parseComposeCPUs), n.CHSrc),
		makeGap("clickhouse", "ram", "gib", "CLICKHOUSE_MEMORY", n.CHGiB, need("CLICKHOUSE_MEMORY", plan.ClickHouse.RAMRecommendedGiB, parseComposeGiB), n.CHSrc),
		makeGap("clickhouse", "disk", "bytes", "", n.CHDiskFree, plan.ClickHouse.DiskTotalBytes, "benchmark"),
	)
	if plan.Vector != nil {
		out = append(out,
			makeGap("vector", "replicas", "count", "", float64(n.VectorInstances), float64(plan.Vector.Instances), "dns"),
			makeGap("vector", "cpu", "cores", "VECTOR_CPUS", n.VectorCPU, need("VECTOR_CPUS", plan.Vector.CPULimitEach, parseComposeCPUs), n.VectorSrc),
			makeGap("vector", "ram", "gib", "VECTOR_MEMORY", n.VectorGiB, need("VECTOR_MEMORY", plan.Vector.RAMGiBEach, parseComposeGiB), n.VectorSrc),
		)
	}
	// Resources whose minimum is known: ok if the recommended is met, tight if only the minimum is met (a warning; increasing is not mandatory), increase if the minimum is not met either.
	// The minimum of Redpanda memory is 1 GiB per core (measured: 13.6 thousand events/s with --memory 1G); the model's 2 GiB is recommended for the page cache.
	withMin := func(g benchGap, min float64) benchGap {
		g.Min = round2f(min)
		if g.Status == "increase" && g.Now+1e-9 >= min {
			g.Status, g.Delta = "tight", round2f(g.Need-g.Now)
		}
		return g
	}
	out = append(out,
		makeGap("redpanda", "cpu", "cores", "REDPANDA_SMP", n.RedpandaCPU, float64(plan.Redpanda.SMP), n.RedpandaSrc),
		withMin(makeGap("redpanda", "ram", "gib", "REDPANDA_MEMORY", n.RedpandaGiB, plan.Redpanda.RAMGiB, n.RedpandaSrc), float64(plan.Redpanda.SMP)),
		// Machine total (a single-machine installation).
		withMin(makeGap("host", "cpu", "cores", "", float64(n.HostCPUs), plan.HostTotal.CPU, n.HostSrc), plan.HostMin.CPU),
		withMin(makeGap("host", "ram", "gib", "", n.HostGiB, plan.HostTotal.RAMGiB, n.HostSrc), plan.HostMin.RAMGiB),
	)
	// Rows whose replica count is unknown (0) (e.g. Vector outside compose) stay "unknown"; rows with a zero requirement (need <= 0) are not kept in the list.
	filtered := out[:0]
	for _, g := range out {
		if g.Need > 0 {
			filtered = append(filtered, g)
		}
	}
	return filtered
}
