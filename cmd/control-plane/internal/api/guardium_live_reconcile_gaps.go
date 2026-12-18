// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/qubesight/control-plane/internal/humantime"
)

// Live <-> archive gap. Rule: a live row that has a counterpart in the archive is deleted, one that has none stays. Guardium's archive contains every event the live path sent (lab, 19 Oct:
// all 3411 events of the real source), so a live row left after the archive arrives is either a gap in the matching or in the archive: both are an alarm.
//
// A live row does not know which archive device it belongs to (only the IP of the unit that sent the trap, sender_ip). When a device's archive arrives, the live rows of the other units also
// look "unmatched"; therefore the sender <-> device mapping is learned from the data: the sender whose rows match that device's archive in a round belongs to that device. Each round writes a row for senders
// with a proven mapping (at least one match in this round or earlier); the alarm looks only at them.

const liveReconcileSendersDDL = `CREATE TABLE IF NOT EXISTS guardium_live_reconcile_senders (
	run_id UUID,
	at DateTime64(3),
	device LowCardinality(String),
	source_file String,
	sender_ip String,
	window_from DateTime64(3),
	window_to DateTime64(3),
	candidates UInt32,
	matched UInt32,
	unmatched UInt32,
	unmatched_ids Array(String)
) ENGINE = MergeTree ORDER BY (sender_ip, window_from, at) TTL toDateTime(at) + INTERVAL 400 DAY`

// SenderGap is the result of one sender in one round.
type SenderGap struct {
	SenderIP     string   `json:"sender_ip"`
	Candidates   int      `json:"candidates"`
	Matched      int      `json:"matched"`
	Unmatched    int      `json:"unmatched"`
	UnmatchedIDs []string `json:"unmatched_ids,omitempty"` // at most 50
}

const maxGapIDs = 50

// senderGaps produces a result per sender from the live candidates of the round (ordered).
func senderGaps(sender map[string]string, counted, used map[string]bool) []SenderGap {
	by := map[string]*SenderGap{}
	ids := make([]string, 0, len(counted))
	for id := range counted {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		s := sender[id]
		g := by[s]
		if g == nil {
			g = &SenderGap{SenderIP: s}
			by[s] = g
		}
		g.Candidates++
		if used[id] {
			g.Matched++
			continue
		}
		g.Unmatched++
		if len(g.UnmatchedIDs) < maxGapIDs {
			g.UnmatchedIDs = append(g.UnmatchedIDs, id)
		}
	}
	out := make([]SenderGap, 0, len(by))
	for _, g := range by {
		out = append(out, *g)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].SenderIP < out[j].SenderIP })
	return out
}

// knownSenders are the senders that previously matched this device's archive.
func (gm *GuardiumManager) knownSenders(ctx context.Context, device string) (map[string]bool, error) {
	out := map[string]bool{}
	rows, err := gm.Repo.Conn.Query(ctx, `SELECT DISTINCT sender_ip FROM guardium_live_reconcile_senders WHERE device = ? AND matched > 0`, device)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out[s] = true
	}
	return out, rows.Err()
}

// writeSenderGaps writes the rows of senders with a proven mapping and leaves only them in the result.
func (gm *GuardiumManager) writeSenderGaps(ctx context.Context, res *ReconcileResult, gaps []SenderGap) error {
	known, err := gm.knownSenders(ctx, res.Device)
	if err != nil {
		return err
	}
	var keep []SenderGap
	for _, g := range gaps {
		if g.SenderIP != "" && (g.Matched > 0 || known[g.SenderIP]) {
			keep = append(keep, g)
		}
	}
	res.Senders = keep
	if len(keep) == 0 || res.DryRun {
		return nil
	}
	batch, err := gm.Repo.Conn.PrepareBatch(ctx, `INSERT INTO guardium_live_reconcile_senders (run_id, at, device, source_file, sender_ip, window_from, window_to, candidates, matched, unmatched, unmatched_ids)`)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	for _, g := range keep {
		if err := batch.Append(uuid.MustParse(res.RunID), now, res.Device, res.SourceFile, g.SenderIP, res.From, res.To, uint32(g.Candidates), uint32(g.Matched), uint32(g.Unmatched), g.UnmatchedIDs); err != nil {
			_ = batch.Abort()
			return err
		}
	}
	return batch.Send()
}

// ---- alarm: guardium_archive_gap ----
//
//	check=live_not_in_archive: in the LATEST round of a sender for an archive range, live rows with no archive counterpart remained (resolved if a manual rerun brings it to 0).
//	check=archive_missing:     live rows older than max_age_hours (default 36) of a sender with a proven mapping fall in no archive round's range: that day's archive
//	                           did not arrive or could not be restored (the live rows are kept).

func evalGuardiumArchiveGap(ctx context.Context, e *AlertEngine, ec evalContext) (evalResult, error) {
	gm := e.gm
	if gm == nil || gm.Repo == nil || gm.Repo.Conn == nil {
		return stateful(nil), nil
	}
	if err := gm.ensureLiveReconcileTables(ctx); err != nil {
		return evalResult{}, err
	}
	switch pStr(ec.Rule.Params, "check", "") {
	case "live_not_in_archive":
		ms, err := gm.liveNotInArchiveMatches(ctx, pInt(ec.Rule.Params, "lookback_days", 14))
		return stateful(ms), err
	case "archive_missing":
		ms, err := gm.archiveMissingMatches(ctx, pInt(ec.Rule.Params, "max_age_hours", 36), pInt(ec.Rule.Params, "lookback_days", 14))
		return stateful(ms), err
	}
	return stateful(nil), nil
}

func (gm *GuardiumManager) liveNotInArchiveMatches(ctx context.Context, lookbackDays int) ([]Match, error) {
	rows, err := gm.Repo.Conn.Query(ctx, `SELECT sender_ip, device, toDate(window_from) d, argMax(unmatched, at) u, argMax(candidates, at) c, argMax(unmatched_ids, at) ids, argMax(source_file, at) f
		FROM guardium_live_reconcile_senders WHERE window_from >= now() - toIntervalDay(?)
		GROUP BY sender_ip, device, d HAVING u > 0 ORDER BY d`, lookbackDays)
	if err != nil {
		return nil, fmt.Errorf("canlı-arşiv boşluğu: %w", err)
	}
	defer rows.Close()
	var ms []Match
	for rows.Next() {
		var sender, device, file string
		var day time.Time
		var u, c uint32
		var ids []string
		if err := rows.Scan(&sender, &device, &day, &u, &c, &ids, &file); err != nil {
			return nil, err
		}
		d := day.Format("2006-01-02")
		ms = append(ms, Match{
			Fingerprint: "live_not_in_archive|" + sender + "|" + device + "|" + d,
			Title:       fmt.Sprintf("Arşivde karşılığı olmayan canlı kayıt: %s (%s, %s)", sender, device, d),
			Summary: fmt.Sprintf("%s ünitesinden canlı (SNMP) gelen %s olayın %s tanesi %s cihazının %s arşivinde bulunamadı. Bu satırlar silinmedi. Guardium arşivi canlı yolun her olayını içermelidir: "+
				"eşleştirmede ya da arşivde eksik var. Örnek kimlikler kanıtta; düzeltmeden sonra yönetici birleştirmeyi yeniden çalıştırınca alarm çözülür.", sender, nTR(int64(c)), nTR(int64(u)), device, d),
			TitleEN: fmt.Sprintf("Live records with no match in the archive: %s (%s, %s)", sender, device, d),
			SummaryEN: fmt.Sprintf("%s of %s events received live (SNMP) from unit %s were not found in the %s archive of device %s. These rows were not deleted. The Guardium archive should contain every event of the live path: "+
				"something is missing in the matching or in the archive. Sample IDs are in the evidence; after fixing the cause, the alert resolves when an administrator re-runs the reconciliation.", nEN(int64(u)), nEN(int64(c)), sender, d, device),
			Count:    int64(u),
			Evidence: map[string]any{"sender_ip": sender, "device": device, "day": d, "source_file": file, "candidates": c, "unmatched": u, "sample_log_ids": ids},
		})
	}
	return ms, rows.Err()
}

func (gm *GuardiumManager) archiveMissingMatches(ctx context.Context, maxAgeHours, lookbackDays int) ([]Match, error) {
	// senders with a proven mapping and the covered ranges
	type win struct{ from, to time.Time }
	covered := map[string][]win{}
	devices := map[string]map[string]bool{}
	rows, err := gm.Repo.Conn.Query(ctx, `SELECT sender_ip, device, window_from, window_to FROM guardium_live_reconcile_senders`)
	if err != nil {
		return nil, fmt.Errorf("arşiv kapsamı: %w", err)
	}
	for rows.Next() {
		var s, d string
		var f, t time.Time
		if err := rows.Scan(&s, &d, &f, &t); err != nil {
			rows.Close()
			return nil, err
		}
		covered[s] = append(covered[s], win{f.UTC(), t.UTC()})
		if devices[s] == nil {
			devices[s] = map[string]bool{}
		}
		devices[s][d] = true
	}
	rows.Close()
	if len(covered) == 0 {
		return nil, nil
	}
	senders := make([]string, 0, len(covered))
	for s := range covered {
		senders = append(senders, s)
	}
	sort.Strings(senders)
	// old live rows, per sender + hour
	q := `SELECT sender_ip, toStartOfHour(sql_timestamp) h, count() FROM global_db_activity_logs
		WHERE source = ? AND product = ? AND sender_ip IN (?) AND sql_timestamp < now() - toIntervalHour(?) AND sql_timestamp >= now() - toIntervalDay(?)
		GROUP BY sender_ip, h ORDER BY h`
	lr, err := gm.Repo.Conn.Query(ctx, q, liveRowSource, liveRowProduct, senders, maxAgeHours, lookbackDays)
	if err != nil {
		return nil, fmt.Errorf("eski canlı satırlar: %w", err)
	}
	defer lr.Close()
	type key struct{ sender, day string }
	missing := map[key]uint64{}
	for lr.Next() {
		var s string
		var h time.Time
		var n uint64
		if err := lr.Scan(&s, &h, &n); err != nil {
			return nil, err
		}
		h = h.UTC()
		in := false
		for _, w := range covered[s] {
			// if the hour overlaps an archive range it counts as covered (unmatched ones inside the range are the job of the other check)
			if h.Before(w.to) && h.Add(time.Hour).After(w.from) {
				in = true
				break
			}
		}
		if !in {
			missing[key{s, h.Format("2006-01-02")}] += n
		}
	}
	var ms []Match
	for k, n := range missing {
		var devs []string
		for d := range devices[k.sender] {
			devs = append(devs, d)
		}
		sort.Strings(devs)
		dayTR, dayEN := humantime.Day(k.day, "tr"), humantime.Day(k.day, "en")
		ms = append(ms, Match{
			Fingerprint: "archive_missing|" + k.sender + "|" + k.day,
			Title:       fmt.Sprintf("Guardium arşivi gelmedi: %s, %s", k.sender, dayTR),
			Summary: fmt.Sprintf("%s ünitesinin %s gününe ait %d canlı (SNMP) kaydı %d saati geçtiği halde hiçbir arşiv restore'uyla karşılaştırılmadı (cihaz: %s). Arşiv üretilmemiş, "+
				"indirilememiş ya da restore hata vermiş olabilir (Guardium → Arşivden yükleme). Canlı kayıtlar korunuyor.", k.sender, dayTR, n, maxAgeHours, strings.Join(devs, ", ")),
			TitleEN: fmt.Sprintf("Guardium archive not received: %s, %s", k.sender, dayEN),
			SummaryEN: fmt.Sprintf("%s of unit %s for %s %s not been compared with any archive restore although more than %d hours have passed (device: %s). The archive may not have been produced, "+
				"could not be downloaded, or the restore failed (Guardium → Archive import). Live records are kept.", enCount(n, "live (SNMP) record", "live (SNMP) records"), k.sender, dayEN, pluralWord(n, "has", "have"), maxAgeHours, strings.Join(devs, ", ")),
			Count:    int64(n),
			Evidence: map[string]any{"sender_ip": k.sender, "day": k.day, "live_rows": n, "devices": devs, "max_age_hours": maxAgeHours},
		})
	}
	sort.Slice(ms, func(i, j int) bool { return ms[i].Fingerprint < ms[j].Fingerprint })
	return ms, nil
}
