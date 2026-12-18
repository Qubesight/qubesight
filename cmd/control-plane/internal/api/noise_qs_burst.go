// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"fmt"
	"log"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/noisefp"
	"github.com/qubesight/control-plane/internal/notify"
)

// Sudden log burst detector (minute scale) and automatic summarization.
//
// The EE-13 detector looks at 3-24 hour windows of the hourly summary (dash_tuple_hourly): the activity "that filled the disk in recent hours". This detector answers the question
// "if an excessive sudden log arrives" within minutes: from the raw table it counts, per tuple, the SQL events written in the last few FULL minutes (received_at = write time)
// (sum(event_count): summarized rows with their real event count too), and if the average of the last BurstSustainMinutes minutes exceeds BurstMinPerMinute and BurstRatio times the tuple's
// baseline (dash_tuple_hourly, last 7 days, excluding the last 2 hours; executions per active hour / 60) it counts as a burst.
//
// The query is narrowed with the primary key (sql_timestamp +/- 15 hours: live Guardium rows may carry local time before correction) and reads only low-cardinality columns;
// the alarm engine evaluates every 30 s, the query runs at most once per burstEvalEvery. It puts no load on the worker.
//
// What happens (settings -> trigger):
//   - approval (default): a proposal is opened for the tuple (source "burst"), the notification goes with "ignore / summarize / keep watching" buttons;
//   - auto: if the tuple needs no review a QubeSight summarization rule is opened with a duration (QSAutoTTLMinutes) and a notification goes; if the burst is not
//     seen for QSQuietMinutes or the time expires the rule closes by itself (the alarm is also resolved with "condition fixed"). The automatic mode never touches Guardium;
//     for a tuple that needs review a proposal is still opened.

const burstEvalEvery = 50 * time.Second

// lockNoiseQS: the expiry / automatic closing of QubeSight summarization rules runs on a single instance in the cluster.
const lockNoiseQS int64 = 0x5153514e53450011 // "QSQNSE"

type burstPattern struct {
	Pattern string `json:"pattern"`
	FP      string `json:"fp"`
	Events  uint64 `json:"events"`
}

// burstItem, patlayan bir demettir.
type burstItem struct {
	IgnoreTuple
	Minutes           []uint64       `json:"minutes"` // eskiden yeniye, son tam dakikalar
	PerMinute         float64        `json:"per_minute"`
	BaselinePerMinute float64        `json:"baseline_per_minute"`
	Ratio             float64        `json:"ratio"`
	NewTuple          bool           `json:"new_tuple"`
	Patterns          []burstPattern `json:"patterns,omitempty"`
}

type burstCache struct {
	at     time.Time
	result evalResult
}

// detectBursts finds the bursts in the last full minutes. ok=false: no ClickHouse.
func (s *IgnoreService) detectBursts(ctx context.Context, set IgnoreSettings) ([]burstItem, bool, error) {
	if s == nil || s.a == nil || s.a.GM == nil || s.a.GM.Repo == nil || s.a.GM.Repo.Conn == nil {
		return nil, false, nil
	}
	conn := s.a.GM.Repo.Conn
	sustain := set.BurstSustainMinutes
	// Last full minute: the current minute and (if we are in the first 40 seconds of the minute) the previous minute may still be filling (the worker writes every 30 s).
	q := fmt.Sprintf(`WITH toStartOfMinute(now() - INTERVAL 40 SECOND) AS cut
		SELECT db_user, client_ip, source_program, toUInt32(dateDiff('minute', toStartOfMinute(received_at), cut)) AS age, toUInt64(sum(event_count)) AS n
		FROM global_db_activity_logs
		WHERE sql_timestamp >= now() - INTERVAL 15 HOUR AND sql_timestamp <= now() + INTERVAL 15 HOUR
		  AND received_at >= cut - INTERVAL %d MINUTE AND received_at < cut
		  AND request_type = 'DB_SQL' AND db_user != '' AND NOT startsWith(source, 'restore:') AND NOT startsWith(source, 'backfill:')
		GROUP BY db_user, client_ip, source_program, age
		HAVING n >= %d
		SETTINGS max_execution_time = 20`, sustain, int64(math.Max(1, float64(set.BurstMinPerMinute)/2)))
	rows, err := conn.Query(ctx, q)
	if err != nil {
		return nil, true, fmt.Errorf("patlama sorgusu: %w", err)
	}
	type acc struct {
		t   IgnoreTuple
		min []uint64
	}
	by := map[string]*acc{}
	for rows.Next() {
		var user, ip, prog string
		var age uint32
		var n uint64
		if err := rows.Scan(&user, &ip, &prog, &age, &n); err != nil {
			rows.Close()
			return nil, true, err
		}
		t := IgnoreTuple{DBUser: user, ClientIP: ip, SourceProgram: prog}
		k := t.key()
		a := by[k]
		if a == nil {
			a = &acc{t: t, min: make([]uint64, sustain)}
			by[k] = a
		}
		// age 1 = the last full minute (the minute before cut), sustain = the oldest.
		if age >= 1 && int(age) <= sustain {
			a.min[sustain-int(age)] += n
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, true, err
	}
	var out []burstItem
	for _, a := range by {
		var total uint64
		for _, v := range a.min {
			total += v
		}
		avg := float64(total) / float64(sustain)
		last := a.min[len(a.min)-1]
		if avg < float64(set.BurstMinPerMinute) || float64(last) < float64(set.BurstMinPerMinute)/2 {
			continue
		}
		out = append(out, burstItem{IgnoreTuple: a.t, Minutes: a.min, PerMinute: math.Round(avg)})
	}
	if len(out) == 0 {
		return nil, true, nil
	}
	// Baseline: the last 7 days (excluding the last 2 hours), executions per active hour / 60.
	users := make([]string, 0, len(out))
	for _, b := range out {
		users = append(users, b.DBUser)
	}
	base := map[string][2]float64{}
	if brows, err := conn.Query(ctx, `SELECT db_user, client_ip, source_program, toFloat64(sum(execs)), toFloat64(uniqExact(hour))
		FROM dash_tuple_hourly WHERE hour >= now() - INTERVAL 7 DAY AND hour < now() - INTERVAL 2 HOUR AND db_user IN (?)
		GROUP BY db_user, client_ip, source_program SETTINGS max_execution_time = 10`, users); err == nil {
		for brows.Next() {
			var u, ip, prog string
			var execs, hours float64
			if brows.Scan(&u, &ip, &prog, &execs, &hours) == nil {
				base[IgnoreTuple{DBUser: u, ClientIP: ip, SourceProgram: prog}.key()] = [2]float64{execs, hours}
			}
		}
		brows.Close()
	}
	kept := out[:0]
	for _, b := range out {
		bl := base[b.IgnoreTuple.key()]
		if bl[1] > 0 {
			b.BaselinePerMinute = bl[0] / (bl[1] * 60)
		}
		if b.BaselinePerMinute <= 0 {
			b.NewTuple = true
		} else {
			b.Ratio = math.Round(b.PerMinute/b.BaselinePerMinute*10) / 10
			if b.PerMinute < set.BurstRatio*b.BaselinePerMinute {
				continue
			}
		}
		b.BaselinePerMinute = math.Round(b.BaselinePerMinute*10) / 10
		kept = append(kept, b)
	}
	sort.Slice(kept, func(i, j int) bool { return kept[i].PerMinute > kept[j].PerMinute })
	if len(kept) > 10 {
		kept = kept[:10]
	}
	for i := range kept {
		kept[i].Patterns = s.burstPatterns(ctx, kept[i].IgnoreTuple, sustain)
	}
	return kept, true, nil
}

// burstPatterns are the three most repeated SQL patterns of the bursting tuple (with the QubeSight fingerprint, for display and "summarize only this pattern").
func (s *IgnoreService) burstPatterns(ctx context.Context, t IgnoreTuple, sustain int) []burstPattern {
	rows, err := s.a.GM.Repo.Conn.Query(ctx, fmt.Sprintf(`WITH toStartOfMinute(now() - INTERVAL 40 SECOND) AS cut
		SELECT any(sql_query) AS sample, toUInt64(sum(event_count)) AS n FROM global_db_activity_logs
		WHERE sql_timestamp >= now() - INTERVAL 15 HOUR AND sql_timestamp <= now() + INTERVAL 15 HOUR
		  AND received_at >= cut - INTERVAL %d MINUTE AND received_at < cut AND request_type = 'DB_SQL'
		  AND db_user = ? AND client_ip = ? AND source_program = ?
		GROUP BY normalizedQueryHash(sql_query) ORDER BY n DESC LIMIT 3 SETTINGS max_execution_time = 10`, sustain), t.DBUser, t.ClientIP, t.SourceProgram)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []burstPattern
	for rows.Next() {
		var sample string
		var n uint64
		if rows.Scan(&sample, &n) != nil {
			continue
		}
		pat := noisefp.Normalize(sample)
		if len(pat) > 300 {
			pat = pat[:300]
		}
		out = append(out, burstPattern{Pattern: pat, FP: noisefp.Of(sample), Events: n})
	}
	return out
}

// evaluateBurst is the evaluator of the "noise_burst" rule type (a state rule: the bursts happening now).
func (s *IgnoreService) evaluateBurst(ctx context.Context, ec evalContext) (evalResult, error) {
	res := evalResult{Stateful: true}
	if s == nil || s.a == nil {
		return res, nil
	}
	if !ec.DryRun {
		s.mu.Lock()
		c, ok := s.burstCache[ec.Rule.ID]
		s.mu.Unlock()
		if ok && time.Since(c.at) < burstEvalEvery {
			return c.result, nil
		}
	}
	set, err := s.store.settings(ctx)
	if err != nil {
		return res, err
	}
	if !ec.DryRun {
		s.qsTick(ctx, set)
	}
	if set.BurstDisabled {
		return res, nil
	}
	bursts, ok, err := s.detectBursts(ctx, set)
	if err != nil {
		return res, err
	}
	if !ok {
		return evalResult{Skip: true}, nil
	}
	active, _ := s.store.qsRules(ctx, []string{qsRuleActive}, 1000)
	activeByKey := map[string]QSNoiseRule{}
	for _, r := range active {
		if r.SQLFP == "" {
			activeByKey[r.TupleKey] = r
		}
	}
	available, def := s.noiseTargetsFor(ctx, set)
	for _, b := range bursts {
		key := b.IgnoreTuple.key()
		verdict := checkTuple(b.IgnoreTuple, set.protectedRe(), set.MemberSeparator)
		// Automatic summarization looks only at the tuple's scope (protected user / missing tuple: qsReviewReasons); violation, failed login and sensitive access rows
		// are never folded anyway. The proposal (which can also be applied to Guardium) carries these flags too.
		qsReview := qsReviewReasons(verdict)
		extra, _, _ := s.signalReasons(ctx, set, b.IgnoreTuple)
		verdict.Review = unionStrings(verdict.Review, extra)
		evidence := burstEvidence(b, verdict)
		m := Match{
			Fingerprint: "noise_burst|" + key[:24],
			Count:       int64(b.PerMinute),
			Evidence:    evidence,
			Fields:      burstFields(b, verdict),
		}
		existing, covered := activeByKey[key]
		auto := set.QSTrigger == qsTriggerAuto && !set.QSDisabled && !verdict.blocked() && len(qsReview) == 0
		switch {
		case covered:
			if !ec.DryRun && existing.Trigger == qsTriggerAuto {
				_ = s.store.touchBurst(ctx, existing.ID)
			}
			m.Title = fmt.Sprintf("Ani log patlaması — %s (QubeSight özetliyor)", b.IgnoreTuple.display())
			m.TitleEN = fmt.Sprintf("Sudden log burst — %s (QubeSight is summarizing)", b.IgnoreTuple.display())
			m.Summary = burstSummary(b) + fmt.Sprintf(" Özetleme kuralı #%d etkin: her SQL kalıbının dakikada ilk %s satırı tam yazılıyor, gerisi özet satırında sayılıyor.", existing.ID, nTR(int64(existing.KeepPerMinute)))
			m.SummaryEN = burstSummaryEN(b) + fmt.Sprintf(" Summarize rule #%d is active: the first %s rows of each SQL pattern per minute are kept in full, the rest are counted in a summary row.", existing.ID, nEN(int64(existing.KeepPerMinute)))
			m.Evidence["qs_rule_id"] = existing.ID
		case auto:
			m.Title = fmt.Sprintf("Ani log patlaması — %s: QubeSight özetlemeyi otomatik açtı", b.IgnoreTuple.display())
			m.TitleEN = fmt.Sprintf("Sudden log burst — %s: QubeSight turned on summarizing automatically", b.IgnoreTuple.display())
			m.Summary = burstSummary(b) + fmt.Sprintf(" Otomatik kip: her SQL kalıbının dakikada ilk %s satırı tam yazılır, gerisi tek özet satırında sayılır; patlama %d dakika görülmezse ya da en geç %d dakikada kural kendiliğinden kapanır. Guardium'a dokunulmadı.",
				nTR(int64(set.QSKeepPerMinute)), set.QSQuietMinutes, set.QSAutoTTLMinutes)
			m.SummaryEN = burstSummaryEN(b) + fmt.Sprintf(" Automatic mode: the first %s rows of each SQL pattern per minute are kept in full, the rest are counted in one summary row; the rule turns itself off when the burst has not been seen for %d minutes or after %d minutes at the latest. Guardium was not touched.",
				nEN(int64(set.QSKeepPerMinute)), set.QSQuietMinutes, set.QSAutoTTLMinutes)
			if !ec.DryRun {
				r, e := s.CreateQSRule(ctx, QSRuleRequest{Tuple: b.IgnoreTuple, KeepPerMinute: set.QSKeepPerMinute, TTLMinutes: set.QSAutoTTLMinutes, Trigger: qsTriggerAuto,
					Evidence: evidence, Actor: ignoreActor{Name: "system", Role: "system", Via: ignoreViaSystem}, AllowExtend: true})
				if e != nil {
					log.Printf("[noise] could not open the automatic summarizing rule (%s): %s", b.IgnoreTuple.display(), e.Message)
					m.Summary += " Kural açılamadı: " + e.Message
					m.SummaryEN += " The rule could not be opened: " + firstNonEmpty(e.MessageEN, e.Message)
				} else {
					log.Printf("[noise] automatic summarizing rule #%d opened: %s (%.0f events/min)", r.ID, b.IgnoreTuple.display(), b.PerMinute)
					m.Evidence["qs_rule_id"] = r.ID
				}
			}
		default:
			m.Title = fmt.Sprintf("Ani log patlaması — %s", b.IgnoreTuple.display())
			m.TitleEN = fmt.Sprintf("Sudden log burst — %s", b.IgnoreTuple.display())
			m.Summary = burstSummary(b)
			m.SummaryEN = burstSummaryEN(b)
			if set.QSTrigger == qsTriggerAuto && (verdict.blocked() || len(qsReview) > 0) {
				m.Summary += " Otomatik kipte olsa da bu demet inceleme gerektirdiği için özetleme açılmadı; Boru Hattı → Gürültü yönetimi'nde karar verin."
				m.SummaryEN += " Although automatic mode is on, summarizing was not turned on because this tuple requires review; decide under Pipeline → Noise management."
			}
			if !ec.DryRun && !verdict.blocked() {
				// If there is no Guardium target the proposal's review flag is only QubeSight's scope reasons (the mail buttons follow that too).
				pv := verdict
				if !hasTarget(available, noiseTargetGuardium) {
					pv.Review = qsReview
				}
				pid, err := s.ensureBurstProposal(ctx, ec.Rule.ID, b, pv, set, evidence, def)
				if err != nil {
					return res, err
				}
				m.Evidence["proposal_id"] = pid
				m.Actions = s.noiseNotificationActions(pid, pv, available)
			}
		}
		res.Matches = append(res.Matches, m)
	}
	if !ec.DryRun {
		s.mu.Lock()
		s.burstCache[ec.Rule.ID] = burstCache{at: time.Now(), result: res}
		s.mu.Unlock()
	}
	return res, nil
}

// ensureBurstProposal opens/updates the proposal for the bursting tuple (source "burst"; proposed targets = default).
func (s *IgnoreService) ensureBurstProposal(ctx context.Context, detectorRule string, b burstItem, v ignoreVerdict, set IgnoreSettings, evidence map[string]any, targets []string) (string, error) {
	reasons := append(append([]string{}, v.Hard...), v.Review...)
	p := IgnoreProposal{
		Fingerprint: "noise_burst|" + b.IgnoreTuple.key()[:24], ReviewReq: len(reasons) > 0, ReviewReasons: reasons, Tuple: b.IgnoreTuple.normalized(),
		TupleKey: b.IgnoreTuple.key(), Evidence: evidence, Mode: set.DefaultMode, Source: "burst", DetectorRule: detectorRule,
	}
	id, created, err := s.store.upsertProposal(ctx, p)
	if err != nil {
		return "", err
	}
	if created {
		_ = s.store.setProposalTargets(ctx, id, targets, nil)
		s.audit(ignoreActor{Name: "system", Role: "system", Via: ignoreViaSystem}, "noise_burst_proposed", "success", "guardium_ignore_proposal", id,
			map[string]any{"tuple": p.Tuple.display(), "review_required": p.ReviewReq, "reasons": reasons, "per_minute": b.PerMinute})
	}
	return id, nil
}

// noiseNotificationActions: notification buttons. The one-click approval page shows the target selection (Guardium / QubeSight / both); the button text changes with the
// available targets.
func (s *IgnoreService) noiseNotificationActions(proposalID string, v ignoreVerdict, available []string) []notify.Action {
	acts := s.notificationActions(proposalID, v)
	if len(available) == 1 && available[0] == noiseTargetQubeSight {
		for i := range acts {
			if acts[i].Kind == notify.ActionIgnore {
				acts[i].Label, acts[i].LabelEN = "QubeSight'ta özetle", "Summarize in QubeSight"
			}
		}
	} else if hasTarget(available, noiseTargetQubeSight) {
		for i := range acts {
			if acts[i].Kind == notify.ActionIgnore {
				acts[i].Label, acts[i].LabelEN = "Ignore et / özetle", "Ignore / summarize"
			}
		}
	}
	return acts
}

func burstEvidence(b burstItem, v ignoreVerdict) map[string]any {
	e := map[string]any{
		"tuple": b.IgnoreTuple.normalized(), "tuple_key": b.IgnoreTuple.key(), "per_minute": b.PerMinute, "minutes": b.Minutes,
		"baseline_per_minute": b.BaselinePerMinute, "new_tuple": b.NewTuple, "patterns": b.Patterns, "kind": "burst",
		"recent_per_hour": b.PerMinute * 60, "hard": nonNilStrings(v.Hard), "review": nonNilStrings(v.Review),
	}
	if !b.NewTuple {
		e["ratio"] = b.Ratio
	}
	return e
}

func burstSummary(b burstItem) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "%s son %d dakikada dakikada ortalama %s SQL olayı üretiyor", b.IgnoreTuple.display(), len(b.Minutes), humanCount(b.PerMinute))
	if b.NewTuple {
		sb.WriteString(" (son 7 günde bu demetten olay yoktu).")
	} else {
		fmt.Fprintf(&sb, " (son 7 günün dakika ortalaması %s: %.0f kat).", humanCount(b.BaselinePerMinute), b.Ratio)
	}
	if len(b.Patterns) > 0 {
		fmt.Fprintf(&sb, " En sık kalıp: %s.", cleanDisplay(b.Patterns[0].Pattern))
	}
	return sb.String()
}

func burstSummaryEN(b burstItem) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "%s produced on average %s SQL events per minute in the last %d minutes", b.IgnoreTuple.display(), humanCountEN(b.PerMinute), len(b.Minutes))
	if b.NewTuple {
		sb.WriteString(" (no events from this tuple in the last 7 days).")
	} else {
		fmt.Fprintf(&sb, " (7-day average per minute %s: %.0f times more).", humanCountEN(b.BaselinePerMinute), b.Ratio)
	}
	if len(b.Patterns) > 0 {
		fmt.Fprintf(&sb, " Most frequent pattern: %s.", cleanDisplay(b.Patterns[0].Pattern))
	}
	return sb.String()
}

func burstFields(b burstItem, v ignoreVerdict) []notify.Field {
	n := b.IgnoreTuple.normalized()
	f := []notify.Field{
		{Name: "DB kullanıcısı", Value: cleanDisplay(n.DBUser)}, {Name: "İstemci IP", Value: firstNonEmpty(cleanDisplay(n.ClientIP), "—")},
		{Name: "Kaynak program", Value: firstNonEmpty(cleanDisplay(n.SourceProgram), "—")},
		{Name: "Dakikada olay", NameEN: "Events per minute", Value: fmt.Sprintf("%s (son %d dakika ortalaması)", humanCount(b.PerMinute), len(b.Minutes)), ValueEN: fmt.Sprintf("%s (average of the last %d minutes)", humanCountEN(b.PerMinute), len(b.Minutes))},
	}
	if b.NewTuple {
		f = append(f, notify.Field{Name: "Taban çizgisi", NameEN: "Baseline", Value: "son 7 günde bu demetten olay yok", ValueEN: "no events from this tuple in the last 7 days"})
	} else {
		f = append(f, notify.Field{Name: "Taban çizgisi", NameEN: "Baseline", Value: fmt.Sprintf("dakikada %s (%.0f kat artış)", humanCount(b.BaselinePerMinute), b.Ratio), ValueEN: fmt.Sprintf("%s per minute (%.0f× increase)", humanCountEN(b.BaselinePerMinute), b.Ratio)})
	}
	for i, p := range b.Patterns {
		f = append(f, notify.Field{Name: fmt.Sprintf("Kalıp %d", i+1), NameEN: fmt.Sprintf("Pattern %d", i+1), Value: fmt.Sprintf("%s — %s olay", cleanDisplay(p.Pattern), humanCount(float64(p.Events))),
			ValueEN: fmt.Sprintf("%s — %s events", cleanDisplay(p.Pattern), humanCountEN(float64(p.Events)))})
	}
	reasons := append(append([]string{}, v.Hard...), v.Review...)
	if len(reasons) > 0 {
		f = append(f, notify.Field{Name: "İnceleme gerekir", Value: strings.Join(reasonLabels(reasons), "; "), ValueEN: strings.Join(reasonLabelsEN(reasons), "; ")})
	}
	return f
}

// evalNoiseBurst: the "noise_burst" rule type (details: noise_qs_burst.go).
func evalNoiseBurst(ctx context.Context, e *AlertEngine, ec evalContext) (evalResult, error) {
	if e.assurance == nil || e.assurance.Ignore == nil {
		return evalResult{Stateful: true}, nil
	}
	return e.assurance.Ignore.evaluateBurst(ctx, ec)
}

// startQSLoop: expiry and closing of automatic rules that have gone quiet, once a minute (even if the alarm rule is off).
func (s *IgnoreService) startQSLoop(ctx context.Context) {
	go func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				db := s.a.GM.getDB()
				if db == nil {
					continue
				}
				release, ok, err := clusterTryLock(ctx, db, lockNoiseQS)
				if err != nil || !ok {
					continue
				}
				if set, err := s.store.settings(ctx); err == nil {
					s.qsTick(ctx, set)
				}
				release()
			}
		}
	}()
}
