// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/qubesight/control-plane/internal/chmut"
	"github.com/qubesight/control-plane/internal/coldtier"
)

// The last check immediately before dropping a hot month (third review, remaining risk vi). HotDropAllowed may have said "allowed" seconds/minutes ago; DROP PARTITION, however, is applied on ALL replicas of a replicated
// table (HA cluster). So immediately before the DROP:
//
//  1. this node's replica is SYNCED with the other replicas (SYSTEM SYNC REPLICA <table> LIGHTWEIGHT, 60 s): parts that arrived on another node but have not yet landed here land first and change hot_mod_at.
//     Plain SYSTEM SYNC REPLICA waits for EVERY entry in the queue (merges included); on a busy HA pair it does not finish in 60 s and leaves the hot drop open (2.0.138 N1). LIGHTWEIGHT waits only for
//     the GET_PART / ATTACH_PART / DROP entries up to the sync point, it does not wait for merges;
//  2. in system.replicas the replica must not be read-only, the Keeper session must be alive and with no exception (zookeeper_exception = "), the log pointer must have passed the last entry (log_pointer = log_max_index + 1) and the delay must be small;
//     also in system.replication_queue there must be no pending GET_PART / ATTACH_PART / REPLACE_RANGE entry for a part of the MONTH BEING DROPPED. (The old check would have required queue_size = 0 for the WHOLE table:
//     that would also count the merges and fetches of the current month and reject every drop on a busy pair.) Otherwise there may be a part on another replica we have not yet seen: it is not dropped;
//  3. HotDropAllowed is run AGAIN and row-by-row proof (in the archive OR in the sealed quarantine) is added for quarantined days; new parts that land after the sync make the day "stale" and block the drop.
//
// The gap remaining in ClickHouse after these three steps: an insert processed AFTER the DROP's block number is allocated is already outside the dropped range (it is not dropped); an insert processed BEFORE allocation
// is seen by (2) because it is in the replication log. No separate query is made through the other node's API (the product offers no such endpoint; remote_servers is not defined in the cluster).
func (s *ColdTierService) preDropCheck(ctx context.Context, cfg coldtier.Config, month string) error {
	_, err := s.preDropCheckPeers(ctx, cfg, month)
	return err
}

// preDropCheckPeers is the form of preDropCheck that also returns the peer replica state (N2): when the peer is down the drop is NOT REFUSED (see below) but the record says "peer was unreachable".
//
// N2 (decision): the drop is not refused while the peer replica is down/unreachable. There is no loss path: (a) every accepted insert is in the Keeper log and this node syncs it before dropping
// (LIGHTWEIGHT SYNC + log pointer + no pending fetch entry for the month); (b) when the peer returns it applies the same DROP_RANGE entry, i.e. it also drops the dropped range; (c) refusing
// would fill the disk of the only surviving node (the hot drop is needed in exactly that situation). In addition HotDropAllowed re-proves that every row is in the archive or in the sealed quarantine.
func (s *ColdTierService) preDropCheckPeers(ctx context.Context, cfg coldtier.Config, month string) (replicaPeers, error) {
	peers, err := s.syncReplicasForDrop(ctx, month)
	if err != nil {
		return peers, err
	}
	// A failed last check is remembered for 10 minutes: so that the per-minute lifecycle round does not redo the same expensive proof every minute.
	s.mu.Lock()
	if at, ok := s.dropFailedAt[month]; ok && s.now().Sub(at) < 10*time.Minute {
		why := s.dropFailedWhy[month]
		s.mu.Unlock()
		return peers, fmt.Errorf("%s (son deneme %s, 10 dakika sonra yeniden denenir)", why, at.Format("15:04:05"))
	}
	s.mu.Unlock()
	ok, why := s.hotDropAllowed(ctx, cfg, month, true)
	if ok {
		// Live store check (2.0.140, WP3): even if the PostgreSQL record says "in the archive", immediately before the DROP the store must be reachable RIGHT NOW and every daily object of the month must be visible in the store at its pinned
		// version, with its lock in the future. While the store is down (network, witness node, MinIO) the hot data may be the single copy: it is not dropped. The result is not remembered for 10 min
		// (when the store returns the next round drops).
		if lerr := s.hotDropStoreLive(ctx, cfg, month); lerr != nil {
			return peers, lerr
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !ok {
		if s.dropFailedAt == nil {
			s.dropFailedAt, s.dropFailedWhy = map[string]time.Time{}, map[string]string{}
		}
		s.dropFailedAt[month], s.dropFailedWhy[month] = s.now(), why
		return peers, fmt.Errorf("%s", why)
	}
	delete(s.dropFailedAt, month)
	return peers, nil
}

// Replication lag threshold: even after SYSTEM SYNC REPLICA, the age at the tip of the replica's queue (system.replicas.absolute_delay, s) exceeding this value counts as "not equal".
const coldReplicaMaxDelaySec = 30

// coldReplicaSyncTimeout: the wait limit of SYSTEM SYNC REPLICA (shortened in tests).
var coldReplicaSyncTimeout = 60 * time.Second

// coldReplicaRow holds the fields read from system.replicas / system.replication_queue that enter the drop decision.
type coldReplicaRow struct {
	// MonthQueue: the number of pending fetch/attach/merge entries for a part of the dropped month (other months are not counted); PartsToCheck: the number of parts (lost/suspect) the replica has taken for verification.
	MonthQueue, PartsToCheck               uint64
	LogPointer, LogMaxIndex, AbsoluteDelay uint64
	ReadOnly, SessionExpired               uint8
	ZKException                            string
}

// replicaPeers is the state of the peer replicas (N2): if ActiveReplicas < TotalReplicas at least one peer does not appear active in Keeper (down or unreachable).
type replicaPeers struct{ Total, Active uint64 }

// Down is the number of unreachable peers.
func (p replicaPeers) Down() uint64 {
	if p.Active >= p.Total {
		return 0
	}
	return p.Total - p.Active
}

// (The system.replicas columns are a mix of UInt32/UInt64/UInt8: clickhouse-go does not scan into a different width; the query converts all of them to toUInt64. The old code scanned directly into uint64 and on a real
// ClickHouse it would also have rejected every drop with the error "converting UInt32 to *uint64": the second half of H1, found with a real two-replica test.)
// replicaLagReason says that the replica is not synced enough for the DROP ("" = synced). In ClickHouse log_pointer means "the NEXT log entry to be copied": on a fully synced
// replica log_pointer = log_max_index + 1 (measured on a real HA pair: 27286/27285, 25008/25007, 2/1; 0/0 when the log is empty). An equality (==) check would have rejected
// EVERY drop in every replicated cluster (fourth review H1). The correct one: while the log has entries (log_max_index > 0), if the pointer has not passed the last entry (log_pointer <= log_max_index) the replica
// has not reached the tip of the log. Besides this, the dropped month must have no pending fetch/attach entry, the Keeper session must be alive and there must be no exception, it must not be read-only and absolute_delay must be small.
func replicaLagReason(r coldReplicaRow) string {
	if r.ReadOnly != 0 || r.SessionExpired != 0 || r.ZKException != "" || r.MonthQueue != 0 || r.PartsToCheck != 0 || (r.LogMaxIndex > 0 && r.LogPointer <= r.LogMaxIndex) || r.AbsoluteDelay > coldReplicaMaxDelaySec {
		return fmt.Sprintf("replika eşit değil (bu ayın bekleyen çekme/ekleme/birleştirme girdisi %d, doğrulanacak parça %d, günlük işaretçisi %d / denetim başındaki son girdi %d, gecikme %d sn, salt-okunur %d, Keeper oturumu kapandı %d, Keeper istisnası %q): başka replikada henüz görülmemiş parça olabilir",
			r.MonthQueue, r.PartsToCheck, r.LogPointer, r.LogMaxIndex, r.AbsoluteDelay, r.ReadOnly, r.SessionExpired, r.ZKException)
	}
	return ""
}

// syncReplicasForDrop syncs the replica on the replicated activity table and verifies the sync; does nothing if the table is not replicated (single node).
func (s *ColdTierService) syncReplicasForDrop(ctx context.Context, month string) (replicaPeers, error) {
	return syncReplicasForTable(ctx, s.a.GM.Repo.Conn, coldActivityTbl, month)
}

var coldMonthID = regexp.MustCompile(`^[0-9]{6}$`)

// syncReplicasForTable is the form of syncReplicasForDrop parametrised by the table name (the real two-replica ClickHouse proof runs it on a throwaway table). month: the partition id of the dropped month (YYYYMM).
func syncReplicasForTable(ctx context.Context, conn driver.Conn, table, month string) (replicaPeers, error) {
	var peers replicaPeers
	if !coldMonthID.MatchString(month) {
		return peers, errLf("düşürülecek ay kimliği geçersiz: %q", "the month id to drop is invalid: %q", month)
	}
	var n uint64
	if err := conn.QueryRow(ctx, `SELECT count() FROM system.replicas WHERE database = currentDatabase() AND table = ?`, table).Scan(&n); err != nil {
		return peers, fmt.Errorf("ClickHouse okunamadı: %w", err)
	}
	if n == 0 {
		return peers, nil // unreplicated table: no other replica
	}
	// The tip of the log (Keeper) is read BEFORE the sync: on a busy pair, while inserts continue, log_max_index advances after the sync too and the "pointer passed the last entry" condition would always fail.
	// The right proof: after the sync the pointer must have passed every entry that WAS in the log at the start of the check (later ones are allocated after the DROP's block number or are its own entries).
	var snapMax uint64
	if err := conn.QueryRow(ctx, `SELECT toUInt64(log_max_index) FROM system.replicas WHERE database = currentDatabase() AND table = ?`, table).Scan(&snapMax); err != nil {
		return peers, fmt.Errorf("ClickHouse okunamadı: %w", err)
	}
	sctx, cancel := context.WithTimeout(ctx, coldReplicaSyncTimeout)
	defer cancel()
	// SYSTEM SYNC REPLICA ... LIGHTWEIGHT waits on the server (up to receive_timeout, default 300 s; the client's 60 s cannot end it), so it is not sent: the log is pulled
	// (SYNC REPLICA ... PULL waits for nothing) and the lightweight entries of that moment are waited for from here, within sctx (chmut.SyncReplica).
	if err := chmut.SyncReplica(sctx, conn, "", table, false); err != nil {
		if !lightweightSyncUnsupported(err) {
			return peers, wrapL("replika eşitlenemedi: ", "the replica could not be synced: ", err)
		}
		// An old ClickHouse without PULL/LIGHTWEIGHT: plain sync (the server waits for it up to receive_timeout; it also waits for merges; on timeout the drop is refused, i.e. it fails in the safe direction).
		if err := conn.Exec(sctx, "SYSTEM SYNC REPLICA `"+table+"`"); err != nil {
			return peers, wrapL("replika eşitlenemedi: ", "the replica could not be synced: ", err)
		}
	}
	var r coldReplicaRow
	if err := conn.QueryRow(ctx, `SELECT toUInt64(log_pointer), toUInt64(absolute_delay), toUInt8(is_readonly), toUInt8(is_session_expired), zookeeper_exception, toUInt64(total_replicas), toUInt64(active_replicas)
		FROM system.replicas WHERE database = currentDatabase() AND table = ?`, table).
		Scan(&r.LogPointer, &r.AbsoluteDelay, &r.ReadOnly, &r.SessionExpired, &r.ZKException, &peers.Total, &peers.Active); err != nil {
		return peers, fmt.Errorf("ClickHouse okunamadı: %w", err)
	}
	r.LogMaxIndex = snapMax
	var err error
	if r.MonthQueue, err = replicaMonthQueue(ctx, conn, table, month); err != nil {
		return peers, err
	}
	var parts uint64
	if err := conn.QueryRow(ctx, `SELECT toUInt64(parts_to_check) FROM system.replicas WHERE database = currentDatabase() AND table = ?`, table).Scan(&parts); err != nil {
		return peers, fmt.Errorf("ClickHouse okunamadı: %w", err)
	}
	r.PartsToCheck = parts
	if why := replicaLagReason(r); why != "" {
		return peers, fmt.Errorf("%s", why)
	}
	return peers, nil
}

// replicaMonthQueue is the number of pending entries in this replica's queue for a part of the dropped month: GET_PART, ATTACH_PART, REPLACE_RANGE and (a merge entry for which this replica has no source parts
// DOWNLOADS the merged part) MERGE_PARTS / MUTATE_PART. Since only that month's entries are counted, the merges of other (current) months do not leave the drop open; DROP_RANGE is not counted.
// The same set as new_part_name LIKE '<month>\_%' (part name 202609_<min>_<max>_<level>).
func replicaMonthQueue(ctx context.Context, conn driver.Conn, table, month string) (uint64, error) {
	var n uint64
	if err := conn.QueryRow(ctx, `SELECT count() FROM system.replication_queue WHERE database = currentDatabase() AND table = ? AND type != 'DROP_RANGE' AND new_part_name LIKE ?`,
		table, month+`\_%`).Scan(&n); err != nil {
		return 0, fmt.Errorf("ClickHouse okunamadı: %w", err)
	}
	return n, nil
}

// lightweightSyncUnsupported says that ClickHouse does not recognise the "SYNC REPLICA ... PULL/LIGHTWEIGHT" syntax (an old version): a syntax error (code 62).
func lightweightSyncUnsupported(err error) bool {
	var ex *clickhouse.Exception
	if errors.As(err, &ex) {
		return ex.Code == 62
	}
	return false
}

// hotDropStoreLive verifies the locked store LIVE immediately before a hot month is dropped: (1) the reachability gate + a fresh probe (is the store visible from this process right now), (2) every daily data file and its manifest of the month (a day before/after
// with the time zone margin) can be found in the store at its PINNED version, the lock mode is the mode in the setting and the lock end is in the future. If one does not hold it does not return nil:
// it is not dropped and the reason is stated in two languages.
func (s *ColdTierService) hotDropStoreLive(ctx context.Context, cfg coldtier.Config, month string) error {
	mt, err := time.Parse("200601", month)
	if err != nil {
		return errLf("ay okunamadı", "the month could not be parsed")
	}
	d := s.reachCheck(ctx, cfg, true)
	if d.Up {
		// The cached decision is not enough: DROP cannot be undone, so this check always makes a fresh probe.
		s.reachRun(ctx, cfg)
		d, _ = s.reachCached()
	}
	if !d.Up {
		why, whyEN := reachReasonText(d.Reason)
		det := ""
		if d.Detail != "" {
			det = ": " + trunc(d.Detail, 120)
		}
		return errLfLang("arşive şu an ulaşılamıyor: düşürülmedi (%s: %s%s)", []any{cfg.Endpoint, why, det}, "the archive is unreachable right now: nothing was dropped (%s: %s%s)", []any{cfg.Endpoint, whyEN, det})
	}
	d0, d1 := mt.AddDate(0, 0, -1).Format("20060102"), mt.AddDate(0, 1, 0).Format("20060102")
	rows, err := s.db().QueryContext(ctx, `SELECT trim(day), batch, data_key, data_version, data_read_version, manifest_key, manifest_version, manifest_read_version
		FROM cold_days WHERE day >= $1 AND day <= $2 ORDER BY day, batch`, d0, d1)
	if err != nil {
		return errLf("PostgreSQL okunamadı: %v", "PostgreSQL could not be read: %v", err)
	}
	type obj struct{ what, key, ver string }
	var objs []obj
	for rows.Next() {
		var day, dk, dv, dr, mk, mv, mr string
		var batch int
		if err := rows.Scan(&day, &batch, &dk, &dv, &dr, &mk, &mv, &mr); err != nil {
			rows.Close()
			return err
		}
		objs = append(objs, obj{fmt.Sprintf("%s/%d veri", day, batch), dk, firstNonEmpty(dv, dr)})
		if mk != "" {
			objs = append(objs, obj{fmt.Sprintf("%s/%d manifest", day, batch), mk, firstNonEmpty(mv, mr)})
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if len(objs) == 0 {
		return nil // no daily file record for this month: hotDropAllowed already decided by another path (quarantine/day check)
	}
	st, err := coldtier.Open(cfg)
	if err != nil {
		return errLf("kilitli depo açılamadı: %v", "the locked store could not be opened: %v", err)
	}
	cctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	now := s.now()
	mode := cfg.ObjectLockMode()
	var mu sync.Mutex
	var bad []string
	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for _, o := range objs {
		wg.Add(1)
		sem <- struct{}{}
		go func(o obj) {
			defer wg.Done()
			defer func() { <-sem }()
			fail := func(why string) {
				mu.Lock()
				bad = append(bad, o.what+": "+why)
				mu.Unlock()
			}
			if o.ver == "" {
				fail("sürüm sabitlenmemiş")
				return
			}
			oc, err := st.StatVersion(cctx, o.key, o.ver)
			switch {
			case err != nil:
				fail("depoda bulunamadı/okunamadı")
			case oc.Mode != mode:
				fail("kilit kipi " + orStr(oc.Mode, "yok"))
			case !oc.Until.After(now):
				fail("kilit süresi dolmuş")
			}
		}(o)
	}
	wg.Wait()
	if len(bad) > 0 {
		sort.Strings(bad)
		shown := bad
		if len(shown) > 3 {
			shown = shown[:3]
		}
		return errLf("arşivde %d nesne doğrulanamadı: düşürülmedi (%s)", "%d objects could not be verified in the archive: nothing was dropped (%s)", len(bad), strings.Join(shown, "; "))
	}
	return nil
}

// DropPlan runs the last check immediately before dropping a hot month (preDropCheckPeers: peer replica sync + HotDropAllowed + live store check) WITHOUT dropping anything:
// the "plan" form. If the month can be dropped ok=true; otherwise the refusal reason. Used by the dry-run command (-cold-drop-plan) and the lab test.
func (s *ColdTierService) DropPlan(ctx context.Context, month string) (ok bool, reason string) {
	cfg, _, err := s.Config(ctx)
	if err != nil {
		return false, err.Error()
	}
	if _, err := s.preDropCheckPeers(ctx, cfg, month); err != nil {
		return false, err.Error()
	}
	return true, ""
}

// dropPlanReadOnlyKey: when set in the context the guards write nothing (day verification is not queued).
type dropPlanReadOnlyKey struct{}

func dropPlanReadOnly(ctx context.Context) bool {
	v, _ := ctx.Value(dropPlanReadOnlyKey{}).(bool)
	return v
}

// DropPlanCheck is the verdict of one guard in the dry-run plan (bilingual).
type DropPlanCheck struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	NameEN   string `json:"name_en"`
	Verdict  string `json:"verdict"` // pass | refuse | not_evaluated
	Reason   string `json:"reason,omitempty"`
	ReasonEN string `json:"reason_en,omitempty"`
	Note     string `json:"note,omitempty"`
	NoteEN   string `json:"note_en,omitempty"`
}

// DropPlanResult is the result of -cold-drop-plan: can the month be dropped, and the verdict of ALL guards (not only the first refusal).
type DropPlanResult struct {
	Month    string          `json:"month"`
	Allowed  bool            `json:"allowed"`
	Reason   string          `json:"reason"` // first refusal (old field)
	ReasonEN string          `json:"reason_en"`
	Checks   []DropPlanCheck `json:"checks"`
}

// dropGuardNames: the guard names (TR, EN) in run order; the peer replica sync and the live store check are parts of the last check before DROP (preDropCheckPeers).
var dropGuardNames = []struct{ id, tr, en string }{
	{"replica_sync", "Eş replika eşitleme", "Peer replica sync"},
	{dgStoreEnabled, "Soğuk katman etkin", "Cold tier enabled"},
	{dgBlocksExported, "Aktarılmış blok var", "Exported blocks exist"},
	{dgExportBacklog, "Aktarım birikimi (kilitli depoya aktarılmamış satır)", "Export backlog (rows not yet in the locked store)"},
	{dgLiveFinal, "Guardium canlı satırları kesinleşmiş", "Guardium live rows finalized"},
	{dgBlockStatus, "Blok durumu (doğrulanmış, ihlalsiz)", "Block status (verified, no violation)"},
	{dgQuarantineLock, "Karantina kararları kilitli", "Quarantine decisions locked"},
	{dgBlocksMerged, "Blok dosyaları günlük dosyaya birleşmiş", "Block files merged into daily files"},
	{dgDayStatus, "Gün durumu (doğrulanmış, ihlalsiz)", "Day status (verified, no violation)"},
	{dgLongLock, "Günlük dosyaların uzun kilidi", "Long-term lock of the daily files"},
	{dgDayChecks, "Gün denetimi güncel (son veri değişikliğinden sonra)", "Day check current (after the latest data change)"},
	{dgRowCount, "Satır sayısı (tablo ≤ arşiv)", "Row count (table <= archive)"},
	{dgQuarantineRows, "Karantina satır kanıtı (arşivde ya da mühürlü karantinada)", "Quarantine row proof (in the archive or in the sealed quarantine)"},
	{"store_live", "Kilitli depo şu an erişilebilir, nesneler sabit sürümünde", "Locked store reachable now, objects at their pinned version"},
}

// DropPlanReport runs every guard of the last check before DROP without dropping anything and returns the verdict of ALL of them (DropPlan names only the first).
// Every refusal reason is bilingual. The 10-minute memory of a failed last check is not used (the plan always reads fresh).
func (s *ColdTierService) DropPlanReport(ctx context.Context, month string) DropPlanResult {
	ctx = context.WithValue(ctx, dropPlanReadOnlyKey{}, true) // the plan is read-only: verification is not queued, no state written (lab round 6, F4)
	res := DropPlanResult{Month: month, Allowed: true}
	byID := map[string]DropPlanCheck{}
	put := func(id string, c DropPlanCheck) {
		c.ID = id
		byID[id] = c
	}
	fillEN := func(c *DropPlanCheck) {
		if c.Reason != "" {
			c.ReasonEN = coldTextEN(c.Reason)
			if c.ReasonEN == "" || textLooksTurkish(c.ReasonEN) {
				c.ReasonEN = "(no English text for this reason; see the Turkish text)"
			}
		}
		if c.Note != "" {
			c.NoteEN = coldTextEN(c.Note)
			if c.NoteEN == "" || textLooksTurkish(c.NoteEN) {
				c.NoteEN = ""
			}
		}
	}
	cfg, _, err := s.Config(ctx)
	if err != nil {
		res.Allowed, res.Reason, res.ReasonEN = false, err.Error(), "the cold tier configuration could not be read"
		return res
	}
	if _, perr := s.syncReplicasForDrop(ctx, month); perr != nil {
		c := DropPlanCheck{Verdict: "refuse", Reason: perr.Error()}
		c.ReasonEN = dropErrEN(perr)
		put("replica_sync", c)
	} else {
		put("replica_sync", DropPlanCheck{Verdict: "pass"})
	}
	for _, c := range s.hotDropChecks(ctx, cfg, month, true, true) {
		pc := DropPlanCheck{Note: c.Note}
		switch {
		case c.Skipped:
			pc.Verdict = "not_evaluated"
		case c.OK:
			pc.Verdict = "pass"
		default:
			pc.Verdict, pc.Reason = "refuse", c.Why
		}
		fillEN(&pc)
		put(c.ID, pc)
	}
	if cfg.Enabled() {
		if lerr := s.hotDropStoreLive(ctx, cfg, month); lerr != nil {
			c := DropPlanCheck{Verdict: "refuse", Reason: lerr.Error(), ReasonEN: dropErrEN(lerr)}
			put("store_live", c)
		} else {
			put("store_live", DropPlanCheck{Verdict: "pass"})
		}
	} else {
		put("store_live", DropPlanCheck{Verdict: "not_evaluated"})
	}
	for _, g := range dropGuardNames {
		c, ok := byID[g.id]
		if !ok {
			continue
		}
		c.Name, c.NameEN = g.tr, g.en
		res.Checks = append(res.Checks, c)
		if c.Verdict == "refuse" && res.Reason == "" {
			res.Allowed, res.Reason, res.ReasonEN = false, c.Reason, c.ReasonEN
		}
	}
	return res
}

// dropErrEN: the English text of a guard's error (the English of a bilingual error, else a known pattern, else a neutral label).
func dropErrEN(err error) string {
	if en := errTextEN(err); en != "" && !textLooksTurkish(en) {
		return en
	}
	if en := coldTextEN(err.Error()); en != "" && !textLooksTurkish(en) {
		return en
	}
	return "(no English text for this reason; see the Turkish text)"
}
