// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package capacity computes the ingest pipeline's resource plan (Vector, worker, Redpanda, ClickHouse: CPU, RAM, disk) from the target event rate (TPS).
//
// The coefficients are in model.json (from the server measurements in docs/PERFORMANCE.md; the status of each is written as "measured", "observed" or "assumed") and
// scripts/loadtest/sizing.py reads the SAME file. The algorithm is written in both languages; parity is verified with testdata/golden.json
// (if you change it, run `python3 scripts/loadtest/sizing.py --write-golden`). The setup wizard (expected TPS -> recommended environment) and
// Settings -> Benchmark (measured TPS -> required replicas/resources) use the same computation.
package capacity

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
)

//go:embed model.json
var modelJSON []byte

// Const is the value of a coefficient and where it comes from.
type Const struct {
	Value  float64 `json:"value"`
	Status string  `json:"status"`
	Note   string  `json:"note"`
}

type model struct {
	Headroom             float64          `json:"headroom"`
	SyslogVectorCPULimit float64          `json:"syslog_vector_cpu_limit"`
	Constants            map[string]Const `json:"constants"`
}

var m = mustLoad()

func mustLoad() model {
	var out model
	if err := json.Unmarshal(modelJSON, &out); err != nil {
		panic(fmt.Sprintf("capacity: model.json okunamadı: %v", err))
	}
	return out
}

// Constants returns the coefficients (so the UI can show "where does this number come from").
func Constants() map[string]Const {
	cp := make(map[string]Const, len(m.Constants))
	for k, v := range m.Constants {
		cp[k] = v
	}
	return cp
}

// DefaultHeadroom is the default margin that plans to run at 70% of capacity.
func DefaultHeadroom() float64 { return m.Headroom }

func c(name string) float64 {
	v, ok := m.Constants[name]
	if !ok {
		panic("capacity: bilinmeyen katsayı " + name)
	}
	return v.Value
}

// Paths and SQL mixes.
const (
	PathSyslog = "syslog" // Guardium/syslog -> Vector (parses) -> Kafka
	PathKafka  = "kafka"  // Filebeat, Event Hub, Kinesis, direct Kafka (no Vector)

	MixSimple = "simple" // short SQL (the mix in the measurement)
	MixHeavy  = "heavy"  // long ORM queries, bulk INSERTs, large IN lists, T-SQL
)

// Confidence levels.
const (
	ConfidenceMeasured     = "measured"      // the rate is within the range a lab-measured configuration sustains
	ConfidenceExtrapolated = "extrapolated"  // beyond the measured range: linear extrapolation
	ConfidenceMeasuredHere = "measured_here" // the worker ceiling was measured in this environment with the in-product benchmark
)

// Input is the input of the computation; zero values select the default.
type Input struct {
	EPS      float64 `json:"eps"`
	Path     string  `json:"path"`
	SQLMix   string  `json:"sql_mix"`
	Headroom float64 `json:"headroom"` // 0 -> default (0.30)
	// EventBytes is the average message size in Redpanda (0 -> as measured for the path/mix).
	EventBytes int `json:"event_bytes"`
	// RetentionDays is the number of days to keep in ClickHouse (0 -> 30). BufferHours is the Redpanda buffer (0 -> 24 hours).
	RetentionDays int     `json:"retention_days"`
	BufferHours   float64 `json:"buffer_hours"`
	// Compression: "" -> lz4 on the syslog path (Vector's setting), none on the Kafka path.
	Compression string `json:"compression"`
	// CHBytesPerEvent, QueryCores, QueryRAMGiB, CompressRatio: 0 -> measured/default.
	CHBytesPerEvent float64 `json:"ch_bytes_per_event"`
	QueryCores      float64 `json:"query_cores"`
	QueryRAMGiB     float64 `json:"query_ram_gib"`
	CompressRatio   float64 `json:"compress_ratio"`
	// ColdYears: years kept in the archive (locked store) (0 -> 5); for the archive size plan.
	ColdYears int `json:"cold_years"`
	// If MeasuredWorkerEPS > 0, it is used as the per-worker ceiling (the value Settings -> Benchmark measured in this environment).
	MeasuredWorkerEPS float64 `json:"measured_worker_eps"`
}

// WorkerPlan is the worker replicas and topic partitions.
type WorkerPlan struct {
	Replicas     int     `json:"replicas"`
	CPUEach      float64 `json:"cpu_each"`
	RAMGiBEach   float64 `json:"ram_gib_each"`
	Partitions   int     `json:"partitions"`
	CapacityEPS  float64 `json:"capacity_eps"`
	PerWorkerEPS float64 `json:"per_worker_eps"`
}

// VectorPlan is the Vector instances on the syslog path.
type VectorPlan struct {
	Instances    int     `json:"instances"`
	CPULimitEach float64 `json:"cpu_limit_each"`
	CPUUsage     float64 `json:"cpu_usage"`
	CPUReserve   float64 `json:"cpu_reserve"`
	RAMGiBEach   float64 `json:"ram_gib_each"`
	RawIntakeCPU float64 `json:"raw_intake_cpu"`
}

// ClickHousePlan is ClickHouse's ingest requirement (minimum) and the resources recommended including the query share.
type ClickHousePlan struct {
	CPUIngestAvg      float64 `json:"cpu_ingest_avg"`
	CPUIngestPeak     float64 `json:"cpu_ingest_peak"`
	CPUMin            float64 `json:"cpu_min"`
	CPURecommended    float64 `json:"cpu_recommended"`
	RAMIngestGiB      float64 `json:"ram_ingest_gib"`
	RAMMinGiB         float64 `json:"ram_min_gib"`
	RAMRecommendedGiB float64 `json:"ram_recommended_gib"`
	DiskPerDayBytes   float64 `json:"disk_per_day_bytes"`
	DiskTotalBytes    float64 `json:"disk_total_bytes"`
	BytesPerEvent     float64 `json:"bytes_per_event"`
	RetentionDays     int     `json:"retention_days"`
}

// RedpandaPlan is the Kafka side.
type RedpandaPlan struct {
	CPU           float64 `json:"cpu"`
	CPUAvg        float64 `json:"cpu_avg"`
	SMP           int     `json:"smp"`
	RAMGiB        float64 `json:"ram_gib"`
	BytesPerEvent float64 `json:"bytes_per_event"`
	BufferHours   float64 `json:"buffer_hours"`
	BufferBytes   float64 `json:"buffer_bytes"`
	PerDayBytes   float64 `json:"per_day_bytes"`
	Compression   string  `json:"compression"`
	EventBytes    int     `json:"event_bytes"`
}

// Sizing is a host's total CPU/RAM requirement.
type Sizing struct {
	CPU    float64 `json:"cpu"`
	RAMGiB float64 `json:"ram_gib"`
}

// ArchivePlan is the disk plan of the product-managed archive (locked MinIO; on the witness node or on a single server) (2.0.140). The formula is the same as clusternode.EstimateArchive:
// daily files EPS*86400*b*365*years, blocks EPS*86400*b*1.45*33, manifests 0.5 GiB/year, all *1.2 + 10 GiB.
type ArchivePlan struct {
	ColdYears     int     `json:"cold_years"`
	BytesPerRow   float64 `json:"bytes_per_row"`
	PerDayBytes   float64 `json:"per_day_bytes"`
	YearBytes     float64 `json:"year_bytes"`
	TotalBytes    float64 `json:"total_bytes"`
	WitnessFactor float64 `json:"witness_vs_node_factor"` // the witness's disk requirement / the activity disk of one data node
}

// Plan is the resource plan for the target rate.
type Plan struct {
	EPS         float64        `json:"eps"`
	Path        string         `json:"path"`
	SQLMix      string         `json:"sql_mix"`
	Headroom    float64        `json:"headroom"`
	CapacityEPS float64        `json:"capacity_eps"`
	Confidence  string         `json:"confidence"`
	Worker      WorkerPlan     `json:"worker"`
	Vector      *VectorPlan    `json:"vector,omitempty"`
	ClickHouse  ClickHousePlan `json:"clickhouse"`
	Redpanda    RedpandaPlan   `json:"redpanda"`
	Archive     ArchivePlan    `json:"archive"`
	HostMin     Sizing         `json:"host_min"`
	HostTotal   Sizing         `json:"host_total"`
	// Env is the recommended values that have an equivalent in the compose .env (WORKER_CPUS, WORKER_MEMORY, CLICKHOUSE_CPUS, CLICKHOUSE_MEMORY, VECTOR_CPUS, VECTOR_MEMORY).
	Env map[string]string `json:"env"`
}

func ceilTo(x, step float64) float64 { return math.Ceil(x/step-1e-9) * step }

// roundTo reproduces Python's round(x, n) behavior (correct rounding over the exact decimal expansion of the binary value): it gives the same numbers as sizing.py.
func roundTo(x float64, digits int) float64 {
	f, err := strconv.ParseFloat(strconv.FormatFloat(x, 'f', digits, 64), 64)
	if err != nil {
		return x
	}
	return f
}

func round2(x float64) float64 { return roundTo(x, 2) }

func round1(x float64) float64 { return roundTo(x, 1) }

// workerPlan: the required worker replicas, topic partitions and planned capacity. perWorker is the measured reference value if 0.
func workerPlan(eps, headroom float64, heavy bool, perWorker float64) (int, int, float64, float64) {
	if perWorker <= 0 {
		perWorker = c("worker_eps")
		if heavy {
			perWorker = c("worker_eps_heavy")
		}
	}
	required := eps / (1 - headroom)
	if required <= perWorker {
		return 1, 1, perWorker, perWorker
	}
	eff := c("worker_scale_eff")
	n := int(math.Ceil(required / (perWorker * eff)))
	partitions := int(ceilTo(float64(2*n), 2))
	if partitions < 4 {
		partitions = 4
	}
	return n, partitions, float64(n) * perWorker * eff, perWorker
}

// Recommend computes the resource plan for the input.
func Recommend(in Input) Plan {
	path := in.Path
	if path != PathKafka {
		path = PathSyslog
	}
	heavy := in.SQLMix == MixHeavy
	mix := MixSimple
	if heavy {
		mix = MixHeavy
	}
	headroom := in.Headroom
	if headroom <= 0 || headroom >= 0.95 {
		headroom = m.Headroom
	}
	eps := in.EPS
	if eps < 0 {
		eps = 0
	}
	keps := eps / 1000.0
	retentionDays := in.RetentionDays
	if retentionDays <= 0 {
		retentionDays = 30
	}
	bufferHours := in.BufferHours
	if bufferHours <= 0 {
		bufferHours = 24
	}
	compression := strings.ToLower(strings.TrimSpace(in.Compression))
	if compression == "" {
		compression = "none"
		if path == PathSyslog {
			compression = "lz4"
		}
	}
	eventBytes := in.EventBytes
	if eventBytes <= 0 {
		switch {
		case heavy:
			eventBytes = int(c("event_bytes_heavy"))
		case path == PathSyslog:
			eventBytes = int(c("event_bytes_syslog"))
		default:
			eventBytes = int(c("event_bytes"))
		}
	}
	queryCores := in.QueryCores
	if queryCores <= 0 {
		queryCores = c("query_cores")
	}
	queryRAM := in.QueryRAMGiB
	if queryRAM <= 0 {
		queryRAM = c("query_ram_gib")
	}
	chBytes := in.CHBytesPerEvent
	if chBytes <= 0 {
		chBytes = c("ch_bytes_per_event")
		if heavy {
			chBytes = c("ch_bytes_per_event_heavy")
		}
	}
	ratio := in.CompressRatio
	if ratio <= 0 {
		ratio = c("compress_ratio")
	}

	workers, partitions, workerCapacity, perWorker := workerPlan(eps, headroom, heavy, in.MeasuredWorkerEPS)
	workerRAM := c("worker_ram_gib")
	if heavy {
		workerRAM = c("worker_ram_gib_heavy")
	}

	var vec *VectorPlan
	vectorCapacity := 0.0
	if path == PathSyslog {
		n := int(math.Ceil(eps / (c("vector_parse_eps") * (1 - headroom))))
		if n < 1 {
			n = 1
		}
		vec = &VectorPlan{
			Instances:    n,
			CPULimitEach: m.SyslogVectorCPULimit,
			CPUUsage:     round2(c("vector_parse_cpu_per_keps") * keps),
			CPUReserve:   ceilTo(c("vector_parse_cpu_per_keps")*keps/(1-headroom), 0.5),
			RAMGiBEach:   0.25,
			RawIntakeCPU: round2(eps / c("vector_raw_eps_per_cpu")),
		}
		vectorCapacity = float64(n) * c("vector_parse_eps")
	}

	chPerKeps := c("ch_cpu_per_keps")
	if heavy {
		chPerKeps = c("ch_cpu_per_keps_heavy")
	}
	chAvg := c("ch_cpu_base") + chPerKeps*keps
	chPeak := math.Max(1.0, chAvg*c("ch_peak_factor"))
	chRAMIngest := c("ch_ram_base_gib") + c("ch_ram_per_keps")*keps

	rpEvent := float64(eventBytes) * c("rp_overhead")
	if compression != "none" {
		rpEvent /= ratio
	}
	rpAvg := c("rp_cpu_base") + c("rp_cpu_per_keps")*keps
	rpCPU := math.Max(1.0, ceilTo(rpAvg, 1))
	rpSMP := 1
	if keps > 40 {
		rpSMP = int(ceilTo(rpAvg/0.6, 1))
	}

	chDay := eps * 86400.0 * chBytes
	ch := ClickHousePlan{
		CPUIngestAvg:      round2(chAvg),
		CPUIngestPeak:     round2(chPeak),
		CPUMin:            ceilTo(math.Max(2.0, chPeak), 1),
		CPURecommended:    ceilTo(math.Max(2.0, chPeak)+queryCores, 1),
		RAMIngestGiB:      round1(chRAMIngest),
		RAMRecommendedGiB: ceilTo(chRAMIngest+queryRAM, 4),
		DiskPerDayBytes:   chDay,
		DiskTotalBytes:    chDay * float64(retentionDays) * 1.25,
		BytesPerEvent:     chBytes,
		RetentionDays:     retentionDays,
	}
	ch.RAMMinGiB = ceilTo(chRAMIngest, 2)
	rp := RedpandaPlan{
		CPU: rpCPU, CPUAvg: round2(rpAvg), SMP: rpSMP, RAMGiB: 2.0, BytesPerEvent: rpEvent, BufferHours: bufferHours,
		BufferBytes: eps * rpEvent * bufferHours * 3600.0, PerDayBytes: eps * rpEvent * 86400.0, Compression: compression, EventBytes: eventBytes,
	}

	capacity := workerCapacity
	if vectorCapacity > 0 && vectorCapacity < capacity {
		capacity = vectorCapacity
	}
	vecCPU, vecRAM := 0.0, 0.0
	if vec != nil {
		vecCPU = vec.CPUReserve
		vecRAM = float64(vec.Instances) * vec.RAMGiBEach
	}
	cpuEach := c("worker_cpu")
	host := Sizing{
		CPU:    float64(workers)*cpuEach + ch.CPURecommended + rpCPU + vecCPU + c("other_cpu"),
		RAMGiB: float64(workers)*workerRAM + ch.RAMRecommendedGiB + rp.RAMGiB + vecRAM + c("other_ram_gib"),
	}
	hostMin := Sizing{
		CPU:    float64(workers)*cpuEach + ch.CPUMin + rpCPU + vecCPU + c("other_cpu_min"),
		RAMGiB: float64(workers)*workerRAM + ch.RAMMinGiB + 1.0 + vecRAM + c("other_ram_gib_min"),
	}

	measuredMax := c("measured_max_eps")
	if heavy {
		measuredMax = c("measured_max_eps_heavy")
	}
	if path == PathSyslog {
		measuredMax = math.Min(measuredMax, c("vector_parse_eps"))
	}
	confidence := ConfidenceMeasured
	if eps > measuredMax {
		confidence = ConfidenceExtrapolated
	}
	if in.MeasuredWorkerEPS > 0 {
		// The worker ceiling was measured in this environment: only the part it determines (the Kafka path) counts as measured; Vector is still a reference value.
		if path == PathKafka {
			confidence = ConfidenceMeasuredHere
		}
	}

	coldYears := in.ColdYears
	if coldYears <= 0 {
		coldYears = 5
	}
	archRow := c("arch_ratio") * chBytes
	archDay := eps * 86400.0 * archRow
	const gib = 1 << 30
	archTotal := (archDay*365*float64(coldYears)+archDay*c("arch_block_factor")*c("arch_block_days")+c("arch_manifest_gib_year")*gib*float64(coldYears))*c("arch_headroom") + c("arch_base_gib")*gib
	archive := ArchivePlan{ColdYears: coldYears, BytesPerRow: round2(archRow), PerDayBytes: math.Round(archDay), YearBytes: math.Round((archDay*365 + c("arch_manifest_gib_year")*gib) * c("arch_headroom")), TotalBytes: math.Round(archTotal)}
	if ch.DiskTotalBytes > 0 {
		archive.WitnessFactor = round2(archTotal / ch.DiskTotalBytes)
	}
	p := Plan{
		EPS: eps, Path: path, SQLMix: mix, Headroom: headroom, CapacityEPS: capacity, Confidence: confidence,
		Worker:     WorkerPlan{Replicas: workers, CPUEach: cpuEach, RAMGiBEach: workerRAM, Partitions: partitions, CapacityEPS: workerCapacity, PerWorkerEPS: perWorker},
		Vector:     vec,
		ClickHouse: ch, Redpanda: rp, Archive: archive, HostMin: hostMin, HostTotal: host,
	}
	p.Env = envRecommendation(p)
	return p
}

// vectorCPUChoices are the meaningful steps for compose VECTOR_CPUS (anything beyond >= 1.5 CPU gains nothing).
var vectorCPUChoices = []float64{0.5, 1.0, 1.5, 2.0}

// envRecommendation is the plan's compose .env equivalent (only the keys compose reads).
func envRecommendation(p Plan) map[string]string {
	env := map[string]string{
		"WORKER_CPUS":       fmtCPU(p.Worker.CPUEach),
		"WORKER_MEMORY":     fmt.Sprintf("%dG", int(math.Ceil(p.Worker.RAMGiBEach))),
		"CLICKHOUSE_CPUS":   fmtCPU(p.ClickHouse.CPURecommended),
		"CLICKHOUSE_MEMORY": fmt.Sprintf("%dG", int(p.ClickHouse.RAMRecommendedGiB)),
	}
	if p.Vector != nil {
		usage := p.Vector.CPUUsage / float64(p.Vector.Instances) / (1 - p.Headroom)
		pick := vectorCPUChoices[len(vectorCPUChoices)-1]
		for _, v := range vectorCPUChoices {
			if v >= usage-1e-9 {
				pick = v
				break
			}
		}
		env["VECTOR_CPUS"] = fmtCPU(pick)
		env["VECTOR_MEMORY"] = "512M"
	}
	return env
}

func fmtCPU(v float64) string { return fmt.Sprintf("%.1f", v) }

// Spike is the capacity-overrun analysis (backlog, delay, drain).
type Spike struct {
	CapacityEPS        float64  `json:"capacity_eps"`
	SpikeEPS           float64  `json:"spike_eps"`
	SpikeMinutes       float64  `json:"spike_minutes"`
	BacklogEvents      float64  `json:"backlog_events"`
	BacklogBytes       float64  `json:"backlog_bytes"`
	LagSecondsAtEnd    *float64 `json:"lag_seconds_at_end"` // nil: kapasite 0
	DrainSeconds       *float64 `json:"drain_seconds"`      // nil: never (the baseline rate is at or above capacity)
	SustainedExpiryDay *float64 `json:"sustained_expiry_days"`
}

// Overload computes the backlog, the delay and the drain time when the rate exceeds capacity.
func Overload(capacityEPS, baseEPS, spikeEPS, spikeMinutes, rpBytesPerEvent float64, retentionDays float64) Spike {
	growth := math.Max(0, spikeEPS-capacityEPS)
	backlog := growth * spikeMinutes * 60
	s := Spike{CapacityEPS: capacityEPS, SpikeEPS: spikeEPS, SpikeMinutes: spikeMinutes, BacklogEvents: backlog, BacklogBytes: backlog * rpBytesPerEvent}
	if capacityEPS > 0 {
		lag := backlog / capacityEPS
		s.LagSecondsAtEnd = &lag
	}
	if free := capacityEPS - baseEPS; free > 0 {
		d := backlog / free
		s.DrainSeconds = &d
	}
	if spikeEPS > capacityEPS {
		d := retentionDays * capacityEPS / (spikeEPS - capacityEPS)
		s.SustainedExpiryDay = &d
	}
	return s
}
