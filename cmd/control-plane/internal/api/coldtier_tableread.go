// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"log"
	"os"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lib/pq"

	"github.com/qubesight/control-plane/internal/chmem"
	"github.com/qubesight/control-plane/internal/coldtier"
)

// Reading an archive day from the table (2.0.139, migration 101).
//
// Problem: when a report range extends behind the hot boundary (cold_hot_floor) old days are read from Parquet files. Since the default retention is unlimited the rows of those days
// often also sit in the ClickHouse table, and the table is much faster (primary index, stored flag columns). But the table is not always the same as the archive:
// partition drop (retention, disk protection, pre-cold drop), a node deleted and restored, a partial restore, a manual delete, a row added later with a past date.
// So the archive stays the "source of truth" and a day is read from the table ONLY if it is proven that the table carries the same row set as the archive for that day.
//
// Proof (per day, ProveDay): the day's FINAL digest in the table must EQUAL the day's recorded archive digest:
//   - (row count, sum, xor) = the total of the archive daily files' cold_days.digest values: sipHash64(all columns, except received_at), with the archive's own column
//     list (the digest read back from the file and verified at transfer time). The table side is FINAL (one row per key); the digest is a multiset equality: if the archive has
//     a duplicate key (restore duplication, a late version) or a row's content differs the equality breaks and the day is read from the archive;
//   - received_at is tested with a separate digest: sipHash64(log_id, sql_timestamp, received_at) (count, sum, xor). The archive side is extracted once from the files by reading ONLY these three columns
//     and kept as long as the signature does not change; when the table is re-proven the archive is not read again (the report can show "Received time", which is why it is in scope);
//   - columns that are in the archive but absent from the table (the schema widened later) must be at the type default in the table (the archive reads a missing column with the type default,
//     the table with the column's DEFAULT expression: event_count DEFAULT 1);
//   - the day must have no unmerged block file and all the daily files must have the same column list.
// The day is a UTC day ([00:00, +24 h) UTC); if it does not match the archive's day definition the digest does not match and no proof is built.
//
// Non-staleness (2.0.139, background watcher): a report request NEVER asks ClickHouse: a single watcher (StartTableWatcher, tableWatchTick) reads the table state (active
// parts, pending mutation, ongoing restore, replica agreement) every 60 s and writes the set of days whose proof is still valid to an in-memory snapshot (tableSnap); a request reads only that
// snapshot and the in-memory "verified" flag of the days. If there is no snapshot or it is older than ~3 min (the watcher is stuck) table mode is OFF for that request (read from
// the archive): the safe side. While a mutation has not finished (is_done=0) or a Guardium restore job is running no day is read from the table.
//
// Validity has two layers (round 14, detail in coldtier_tableread_track.go): (1) the STABLE part of the fingerprint in the row (table identity + mutation trace, fpStable) must be
// equal to today's table; (2) the watcher compares the parts with the previous round and only on changes that may have changed the rows of an exported day (new
// blocks intersecting that day, coverage shrinking, a new DELETE mutation, the table being rebuilt, startup) makes that day "unverified" and a SINGLE light verification per partition (the FINAL row
// count per day + the received_at digest, with the facts the proof row stored) is queued. The ordinary intake of today's rows, merges (including ones that eliminate a duplicate key) and
// growth in the partition total affect no day: no proof write, no extra query. The row total/block range is only a hint that "the partition has not changed since the proof" (at startup closed months
// are verified without a query).
//
// ACCEPTED TRADE-OFF (the owner knows): the product's OWN paths (disk protection/partition drop, retention, rollback, rehydrate, Guardium restore, flag backfill,
// callers of InvalidateReportExecCache) increase tableStateEpoch (the generation) synchronously before and after changing data; if the snapshot generation does not
// match the current generation the request is read from the archive and the watcher is woken immediately, i.e. the product's own actions leave no stale window. Data deleted from ClickHouse OUTSIDE THE PRODUCT (e.g. a manual
// ALTER/DELETE or DROP PARTITION in clickhouse-client) can be served from the table until the watcher notices (at most ~60 s). There is no post-query fingerprint recheck and no re-run against the archive. The strength of the light verification
// is limited by the stored facts: an insert that keeps the (log_id, sql_timestamp, received_at) triple and the row count but changes another column
// is not caught by the count (UPDATE/MATERIALIZE mutations are caught by the trace).
//
// Cluster: the proof is per node; on a replicated table a single record is stored with the "replicated" key and is valid on EVERY coordinated replica. So a replicated table's
// fingerprint carries only replica-independent facts: the ZooKeeper path as the table identity (the local uuid DIFFERS between replicas and is not included), the row total per partition
// (with an empty queue the same part set on all replicas, i.e. the same total; only a hint), the block range (assigned in Keeper; a hint) and the finished mutation ids (shared in Keeper). A pending
// mutation is a gate (not in the fingerprint). The gate is checked BEFORE the fingerprint: if the replication queue is not empty, there is lag, the log has not been pulled to its end and not all replicas are active
// this node reads no day from the table and touches no proof row. The record is not rewritten unless the same new value is seen in two consecutive watcher rounds when the stable fingerprint differs;
// a write with identical content does not change the row. Each node keeps its own "verified" flag in memory (its own light verification or the partition hint); a record written by another node
// is accepted without computing the content digest if it matches the measured facts. On an unreplicated table the record is node-specific and the local uuid stays in the fingerprint.
//
// Mixed range: the query's union is three disjoint parts: (1) rows newer than the hot boundary (table), (2) rows older than the boundary of proven days (table),
// (3) the files of the remaining archive days. The files of a proven day are not read; even if the boundary passes through the middle of a day (2) and (1) are separated by disjoint conditions.

const (
	tableProofVersion    = "tp-v2"           // tp-v2: the fingerprint on a replicated table is replica-independent (ZooKeeper path instead of the local uuid); tp-v1 records are re-proven once
	settingColdTableRead = "cold_table_read" // kill switch: if false no day is read from the table (if there is no setting: on)
	tableStateTTL        = 5 * time.Second
	tableProofQueueMax   = 800
	// tableReasonRev: revision of the evaluation that produces the REASON text of an unproven day (2.0.140 lab5, B2). An unproven record writes
	// tableProofVersion+"+"+tableReasonRev as proof_ver; when the reason text or the evaluation changes the revision is raised and the days recorded
	// unproven by the older revision are evaluated once again (proven records are untouched: they only look at tableProofVersion).
	tableReasonRev   = "r2"
	tableWatchEvery  = 60 * time.Second    // watcher round interval
	tableSnapMaxAge  = 3 * time.Minute     // if the snapshot is older than this table mode is off (the watcher is stuck)
	tableKickMin     = 10 * time.Second    // the minimum time between watcher rounds (whatever wakes it)
	tableStateMaxAge = 2 * tableWatchEvery // the proof job reuses the watcher's table state up to this age (no state query per proof)
	tableIdleEvery   = 10                  // when there is no proven day the proof queue is computed once every this many rounds
	tableIdentTTL    = 10 * time.Minute
)

// tableStateEpoch: the table generation. Paths that change data (InvalidateReportExecCache, partition drop, rollback...) increase it with bumpTableGen; a snapshot whose generation
// does not match the current generation is not used and the watcher is woken.
var tableStateEpoch atomic.Int64

// tableKick: wakes the watcher early (buffer 1: coalesces).
var tableKick = make(chan struct{}, 1)

// Early wake reasons (diagnostics): which product path increased the generation is counted and written to the log as a single line every 10 minutes. Outside the normal 60 s round the watcher is run
// only by these wake-ups; if rounds are seen more often than expected the source can be read from here.
var kickCauses struct {
	sync.Mutex
	n    map[string]int
	last time.Time
}

func noteKickCause(skip int) {
	name := "?"
	for i := skip; i < skip+4; i++ {
		pc, _, _, ok := runtime.Caller(i)
		if !ok {
			break
		}
		f := runtime.FuncForPC(pc)
		if f == nil {
			break
		}
		name = f.Name()
		if j := strings.LastIndex(name, "/"); j >= 0 {
			name = name[j+1:]
		}
		if !strings.Contains(name, ".Invalidate") { // the caller of the wrappers (InvalidateReportExecCache, InvalidateTableProofs) is the real reason
			break
		}
	}
	kickCauses.Lock()
	if kickCauses.n == nil {
		kickCauses.n = map[string]int{}
	}
	kickCauses.n[name]++
	kickCauses.Unlock()
}

func logKickCauses(now time.Time) {
	kickCauses.Lock()
	defer kickCauses.Unlock()
	if kickCauses.last.IsZero() {
		kickCauses.last = now
	}
	if now.Sub(kickCauses.last) < 10*time.Minute {
		return
	}
	kickCauses.last = now
	if len(kickCauses.n) == 0 {
		return
	}
	var parts []string
	for k, v := range kickCauses.n {
		parts = append(parts, fmt.Sprintf("%s=%d", k, v))
	}
	sort.Strings(parts)
	kickCauses.n = nil
	log.Printf("[cold] table watcher wake-up reasons (last 10 min): %s", strings.Join(parts, ", "))
}

// bumpTableGen: increases the generation (synchronously) and wakes the watcher.
func bumpTableGen() {
	tableStateEpoch.Add(1)
	noteKickCause(2)
	select {
	case tableKick <- struct{}{}:
	default:
	}
}

type tableModeKey struct{} // context: this ColdSource call may use table mode (the value is *tableDecision)

// tableDecision: the decision of a ColdSource call.
type tableDecision struct {
	days         map[string]bool // proven days read from the table
	archiveDays  int             // the number of days read from the archive
	archiveFiles bool            // whether the union's cold arm reads files
	cutoff       time.Time       // the moment the hot tier starts (for the response's "source" object)
	// unreach: the union's archive arm was not built because the archive store is not visible from this process (the response carries source.partial + archive_unreachable); nil: the archive could be read/was not needed.
	unreach *archiveUnreachable
}

// ---- kill switch ----

var tableReadCache struct {
	sync.Mutex
	at time.Time
	on bool
}

// tableReadEnabled: is the feature on. If there is no setting ON; "false" turns it off. 10 s cache (turning off takes effect quickly).
func (s *ColdTierService) tableReadEnabled(ctx context.Context) bool {
	if os.Getenv("QUBESIGHT_COLD_TABLE_READ") == "0" {
		return false // process-level off (when the setting cannot be written)
	}
	tableReadCache.Lock()
	defer tableReadCache.Unlock()
	if !tableReadCache.at.IsZero() && time.Since(tableReadCache.at) < 10*time.Second {
		return tableReadCache.on
	}
	on := true
	if db := s.db(); db != nil {
		var raw []byte
		if err := db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = $1`, settingColdTableRead).Scan(&raw); err == nil {
			var v bool
			if json.Unmarshal(raw, &v) == nil {
				on = v
			}
		}
	}
	tableReadCache.at, tableReadCache.on = time.Now(), on
	return on
}

// SetTableReadEnabled: writes the kill switch.
func (s *ColdTierService) SetTableReadEnabled(ctx context.Context, on bool) error {
	db := s.db()
	if db == nil {
		return errNoDB
	}
	b, _ := json.Marshal(on)
	_, err := db.ExecContext(ctx, `INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`, settingColdTableRead, string(b))
	tableReadCache.Lock()
	tableReadCache.at = time.Time{}
	tableReadCache.Unlock()
	return err
}

// ---- tablo durumu ve parmak izi ----

type tableState struct {
	ok         bool
	why        string
	node       string // the node key of the proof record
	replicated bool
	fps        map[string]string     // partition id -> fingerprint
	parts      map[string][]partInfo // partition id -> active parts (the watcher compares with the previous round)
	dels       map[string]bool       // "DELETE WHERE" mutation ids (outside the trace; when a new one appears the watcher asks for a light verification)
	luuid      string                // the table uuid on this node (it DIFFERS between replicas; not in the fingerprint, used only in node-specific cache keys)
	epoch      int64
	at         time.Time
}

// replicaRow: a system.replicas row.
type replicaRow struct {
	readonly, sessionExpired      uint8
	queue, inserts, merges, muts  uint32
	absoluteDelay                 uint64
	totalReplicas, activeReplicas uint32 // system.replicas: UInt8 up to 24.x, UInt32 since 25/26 (the query casts, so any width scans)
	logPointer, logMax            uint64 // the next entry of the replication log / the last entry number (if caught up pointer = max+1)
	zkPath                        string // the table's ZooKeeper/Keeper path: the same on all replicas (it is not the local uuid)
}

// replicasAgree: on a replicated table the conditions for this node to consider the table the same as its peers: the replication queue is empty, no lag, all replicas are active.
func replicasAgree(r replicaRow) bool {
	return r.readonly == 0 && r.sessionExpired == 0 && r.queue == 0 && r.inserts == 0 && r.merges == 0 && r.muts == 0 &&
		r.absoluteDelay == 0 && r.totalReplicas > 0 && r.activeReplicas == r.totalReplicas &&
		(r.logMax == 0 || r.logPointer > r.logMax) // this replica has pulled to the end of the log (no entry that has not entered the queue)
}

// partitionIDsOfDay: the month partitions the UTC day falls into (the partition key is the month in the server time zone; a day can fall into two partitions).
func partitionIDsOfDay(day string, loc *time.Location) []string {
	d, err := time.Parse("20060102", day)
	if err != nil {
		return nil
	}
	a := d.In(loc).Format("200601")
	b := d.Add(24*time.Hour - time.Millisecond).In(loc).Format("200601")
	if a == b {
		return []string{a}
	}
	return []string{a, b}
}

// dayFingerprint: the combination of the fingerprints of the day's partitions; if a partition is not in the table "-" (dropped/empty) is written.
func dayFingerprint(fps map[string]string, parts []string) string {
	var b strings.Builder
	for _, p := range parts {
		fp, ok := fps[p]
		if !ok {
			fp = "-"
		}
		b.WriteString(p + "=" + fp + ";")
	}
	return b.String()
}

func (s *ColdTierService) serverLoc(ctx context.Context) *time.Location {
	var tz string
	_ = s.a.GM.Repo.Conn.QueryRow(ctx, "SELECT timezone()").Scan(&tz)
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return time.UTC
	}
	return loc
}

// mutPartitionRe: a mutation whose command is limited to a single partition ("... IN PARTITION ID '202608'").
var mutPartitionRe = regexp.MustCompile(`IN PARTITION ID '([^']+)'`)

// unwrapMutationCommand: system.mutations.command is "DELETE WHERE x" up to 24.x and "(DELETE WHERE x)" (the whole command in one pair of parentheses) since 25/26.
func unwrapMutationCommand(cmd string) string {
	cmd = strings.TrimSpace(cmd)
	if strings.HasPrefix(cmd, "(") && strings.HasSuffix(cmd, ")") {
		cmd = strings.TrimSpace(cmd[1 : len(cmd)-1])
	}
	return cmd
}

// tableIdent: the table's identity (engine, uuid, host). If the table is rebuilt (restore) the generation increases; so it is refreshed when the generation or 10 min changes.
type tableIdent struct {
	uuid, host string
	replicated bool
	gen        int64
	at         time.Time
}

func (s *ColdTierService) tableIdentity(ctx context.Context) (tableIdent, error) {
	if sim := s.simRepl; sim != nil {
		return tableIdent{uuid: sim.uuid, host: sim.host, replicated: true, gen: tableStateEpoch.Load(), at: time.Now()}, nil
	}
	s.tblMu.Lock()
	cur := s.tblID
	s.tblMu.Unlock()
	if cur.uuid != "" && cur.gen == tableStateEpoch.Load() && time.Since(cur.at) < tableIdentTTL {
		return cur, nil
	}
	gen := tableStateEpoch.Load()
	var engine string
	id := tableIdent{gen: gen, at: time.Now()}
	if err := s.a.GM.Repo.Conn.QueryRow(ctx, `SELECT engine, toString(uuid), hostName() FROM system.tables WHERE database = currentDatabase() AND name = ?`, coldActivityTbl).Scan(&engine, &id.uuid, &id.host); err != nil {
		return tableIdent{}, err
	}
	id.replicated = strings.HasPrefix(engine, "Replicated")
	s.tblMu.Lock()
	s.tblID = id
	s.tblMu.Unlock()
	return id, nil
}

// tableStateNow: the table's instantaneous state (cached; force: ignores the cache).
func (s *ColdTierService) tableStateNow(ctx context.Context, force bool) tableState {
	if force {
		return s.tableStateFresh(ctx, 0)
	}
	return s.tableStateFresh(ctx, tableStateTTL)
}

// tableStateFresh: the last table state (the watcher writes it every round), if its generation is current and it is younger than maxAge it is returned; otherwise it is read once and stored.
// The proof job uses this: there is no system.parts/mutations/replicas query per day, the watcher's read in a round is shared.
func (s *ColdTierService) tableStateFresh(ctx context.Context, maxAge time.Duration) tableState {
	s.tblMu.Lock()
	cur := s.tbl
	s.tblMu.Unlock()
	if maxAge > 0 && cur.fps != nil && cur.epoch == tableStateEpoch.Load() && time.Since(cur.at) < maxAge {
		return cur
	}
	st := s.tableStateUncached(ctx)
	s.tblMu.Lock()
	s.tbl = st
	s.tblMu.Unlock()
	return st
}

func (s *ColdTierService) tableStateUncached(ctx context.Context) tableState {
	epoch := tableStateEpoch.Load()
	st := tableState{epoch: epoch, at: time.Now(), fps: map[string]string{}}
	if !s.chReady() {
		st.why = "clickhouse yok"
		return st
	}
	conn := s.a.GM.Repo.Conn
	id, err := s.tableIdentity(ctx)
	if err != nil {
		st.why = "tablo okunamadı"
		return st
	}
	// Table identity (the first part of the fingerprint). On a replicated table the local uuid DIFFERS from replica to replica (lab: 7db3f2f7... / a698b699...), whereas the proof is stored once
	// with the "replicated" node key and must be valid on all the coordinated replicas: the ZooKeeper path is used as the identity (the same on all of them).
	// On an unreplicated table the record is node-specific: the local uuid stays (it changes if the table is rebuilt).
	ident := id.uuid
	st.luuid = id.uuid
	st.replicated = id.replicated
	st.node = id.host
	if st.replicated {
		st.node = "replicated"
		// ORDER MATTERS: replica agreement is checked BEFORE the fingerprints are compared. A replica that does not agree (lag, pending merge/fetch) touches no
		// record with its own view and does not read from the table; a part set that is "different per the replica" cannot break a proof.
		var r replicaRow
		if sim := s.simRepl; sim != nil {
			r = sim.row
		} else if err := conn.QueryRow(ctx, `SELECT is_readonly, is_session_expired, queue_size, inserts_in_queue, merges_in_queue, part_mutations_in_queue, toUInt64(absolute_delay), toUInt32(total_replicas), toUInt32(active_replicas),
			log_pointer, log_max_index, zookeeper_path FROM system.replicas WHERE database = currentDatabase() AND table = ?`, coldActivityTbl).Scan(&r.readonly, &r.sessionExpired, &r.queue, &r.inserts, &r.merges, &r.muts, &r.absoluteDelay, &r.totalReplicas, &r.activeReplicas,
			&r.logPointer, &r.logMax, &r.zkPath); err != nil {
			st.why = "replika durumu okunamadı"
			return st
		}
		if !replicasAgree(r) {
			st.why = "replikalar uyumlu değil (kuyruk/gecikme/etkinlik)"
			return st
		}
		if r.zkPath == "" {
			st.why = "replika yolu okunamadı"
			return st
		}
		ident = "zk:" + r.zkPath
	}
	// A single system.mutations read: is there a pending mutation + the mutation trace. A merge changes the part name and the modification time but does not change the mutation history.
	// Trace (from the command text; block_numbers may be empty for finished mutations): mutations containing "IN PARTITION ID 'x'" (flag backfill) enter only that partition's trace, mutations that
	// do not specify a partition and are NOT DELETES (UPDATE, MATERIALIZE, lightweight delete = a _row_exists update) enter the trace of all partitions: they
	// can write content without changing the row count and a merge cannot hide them. A "DELETE WHERE" that does not specify a partition is not tracked: if it deletes rows that partition's row total drops (the fingerprint
	// changes), if it does not the content is the same; so live copy deletions do not needlessly drop the proof of old partitions. If ClickHouse discards old mutation records (default
	// 100) the set changes and the fingerprint changes (the safe direction).
	mrows, err := conn.Query(ctx, `SELECT is_done, mutation_id, command FROM system.mutations WHERE database = currentDatabase() AND table = ? ORDER BY mutation_id`, coldActivityTbl)
	if err != nil {
		st.why = "mutasyonlar okunamadı"
		return st
	}
	muts := map[string]string{} // partition id -> mutation ids; "" = all partitions
	dels := map[string]bool{}
	pending := 0
	for mrows.Next() {
		var done bool
		var id, cmd string
		if err := mrows.Scan(&done, &id, &cmd); err != nil {
			mrows.Close()
			st.why = "mutasyonlar okunamadı"
			return st
		}
		if !done {
			pending++
		}
		cmd = unwrapMutationCommand(cmd)
		if m := mutPartitionRe.FindStringSubmatch(cmd); m != nil {
			muts[m[1]] += id + ","
		} else if !strings.HasPrefix(cmd, "DELETE WHERE") {
			muts[""] += id + ","
		} else {
			dels[id] = true
		}
	}
	mrows.Close()
	if mrows.Err() != nil {
		st.why = "mutasyonlar okunamadı"
		return st
	}
	if pending > 0 {
		st.why = "biten mutasyon yok"
		return st
	}
	mutSig := func(k string) string {
		h := fnv.New64a()
		_, _ = h.Write([]byte(muts[k]))
		return fmt.Sprintf("%x/%d", h.Sum64(), strings.Count(muts[k], ","))
	}
	// Partition fingerprint (merge-robust): row total + block range (smallest/largest block number) + mutation trace + table identity. A single system.parts read
	// per part (name, block range, rows, the time range of the partition key): the partition total is computed here; the watcher compares the parts with the previous round
	// (tableTrackParts). The VALIDITY of the proof depends only on identity + mutation trace (fpStable); the row total and block range are only a hint (fpBlocks):
	// inserts into the running month change this hint but do not break the running month's exported days.
	rows, err := conn.Query(ctx, `SELECT partition_id, name, min_block_number, max_block_number, rows, toUnixTimestamp(min_time), toUnixTimestamp(max_time) FROM system.parts WHERE active AND database = currentDatabase() AND table = ?`, coldActivityTbl)
	if err != nil {
		st.why = "parçalar okunamadı"
		return st
	}
	defer rows.Close()
	type agg struct {
		n      uint64
		mn, mx int64
	}
	sums := map[string]*agg{}
	st.parts = map[string][]partInfo{}
	for rows.Next() {
		var pid string
		var pi partInfo
		var t1, t2 uint32
		if err := rows.Scan(&pid, &pi.name, &pi.minB, &pi.maxB, &pi.rows, &t1, &t2); err != nil {
			st.why = "parçalar okunamadı"
			return st
		}
		pi.minT, pi.maxT = int64(t1), int64(t2)
		st.parts[pid] = append(st.parts[pid], pi)
		if a := sums[pid]; a == nil {
			sums[pid] = &agg{n: pi.rows, mn: pi.minB, mx: pi.maxB}
		} else {
			a.n += pi.rows
			a.mn, a.mx = min(a.mn, pi.minB), max(a.mx, pi.maxB)
		}
	}
	if rows.Err() != nil {
		st.why = "parçalar okunamadı"
		return st
	}
	for pid, a := range sums {
		st.fps[pid] = fmt.Sprintf("%s:%d.%d.%d.m%s.%s", ident, a.n, a.mn, a.mx, mutSig(pid), mutSig(""))
	}
	st.dels = dels
	st.ok = true
	return st
}

// ---- proof record ----

type archiveDay struct {
	sig        string
	n, sum, x  uint64
	cols       []coldCol
	batches    int
	colsDiffer bool
}

// archiveDays: the days' archive information (signature + the total of the daily files' digests + the column list).
func (s *ColdTierService) archiveDays(ctx context.Context, days []string) (map[string]*archiveDay, error) {
	out := map[string]*archiveDay{}
	if len(days) == 0 {
		return out, nil
	}
	sigs, err := daySignatures(ctx, s.db(), days)
	if err != nil {
		return nil, err
	}
	rows, err := s.db().QueryContext(ctx, `SELECT day, digest, columns FROM cold_days WHERE day = ANY($1) ORDER BY day, batch`, pq.Array(days))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	colsKey := map[string]string{}
	for rows.Next() {
		var d, digest string
		var colsRaw []byte
		if err := rows.Scan(&d, &digest, &colsRaw); err != nil {
			return nil, err
		}
		d = strings.TrimSpace(d)
		a := out[d]
		if a == nil {
			a = &archiveDay{sig: sigs[d]}
			out[d] = a
		}
		var n, sum, x uint64
		if _, err := fmt.Sscanf(digest, "%d:%x:%x", &n, &sum, &x); err != nil {
			a.colsDiffer = true // the digest could not be read: cannot be proven
			continue
		}
		a.n += n
		a.sum += sum
		a.x ^= x
		a.batches++
		var cols []coldCol
		if json.Unmarshal(colsRaw, &cols) != nil || len(cols) == 0 {
			a.colsDiffer = true
			continue
		}
		if k := string(colsRaw); colsKey[d] == "" {
			colsKey[d], a.cols = k, cols
		} else if colsKey[d] != k {
			a.colsDiffer = true
		}
	}
	return out, rows.Err()
}

// unprovenProofVer: the current evaluation revision of an unproven record.
const unprovenProofVer = tableProofVersion + "+" + tableReasonRev

// proofVerCurrent: is the record's version current. A proven record is written with tableProofVersion, an unproven one with unprovenProofVer; an unproven
// record of the older evaluation ("tp-v2", the reason text changed afterwards) is not current and is evaluated again.
func proofVerCurrent(r tableProofRow) bool {
	if r.proven {
		return r.ver == tableProofVersion
	}
	return r.ver == unprovenProofVer
}

type tableProofRow struct {
	sig, ver, fp, reason, archR string
	proven                      bool
	rows                        int64
}

func (s *ColdTierService) loadProofs(ctx context.Context, node string, days []string) (map[string]tableProofRow, error) {
	out := map[string]tableProofRow{}
	if len(days) == 0 {
		return out, nil
	}
	rows, err := s.db().QueryContext(ctx, `SELECT day, signature, proof_ver, tbl_fp, proven, reason, table_rows, arch_r FROM cold_day_table_proof WHERE node = $1 AND day = ANY($2)`, node, pq.Array(days))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var d string
		var r tableProofRow
		if err := rows.Scan(&d, &r.sig, &r.ver, &r.fp, &r.proven, &r.reason, &r.rows, &r.archR); err != nil {
			return nil, err
		}
		out[strings.TrimSpace(d)] = r
	}
	return out, rows.Err()
}

// unmergedBlockDays: the days in the range [fromDay, toDay] that have unmerged block files (the files of these days are always read).
func (s *ColdTierService) unmergedBlockDays(ctx context.Context, fromDay, toDay string) (map[string]bool, error) {
	rows, err := s.db().QueryContext(ctx, `SELECT DISTINCT d FROM (SELECT unnest(days) AS d, merged_days FROM cold_blocks
		WHERE rows > 0 AND purged_at IS NULL AND NOT (merged_days @> days)) x WHERE NOT (d = ANY(merged_days)) AND d >= $1 AND d <= $2`, fromDay, toDay)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var d string
		if err := rows.Scan(&d); err != nil {
			return nil, err
		}
		out[strings.TrimSpace(d)] = true
	}
	return out, rows.Err()
}

// ---- snapshot (request path) and watcher ----

// tableSnap: the watcher's last in-memory view. A request reads only this (no ClickHouse/PG query).
type tableSnap struct {
	fps    map[string]string // partition id -> fingerprint (the hotDayCounts signature uses this)
	luuid  string            // the local table uuid (for node-specific cache keys)
	gen    int64             // the generation at the start of the round the view was taken
	at     time.Time         // round time
	ok     bool              // tablo durumu uygun (mutasyon yok, restore yok, replikalar uyumlu)
	why    string            // the reason if not usable
	node   string            // the node key of the proof record
	proven map[string]bool   // the archive days whose proof is still valid (signature, version, fingerprint match; no unmerged block)
}

// tableSnapUsable: is the view usable for this request (exists, fresh, generation current, state suitable).
func (s *ColdTierService) tableSnapUsable() (*tableSnap, bool) {
	sn := s.tblSnap.Load()
	if sn == nil || !sn.ok || time.Since(sn.at) > tableSnapMaxAge {
		return nil, false
	}
	if sn.gen != tableStateEpoch.Load() {
		return nil, false // the generation changed: this request reads from the archive. Only the product path that increases the generation wakes the watcher (bumpTableGen); the request path does not.
	}
	return sn, true
}

// tableDaysFor: the proven days that can be read from the table in the range [fromDay, toDay] (intersected with allowed if given); reads only the in-memory view.
// ok=false: no day is read from the table.
func (s *ColdTierService) tableDaysFor(fromDay, toDay string, allowed map[string]bool) (map[string]bool, bool) {
	sn, ok := s.tableSnapUsable()
	if !ok {
		return nil, false
	}
	days := map[string]bool{}
	for d := range sn.proven {
		if d >= fromDay && d <= toDay && (allowed == nil || allowed[d]) && s.dayValidated(d) {
			days[d] = true
		}
	}
	return days, true
}

// provenSet: for all the archive days, those whose proof is still valid with this table state and those (without a record or stale) to be proven.
//
// watch=true only in the watcher round: (1) compares the parts with the previous round (tableTrackParts) and queues a light verification for unverified days; (2) a day that differs from the record
// ONLY in the stable fingerprint (table identity + mutation trace) (same signature and version) is queued to the proof queue when the same new stable fingerprint is seen in two consecutive rounds
// (a one-round transient difference does not touch the record). Days whose signature/version changed, without a record or explicitly invalidated are queued immediately. watch=false (scan):
// writes only this last class and leaves the fingerprint difference to the watcher.
func (s *ColdTierService) provenSet(ctx context.Context, st tableState, watch bool) (proven map[string]bool, todo []string, err error) {
	db := s.db()
	rows, err := db.QueryContext(ctx, `SELECT DISTINCT day FROM cold_days ORDER BY day`)
	if err != nil {
		return nil, nil, err
	}
	var cand []string
	for rows.Next() {
		var d string
		if rows.Scan(&d) == nil {
			cand = append(cand, strings.TrimSpace(d))
		}
	}
	rows.Close()
	if rows.Err() != nil {
		return nil, nil, rows.Err()
	}
	proven = map[string]bool{}
	if len(cand) == 0 {
		return proven, nil, nil
	}
	blocks, err := s.unmergedBlockDays(ctx, cand[0], cand[len(cand)-1])
	if err != nil {
		return nil, nil, err
	}
	sigs, err := daySignatures(ctx, db, cand)
	if err != nil {
		return nil, nil, err
	}
	proofs, err := s.loadProofs(ctx, st.node, cand)
	if err != nil {
		return nil, nil, err
	}
	loc := s.serverLoc(ctx)
	if watch {
		s.tableTrackParts(st, cand, loc) // comparing parts with the previous round: affected days become "unverified"
	}
	plan := map[string][]lvDay{}
	for _, d := range cand {
		if blocks[d] || sigs[d] == "" {
			continue
		}
		fp := dayFingerprint(st.fps, partitionIDsOfDay(d, loc))
		r, have := proofs[d]
		sameProof := have && r.sig == sigs[d] && proofVerCurrent(r)
		// Validity: identity + mutation trace (fpStable). The row total/block range is NOT a validity test (the running month grows continuously).
		fresh := sameProof && fpStable(r.fp) == fpStable(fp)
		fpOnly := sameProof && !fresh && r.fp != "invalidated"
		s.tblMu.Lock()
		if s.fpSeen == nil {
			s.fpSeen = map[string]string{}
		}
		switch {
		case fresh:
			delete(s.fpSeen, d)
			if r.proven {
				proven[d] = true
			}
			if watch && !s.dayValidated(d) {
				if fpBlocks(r.fp) == fpBlocks(fp) {
					s.markHint(d) // the partition has not changed since the proof: verified without a query
				} else if pp := partitionIDsOfDay(d, loc); len(pp) > 0 && r.proven { // an unproven day is not read anyway: it needs no verification
					plan[pp[0]] = append(plan[pp[0]], lvDay{day: d, n: r.rows, archR: r.archR, proven: r.proven})
				}
			}
		case fpOnly:
			// Identity/mutation trace differs: the day is not read from the table in this round but the record is not rewritten until it is verified in two rounds.
			if watch {
				if s.fpSeen[d] == fpStable(fp) {
					delete(s.fpSeen, d)
					todo = append(todo, d)
				} else {
					s.fpSeen[d] = fpStable(fp)
				}
			}
		default:
			delete(s.fpSeen, d)
			todo = append(todo, d) // no record / the signature or version changed / invalidated: (re)proven in the background
		}
		s.tblMu.Unlock()
	}
	if watch {
		s.queueLightVerify(plan)
	}
	return proven, todo, nil
}

// tableWatchTick: one round of the watcher. If the switch is off it deletes the view and asks nothing. If there is no proven day it asks ClickHouse only once every tableIdleEvery rounds
// (for the proof queue). A normal round: one system.parts total + one system.mutations count in ClickHouse (+ one system.replicas row if replicated), read-only in PG;
// it does NOT WRITE to PG (the proof write is in the proof worker).
func (s *ColdTierService) tableWatchTick(ctx context.Context) {
	db := s.db()
	if db == nil || !s.chReady() || !s.tableReadEnabled(ctx) {
		s.tblSnap.Store(nil)
		return
	}
	gen := tableStateEpoch.Load() // generation first: if it increases during the round the view is not used
	snap := &tableSnap{gen: gen, at: time.Now(), proven: map[string]bool{}}
	var any bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM cold_day_table_proof WHERE proven)`).Scan(&any); err != nil {
		snap.why = "kanıt kayıtları okunamadı"
		s.tblSnap.Store(snap)
		return
	}
	if !any {
		s.tblIdle++
		snap.why = "kanıtlı gün yok"
		s.tblSnap.Store(snap)
		if s.tblIdle%tableIdleEvery != 1 {
			return
		}
	} else {
		s.tblIdle = 0
	}
	if s.restoreRunning(ctx) {
		snap.why = "restore sürüyor"
		s.tblSnap.Store(snap)
		return
	}
	st := s.tableStateUncached(ctx)
	s.tblMu.Lock()
	s.tbl = st // the proof job shares this round's read (no state query per proof)
	s.tblMu.Unlock()
	if !st.ok {
		snap.why = st.why
		s.tblSnap.Store(snap)
		return
	}
	proven, todo, err := s.provenSet(ctx, st, true)
	if err != nil {
		snap.why = "kanıt kümesi okunamadı"
		s.tblSnap.Store(snap)
		return
	}
	snap.ok, snap.node, snap.proven, snap.fps, snap.luuid = true, st.node, proven, st.fps, st.luuid
	s.tblSnap.Store(snap)
	if len(todo) > 0 {
		s.queueTableProof(todo)
	}
}

// StartTableWatcher: a single light watcher (60 s; wakes early when the generation changes, at most once every 3 s).
func (s *ColdTierService) StartTableWatcher(ctx context.Context) {
	go func() {
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
		tk := time.NewTicker(tableWatchEvery)
		defer tk.Stop()
		var last time.Time
		for {
			s.tableWatchTick(ctx)
			last = time.Now()
			logKickCauses(last)
			select {
			case <-ctx.Done():
				return
			case <-tk.C:
			case <-tableKick:
				// A round woken early also replaces the normal round: the counter is reset (otherwise every wake-up would be an extra round; lab: 1.4 statements per round).
				tk.Reset(tableWatchEvery)
			}
			// Rate protection: whatever wakes it (expiry, generation increase) at least tableKickMin between two rounds.
			if d := time.Since(last); d < tableKickMin {
				select {
				case <-ctx.Done():
					return
				case <-time.After(tableKickMin - d):
				}
			}
		}
	}()
}

// ---- proof job ----

// tableDaySQL: the condition for the day's UTC range.
func tableDayRange(day string) (string, error) {
	d, err := time.Parse("20060102", day)
	if err != nil {
		return "", err
	}
	f := func(t time.Time) string { return "toDateTime64('" + t.Format("2006-01-02 15:04:05") + "', 3, 'UTC')" }
	return "sql_timestamp >= " + f(d) + " AND sql_timestamp < " + f(d.Add(24*time.Hour)), nil
}

const tableRKeyExpr = `sipHash64(toString(log_id), toString(toUnixTimestamp64Milli(sql_timestamp)), toString(toUnixTimestamp64Milli(received_at)))`

// tableDigestSQL: the table-side digest: (rows, sum, xor) with the archive's columns, the received_at digest and the number of rows where columns absent from the archive differ from the default.
func tableDigestSQL(day string, archCols, extra []coldCol) (string, error) {
	rng, err := tableDayRange(day)
	if err != nil {
		return "", err
	}
	ex := "toUInt8(0)"
	if len(extra) > 0 {
		parts := make([]string, len(extra))
		for i, c := range extra {
			parts[i] = "toString(" + coldQuote(c.Name) + ") != toString(defaultValueOfTypeName('" + strings.ReplaceAll(c.Type, "'", "\\'") + "'))"
		}
		ex = "toUInt8(" + strings.Join(parts, " OR ") + ")"
	}
	return "SELECT count(), sum(h), groupBitXor(h), sum(r), groupBitXor(r), sum(ex) FROM (SELECT " + coldRowHash(archCols) + " AS h, " + tableRKeyExpr + " AS r, " + ex + " AS ex FROM " +
		coldActivityTbl + " FINAL WHERE " + rng + ") SETTINGS max_threads = 2", nil
}

type tableDigest struct {
	n, sum, x, rsum, rx, extra uint64
}

func (s *ColdTierService) tableDigest(ctx context.Context, day string, archCols, extra []coldCol) (tableDigest, error) {
	q, err := tableDigestSQL(day, archCols, extra)
	if err != nil {
		return tableDigest{}, err
	}
	var d tableDigest
	err = s.a.GM.Repo.Conn.QueryRow(chmem.Threads(chmem.WithLevel(ctx, chmem.MaxLevel), 2), q).Scan(&d.n, &d.sum, &d.x, &d.rsum, &d.rx, &d.extra)
	return d, err
}

func archiveRKeySQL(src string) string {
	return `SELECT count(), sum(r), groupBitXor(r) FROM (SELECT ` + tableRKeyExpr + ` AS r FROM ` + src + `) SETTINGS input_format_parquet_allow_missing_columns = 1, max_threads = 2`
}

// proofArchiveRKeyHook: test only; gives the archive's (log_id, sql_timestamp, received_at) digest from a source instead of files.
var proofArchiveRKeyHook func(ctx context.Context, s *ColdTierService, day string) (string, error)

// archiveRKey: the archive daily files' received_at digest ("count:sum:xor"); only three columns are read from the files.
func (s *ColdTierService) archiveRKey(ctx context.Context, day string) (string, error) {
	if proofArchiveRKeyHook != nil {
		return proofArchiveRKeyHook(ctx, s, day)
	}
	cfg, _, err := s.Config(ctx)
	if err != nil || !cfg.Enabled() {
		return "", errLf("arşiv kapalı", "the archive is disabled")
	}
	if d := s.reachCheck(ctx, cfg, true); !d.Up {
		return "", archiveDownError(d)
	}
	st, err := coldtier.Open(cfg)
	if err != nil {
		return "", err
	}
	files, err := s.coldDayFiles(ctx, day, day, nil)
	if err != nil || len(files) == 0 {
		return "", errLf("günün dosyaları okunamadı", "the day's files could not be read")
	}
	cols, err := loadColdColumns(ctx, s)
	if err != nil {
		return "", err
	}
	var n, sum, x uint64
	if err := s.a.GM.Repo.Conn.QueryRow(chmem.Threads(chmem.WithLevel(ctx, chmem.MaxLevel), 2), archiveRKeySQL(coldUnionSource(st, files, cols))).Scan(&n, &sum, &x); err != nil {
		return "", err
	}
	return fmt.Sprintf("%d:%016x:%016x", n, sum, x), nil
}

func fmtDigest(n, sum, x uint64) string { return fmt.Sprintf("%d:%016x:%016x", n, sum, x) }

// ProveDay: builds and writes the day's table proof. Error: the proof was not written (retried later). A day that cannot be proven is recorded together with the reason
// (not retried unless the same signature and fingerprint change).
func (s *ColdTierService) ProveDay(ctx context.Context, day string) error {
	if !s.chReady() || s.db() == nil {
		return errLf("depo hazır değil", "the store is not ready")
	}
	// The state is taken from the watcher's last round (if absent/old it is read once): no state query per proof. Replica agreement (queue empty, no lag, all active) was checked
	// BEFORE the fingerprint when the state was read; if it does not agree no record is touched.
	st := s.tableStateFresh(ctx, tableStateMaxAge)
	if !st.ok {
		return errLf("tablo durumu uygun değil: %s", "the table state is not suitable: %s", st.why)
	}
	g0 := s.track.gen(day) // flag generation: if during the proof the watcher sees a change affecting the day (the generation increases) the result is not made "verified"
	arch, err := s.archiveDays(ctx, []string{day})
	if err != nil {
		return err
	}
	a := arch[day]
	if a == nil || a.sig == "" {
		return errLf("günün arşiv kaydı yok", "the day has no archive record")
	}
	blocks, err := s.unmergedBlockDays(ctx, day, day)
	if err != nil {
		return err
	}
	if blocks[day] {
		return errLf("günün birleşmemiş blok dosyası var", "the day has unmerged block files")
	}
	loc := s.serverLoc(ctx)
	parts := partitionIDsOfDay(day, loc)
	fp1 := dayFingerprint(st.fps, parts)
	rec := tableProofRow{sig: a.sig, ver: tableProofVersion, fp: fp1}
	// If the light verification measured this day and the record was rewritten with the same facts (by another node) in the meantime the content digest is not computed.
	if s.confirmFromFacts(ctx, day, st.node, a.sig, fp1, g0) {
		return nil
	}
	changed := func() error {
		s.queueTableProof([]string{day})
		return errLf("tablo kanıt sırasında değişti", "the table changed while proving")
	}
	finish := func() error {
		if s.track.gen(day) != g0 {
			return changed()
		}
		if !rec.proven {
			rec.ver = unprovenProofVer
		}
		if err := s.storeTableProof(ctx, day, st.node, rec); err != nil {
			return err
		}
		if rec.proven { // an unproven day does not count as "verified": the old "proven" record in the snapshot stays unusable for this day
			s.track.mark(day, g0)
		}
		return nil
	}
	// finishUnproven: before writing the "unproven" result the replica state and fingerprint are read again once; the result may have come out because of replica lag (partial fetch/merge) at that time
	// and must not drop a PROVEN record by mistake. If the state is not suitable or the fingerprint changed nothing is written.
	finishUnproven := func() error {
		st3 := s.tableStateFresh(ctx, 0)
		if !st3.ok || st3.node != st.node || fpStable(dayFingerprint(st3.fps, parts)) != fpStable(fp1) || tableStateEpoch.Load() != st.epoch {
			return errLf("tablo kanıt sırasında değişti", "the table changed while proving")
		}
		return finish()
	}
	if a.colsDiffer || len(a.cols) == 0 {
		rec.reason = "günlük dosyaların sütun listesi ortak değil ya da özet okunamadı"
		return finish()
	}
	cur, err := loadColdColumns(ctx, s)
	if err != nil {
		return err
	}
	have := map[string]bool{}
	for _, c := range a.cols {
		have[c.Name] = true
	}
	var extra []coldCol
	for _, c := range cur {
		if !have[c.Name] {
			extra = append(extra, c)
		}
	}
	// The table side comes FIRST (2.0.141 lab build 26, F-26-2): it is one cheap scan of the day's own partition. The archive-side dedup digest of a duplicate day reads the WHOLE archive day
	// (lab: 6.45 M rows, 4-5.6 GiB of ClickHouse memory, 30-55 s, retried forever) and used to run BEFORE this; a day whose table rows are gone (retention / disk guard) never needed it.
	td, err := s.tableDigest(ctx, day, a.cols, extra)
	if err != nil {
		// A transient error (timeout, connection) never drops a proven record; if there is no record it is written with the reason (not retried unless the same signature+fingerprint change).
		if old, _ := s.loadProofs(ctx, st.node, []string{day}); old[day].proven && old[day].sig == a.sig {
			return err
		}
		rec.reason = "tablo özeti hesaplanamadı: " + trunc(err.Error(), 200)
		return finish()
	}
	// Archive only: the table holds NO row of the day (the hot tier dropped the month by retention or the disk guard) while the archive holds it. There is nothing to prove against: the day is classified as
	// what it is and recorded (not retried unless the signature/fingerprint change); the archive is not read. Same outcome as before (unproven: table 0 rows differs from the archive), without the heavy read.
	if archiveOnlyDay(td.n, a.n) {
		if tableStateEpoch.Load() != st.epoch {
			return errLf("tablo kanıt sırasında değişti", "the table changed while proving")
		}
		rec.rows = 0
		rec.reason = archiveOnlyReason(a.n)
		return finishUnproven()
	}
	// A day with a duplicate key (coldtier_dedup.go): the archive digest is recomputed with the newest version per key (the recorded digest totals the raw rows, duplicates included).
	dupArchR := ""
	if dd := s.dupDaySet(ctx, day, day); dd[day] {
		n, sm, xx, rk, derr := s.dedupArchiveDigest(ctx, day, a.cols)
		if derr != nil {
			return derr
		}
		a.n, a.sum, a.x, dupArchR = n, sm, xx, rk
	}
	// If a product path (generation) changed data during the proof the result is not written. On another (non-product) change the fingerprint will differ from the record in the next round and the day will be
	// proven again: so the state is not read again.
	if tableStateEpoch.Load() != st.epoch {
		return errLf("tablo kanıt sırasında değişti", "the table changed while proving")
	}
	rec.rows = int64(td.n)
	switch {
	case td.extra != 0:
		rec.reason = "arşivde olmayan sütunlarda varsayılandan farklı değer var"
		return finishUnproven()
	case td.n != a.n || td.sum != a.sum || td.x != a.x:
		rec.reason = fmt.Sprintf("tablo özeti arşivle tutmuyor (tablo %d satır, arşiv %d satır)", td.n, a.n)
		// If the difference is exactly the rows in sealed quarantine say the reason (2.0.140 lab4): these are rows that were not taken into the archive by administrator decision and sit in the locked quarantine; the day is not
		// proven for that reason (if read from the table the rows not in the archive would be visible too), it is not missing or lost.
		if td.n > a.n {
			if qn, ids := s.sealedQuarantineOfDay(ctx, day); qn > 0 && uint64(qn) == td.n-a.n {
				rec.reason = fmt.Sprintf("tabloda arşivde olmayan %d satır var: hepsi mühürlü karantinada (yönetici kararı #%s); tablo %d, arşiv %d satır", qn, ids, td.n, a.n)
			}
		}
		return finishUnproven()
	default:
		archR, err := s.knownArchiveRKey(ctx, day, a.sig)
		if err != nil {
			return err
		}
		if dupArchR != "" {
			archR = dupArchR // duplicate day: the previous raw digest is invalid
		}
		if archR == "" {
			if archR, err = s.archiveRKey(ctx, day); err != nil {
				return err
			}
		}
		rec.archR = archR
		if archR != fmtDigest(td.n, td.rsum, td.rx) {
			rec.reason = "received_at özeti arşivle tutmuyor"
			return finishUnproven()
		}
		rec.proven = true
	}
	return finish()
}

// knownArchiveRKey: the archive received_at digest already read for the same archive signature (from the record of any node and ANY proof version: the archive-side
// is independent of the fingerprint definition, so the tp-v1 -> tp-v2 re-proof does not read the archive files); "" if none.
func (s *ColdTierService) knownArchiveRKey(ctx context.Context, day, sig string) (string, error) {
	var r string
	err := s.db().QueryRowContext(ctx, `SELECT arch_r FROM cold_day_table_proof WHERE day = $1 AND signature = $2 AND arch_r <> '' LIMIT 1`, day, sig).Scan(&r)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return r, err
}

// storeTableProof: writes the proof row; if the row's content (signature, version, fingerprint, result, reason, row count, archive digest) is THE SAME nothing is written
// (two nodes producing the same proof or a duplicate job does not change the row, verified_at does not move).
func (s *ColdTierService) storeTableProof(ctx context.Context, day, node string, r tableProofRow) error {
	res, err := s.db().ExecContext(ctx, `INSERT INTO cold_day_table_proof AS p (day, node, signature, proof_ver, tbl_fp, proven, reason, table_rows, arch_r, verified_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, NOW())
		ON CONFLICT (day, node) DO UPDATE SET signature = EXCLUDED.signature, proof_ver = EXCLUDED.proof_ver, tbl_fp = EXCLUDED.tbl_fp, proven = EXCLUDED.proven,
		reason = EXCLUDED.reason, table_rows = EXCLUDED.table_rows, arch_r = EXCLUDED.arch_r, verified_at = EXCLUDED.verified_at
		WHERE (p.signature, p.proof_ver, p.tbl_fp, p.proven, p.reason, p.table_rows, p.arch_r) IS DISTINCT FROM
		(EXCLUDED.signature, EXCLUDED.proof_ver, EXCLUDED.tbl_fp, EXCLUDED.proven, EXCLUDED.reason, EXCLUDED.table_rows, EXCLUDED.arch_r)`,
		day, node, r.sig, r.ver, r.fp, r.proven, trunc(r.reason, 300), r.rows, r.archR)
	if err == nil {
		if n, _ := res.RowsAffected(); n > 0 {
			s.proofWrites.Add(n)
		} else if !r.proven {
			// Same result: the unproven day was evaluated again and did not change. The evaluation time (verified_at) still moves on, otherwise every sweep would
			// pick the same oldest days and the next ones would never be evaluated (the QueueUnprovenDays limit). A proven record's verified_at stays (rule above).
			_, err = s.db().ExecContext(ctx, `UPDATE cold_day_table_proof SET verified_at = NOW() WHERE day = $1 AND node = $2 AND NOT proven AND signature = $3 AND proof_ver = $4`, day, node, r.sig, r.ver)
		}
	}
	return err
}

// InvalidateTableProofs: invalidates the days' proof (the archive digest is kept: re-proving does not read the files). Called by paths that change data; the real protection
// is the fingerprint, this explicit invalidation is an extra measure.
func (s *ColdTierService) InvalidateTableProofs(ctx context.Context, days ...string) {
	defer bumpTableGen() // first the PG record, then the generation: the watcher cannot publish a stale record with the new generation
	if s == nil || s.db() == nil || len(days) == 0 {
		return
	}
	if _, err := s.db().ExecContext(ctx, `UPDATE cold_day_table_proof SET proven = FALSE, tbl_fp = 'invalidated', reason = 'geçersiz kılındı' WHERE day = ANY($1)`, pq.Array(days)); err != nil {
		log.Printf("[cold] could not invalidate the table proof: %v", err)
	}
}

// InvalidateTableProofsMonth: invalidates the proof of the days of a month partition (YYYYMM, server time zone) (including a day before/after for the UTC day offset margin).
func (s *ColdTierService) InvalidateTableProofsMonth(ctx context.Context, month string) {
	defer bumpTableGen()
	t, err := time.Parse("200601", month)
	if err != nil || s == nil || s.db() == nil {
		return
	}
	lo, hi := t.AddDate(0, 0, -2).Format("20060102"), t.AddDate(0, 1, 1).Format("20060102")
	if _, err := s.db().ExecContext(ctx, `UPDATE cold_day_table_proof SET proven = FALSE, tbl_fp = 'invalidated', reason = 'geçersiz kılındı' WHERE day >= $1 AND day <= $2`, lo, hi); err != nil {
		log.Printf("[cold] could not invalidate the table proof: %v", err)
	}
}

// queueTableProof: queues the days that cannot be proven to the background worker (the request does not wait). The queue is bounded.
func (s *ColdTierService) queueTableProof(days []string) {
	if len(days) == 0 {
		return
	}
	// While the kill switch is off no proof job is queued (proveNext also discards what is in the queue).
	if !s.tableReadEnabled(context.Background()) {
		return
	}
	sort.Strings(days)
	now := time.Now()
	dayVerifyState.Lock()
	for _, d := range days {
		if len(dayVerifyState.proveQueued) >= tableProofQueueMax {
			break
		}
		if proofBackedOff(d, now) { // failed on ClickHouse memory/time recently (F-26-2): not queued again before its back-off ends
			continue
		}
		dayVerifyState.proveQueued[d] = true
	}
	start := !dayVerifyState.running
	dayVerifyState.running = true
	dayVerifyState.Unlock()
	if start {
		go func() {
			time.Sleep(dayVerifyStartDelay)
			s.dayVerifyWorker()
		}()
	}
}

// ProveAfterExport: when the transfer finalises a day (the last file of the sequence) it queues the day to the proof queue immediately; the day is proven without anyone querying.
// The table still holds the day at this moment (the partition drop comes later). The same single worker, the same rate; after the verification queue.
func (s *ColdTierService) ProveAfterExport(day string) {
	s.queueTableProof([]string{strings.TrimSpace(day)})
}

// tableProofSweepFirst / tableProofSweepEvery: the first scan delay after startup and the repeat interval (tests lengthen them).
var tableProofSweepFirst = 2 * time.Minute

const tableProofSweepEvery = 24 * time.Hour

// QueueUnprovenDays: queues all archive days that have no record or are stale (signature, version or fingerprint mismatch) to the proof queue; returns how many days were queued.
// It writes NOTHING to ClickHouse: a day that cannot be proven continues to be read from the archive. The queue limit and rate are the same (single worker, wait between days).
// If the table state is not suitable (replica disagreement etc.) it returns 0; the next round retries. If the kill switch is off nothing is written.
// 2.0.140 lab5 (B2): in addition, of the days that stayed unproven, those whose last evaluation is older than tableUnprovenRecheckEvery (oldest first, at most
// tableUnprovenRecheckMax days) are evaluated again: the reason may have changed or the day may have become provable (e.g. a quarantine decision taken later:
// the signature and fingerprint do not change then, so such a day used to be looked at never again).
func (s *ColdTierService) QueueUnprovenDays(ctx context.Context) int {
	return s.queueUnprovenDays(ctx, tableUnprovenRecheckEvery)
}

const (
	tableUnprovenRecheckEvery = 20 * time.Hour // for the sweep (24 h) and the first start
	tableUnprovenOnDemandAge  = time.Hour      // when the admin opens the archive screen
	tableUnprovenRecheckMax   = 10             // at most this many unproven days are evaluated again per run (bounded work)
)

func (s *ColdTierService) queueUnprovenDays(ctx context.Context, recheckAge time.Duration) int {
	db := s.db()
	if db == nil || !s.chReady() || !s.tableReadEnabled(ctx) {
		return 0
	}
	if s.restoreRunning(ctx) {
		return 0
	}
	st := s.tableStateFresh(ctx, tableStateMaxAge)
	if !st.ok {
		return 0
	}
	_, todo, err := s.provenSet(ctx, st, false)
	if err != nil {
		return 0
	}
	todo = append(todo, s.staleUnprovenDays(ctx, st.node, recheckAge, tableUnprovenRecheckMax)...)
	seen := map[string]bool{}
	out := todo[:0]
	for _, d := range todo {
		if !seen[d] {
			seen[d], out = true, append(out, d)
		}
	}
	s.queueTableProof(out)
	return len(out)
}

// staleUnprovenDays: unproven archive days whose last evaluation is older than recheckAge, oldest evaluation first.
func (s *ColdTierService) staleUnprovenDays(ctx context.Context, node string, recheckAge time.Duration, limit int) []string {
	rows, err := s.db().QueryContext(ctx, `SELECT trim(p.day) FROM cold_day_table_proof p WHERE p.node = $1 AND NOT p.proven AND p.tbl_fp <> 'invalidated'
		AND p.verified_at < NOW() - make_interval(secs => $2) AND EXISTS (SELECT 1 FROM cold_days c WHERE trim(c.day) = trim(p.day)) ORDER BY p.verified_at LIMIT $3`,
		node, recheckAge.Seconds(), limit)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var d string
		if rows.Scan(&d) == nil {
			out = append(out, d)
		}
	}
	return out
}

var unprovenOnDemand struct {
	sync.Mutex
	last time.Time
}

// RecheckUnprovenOnOpen: when the admin opens the archive screen (summary / missing days), queues the stale unproven days in the background. The request does
// not wait; at most once per 10 minutes per process; the work is bounded by the limits above.
func (s *ColdTierService) RecheckUnprovenOnOpen() {
	if s == nil {
		return
	}
	unprovenOnDemand.Lock()
	if time.Since(unprovenOnDemand.last) < 10*time.Minute {
		unprovenOnDemand.Unlock()
		return
	}
	unprovenOnDemand.last = time.Now()
	unprovenOnDemand.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if n := s.queueUnprovenDays(ctx, tableUnprovenOnDemandAge); n > 0 {
			log.Printf("[cold] archive screen opened: %d archive days queued for a table proof round (the queue, not the number of unproven days shown on the screen)", n)
		}
	}()
}

// StartTableProofSweep: at startup (with a short delay) and once a day queues unproven/stale days; an upgraded system reaches the proven state without waiting for a query.
func (s *ColdTierService) StartTableProofSweep(ctx context.Context) {
	go func() {
		wait := tableProofSweepFirst
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
			if cfg, _, err := s.Config(ctx); err == nil && cfg.Enabled() {
				if n := s.QueueUnprovenDays(ctx); n > 0 {
					log.Printf("[cold] %d archive days queued for a table proof round (the queue, not the number of unproven days shown on the screen)", n)
				}
			}
			wait = tableProofSweepEvery
		}
	}()
}

// proveNext: proves the oldest day in the queue; false if there is no work. It runs in the SAME worker as the archive day verifier, in order (heavy scans do not run concurrently).
func (s *ColdTierService) proveNext() bool {
	dayVerifyState.Lock()
	var day string
	for d := range dayVerifyState.proveQueued {
		if day == "" || d > day {
			day = d // the newest day first: the latest reports speed up first
		}
	}
	if day == "" {
		dayVerifyState.Unlock()
		return false
	}
	delete(dayVerifyState.proveQueued, day)
	dayVerifyState.Unlock()
	if !s.tableReadEnabled(context.Background()) {
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	if pid, ok := strings.CutPrefix(day, lvPrefix); ok {
		if err := s.lightVerify(ctx, pid); err != nil {
			log.Printf("[cold] light verification %s: %v (the days are read from the archive)", pid, err)
		}
		return true
	}
	err := s.ProveDay(ctx, day)
	wait := recordProofOutcome(day, err, time.Now())
	if err != nil {
		if wait > 0 {
			log.Printf("[cold] day table proof %s: %v (the day is read from the archive; next try in %s)", day, err, wait.Round(time.Minute))
		} else {
			log.Printf("[cold] day table proof %s: %v (the day is read from the archive)", day, err)
		}
	}
	return true
}

// ---- union ----

// tableSection: the arm where the rows older than the hot boundary of proven days are read from the table (with the same flag columns as in the hot arm).
func tableSection(flagHot, cut string, days map[string]bool) string {
	return "SELECT *" + flagHot + " FROM global_db_activity_logs FINAL WHERE sql_timestamp < toDateTime64('" + cut + "', 3, 'UTC') AND " + dayRangesCond(days)
}

func daysMinus(all []string, minus map[string]bool) map[string]bool {
	out := map[string]bool{}
	for _, d := range all {
		if !minus[d] {
			out[d] = true
		}
	}
	return out
}

// sealedQuarantineOfDay: the row total and ids ("1, 2, 4") of the sealed quarantine decisions belonging only to this day. A decision covering more than one day is not counted (its distribution over days is unknown).
func (s *ColdTierService) sealedQuarantineOfDay(ctx context.Context, day string) (int64, string) {
	rows, err := s.db().QueryContext(ctx, `SELECT id, rows FROM cold_late_exceptions WHERE state = 'sealed' AND superseded_at IS NULL AND cardinality(days) = 1 AND days[1] = $1 ORDER BY id`, day)
	if err != nil {
		return 0, ""
	}
	defer rows.Close()
	var n int64
	var ids []string
	for rows.Next() {
		var id, r int64
		if rows.Scan(&id, &r) == nil {
			n += r
			ids = append(ids, strconv.FormatInt(id, 10))
		}
	}
	return n, strings.Join(ids, ", #")
}
