// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

// Host resources: the control plane side (2.0.139, docs/ALARMS_CLUSTER_SILENCE_AND_HOST.md C1-C5 and AM8-AM12).
//
// Source: the "host_resources" measurement in each node's worker heartbeat (worker_beat.go, host_resources_worker.go). On a node where the path disk "data" cannot be measured, the data disk is read
// from ClickHouse: in a cluster all replicas (clusterAllReplicas(<cluster>, system.disks), getMacro('replica') = node name),
// on a single server the attached ClickHouse. The witness has no worker: the measurement at join time (cluster_nodes.facts) is shown, no alert is produced.
// The forecast (C3) is computed from the host_metrics history. Endpoint: GET /api/v1/assurance/platform/host-resources (AM10; same permission as platform/components).

import (
	"context"

	"fmt"
	"math"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"github.com/qubesight/control-plane/internal/chlimit"
	"github.com/qubesight/control-plane/internal/hostres"
	"github.com/qubesight/control-plane/internal/lifecycle"

	"database/sql"
)

// Node roles (hostNode.Role).
const (
	hostRoleSingle  = "single"
	hostRoleFull    = "full"
	hostRoleWitness = "witness"
)

// Disk source (hostNode.DiskSource).
const (
	hostDiskSourcePaths = "host"       // QUBESIGHT_HOST_PATHS yol diskleri
	hostDiskSourceCH    = "clickhouse" // ClickHouse system.disks fallback
	hostDiskSourceNone  = "none"
)

// witnessFacts is the witness's measurement at join time (no alerts).
type witnessFacts struct {
	CPUs        int        `json:"cpus"`
	MemMB       int        `json:"mem_mb"`
	DiskFreeGB  int        `json:"disk_free_gb"`
	DiskTotalGB int        `json:"disk_total_gb,omitempty"`
	DiskTotalKB int64      `json:"disk_total_kb,omitempty"`
	DiskFreeKB  int64      `json:"disk_free_kb,omitempty"`
	DiskPath    string     `json:"disk_path,omitempty"`
	CheckedAt   *time.Time `json:"checked_at,omitempty"`
}

// hostNode is the resource view of a node.
type hostNode struct {
	Node string `json:"node"` // may be empty on a single server ("this server")
	Role string `json:"role"`
	Self bool   `json:"self"`
	// Measured: there is a measurement in a fresh (3 min) heartbeat. Stale: there is a heartbeat but it is old.
	Measured bool       `json:"measured"`
	BeatAt   *time.Time `json:"beat_at,omitempty"`
	Reason   string     `json:"reason,omitempty"` // if it cannot be measured (e.g. a non-Linux development environment)

	Memory *hostres.Memory `json:"memory,omitempty"`
	CPU    *hostres.CPU    `json:"cpu,omitempty"`
	// CHMemCap: the memory ceiling ClickHouse on this node works with (max_server_memory_usage, bytes; 0 = unknown). Compared with the host's
	// memory by the health_host_memory rule (internal/chlimit): a container limit far below what the host allows.
	CHMemCap uint64 `json:"clickhouse_memory_cap,omitempty"`
	// CHHostMem: the server's memory as ClickHouse sees it (OSMemoryTotal, its own /proc/meminfo; the container limit is CGroupMemoryTotal, a
	// different metric). Known without any mount of the worker, so a node that came by update still has a trustworthy host total (0 = unknown).
	CHHostMem uint64 `json:"clickhouse_host_memory,omitempty"`
	// CHLimit: the container memory limit behind CHMemCap (see localCHMemory; 0 = unknown). The health rule checks the ceiling against it.
	CHLimit uint64         `json:"clickhouse_container_limit,omitempty"`
	Disks   []hostres.Disk `json:"disks"`
	// DataDisk: the disk of the forecast and the main indicator ("data" or "clickhouse"); DiskSource: host | clickhouse | none.
	DataDisk   string `json:"data_disk,omitempty"`
	DiskSource string `json:"disk_source"`
	// HostProc: memory/CPU from the server's /proc (AM8); otherwise the container view applies and the memory/CPU alert is not evaluated.
	HostProc        bool `json:"host_proc"`
	MemCPUEvaluated bool `json:"mem_cpu_evaluated"`
	// MountsMissing (AM9): the server mounts are missing (an installation updated by a GUI patch: compose does not change). A regeneration hint is shown.
	MountsMissing bool     `json:"mounts_missing"`
	PathProblems  []string `json:"path_problems,omitempty"`

	Forecast     *hostres.Forecast `json:"forecast,omitempty"`
	ForecastText *Loc              `json:"forecast_text,omitempty"`
	Guidance     Loc               `json:"guidance"`
	DocsURL      string            `json:"docs_url,omitempty"`
	Witness      *witnessFacts     `json:"witness,omitempty"`
}

// dataDisk is the view's data disk.
func (n hostNode) dataDisk() (hostres.Disk, bool) {
	for _, d := range n.Disks {
		if n.DataDisk != "" && d.Has(n.DataDisk) {
			return d, true
		}
	}
	return hostres.Disk{}, false
}

// hostResourcesView is the endpoint response.
type hostResourcesView struct {
	Nodes         []hostNode `json:"nodes"`
	Cluster       bool       `json:"cluster"`
	Marketplace   string     `json:"marketplace,omitempty"`
	GuardPercent  float64    `json:"guard_percent"`
	GuardEnabled  bool       `json:"guard_enabled"`
	RetentionDays int        `json:"retention_days"`
	// CHScope: the scope of the ClickHouse fallback ("all replicas" / "this node only").
	CHScope   string    `json:"clickhouse_scope,omitempty"`
	CheckedAt time.Time `json:"checked_at"`
}

// node is the node view by name.
func (v *hostResourcesView) node(name string) *hostNode {
	for i := range v.Nodes {
		if v.Nodes[i].Node == name {
			return &v.Nodes[i]
		}
	}
	return nil
}

func marketplaceKind() string {
	switch v := strings.ToLower(strings.TrimSpace(os.Getenv("QUBESIGHT_MARKETPLACE"))); v {
	case "aws", "azure":
		return v
	}
	return ""
}

// hostDocsURL is the documentation page of the growth steps (C4).
func hostDocsURL(marketplace string) string {
	switch marketplace {
	case "aws":
		return "https://qubesight.io/docs/installation/aws/#grow-the-data-volume-later"
	case "azure":
		return "https://qubesight.io/docs/installation/azure/"
	}
	return ""
}

// hostGuidance is what to do depending on the installation (C4). In a cluster the node name is mentioned; if the measurement is of the container limit, "container limit" is said.
func hostGuidance(marketplace string, cluster bool, node string) Loc {
	var g Loc
	switch marketplace {
	case "aws":
		g = L("EBS veri birimini yığın güncellemesiyle (CloudFormation) büyütün", "extend the EBS data volume with a stack update (CloudFormation)")
	case "azure":
		g = L("yönetilen veri diskini büyütün", "extend the managed data disk")
	default:
		g = L("birimi büyütün ya da yer açın; saklama süresi belirleyin (Veri ve Yedekleme → Saklama)", "extend the volume or free space; set a retention period (Data and Backup → Retention)")
	}
	if cluster && node != "" {
		g = L(fmt.Sprintf("%s düğümünde: %s (tahmin düğüm başınadır; çoğaltılan veri iki düğümde de büyür)", node, g.TR),
			fmt.Sprintf("on %s: %s (the forecast is per node; replicated data grows on both)", nodeWordEN(node), g.EN))
	}
	return g
}

// memWhat: what the memory/CPU measurement is ("server" or "container limit").
func memWhat(limited bool) Loc {
	if limited {
		return L("konteyner sınırı", "the container limit")
	}
	return L("sunucu", "the server")
}

func gbStr(b float64) string {
	switch {
	case b >= 100*(1<<30):
		return fmt.Sprintf("%.0f GB", b/(1<<30))
	case b >= 1<<30:
		return fmt.Sprintf("%.1f GB", b/(1<<30))
	}
	return fmt.Sprintf("%.0f MB", b/(1<<20))
}

// forecastText is the forecast sentence (C3).
func forecastText(f hostres.Forecast) Loc {
	switch f.State {
	case hostres.ForecastCollecting:
		return L(fmt.Sprintf("Tahmin için veri toplanıyor: %d / %d gün", f.DaysCollected, f.DaysNeeded),
			fmt.Sprintf("Collecting data for the forecast: %d of %d days", f.DaysCollected, f.DaysNeeded))
	case hostres.ForecastNoGrowth:
		return L("Veri diski son günlerde büyümüyor: dolma tahmini yok", "The data disk has not grown in recent days: no fill-up forecast")
	}
	rate := gbStr(f.GrowthPerDay)
	if f.Fits != nil {
		if *f.Fits {
			return L(fmt.Sprintf("Sığıyor: %d günlük saklama yaklaşık %s ister, %s kullanılabilir (≈ %s/gün)", f.RetentionDays, gbStr(float64(f.NeedBytes)), gbStr(float64(f.AvailBytes)), rate),
				fmt.Sprintf("Fits: a retention of %d days needs about %s, %s available (≈ %s/day)", f.RetentionDays, gbStr(float64(f.NeedBytes)), gbStr(float64(f.AvailBytes)), rate))
		}
		return L(fmt.Sprintf("Sığmıyor: bu hızla (≈ %s/gün) disk yaklaşık %d günlük log tutar; saklama %d gün. Eşiğe %s gün kaldı", rate, f.HoldsDays, f.RetentionDays, daysStr(f.DaysLeft)),
			fmt.Sprintf("Does not fit: at this rate (≈ %s/day) the disk holds about %d days of logs; retention is %d days. %s days to the threshold", rate, f.HoldsDays, f.RetentionDays, daysStr(f.DaysLeft)))
	}
	tr := fmt.Sprintf("Bu hızla yaklaşık %s gün daha log sığar (≈ %s/gün, eşik %%%.0f)", daysStr(f.DaysLeft), rate, f.GuardPercent)
	en := fmt.Sprintf("About %s more days of logs fit at the current rate (≈ %s/day, threshold %.0f%%)", daysStr(f.DaysLeft), rate, f.GuardPercent)
	if f.SuggestRetentionDays > 0 {
		tr += fmt.Sprintf("; sığacak saklama süresi ≈ %d gün ya da diski büyütün", f.SuggestRetentionDays)
		en += fmt.Sprintf("; a retention of ≈ %d days would fit, or extend the disk", f.SuggestRetentionDays)
	}
	return L(tr, en)
}

func daysStr(d *float64) string {
	if d == nil {
		return "-"
	}
	if *d >= 10 {
		return fmt.Sprintf("%.0f", math.Floor(*d))
	}
	return fmt.Sprintf("%.1f", *d)
}

// ---- veri toplama ----

// hostCHCluster: is a cluster named coldClusterName() defined in ClickHouse (5 min cache; only this question is asked of system.clusters, so a query that would fail with
// "Requested cluster ... not found" for a nonexistent cluster is never sent and the ClickHouse log is not polluted). If there is no definition the disk read falls back to the local node.
var hostCHCluster struct {
	sync.Mutex
	name   string
	at     time.Time
	usable bool
}

const hostCHClusterTTL = 5 * time.Minute

// hostCHClusterDecision: the decision from the system.clusters count. If the query failed (err) the cluster is not used and the result is not cached.
func hostCHClusterDecision(n uint64, err error) (usable, cache bool) {
	if err != nil {
		return false, false
	}
	return n >= 1, true
}

func hostCHClusterUsable(ctx context.Context, conn driver.Conn) bool {
	name := coldClusterName()
	hostCHCluster.Lock()
	if hostCHCluster.name == name && time.Since(hostCHCluster.at) < hostCHClusterTTL {
		u := hostCHCluster.usable
		hostCHCluster.Unlock()
		return u
	}
	hostCHCluster.Unlock()
	var n uint64
	err := conn.QueryRow(ctx, `SELECT count() FROM system.clusters WHERE cluster = ?`, name).Scan(&n)
	usable, cache := hostCHClusterDecision(n, err)
	if cache {
		hostCHCluster.Lock()
		hostCHCluster.name, hostCHCluster.at, hostCHCluster.usable = name, time.Now(), usable
		hostCHCluster.Unlock()
	}
	return usable
}

// hostCHDisks reads the ClickHouse data disks per node (fallback). In a cluster all replicas (an unreachable replica is skipped); if the query fails or
// there is no cluster definition, only the attached ClickHouse (written to the self node). The returned scope text is shown on screen.
func hostCHDisks(ctx context.Context, conn driver.Conn, cluster bool, self string) (map[string][]hostres.Disk, string) {
	out := map[string][]hostres.Disk{}
	if conn == nil {
		return out, ""
	}
	type row struct {
		node, name  string
		total, free uint64
	}
	group := func(rows []row) {
		byNode := map[string][]lifecycle.Disk{}
		for _, r := range rows {
			byNode[r.node] = append(byNode[r.node], lifecycle.Disk{Name: r.name, Total: r.total, Free: r.free})
		}
		for n, ds := range byNode {
			ps, err := lifecycle.Pressures(ds)
			if err != nil {
				continue
			}
			for _, p := range ps {
				out[n] = append(out[n], hostres.CHDisk(p.Disks, p.Total, p.Total-p.Used))
			}
		}
	}
	if cluster && hostCHClusterUsable(ctx, conn) {
		q := fmt.Sprintf(`SELECT getMacro('replica'), name, total_space, free_space FROM clusterAllReplicas('%s', system.disks)
			WHERE lower(type) = 'local' AND total_space > 0 SETTINGS skip_unavailable_shards = 1, connect_timeout_with_failover_ms = 3000`, coldClusterName())
		if rows, err := conn.Query(ctx, q); err == nil {
			var rs []row
			for rows.Next() {
				var r row
				if rows.Scan(&r.node, &r.name, &r.total, &r.free) == nil {
					rs = append(rs, r)
				}
			}
			rows.Close()
			if rows.Err() == nil && len(rs) > 0 {
				group(rs)
				return out, "all replicas"
			}
		}
	}
	ds, err := lifecycle.LoadDisks(ctx, conn)
	if err != nil {
		return out, ""
	}
	var rs []row
	for _, d := range ds {
		rs = append(rs, row{node: self, name: d.Name, total: d.Total, free: d.Free})
	}
	group(rs)
	return out, "this node only"
}

// chMemInfo is what ClickHouse says about its own memory: Cap is max_server_memory_usage (what the container limit leaves to it), HostTotal is
// OSMemoryTotal (the server's memory from ClickHouse's own /proc/meminfo; a container limit does not change it).
// Limit is the container memory limit the start wrapper saw (macro qs_memory_limit, 2.0.140; 0 = no wrapper, or no limit).
type chMemInfo struct{ Cap, HostTotal, Limit uint64 }

// hostCHMemory reads the two values per node (cluster: every replica, an unreachable one is skipped; otherwise the connected server, written under
// self). The ceiling is what the container limit leaves to ClickHouse, so a rebuilt node with a small limit shows here.
func hostCHMemory(ctx context.Context, conn driver.Conn, cluster bool, self string) map[string]chMemInfo {
	out := map[string]chMemInfo{}
	if conn == nil {
		return out
	}
	if cluster && hostCHClusterUsable(ctx, conn) {
		perNode := func(from, where, expr string) map[string]uint64 {
			m := map[string]uint64{}
			q := fmt.Sprintf(`SELECT getMacro('replica'), %s FROM clusterAllReplicas('%s', %s) WHERE %s SETTINGS skip_unavailable_shards = 1, connect_timeout_with_failover_ms = 3000`,
				expr, coldClusterName(), from, where)
			if rows, err := conn.Query(ctx, q); err == nil {
				for rows.Next() {
					var node string
					var v uint64
					if rows.Scan(&node, &v) == nil && v > 0 {
						m[node] = v
					}
				}
				rows.Close()
			}
			return m
		}
		caps := perNode("system.server_settings", "name = 'max_server_memory_usage'", "toUInt64OrZero(value)")
		totals := perNode("system.asynchronous_metrics", "metric = 'OSMemoryTotal'", "toUInt64(value)")
		limits := perNode("system.macros", "macro = 'qs_memory_limit'", "toUInt64OrZero(substitution)")
		for n, c := range caps {
			out[n] = chMemInfo{Cap: c, HostTotal: totals[n], Limit: limits[n]}
		}
		if len(out) > 0 {
			return out
		}
	}
	c, t, l, err := localCHMemory(ctx, conn)
	if err != nil || c == 0 {
		return out
	}
	out[self] = chMemInfo{Cap: c, HostTotal: t, Limit: l}
	return out
}

// localCHMemory reads the two values from the connected ClickHouse. The total may be missing right after a start (0 = unknown, no finding).
//
// limit is the container limit behind the ceiling: what the start wrapper recorded (system.macros qs_memory_limit); without the wrapper (an install
// that was never given the 2.0.140 compose file) the CLICKHOUSE_MEMORY value this process was started with (LIMIT_CLICKHOUSE_MEMORY), 0 when unknown.
func localCHMemory(ctx context.Context, conn driver.Conn) (capBytes, hostTotal, limit uint64, err error) {
	const capQ = `SELECT toUInt64OrZero(value) FROM system.server_settings WHERE name = 'max_server_memory_usage'`
	const totalQ = `SELECT toUInt64(value) FROM system.asynchronous_metrics WHERE metric = 'OSMemoryTotal'`
	const limitQ = `SELECT toUInt64OrZero(substitution) FROM system.macros WHERE macro = 'qs_memory_limit'`
	if err = conn.QueryRow(ctx, capQ).Scan(&capBytes); err != nil {
		return 0, 0, 0, err
	}
	_ = conn.QueryRow(ctx, totalQ).Scan(&hostTotal)
	if conn.QueryRow(ctx, limitQ).Scan(&limit) != nil || limit == 0 {
		limit, _ = chlimit.ParseBytes(os.Getenv("LIMIT_CLICKHOUSE_MEMORY"))
	}
	return capBytes, hostTotal, limit, nil
}

// fillCHMemory puts the per-node ClickHouse memory facts on the nodes. A single server has one node, whose name may differ from the key the direct read
// used (single = true): it takes the local entry.
func fillCHMemory(nodes []hostNode, mem map[string]chMemInfo, single bool, local string) {
	for i := range nodes {
		if c, ok := mem[nodes[i].Node]; ok {
			nodes[i].CHMemCap, nodes[i].CHHostMem, nodes[i].CHLimit = c.Cap, c.HostTotal, c.Limit
		} else if single && len(nodes) == 1 {
			c := mem[local]
			nodes[i].CHMemCap, nodes[i].CHHostMem, nodes[i].CHLimit = c.Cap, c.HostTotal, c.Limit
		}
	}
}

// freshCHFacts is a node's published ClickHouse facts when they are recent enough to trust (the heartbeat itself and the facts inside it both
// younger than workerBeatStale); nil = unknown.
func freshCHFacts(b workerBeat, now time.Time) *workerCHFacts {
	f := b.CHFacts
	if f == nil || now.Sub(b.At) > workerBeatStale || now.Sub(f.At) > workerBeatStale {
		return nil
	}
	return f
}

// mergeBeatCHMemory makes the memory facts independent of which node evaluates (R10-1): a node's own published facts win over what this control
// plane could read directly, which is only its own ClickHouse. A node with neither stays absent (unknown).
func mergeBeatCHMemory(direct map[string]chMemInfo, latest map[string]workerBeat, now time.Time) map[string]chMemInfo {
	out := map[string]chMemInfo{}
	for k, v := range direct {
		out[k] = v
	}
	for name, b := range latest {
		if f := freshCHFacts(b, now); f != nil && f.MemCap > 0 {
			out[name] = chMemInfo{Cap: f.MemCap, HostTotal: f.HostTotal, Limit: f.MemLimit}
		}
	}
	return out
}

// mergeBeatCHDisks adds the ClickHouse disks other nodes published, for nodes this control plane could not read (no cluster definition: it reads only
// its own ClickHouse). What was read directly stays.
func mergeBeatCHDisks(ch map[string][]hostres.Disk, latest map[string]workerBeat, now time.Time) {
	for name, b := range latest {
		if len(ch[name]) > 0 {
			continue
		}
		if f := freshCHFacts(b, now); f != nil && len(f.Disks) > 0 {
			ch[name] = f.Disks
		}
	}
}

// hostLocalNode: the node the attached ClickHouse's disks are written to. It is the responding node's name when known; when unknown, the owner of measurements with an empty name.
func hostLocalNode(self, fallback string) string {
	if strings.TrimSpace(self) != "" {
		return strings.TrimSpace(self)
	}
	return fallback
}

// latestBeats is the freshest heartbeat per node (key: node name; a heartbeat with an empty name is written under the name "fallback").
func latestBeats(beats []workerBeat, fallback string) map[string]workerBeat {
	out := map[string]workerBeat{}
	for _, b := range beats {
		n := strings.TrimSpace(b.Node)
		if n == "" {
			n = fallback
		}
		cur, ok := out[n]
		// A heartbeat that carries a measurement is preferred over a record of the same freshness without one (an old version).
		if !ok || b.At.After(cur.At) || (b.HostResources != nil && cur.HostResources == nil && !b.At.Before(cur.At.Add(-workerBeatStale))) {
			out[n] = b
		}
	}
	return out
}

// buildHostNode builds a node's view from the heartbeat and the ClickHouse disks.
func buildHostNode(name, role string, beat *workerBeat, chDisks []hostres.Disk, now time.Time) hostNode {
	n := hostNode{Node: name, Role: role, Disks: []hostres.Disk{}, DiskSource: hostDiskSourceNone}
	if role == hostRoleWitness {
		return n
	}
	var snap *hostres.Snapshot
	if beat != nil {
		at := beat.At
		n.BeatAt = &at
		if now.Sub(beat.At) <= workerBeatStale && beat.HostResources != nil {
			snap = beat.HostResources
		}
	}
	if snap != nil && snap.Available {
		n.Measured = true
		n.Memory, n.CPU = snap.Memory, snap.CPU
		n.HostProc = snap.HostProc
		n.MemCPUEvaluated = snap.HostProc
		n.PathProblems = snap.PathProblems
		n.Disks = append(n.Disks, snap.Disks...)
		n.MountsMissing = !snap.ProcConfigured && !snap.PathsConfigured
	} else if snap != nil {
		n.Reason = snap.Reason
	}
	if snap != nil {
		if _, ok := snap.DataDisk(); ok {
			n.DataDisk, n.DiskSource = hostres.DataDisk, hostDiskSourcePaths
		}
	}
	if n.DataDisk == "" && len(chDisks) > 0 {
		n.Disks = append(n.Disks, chDisks...)
		n.DataDisk, n.DiskSource = hostres.CHDataDiskName, hostDiskSourceCH
		if _, ok := n.dataDisk(); !ok { // the only file system that does not contain the "default" disk
			n.DataDisk = chDisks[0].Name
		}
	} else if n.DataDisk == "" && len(n.Disks) > 0 {
		n.DiskSource = hostDiskSourcePaths
	}
	hostres.SortDisks(n.Disks)
	return n
}

// hostResources builds the view of all nodes. withForecast: the forecast is computed from host_metrics.
func (a *Assurance) hostResources(ctx context.Context, withForecast bool) hostResourcesView {
	now := time.Now().UTC()
	v := hostResourcesView{Nodes: []hostNode{}, Marketplace: marketplaceKind(), CheckedAt: now}
	db := a.pg()
	var spec *clusterSpec
	if db != nil {
		if sp, ok, err := loadClusterSpec(ctx, db); err == nil && ok {
			spec = sp
		}
	}
	v.Cluster = spec != nil
	self := selfNodeName()
	fallback := self
	if src := clusterSourceNode(spec); src != "" {
		fallback = src
	}
	var beats []workerBeat
	if db != nil {
		beats, _ = readWorkerBeats(ctx, db)
	}
	latest := latestBeats(beats, fallback)
	var conn driver.Conn
	if a.GM != nil && a.GM.Repo != nil {
		conn = a.GM.Repo.Conn
	}
	// The attached ClickHouse belongs to this node: in an unreplicated installation the disks are written to the responding node (not to the source node).
	ch, scope := hostCHDisks(ctx, conn, spec != nil, hostLocalNode(self, fallback))
	v.CHScope = scope
	mergeBeatCHDisks(ch, latest, now)
	if spec != nil {
		a.addClusterHostNodes(ctx, &v, spec, latest, ch, self, now)
	} else {
		// Single server: the freshest heartbeat (not the old record of a recreated container).
		var best *workerBeat
		for _, b := range latest {
			b := b
			if best == nil || b.At.After(best.At) {
				best = &b
			}
		}
		name := fallback
		if best != nil && strings.TrimSpace(best.Node) != "" {
			name = strings.TrimSpace(best.Node)
		}
		n := buildHostNode(name, hostRoleSingle, best, ch[hostLocalNode(self, fallback)], now)
		n.Self = true
		v.Nodes = append(v.Nodes, n)
	}
	fillCHMemory(v.Nodes, mergeBeatCHMemory(hostCHMemory(ctx, conn, spec != nil, hostLocalNode(self, fallback)), latest, now), spec == nil, hostLocalNode(self, fallback))
	var cfg lifecycle.Config
	if a.Lifecycle != nil {
		cfg = a.Lifecycle.Config(ctx)
	} else {
		cfg = lifecycle.Default()
	}
	v.GuardEnabled = cfg.DiskGuard.Enabled
	v.GuardPercent = hostres.DefaultGuardPercent
	if cfg.DiskGuard.Enabled {
		v.GuardPercent = float64(cfg.DiskGuard.ThresholdPercent)
	}
	v.RetentionDays = cfg.RetentionDays
	var logBytes uint64
	if withForecast && conn != nil {
		logBytes = managedLogBytes(ctx, conn)
	}
	for i := range v.Nodes {
		n := &v.Nodes[i]
		if n.Role == hostRoleWitness {
			// Witness (2.0.140): live disk indicator + forecast (from daily samples); the memory/CPU alert is off.
			n.Guidance = L("tanık düğümün diskini büyütün ya da arşivin saklama süresini kısaltın", "enlarge the witness disk or shorten the archive retention")
			if withForecast {
				if d, ok := n.dataDisk(); ok {
					f := hostres.Compute(hostres.ForecastInput{Days: witnessUsageDays(ctx, db, n.Node, now), Total: d.Total, Used: d.Used(), GuardPercent: v.GuardPercent})
					txt := forecastText(f)
					n.Forecast, n.ForecastText = &f, &txt
				}
			}
			continue
		}
		n.Guidance = hostGuidance(v.Marketplace, v.Cluster, n.Node)
		n.DocsURL = hostDocsURL(v.Marketplace)
		if !withForecast || conn == nil {
			continue
		}
		d, ok := n.dataDisk()
		if !ok {
			continue
		}
		days, err := loadDailyUsage(ctx, conn, metricsNodeKeys(n.Node, fallback), n.DataDisk, now)
		if err != nil {
			continue
		}
		f := hostres.Compute(hostres.ForecastInput{Days: days, Total: d.Total, Used: d.Used(), GuardPercent: v.GuardPercent, RetentionDays: v.RetentionDays, LogBytes: logBytes})
		txt := forecastText(f)
		n.Forecast, n.ForecastText = &f, &txt
	}
	return v
}

// metricsNodeKeys: the node's names in host_metrics (the containers of the first installed node may write an empty name).
func metricsNodeKeys(node, fallback string) []string {
	if node == fallback && node != "" {
		return []string{node, ""}
	}
	return []string{node}
}

// managedLogBytes: the active bytes, in the attached ClickHouse, of the log tables managed by retention (in a cluster the tables are replicated: the same on every node).
func managedLogBytes(ctx context.Context, conn driver.Conn) uint64 {
	names := make([]string, 0, len(lifecycle.ManagedTables))
	for _, t := range lifecycle.ManagedTables {
		names = append(names, t.Name)
	}
	var b uint64
	if err := conn.QueryRow(ctx, `SELECT sum(bytes_on_disk) FROM system.parts WHERE active AND database = currentDatabase() AND table IN (?)`, names).Scan(&b); err != nil {
		return 0
	}
	return b
}

// loadDailyUsage is the first and last used bytes of the data disk over full days (excluding today, UTC).
func loadDailyUsage(ctx context.Context, conn driver.Conn, nodes []string, disk string, now time.Time) ([]hostres.DayUsage, error) {
	today := now.UTC().Truncate(24 * time.Hour)
	rows, err := conn.Query(ctx, `SELECT toDate(ts) AS d, toUInt64(argMin(disk_total - disk_free, ts)), toUInt64(argMax(disk_total - disk_free, ts)) FROM host_metrics
		WHERE node IN (?) AND disk_name = ? AND ts >= ? AND ts < ? GROUP BY d ORDER BY d`, nodes, disk, today.AddDate(0, 0, -(hostres.ForecastWindowDays+1)), today)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []hostres.DayUsage
	for rows.Next() {
		var d hostres.DayUsage
		if err := rows.Scan(&d.Day, &d.First, &d.Last); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// loadMemSamples are the memory measurements of the last "minutes" minutes (per node).
func loadMemSamples(ctx context.Context, conn driver.Conn, minutes int, now time.Time) (map[string][]hostres.MemSample, error) {
	rows, err := conn.Query(ctx, `SELECT node, ts, max(mem_used_pct) FROM host_metrics WHERE ts >= ? GROUP BY node, ts`, now.UTC().Add(-time.Duration(minutes+1)*time.Minute))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]hostres.MemSample{}
	for rows.Next() {
		var node string
		var at time.Time
		var v float32
		if err := rows.Scan(&node, &at, &v); err != nil {
			return nil, err
		}
		out[node] = append(out[node], hostres.MemSample{At: at, UsedPercent: float64(v)})
	}
	return out, rows.Err()
}

// ---- endpoint ----

// handleHostResources: GET /api/v1/assurance/platform/host-resources (AM10).
func (a *Assurance) handleHostResources(w http.ResponseWriter, r *http.Request) {
	if _, ok := requireRole(w, r, alertReaderRoles...); !ok {
		return
	}
	if a.pg() == nil {
		writeErrorLoc(w, http.StatusServiceUnavailable, L("Ayar veritabanına (PostgreSQL) ulaşılamıyor; sunucu kaynakları okunamadı.",
			"The settings database (PostgreSQL) is not reachable; server resources could not be read."))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	v := a.hostResources(ctx, true)
	sort.SliceStable(v.Nodes, func(i, j int) bool {
		if (v.Nodes[i].Role == hostRoleWitness) != (v.Nodes[j].Role == hostRoleWitness) {
			return v.Nodes[j].Role == hostRoleWitness
		}
		return v.Nodes[i].Node < v.Nodes[j].Node
	})
	writeJSON(w, http.StatusOK, v)
}

// witnessUsageDays: the witness's full-day disk usage (excluding today), oldest to newest.
func witnessUsageDays(ctx context.Context, db *sql.DB, node string, now time.Time) []hostres.DayUsage {
	if db == nil {
		return nil
	}
	rows, err := db.QueryContext(ctx, `SELECT day, first_used, last_used FROM witness_disk_daily WHERE node = $1 AND day < $2::date ORDER BY day`, node, now.UTC().Format("2006-01-02"))
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []hostres.DayUsage
	for rows.Next() {
		var d time.Time
		var first, last int64
		if rows.Scan(&d, &first, &last) == nil && first >= 0 && last >= 0 {
			out = append(out, hostres.DayUsage{Day: d.UTC(), First: uint64(first), Last: uint64(last)})
		}
	}
	return out
}
