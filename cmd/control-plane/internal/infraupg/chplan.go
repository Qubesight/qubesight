// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package infraupg

import (
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// ClickHouse plan: pure decisions. The facts are read by the caller (over SSH for a cluster, with `docker exec` for a single node); this file decides
// what may start, in which order and in which mode, and whether a node that was recreated is healthy. The executors share these functions, so the
// single-node path and the cluster path judge a node by the same rules.

// Block codes of a refusal (nothing is changed on any node). The caller turns them into Turkish and English texts.
const (
	CHBlockUnreachable   = "unreachable"
	CHBlockServerDown    = "server_down"     // ClickHouse does not answer on the node
	CHBlockReadonly      = "readonly"        // a replicated table is read-only or its Keeper session expired
	CHBlockQueueBig      = "queue_big"       // the replication queue is above the limit: wait until it drains
	CHBlockQueueStuck    = "queue_stuck"     // a queue entry fails repeatedly (ee/chheal finding): repair it first
	CHBlockJobRunning    = "job_running"     // backup, cold tier, off-site log copy, lifecycle job
	CHBlockRestore       = "restore_running" // disaster restore in progress
	CHBlockNoImage       = "no_image"
	CHBlockNoRecord      = "no_record" // the release has no signed record for the derived image (nothing can verify it)
	CHBlockLowDisk       = "low_disk"
	CHBlockNoAVX2        = "no_avx2" // the 26.6+ default x86 build needs AVX2
	CHBlockKeeper        = "keeper_unhealthy"
	CHBlockOtherDiff     = "other_diff" // wizard node: other pending changes in the node files
	CHBlockMixedUnknown  = "version_unknown"
	CHBlockNeedConfirm   = "confirm"          // Detail: "downtime" | "no_rollback" | "single_node"
	CHBlockVersionAhead  = "version_ahead"    // the node already runs a newer line than the target
	CHBlockUnsupportedUp = "unsupported_from" // an older line than the vendor's oldest tested upgrade source (no known release date)
	CHBlockFinalQueue    = "final_queue"      // every node is on the target but a replica's queue still holds a stuck entry: the final check of the update did not pass (Detail: count|table|part|source)
)

// CHDetailNewElsewhere is the Detail of a server_down block when another node of the cluster already runs the new version.
const CHDetailNewElsewhere = "new_elsewhere"

// Definition generations of a ClickHouse node (cluster: SpecNode.SvcGen["clickhouse"]; a single server has no record and is judged by the image it runs).
const (
	CHGenOld     = 1 // the definition of 2.0.139/2.0.140 (older line)
	CHGenLine    = 2 // the target line on the vendor image (a node moved by a 2.0.141 build before the derived image existed)
	CHGenDerived = 3 // the target line on the derived image qubesight/log-db (ClickHouseTargetRef)
	// CHGenCurrent is the generation every node ends on.
	CHGenCurrent = CHGenDerived
)

// CHNode is what the caller read from one node.
type CHNode struct {
	Name string
	Gen  int // recorded definition generation (CHGenOld ... CHGenCurrent)
	// ImageCurrent: the node runs the derived target image (the container's image is ClickHouseTargetRef with the signed identity). A node of any recorded generation that does is done;
	// without it a node on the target line is only a node on the vendor image, which the step moves to the derived image (a same-version refresh).
	ImageCurrent bool
	Reachable    bool // SSH (cluster) works / the update service can talk to Docker (single node)
	Server       bool // ClickHouse answers a query
	Version      Version
	// Stopped: ClickHouse does not answer and its container exists, is stopped (exited) and was created from the OLD definition (an image of an older line than the target, not the
	// derived image): what an all-stop run that stopped half-way leaves on the nodes it had stopped and not yet moved. StoppedVersion is the version its image tag names.
	// A node that is down for any other reason (container missing, created from the new image, crashed while running) has neither.
	Stopped        bool
	StoppedVersion Version
	Holder         bool // cluster: the node holds the virtual IP (it is upgraded last in a rolling run and first in an all-stop run)
	// Replication facts (zero on a non-replicated install).
	ReadonlyTables int
	QueueSize      int
	QueueStuck     int // entries that failed repeatedly (ee/chheal.Classify)
	// StuckEntries: the stuck entries of the queue (the first rows of CHQueueStuckSQL); read only when QueueStuck > 0, for the text of the final-queue finding.
	StuckEntries  []CHQueueEntry
	KeeperOK      bool
	KeeperChecked bool // false on a single node without Keeper
	// Host facts.
	ImagePresent   bool
	DiskFreeBytes  uint64
	DiskTotalBytes uint64
	AVX2           bool
	AVX2Known      bool
	// RunningJobs: exclusive jobs found running (backup, cold tier, off-site, lifecycle); RestoreRunning: a disaster restore holds the data.
	RunningJobs    []string
	RestoreRunning bool
	OtherDiff      []string
}

// CHOptions are the knobs of the decision.
type CHOptions struct {
	QueueMax     int    // replication queue entries tolerated before a node is stopped (default 100)
	MinFreeBytes uint64 // free bytes on the data disk (default 2 GiB)
	MinFreePct   int    // and free percent (default 10)
	Target       Version
	// Confirmations the administrator gave: "downtime", "no_rollback" (and "single_node" for a lone node).
	Confirmed map[string]bool
}

// Defaults of CHOptions.
const (
	DefaultQueueMax     = 100
	DefaultMinFreeBytes = 2 << 30
	DefaultMinFreePct   = 10
)

func (o CHOptions) norm() CHOptions {
	if o.QueueMax <= 0 {
		o.QueueMax = DefaultQueueMax
	}
	if o.MinFreeBytes == 0 {
		o.MinFreeBytes = DefaultMinFreeBytes
	}
	if o.MinFreePct == 0 {
		o.MinFreePct = DefaultMinFreePct
	}
	if o.Target == (Version{}) {
		o.Target = ClickHouseTargetVersion()
	}
	return o
}

// Block is one reason the update refuses to start.
type Block struct {
	Node   string
	Code   string
	Detail string
}

// CHPlan is the verdict.
type CHPlan struct {
	OK     bool
	Plan   Plan
	Blocks []Block
	// From is the oldest version found on a node that has to move; To the target. Gap/Mode explain the strategy.
	From, To  Version
	GapMonths int
	// MixedOK: the two lines may run side by side (rolling). When false the plan is an all-stop run.
	MixedOK bool
	// Confirm lists what the administrator must confirm (and has not yet): the preview shows it, the start refuses without it.
	Confirm []string
	// RollbackAck: the run changes the ClickHouse version somewhere, so the "no way back" acknowledgement applies; false for an image-only refresh.
	RollbackAck bool
	// Adopt: nodes that already run the target image but have no recorded generation; the executor records the current generation for them without a restart.
	Adopt []string
	// Refresh: nodes that run exactly the target VERSION and only change the image (the vendor image -> the derived image). The data directory is opened by the same version, so the old
	// image can be put back if the new one fails (no "no way back" confirmation, rollback after the gate).
	Refresh []string
	// Notes are facts for the preview that are not refusals (rollback impossibility, the Keeper image, expected outage).
	Notes []string
	// ResumeUp: the nodes that already run the new version when the plan is the resume of an all-stop run that stopped half-way (Plan.Resume); empty otherwise.
	ResumeUp []string
	// Unfinished: every node is on the target generation but a replica's queue still holds a stuck entry (the final check of the update did not pass); Blocks carries the
	// CHBlockFinalQueue finding of each such node. Only a cluster: a lone server has no peer whose part it could be waiting for.
	Unfinished bool
}

// runsNew: the node answers on the target line and is on the new definition (its generation is recorded, or its container runs the derived image).
func (n CHNode) runsNew(o CHOptions) bool {
	return n.Server && n.Version != (Version{}) && n.Version.Line() == o.Target.Line() && (n.Gen >= CHGenCurrent || n.ImageCurrent)
}

// PlanClickHouse decides from the facts. nodes: every full node in definition order. A node with Gen >= ClickHouseGenCurrent is done.
func PlanClickHouse(nodes []CHNode, o CHOptions) CHPlan {
	o = o.norm()
	p := CHPlan{OK: true, To: o.Target, Plan: Plan{Service: "clickhouse", TargetGen: CHGenCurrent, Order: []string{}, Done: []string{}}}
	block := func(n, code, detail string) {
		p.OK = false
		p.Blocks = append(p.Blocks, Block{Node: n, Code: code, Detail: detail})
	}
	var todo []CHNode
	for _, n := range nodes {
		if n.Gen >= CHGenCurrent {
			p.Plan.Done = append(p.Plan.Done, n.Name)
			continue
		}
		// A node that already runs the derived target image with the generation not recorded: nothing to move, the generation is only recorded (Adopt), no restart.
		if n.ImageCurrent && n.Server && n.Version != (Version{}) && n.Version.Line() == o.Target.Line() {
			p.Plan.Done = append(p.Plan.Done, n.Name)
			p.Adopt = append(p.Adopt, n.Name)
			continue
		}
		todo = append(todo, n)
	}
	if len(todo) == 0 {
		p.Plan.Mode = ModeRolling
		p.finalQueueFindings(nodes)
		return p
	}
	// The resume of an all-stop run that stopped half-way: at least one node runs the new version and another one is stopped on the old definition. Nothing old may be started next
	// to the new version (two lines apart, outside what the vendor supports for replication), so the stopped nodes are moved on to the new version and nothing else is touched. The
	// state is recognised from what the nodes show, not from a record of the earlier run: a record can be stale or missing, the nodes cannot.
	resume := false
	if len(nodes) > 1 {
		var up, stopped []string
		for _, n := range nodes {
			if n.runsNew(o) {
				up = append(up, n.Name)
			}
		}
		for _, n := range todo {
			if n.Reachable && !n.Server && n.Stopped {
				stopped = append(stopped, n.Name)
			}
		}
		if len(up) > 0 && len(stopped) > 0 {
			resume = true
			p.ResumeUp = up
			p.Plan.Resume = true
			p.Plan.Stopped = stopped
			// The nodes that run the new version but have no recorded generation get their gate and their record from this run (Commit), not the silent record of an adoption.
			p.Plan.Verify = nil
			for _, n := range nodes {
				if slices.Contains(up, n.Name) && n.Gen < CHGenCurrent {
					p.Plan.Verify = append(p.Plan.Verify, n.Name)
				}
			}
			p.Adopt = nil
		}
	}
	for _, n := range todo {
		if !n.Reachable {
			block(n.Name, CHBlockUnreachable, "")
			continue
		}
		if !n.Server && !(resume && n.Stopped) {
			// Detail "new_elsewhere": another node runs the new version, so the text warns against starting the old one next to it (and only then).
			detail := ""
			for _, o2 := range nodes {
				if o2.Name != n.Name && o2.runsNew(o) {
					detail = CHDetailNewElsewhere
					break
				}
			}
			block(n.Name, CHBlockServerDown, detail)
		}
		if n.Server && n.Version == (Version{}) {
			block(n.Name, CHBlockMixedUnknown, "")
		}
		if n.Version != (Version{}) && o.Target.Less(Version{n.Version.Major, n.Version.Minor, 0, 0}) {
			block(n.Name, CHBlockVersionAhead, n.Version.String())
		}
		if n.Version != (Version{}) {
			if _, known := chReleases[n.Version.Line()]; !known {
				block(n.Name, CHBlockUnsupportedUp, n.Version.Line())
			}
		}
		if n.ReadonlyTables > 0 {
			block(n.Name, CHBlockReadonly, strconv.Itoa(n.ReadonlyTables))
		}
		if n.QueueStuck > 0 {
			block(n.Name, CHBlockQueueStuck, strconv.Itoa(n.QueueStuck))
		} else if n.QueueSize > o.QueueMax {
			block(n.Name, CHBlockQueueBig, strconv.Itoa(n.QueueSize))
		}
		if n.KeeperChecked && !n.KeeperOK {
			block(n.Name, CHBlockKeeper, "")
		}
		if len(n.RunningJobs) > 0 {
			block(n.Name, CHBlockJobRunning, strings.Join(n.RunningJobs, ", "))
		}
		if n.RestoreRunning {
			block(n.Name, CHBlockRestore, "")
		}
		if !n.ImagePresent {
			block(n.Name, CHBlockNoImage, "")
		}
		if n.AVX2Known && !n.AVX2 {
			block(n.Name, CHBlockNoAVX2, "")
		}
		if n.DiskTotalBytes > 0 {
			pct := int(n.DiskFreeBytes * 100 / n.DiskTotalBytes)
			if n.DiskFreeBytes < o.MinFreeBytes || pct < o.MinFreePct {
				block(n.Name, CHBlockLowDisk, fmt.Sprintf("%.1f GiB free (%d%%)", float64(n.DiskFreeBytes)/(1<<30), pct))
			}
		}
		if len(n.OtherDiff) > 0 {
			block(n.Name, CHBlockOtherDiff, strings.Join(n.OtherDiff, ", "))
		}
	}
	// A node that runs exactly the target version only changes the image: same data format, the old image can come back.
	changesVersion := false
	for _, n := range todo {
		if n.Server && n.Version == o.Target {
			p.Refresh = append(p.Refresh, n.Name)
		} else {
			changesVersion = true
		}
	}
	p.Plan.Refresh = p.Refresh
	// The oldest running version decides the strategy: the nodes that move are, by construction, all on the old line (or already on the target line, image refresh only).
	for _, n := range todo {
		ver := n.Version
		if ver == (Version{}) && n.Stopped {
			ver = n.StoppedVersion // a stopped node: the version its container was created for
		}
		if ver != (Version{}) && (p.From == (Version{}) || ver.Less(p.From)) {
			p.From = ver
		}
	}
	if p.From == (Version{}) {
		p.From = Version{24, 3, 0, 0}
	}
	p.GapMonths = ReleaseGapMonths(p.From, o.Target)
	p.MixedOK = MixedVersionsSupported(p.From, o.Target)
	p.Plan.Mode = ClickHouseMode(p.From, o.Target)
	if resume {
		p.MixedOK, p.Plan.Mode = false, ModeAllStop // the run being finished is an all-stop run whatever the stopped nodes' tags say
	}
	p.Plan.Order = CHOrder(todo, p.Plan.Mode)
	need := map[string]bool{}
	if p.Plan.Mode == ModeAllStop {
		need["downtime"] = true
	}
	if len(nodes) == 1 {
		need["single_node"] = true
		need["downtime"] = true
	}
	// Rolling or not, going back is not supported once the NEW VERSION has opened the data: ask for the acknowledgement whenever the version changes. A node that only changes
	// the image (the same version) opens the data with the same binary, so nothing is asked and the old image is put back on a failure.
	p.RollbackAck = changesVersion
	if changesVersion {
		need["no_rollback"] = true
	}
	for _, k := range []string{"downtime", "single_node", "no_rollback"} {
		if need[k] && !o.Confirmed[k] {
			p.Confirm = append(p.Confirm, k)
			block("", CHBlockNeedConfirm, k)
		}
	}
	if resume {
		p.Notes = append(p.Notes, "resume")
	} else if p.Plan.Mode == ModeAllStop {
		p.Notes = append(p.Notes, "all_stop")
	}
	if changesVersion && !DowngradeSupported(p.From, o.Target) {
		p.Notes = append(p.Notes, "no_downgrade")
	}
	if len(p.Refresh) > 0 {
		p.Notes = append(p.Notes, "image_refresh")
	}
	return p
}

// finalQueueFindings: every node is on the target generation, so the update has nothing left to move. A replica whose queue still holds a stuck entry means the final check of the
// update (QueuesClear, the last gate of an all-stop run) did not pass: a rerun that saw every node as current would call the step done. The finding names the table, the part and
// the replica; it is a refusal ("repair it first"), there is nothing the step could run, and it goes away when the entry is repaired (Cluster > stuck ClickHouse entries). A lone server
// is not asked: it has no peer that a part could be waiting for.
func (p *CHPlan) finalQueueFindings(nodes []CHNode) {
	if len(nodes) < 2 {
		return
	}
	for _, n := range nodes {
		if !n.Server || n.QueueStuck == 0 {
			continue
		}
		p.OK, p.Unfinished = false, true
		p.Blocks = append(p.Blocks, Block{Node: n.Name, Code: CHBlockFinalQueue, Detail: FinalQueueDetail(n.QueueStuck, n.StuckEntries)})
	}
}

// FinalQueueDetail is the Detail of a CHBlockFinalQueue block: "count|table|part|source" (the last three empty when the entries could not be listed).
func FinalQueueDetail(count int, entries []CHQueueEntry) string {
	d := strconv.Itoa(count) + "|||"
	if len(entries) > 0 {
		e := entries[0]
		d = strconv.Itoa(count) + "|" + strings.NewReplacer("|", "/").Replace(e.Table) + "|" + strings.NewReplacer("|", "/").Replace(e.Part) + "|" + strings.NewReplacer("|", "/").Replace(e.Source)
	}
	return d
}

// StoppedOnOldDefinition decides from what `docker inspect` says about the ClickHouse container of a node that does not answer whether an earlier all-stop run left it stopped on the
// old version: the container is exited (not running, not removed, not still being created), and the image it was created from names a version older than the target line and is not the
// derived image. state is the container's status ("exited", "running", "created", ...), image its configured image reference. The version comes from the image tag; a tag that is not a
// version (latest, a digest) is not recognised: the node stays an ordinary "does not answer" refusal.
func StoppedOnOldDefinition(state, image string, o CHOptions) (Version, bool) {
	o = o.norm()
	if strings.TrimSpace(state) != "exited" || IsDerivedClickHouse(image) {
		return Version{}, false
	}
	v, ok := ParseImageVersion(image)
	if !ok || !v.Less(Version{o.Target.Major, o.Target.Minor, 0, 0}) {
		return Version{}, false
	}
	return v, true
}

// ParseCHContainerState reads the answer of the inspect of the ClickHouse container: "<status>|<image reference>" (an image reference holds no "|").
func ParseCHContainerState(out string) (state, image string) {
	line := strings.TrimSpace(strings.Split(strings.TrimSpace(strings.ReplaceAll(out, "\r", "")), "\n")[0])
	state, image, _ = strings.Cut(line, "|")
	return strings.TrimSpace(state), strings.TrimSpace(image)
}

// CHOrder: rolling: the nodes without the virtual IP first (by name), the holder last, so the address moves at most once and the GUI stays on a node
// that has not been touched. All-stop: the holder first (the address stays where it is; the peers are stopped and untouched until the holder passed its
// gate), then the others by name.
func CHOrder(todo []CHNode, mode Mode) []string {
	var holders, others []string
	for _, n := range todo {
		if n.Holder {
			holders = append(holders, n.Name)
		} else {
			others = append(others, n.Name)
		}
	}
	sort.Strings(holders)
	sort.Strings(others)
	if mode == ModeAllStop {
		return append(holders, others...)
	}
	return append(others, holders...)
}

// ---- gate: is a recreated node healthy ----

// CHGate is what the caller read from a node after it was recreated.
type CHGate struct {
	Answers        bool
	Version        Version
	ReadonlyTables int
	QueueSize      int
	QueueStuck     int
	CanaryOK       bool
	CanaryErr      string
}

// CHGateVerdict: the node passes when it answers, runs the target line, no replicated table is read-only, its queue is not above the limit and the
// canary (insert + select on this node) passed. ok=false carries the reason in English for the journal; the caller adds the Turkish text.
func CHGateVerdict(g CHGate, o CHOptions) (bool, string) {
	o = o.norm()
	switch {
	case !g.Answers:
		return false, "ClickHouse does not answer yet"
	case g.Version == (Version{}):
		return false, "the server version could not be read"
	case g.Version.Major != o.Target.Major || g.Version.Minor != o.Target.Minor:
		return false, fmt.Sprintf("the server runs %s, expected the %s line", g.Version.String(), o.Target.Line())
	case g.ReadonlyTables > 0:
		return false, fmt.Sprintf("%d replicated tables are read-only", g.ReadonlyTables)
	case g.QueueStuck > 0:
		return false, fmt.Sprintf("%d replication queue entries fail repeatedly", g.QueueStuck)
	case g.QueueSize > o.QueueMax:
		return false, fmt.Sprintf("the replication queue has %d entries (limit %d)", g.QueueSize, o.QueueMax)
	case !g.CanaryOK:
		return false, "the insert/select round trip failed: " + g.CanaryErr
	}
	return true, ""
}

// ---- probes: one query each, shared by every executor ----

// CHProbeSQL prints one tab-separated line: version, readonly/expired replicated tables, queue size, stuck queue entries (failed 5 times or more).
// It works on a non-replicated install (the system.replicas aggregates are zero).
const CHProbeSQL = `SELECT version(), toString((SELECT count() FROM system.replicas WHERE is_readonly OR is_session_expired)), ` +
	`toString((SELECT ifNull(sum(queue_size), 0) FROM system.replicas)), ` +
	`toString((SELECT count() FROM system.replication_queue WHERE last_exception != '' AND num_tries >= 5)) FORMAT TSV`

// CHProbe is the parsed answer of CHProbeSQL.
type CHProbe struct {
	Version        Version
	ReadonlyTables int
	QueueSize      int
	QueueStuck     int
}

// ParseCHProbe reads the TSV line (extra output lines, such as warnings, are ignored; the last line with four fields counts).
func ParseCHProbe(out string) (CHProbe, error) {
	for _, line := range reverseLines(out) {
		f := strings.Split(strings.TrimSpace(line), "\t")
		if len(f) != 4 {
			continue
		}
		v, ok := ParseVersion(f[0])
		if !ok {
			continue
		}
		var n [3]int
		good := true
		for i := 0; i < 3; i++ {
			x, err := strconv.Atoi(strings.TrimSpace(f[i+1]))
			if err != nil || x < 0 {
				good = false
				break
			}
			n[i] = x
		}
		if good {
			return CHProbe{Version: v, ReadonlyTables: n[0], QueueSize: n[1], QueueStuck: n[2]}, nil
		}
	}
	return CHProbe{}, fmt.Errorf("the probe answer could not be read: %q", truncate(out, 200))
}

func reverseLines(s string) []string {
	lines := strings.Split(strings.ReplaceAll(s, "\r", ""), "\n")
	for i, j := 0, len(lines)-1; i < j; i, j = i+1, j-1 {
		lines[i], lines[j] = lines[j], lines[i]
	}
	return lines
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

// CHCanary is the round trip on one node: a throw-away local MergeTree table in the current database, one row inserted and read back, the table
// dropped again (also on failure, by the caller running Cleanup). The table name carries the random id so two runs never meet.
type CHCanary struct{ Table string }

// NewCHCanary: id is lowercase hex.
func NewCHCanary(id string) (CHCanary, error) {
	for _, c := range id {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return CHCanary{}, fmt.Errorf("canary id must be lowercase hex")
		}
	}
	if len(id) < 8 || len(id) > 32 {
		return CHCanary{}, fmt.Errorf("canary id must be 8..32 characters")
	}
	return CHCanary{Table: "qs_infra_canary_" + id}, nil
}

// CanaryRows is what a healthy node reads back: two rows, not one. The canary inserts the SAME row twice with insert_deduplicate=0, exactly as the
// product's ingest does (internal/chmem), into a table that deduplicates (non_replicated_deduplication_window). A server that ignores the setting
// (26.x without compatibility=24.3: deduplicate_insert=enable) would silently drop the second block and read back 1.
const CanaryRows = 2

// Statements: create the table, insert the same row twice, count. The last statement prints the number of rows ("2" = round trip and
// product insert semantics passed). Statements are run one by one, so the command-line client needs no multi-query flag (its default changed in 24.8).
func (c CHCanary) Statements() []string {
	ins := "INSERT INTO " + c.Table + " SETTINGS insert_deduplicate = 0 VALUES (42, 1700000000123)"
	return []string{
		"CREATE TABLE " + c.Table + " (id UInt64, at_ms Int64) ENGINE = MergeTree ORDER BY id SETTINGS non_replicated_deduplication_window = 100",
		ins, ins,
		"SELECT count() FROM " + c.Table + " WHERE id = 42 FORMAT TSV",
	}
}

// Cleanup drops the table (idempotent).
func (c CHCanary) Cleanup() string { return "DROP TABLE IF EXISTS " + c.Table + " SYNC" }

// ParseCanary: the script's output ends with the count.
func ParseCanary(out string) bool {
	for _, l := range reverseLines(out) {
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}
		return l == strconv.Itoa(CanaryRows)
	}
	return false
}
