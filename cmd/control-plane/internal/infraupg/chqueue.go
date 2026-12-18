// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package infraupg

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Replication queue handling of the ClickHouse update (2.0.141, defect F-CH1).
//
// An all-stop run stops every replica before the first one is started on the new version, and the health gate of that first replica runs while the others
// are still stopped. A part that a replica wrote just before it was stopped (host_metrics is written by the control plane all the time, the ingest hold does not
// stop it) may not have been fetched by the peer yet: the peer's queue keeps a GET_PART entry whose source replica is stopped, it fails with NO_REPLICA_HAS_PART and
// can only drain after that replica is started again, which happens after the gate. Three rules come out of that, all pure decisions kept here (the executor in
// internal/api only runs the queries):
//
//  1. Before the first stop the queues of every replica are drained (bounded; a timeout is a note, a real queue error refuses the run before anything is stopped).
//  2. The intermediate gate does not count a GET_PART/NO_REPLICA_HAS_PART entry whose source is a replica this job stopped; it reports it as waiting for that node.
//  3. After the last replica is back, a final check requires every replica's queue to be free of stuck entries; nothing excused earlier is forgiven.

// CHQueueEntry is one stuck row of system.replication_queue (failed 5 times or more with an exception, as in CHProbeSQL) of the replica that was asked.
type CHQueueEntry struct {
	Table     string // database.table
	Part      string // new_part_name
	Type      string // GET_PART, MERGE_PARTS, ...
	Source    string // source_replica
	Tries     int
	Exception string // last_exception, cut
}

// CHQueueStuckSQL lists the stuck entries the probe counts (the same condition as CHProbeSQL), one tab-separated row each.
const CHQueueStuckSQL = `SELECT concat(database, '.', table), new_part_name, type, source_replica, toString(num_tries), substring(last_exception, 1, 600) ` +
	`FROM system.replication_queue WHERE last_exception != '' AND num_tries >= 5 ORDER BY database, table, new_part_name LIMIT 100 FORMAT TSV`

// ParseCHQueueStuck reads the rows of CHQueueStuckSQL (a row that does not have six fields is skipped).
func ParseCHQueueStuck(out string) []CHQueueEntry {
	var res []CHQueueEntry
	for _, line := range strings.Split(strings.ReplaceAll(out, "\r", ""), "\n") {
		f := strings.Split(line, "\t")
		if len(f) != 6 {
			continue
		}
		n, err := strconv.Atoi(strings.TrimSpace(f[4]))
		if err != nil || n < 0 {
			continue
		}
		res = append(res, CHQueueEntry{Table: f[0], Part: f[1], Type: f[2], Source: f[3], Tries: n, Exception: f[5]})
	}
	return res
}

// NoActiveReplicaHasPart: the entry is a GET_PART that failed because no active replica has the part. ClickHouse throws it in
// StorageReplicatedMergeTree::executeFetch as Exception(NO_REPLICA_HAS_PART, "No active replica has part {} or covering part (cannot execute {}: {})"), code 234; the
// text is the same on the 24.3, 26.2 and 26.8 lines (checked in the sources of v24.3.18.7, v26.2.4.23 and v26.8.1.2041). system.replication_queue.last_exception
// carries it as "Code: 234. DB::Exception: No active replica has part ... (NO_REPLICA_HAS_PART)". The match is deliberately narrow: the entry type, the message text
// AND the error name or code must all be there. The other NO_REPLICA_HAS_PART throws ("Not found active replica on shard ... to clone part", "Part ... does not
// exist on any replica") have other texts and are not matched.
func NoActiveReplicaHasPart(e CHQueueEntry) bool {
	if e.Type != "GET_PART" {
		return false
	}
	x := e.Exception
	return strings.Contains(x, "No active replica has part") && (strings.Contains(x, "NO_REPLICA_HAS_PART") || strings.Contains(x, "Code: 234"))
}

// ExcuseWaiting applies rule 2: of stuckCount stuck entries (the probe's count) those that wait for a replica this job stopped are not counted. entries is the list read
// with CHQueueStuckSQL; an entry is excused only when it is listed, matches NoActiveReplicaHasPart and its source is exactly one of the stopped node names (the
// replica macro of a node is its name). The count never drops below zero and an entry the list does not show stays counted.
func ExcuseWaiting(stuckCount int, entries []CHQueueEntry, stopped []string) (stuck int, waiting []CHQueueEntry) {
	if len(stopped) == 0 {
		return stuckCount, nil
	}
	for _, e := range entries {
		if NoActiveReplicaHasPart(e) && containsString(stopped, e.Source) {
			waiting = append(waiting, e)
		}
	}
	stuck = stuckCount - len(waiting)
	if stuck < 0 {
		stuck = 0
	}
	return stuck, waiting
}

func containsString(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// WaitingText is the line of the step detail for excused entries: "waiting for node-1 to come back: 2 parts".
func WaitingText(waiting []CHQueueEntry) Text {
	by := map[string]int{}
	for _, e := range waiting {
		by[e.Source]++
	}
	var names []string
	for n := range by {
		names = append(names, n)
	}
	sort.Strings(names)
	var tr, en []string
	for _, n := range names {
		k := by[n]
		part := "parts"
		if k == 1 {
			part = "part"
		}
		tr = append(tr, fmt.Sprintf("%s geri gelmesi bekleniyor: %d parça", n, k))
		en = append(en, fmt.Sprintf("waiting for %s to come back: %d %s", n, k, part))
	}
	return Text{TR: strings.Join(tr, "; "), EN: strings.Join(en, "; ")}
}

// stuckEntryText names one stuck entry: the table, the part and the replica whose queue holds it (and the replica it is to be fetched from).
func stuckEntryText(replica string, e CHQueueEntry) Text {
	src := ""
	if e.Source != "" {
		src = ", " + e.Source
	}
	x := truncate(strings.TrimSpace(e.Exception), 160)
	return Text{
		TR: fmt.Sprintf("%s kopyasında %s tablosunun %s parçası (%s%s) %d denemeden sonra hâlâ alınamıyor: %s", replica, e.Table, e.Part, e.Type, src, e.Tries, x),
		EN: fmt.Sprintf("replica %s: table %s, part %s (%s%s) still fails after %d tries: %s", replica, e.Table, e.Part, e.Type, src, e.Tries, x)}
}

// ---- the probe of one replica ----

// QueryFn runs one statement in one node's ClickHouse and returns its output.
type QueryFn func(ctx context.Context, stmt string) (string, error)

// GateProbe is one read of a replica for the gate: the probe, and what the stuck count is once the entries that wait for a stopped replica are taken out.
type GateProbe struct {
	Probe   CHProbe
	Stuck   int            // stuck entries that count against the gate
	Waiting []CHQueueEntry // stuck entries excused (they wait for a replica this job stopped)
}

// ProbeForGate reads the probe of the replica and applies rule 2 for the given stopped nodes (nil in the final gate: nothing is excused). When the entries cannot be
// listed the probe's count stands.
func ProbeForGate(ctx context.Context, q QueryFn, stopped []string) (GateProbe, error) {
	out, err := q(ctx, CHProbeSQL)
	if err != nil {
		return GateProbe{}, err
	}
	p, err := ParseCHProbe(out)
	if err != nil {
		return GateProbe{}, err
	}
	g := GateProbe{Probe: p, Stuck: p.QueueStuck}
	if p.QueueStuck == 0 || len(stopped) == 0 {
		return g, nil
	}
	lo, err := q(ctx, CHQueueStuckSQL)
	if err != nil {
		return g, nil
	}
	g.Stuck, g.Waiting = ExcuseWaiting(p.QueueStuck, ParseCHQueueStuck(lo), stopped)
	return g, nil
}

// QueuesClear is the final check (rule 3): every node's queue has no stuck entry and is not above the limit. false carries the reason; for a stuck entry it names the
// table, the part and the replica.
func QueuesClear(ctx context.Context, nodes []string, q func(node string) QueryFn, o CHOptions) (bool, Text) {
	o = o.norm()
	for _, n := range nodes {
		g, err := ProbeForGate(ctx, q(n), nil)
		if err != nil {
			return false, Text{TR: n + ": kuyruk okunamadı: " + err.Error(), EN: n + ": the queue could not be read: " + err.Error()}
		}
		if g.Stuck > 0 {
			if lo, lerr := q(n)(ctx, CHQueueStuckSQL); lerr == nil {
				if es := ParseCHQueueStuck(lo); len(es) > 0 {
					return false, stuckEntryText(n, es[0])
				}
			}
			return false, Text{TR: fmt.Sprintf("%s: %d kuyruk kaydı tekrar tekrar hata veriyor", n, g.Stuck), EN: fmt.Sprintf("%s: %d replication queue entries fail repeatedly", n, g.Stuck)}
		}
		if g.Probe.QueueSize > o.QueueMax {
			return false, Text{TR: fmt.Sprintf("%s: çoğaltma kuyruğunda %d kayıt var (sınır %d)", n, g.Probe.QueueSize, o.QueueMax), EN: fmt.Sprintf("%s: the replication queue has %d entries (limit %d)", n, g.Probe.QueueSize, o.QueueMax)}
		}
	}
	return true, Text{}
}

// ---- drain before the first stop ----

// QueueFacts: one replica's queue before the stop.
type QueueFacts struct {
	Size  int // entries in the queue of all replicated tables
	Stuck int // entries that fail repeatedly
}

// DrainProbe reads one replica's queue (and its stuck entries when there are any).
type DrainProbe func(ctx context.Context, node string) (QueueFacts, []CHQueueEntry, error)

// NoteFn receives a progress line or a note (level info | warn).
type NoteFn func(level, tr, en string)

// DrainEnv is the clock of the drain (tests replace it).
type DrainEnv struct {
	Now   func() time.Time
	Sleep func(ctx context.Context, d time.Duration) error
}

func (e DrainEnv) norm() DrainEnv {
	if e.Now == nil {
		e.Now = time.Now
	}
	if e.Sleep == nil {
		e.Sleep = func(ctx context.Context, d time.Duration) error {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(d):
				return nil
			}
		}
	}
	return e
}

// QueueError is a real queue error found by the drain (an entry that fails repeatedly): the run refuses before anything is stopped.
type QueueError struct{ Text Text }

func (e *QueueError) Error() string { return e.Text.EN }

// DrainQueues waits until every node's queue is empty (all nodes read in one pass), for at most wait. A queue that is not empty in time is a warn note and the run
// goes on (rule 3 is the safety net; writes outside the ingest hold keep arriving, so "empty" is never a guarantee). A stuck entry on any node is a real error: it
// returns *QueueError. A node that cannot be read counts as "not empty yet".
func DrainQueues(ctx context.Context, nodes []string, probe DrainProbe, wait, poll time.Duration, note NoteFn, env DrainEnv) error {
	env = env.norm()
	if note == nil {
		note = func(string, string, string) {}
	}
	start := env.Now()
	var lastNote time.Time
	for {
		empty := true
		var parts []string
		var readErr error
		for _, n := range nodes {
			f, entries, err := probe(ctx, n)
			if err != nil {
				empty, readErr = false, err
				parts = append(parts, n+" ?")
				continue
			}
			if f.Stuck > 0 {
				t := Text{TR: fmt.Sprintf("%s: %d kuyruk kaydı tekrar tekrar hata veriyor", n, f.Stuck), EN: fmt.Sprintf("%s: %d replication queue entries fail repeatedly", n, f.Stuck)}
				if len(entries) > 0 {
					t = stuckEntryText(n, entries[0])
				}
				return &QueueError{Text: Text{TR: "çoğaltma kuyruğunda hata var, hiçbir düğüm durdurulmadı: " + t.TR, EN: "a replication queue has an error, nothing was stopped: " + t.EN}}
			}
			if f.Size > 0 {
				empty = false
			}
			parts = append(parts, fmt.Sprintf("%s %d", n, f.Size))
		}
		if empty {
			note("info", "çoğaltma kuyrukları bütün kopyalarda boş", "the replication queues are empty on every replica")
			return nil
		}
		now := env.Now()
		list := strings.Join(parts, ", ")
		if now.Sub(start) >= wait {
			why := list
			if readErr != nil {
				why += "; " + truncate(readErr.Error(), 120)
			}
			note("warn", fmt.Sprintf("çoğaltma kuyrukları %s içinde boşalmadı (%s); devam ediliyor: yalnız durdurulan kopyanın tuttuğu parçalar güncellemeden sonra son kapıda yeniden denetlenir", wait, why),
				fmt.Sprintf("the replication queues did not empty within %s (%s); continuing: parts that only a stopped replica holds are checked again at the final gate after the update", wait, why))
			return nil
		}
		if lastNote.IsZero() || now.Sub(lastNote) >= 10*time.Second {
			note("info", "çoğaltma kuyruklarının boşalması bekleniyor (kayıt sayısı): "+list, "waiting for the replication queues to drain (entries): "+list)
			lastNote = now
		}
		if err := env.Sleep(ctx, poll); err != nil {
			return err
		}
	}
}
