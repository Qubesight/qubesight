// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/qubesight/control-plane/internal/noisefp"
	"github.com/qubesight/control-plane/internal/testutil"
	"github.com/segmentio/kafka-go"
)

// noiseTestState builds a state that supplies the rules and the sensitive object list without PostgreSQL/ClickHouse.
func noiseTestState(rules []noiseRule, sens map[string]bool) *noiseState {
	n := &noiseState{counts: map[string]int{}, next: map[int]int64{}}
	n.loadConfig = func(context.Context) (noiseConfig, error) {
		return noiseConfig{Rules: rules, Recent: true, Protected: regexp.MustCompile(noisefp.DefaultProtectedUsers)}, nil
	}
	if sens == nil {
		sens = map[string]bool{}
	}
	n.loadSensitive = func(context.Context) (map[string]bool, error) { return sens, nil }
	n.ecCol.Store(true)
	return n
}

func noiseRow(part int, off int64, ts time.Time, user, ip, prog, sql string) RawLog {
	return RawLog{IsParsed: true, LogSource: "syslog", SqlTimestamp: ts.UTC().Format("2006-01-02T15:04:05.000Z"), ReceivedAt: ts.UTC().Format("2006-01-02T15:04:05.000Z"),
		DbUser: user, ClientIp: ip, SourceProgram: prog, ServerIp: "10.0.0.5", DbName: "app", SqlQuery: sql, RequestType: "DB_SQL", Succeeded: "TRUE",
		Product: "Guardium", kPart: part, kOff: off, kOK: true}
}

func facts(r *RawLog) noiseFacts {
	ts, _ := parseEventTimestamp(r)
	cat := "DQL_SELECT"
	if strings.HasPrefix(strings.ToUpper(r.SqlQuery), "UPDATE") {
		cat = "DML_MODIFY"
	}
	if strings.HasPrefix(strings.ToUpper(r.SqlQuery), "GRANT") {
		cat = "DCL"
	}
	return noiseFacts{RequestType: r.RequestType, Category: cat, SQLTimestamp: ts, Objects: []string{"orders"}}
}

func newPlan(n *noiseState) *noisePlan {
	n.refresh(context.Background(), &IngestionWorker{})
	return &noisePlan{st: n, active: len(n.cfg.Rules) > 0, segs: map[string]*noiseSeg{}}
}

// For each pattern and minute the first N rows stay in full, the rest are folded into the minute's single summary row; the minute boundary starts a new counter.
func TestNoiseKeepsFirstNPerPatternMinuteAndFoldsTheRest(t *testing.T) {
	n := noiseTestState([]noiseRule{{ID: 7, DBUser: "app_user", ClientIP: "10.1.1.1", Keep: 3}}, nil)
	p := newPlan(n)
	base := time.Date(2026, 11, 10, 10, 0, 50, 0, time.UTC)
	var rows []RawLog
	off := int64(100)
	// Minute 10:00 -> 6 rows of pattern A + 4 rows of pattern B; minute 10:01 -> 5 rows of pattern A.
	for i := 0; i < 6; i++ {
		rows = append(rows, noiseRow(0, off, base.Add(time.Duration(i)*time.Second), "APP_USER", "10.1.1.1", "java", fmt.Sprintf("SELECT * FROM orders WHERE id = %d", i)))
		off++
	}
	for i := 0; i < 4; i++ {
		rows = append(rows, noiseRow(0, off, base.Add(time.Duration(i)*time.Second), "app_user", "10.1.1.1", "java", fmt.Sprintf("UPDATE orders SET s = 'x' WHERE id = %d", i)))
		off++
	}
	for i := 0; i < 5; i++ {
		rows = append(rows, noiseRow(0, off, base.Add(15*time.Second+time.Duration(i)*time.Second), "app_user", "10.1.1.1", "java", fmt.Sprintf("SELECT * FROM orders WHERE id = %d", 100+i)))
		off++
	}
	kept := 0
	for i := range rows {
		f := facts(&rows[i])
		if p.decide(&rows[i], f) {
			p.add(&rows[i], f, []any{uuid.New(), "x"})
		} else {
			kept++
		}
	}
	// A@10:00: 3 full + 3 folded; B@10:00: 3 full + 1 folded; A@10:01: 3 full + 2 folded.
	if kept != 9 {
		t.Fatalf("tam yazılan %d, beklenen 9", kept)
	}
	sums := p.summaries()
	if len(sums) != 3 {
		t.Fatalf("özet satırı %d, beklenen 3", len(sums))
	}
	var total uint64
	for _, s := range sums {
		ai := s[len(s)-2].(string)
		if !strings.HasPrefix(ai, noiseSummaryPrefix) {
			t.Fatalf("özet işareti yok: %s", ai)
		}
		var env struct {
			S noiseSummaryMeta `json:"qs_summary"`
		}
		if err := json.Unmarshal([]byte(ai), &env); err != nil {
			t.Fatal(err)
		}
		if uint64(s[len(s)-1].(uint32)) != env.S.N || env.S.Rule != 7 || env.S.Keep != 3 || env.S.FP == "" {
			t.Fatalf("özet meta: %+v", env.S)
		}
		total += env.S.N
	}
	if total+uint64(kept) != uint64(len(rows)) {
		t.Fatalf("toplam korunmadı: %d + %d != %d", total, kept, len(rows))
	}
}

// The review class is never folded: failed, erroring, DCL, DB_ALERT, other than DB_SQL, protected user, sensitive object, bucket outside the rule.
func TestNoiseNeverFoldsReviewClass(t *testing.T) {
	sens := map[string]bool{"app\x1fsecret_cards": true, "\x1fsecret_cards": true}
	rules := []noiseRule{{ID: 1, DBUser: "app_user", Keep: 0}, {ID: 2, DBUser: "sa", Keep: 0}, {ID: 3, DBUser: `corp\sa`, Keep: 0}}
	n := noiseTestState(rules, sens)
	p := newPlan(n)
	ts := time.Date(2026, 11, 10, 11, 0, 0, 0, time.UTC)
	mk := func(mut func(r *RawLog, f *noiseFacts)) bool {
		r := noiseRow(0, 1, ts, "app_user", "10.1.1.1", "java", "SELECT * FROM orders")
		f := facts(&r)
		mut(&r, &f)
		return p.decide(&r, f)
	}
	if !mk(func(*RawLog, *noiseFacts) {}) {
		t.Fatal("kontrol: uygun satır katlanmalıydı (keep=0)")
	}
	cases := map[string]func(r *RawLog, f *noiseFacts){
		"başarısız":     func(r *RawLog, f *noiseFacts) { r.Succeeded = "FALSE" },
		"kısmi":         func(r *RawLog, f *noiseFacts) { r.Succeeded = "PARTIAL" },
		"hata":          func(r *RawLog, f *noiseFacts) { f.OrigError = "ORA-00942" },
		"DCL":           func(r *RawLog, f *noiseFacts) { f.Category = "DCL" },
		"DDL":           func(r *RawLog, f *noiseFacts) { f.Category = "DDL" },
		"tanınmayan":    func(r *RawLog, f *noiseFacts) { f.Category = "UNKNOWN" },
		"DB_ALERT":      func(r *RawLog, f *noiseFacts) { f.RiskScore = 100 },
		"ihlal":         func(r *RawLog, f *noiseFacts) { f.RequestType = "POLICY_VIOLATION" },
		"oturum":        func(r *RawLog, f *noiseFacts) { f.RequestType = "SESSION_CONNECT" },
		"korumalı":      func(r *RawLog, f *noiseFacts) { r.DbUser = "SA" },
		"korumalı alan": func(r *RawLog, f *noiseFacts) { r.DbUser = `CORP\sa` },
		"hassas":        func(r *RawLog, f *noiseFacts) { f.Objects = []string{"dbo.SECRET_CARDS"} },
		"başka demet":   func(r *RawLog, f *noiseFacts) { r.DbUser = "other" },
		"konum yok":     func(r *RawLog, f *noiseFacts) { r.kOK = false },
	}
	for name, mut := range cases {
		if mk(mut) {
			t.Errorf("%s: katlanmamalıydı", name)
		}
	}
	// If the sensitive object list cannot be read (nil) nothing is folded.
	n.sens = nil
	n.sensAt = time.Now()
	if mk(func(*RawLog, *noiseFacts) {}) {
		t.Fatal("hassas liste bilinmiyorken katlandı")
	}
}

// A retry of the same batch produces the same decisions and the same (stable-identity) summary rows; the counters do not advance twice.
func TestNoiseRetryReusesDecisionsAndIDs(t *testing.T) {
	n := noiseTestState([]noiseRule{{ID: 3, DBUser: "app_user", Keep: 2}}, nil)
	ts := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	var rows []RawLog
	for i := 0; i < 10; i++ {
		rows = append(rows, noiseRow(4, int64(500+i), ts.Add(time.Duration(i)*time.Second), "app_user", "1.1.1.1", "p", fmt.Sprintf("SELECT %d FROM orders", i)))
	}
	run := func() (int, []uuid.UUID) {
		p := newPlan(n)
		kept := 0
		for i := range rows {
			f := facts(&rows[i])
			if p.decide(&rows[i], f) {
				p.add(&rows[i], f, []any{uuid.New()})
			} else {
				kept++
			}
		}
		var ids []uuid.UUID
		for _, s := range p.summaries() {
			ids = append(ids, s[0].(uuid.UUID))
		}
		return kept, ids
	}
	k1, id1 := run()
	k2, id2 := run()
	if k1 != 2 || k2 != 2 || len(id1) != 1 || len(id2) != 1 || id1[0] != id2[0] {
		t.Fatalf("yeniden deneme farklı sonuç verdi: %d %v / %d %v", k1, id1, k2, id2)
	}
	if c := n.counts[noisePatternKey(&rows[0], noisefp.Of(rows[0].SqlQuery), ts)]; c != 2 {
		t.Fatalf("sayaç %d, beklenen 2 (iki kez ilerlememeli)", c)
	}
}

type fakeNoiseLookup struct {
	refs  []noiseSummaryRef
	have  map[uuid.UUID]bool
	calls int
}

func (f *fakeNoiseLookup) summaries(context.Context, time.Time, time.Time) ([]noiseSummaryRef, error) {
	f.calls++
	return f.refs, nil
}
func (f *fakeNoiseLookup) existing(_ context.Context, _, _ time.Time, ids []uuid.UUID) (map[uuid.UUID]bool, error) {
	out := map[uuid.UUID]bool{}
	for _, id := range ids {
		if f.have[id] {
			out[id] = true
		}
	}
	return out, nil
}

// Fresh partition: messages covered by a summary are skipped, messages in the table are still written in full; ClickHouse is not consulted for a continuing partition.
func TestNoiseRecoveryOnFreshPartition(t *testing.T) {
	n := noiseTestState([]noiseRule{{ID: 9, DBUser: "app_user", Keep: 2}}, nil)
	ts := time.Date(2026, 11, 10, 13, 0, 0, 0, time.UTC)
	var rows []RawLog
	for i := 0; i < 6; i++ {
		rows = append(rows, noiseRow(1, int64(10+i), ts.Add(time.Duration(i)*time.Second), "app_user", "1.1.1.1", "p", "SELECT * FROM orders WHERE id = 1"))
	}
	key := noisePatternKey(&rows[0], noisefp.Of(rows[0].SqlQuery), ts)
	env, _ := RawLogToEnvelope(&rows[0])
	written := uuid.MustParse(env.EventID)
	// Earlier delivery: offset 10 was written in full (11 was in an earlier batch), 12..13 were folded into a summary row; 14 and 15 were never written.
	lk := &fakeNoiseLookup{refs: []noiseSummaryRef{{Key: key, Part: 1, O1: 12, I1: 0, O2: 13, I2: 0}}, have: map[uuid.UUID]bool{written: true}}
	n.lookup = lk
	n.refresh(context.Background(), &IngestionWorker{})
	kept := []int{0, 1, 2, 3, 4, 5}
	if err := n.recover(context.Background(), rows, kept); err != nil {
		t.Fatal(err)
	}
	want := []uint8{noiseKeep, noiseUndecided, noiseSkip, noiseSkip, noiseUndecided, noiseUndecided}
	for i, w := range want {
		if rows[i].noise != w {
			t.Fatalf("satır %d karar %d, beklenen %d", i, rows[i].noise, w)
		}
	}
	// If the committed position for partition 1 is 16, the next batch (starting from 16) is not fresh.
	n.next[1] = 16
	more := []RawLog{noiseRow(1, 16, ts, "app_user", "1.1.1.1", "p", "SELECT 1 FROM orders")}
	before := lk.calls
	if err := n.recover(context.Background(), more, []int{0}); err != nil || lk.calls != before {
		t.Fatalf("devam eden bölümde ClickHouse'a bakıldı (%d→%d) %v", before, lk.calls, err)
	}
}

func TestStripSummaryMarkerAndSummaryAI(t *testing.T) {
	if got := stripSummaryMarker(`{"qs_summary":{"n":5},"a":1}`); strings.Contains(got, "qs_summary") || !strings.Contains(got, `"a":1`) {
		t.Fatalf("taklit işaret silinmedi: %s", got)
	}
	if got := stripSummaryMarker(`{"a":"b"}`); got != `{"a":"b"}` {
		t.Fatalf("işaretsiz değer değişti: %s", got)
	}
	m := noiseSummaryMeta{V: 1, N: 3}
	for _, orig := range []string{"", "{}", `{"SenderIP":"1.2.3.4"}`, "düz metin"} {
		ai := summaryAI(m, orig)
		var v map[string]any
		if !strings.HasPrefix(ai, noiseSummaryPrefix) || json.Unmarshal([]byte(ai), &v) != nil {
			t.Fatalf("geçersiz özet JSON (%q): %s", orig, ai)
		}
		if orig == `{"SenderIP":"1.2.3.4"}` && v["SenderIP"] != "1.2.3.4" {
			t.Fatalf("özgün anahtar kayboldu: %s", ai)
		}
	}
}

// ---- End to end with ClickHouse: counts, minute boundary, redelivery ----

func TestNoiseSummarizeClickHouseCountsAndRedelivery(t *testing.T) {
	conn := testutil.ClickHouse(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	if err := conn.Exec(ctx, "ALTER TABLE global_db_activity_logs ADD COLUMN IF NOT EXISTS event_count UInt32 DEFAULT 1"); err != nil {
		t.Fatal(err)
	}
	if err := conn.Exec(ctx, "ALTER TABLE global_db_activity_logs ADD COLUMN IF NOT EXISTS additional_info String"); err != nil {
		t.Fatal(err)
	}
	rules := []noiseRule{{ID: 42, DBUser: "batch_user", ClientIP: "10.9.9.9", Keep: 5}}
	newWorker := func() *IngestionWorker {
		w := &IngestionWorker{chConn: conn, keepSourceReceivedAt: true}
		w.additionalInfo.Store(true)
		w.noise = noiseTestState(rules, nil)
		w.noise.lookup = chNoiseLookup{conn: conn}
		return w
	}
	base := time.Now().UTC().Add(-3 * time.Hour).Truncate(time.Minute).Add(40 * time.Second)
	// 300 messages, partition 0, offsets 0..299; spread over two minutes (each row 0.4 s), two patterns, with rows not matching the rule mixed in.
	var all []RawLog
	for i := 0; i < 300; i++ {
		ts := base.Add(time.Duration(i) * 400 * time.Millisecond)
		q := fmt.Sprintf("SELECT * FROM orders WHERE id = %d", i)
		if i%3 == 0 {
			q = fmt.Sprintf("UPDATE orders SET seen = 1 WHERE id = %d", i)
		}
		user := "batch_user"
		if i%10 == 9 {
			user = "other_user" // outside the rule: always in full
		}
		r := noiseRow(0, int64(i), ts, user, "10.9.9.9", "etl", q)
		r.SessionId = "s1"
		all = append(all, r)
	}
	idx := func(rs []RawLog) []int {
		out := make([]int, len(rs))
		for i := range out {
			out[i] = i
		}
		return out
	}
	_ = idx
	commit := func(w *IngestionWorker, rs []RawLog) {
		var msgs []kafka.Message
		for _, r := range rs {
			msgs = append(msgs, kafka.Message{Partition: r.kPart, Offset: r.kOff})
		}
		w.noiseCommitted(msgs)
	}
	copyRows := func(lo, hi int) []RawLog {
		out := make([]RawLog, hi-lo)
		copy(out, all[lo:hi])
		return out
	}
	totals := func() (rows, events, summaries, otherRows uint64) {
		t.Helper()
		if err := conn.QueryRow(ctx, `SELECT count(), sum(event_count), countIf(startsWith(additional_info, '{"qs_summary"')), countIf(db_user = 'other_user')
			FROM global_db_activity_logs FINAL`).Scan(&rows, &events, &summaries, &otherRows); err != nil {
			t.Fatal(err)
		}
		return
	}

	// 1) First delivery: two batches (0..149 committed, 150..299 written but the process died before committing).
	w1 := newWorker()
	b1 := copyRows(0, 150)
	if err := w1.flushBatch(ctx, b1, nil); err != nil {
		t.Fatal(err)
	}
	commit(w1, b1)
	b2 := copyRows(150, 300)
	if err := w1.flushBatch(ctx, b2, nil); err != nil {
		t.Fatal(err)
	}
	rows, events, sums, other := totals()
	if events != 300 || other != 30 {
		t.Fatalf("ilk teslim: olay %d (beklenen 300), kural dışı satır %d (beklenen 30)", events, other)
	}
	if rows >= 300 || sums == 0 {
		t.Fatalf("özetleme olmadı: satır %d, özet %d", rows, sums)
	}
	// At most 5 full rows per minute x pattern: 3 minutes (starts at 40 s, lasts 120 s) x 2 patterns x 5 + 30 outside-the-rule >= full rows.
	var fullRule uint64
	_ = conn.QueryRow(ctx, `SELECT count() FROM global_db_activity_logs FINAL WHERE db_user = 'batch_user' AND NOT startsWith(additional_info, '{"qs_summary"')`).Scan(&fullRule)
	if fullRule > 3*2*5 {
		t.Fatalf("kalıp/dakika başına 5'ten fazla tam satır: %d", fullRule)
	}
	t.Logf("ilk teslim: %d satır (%d özet, %d tam kural satırı) = %d olay", rows, sums, fullRule, events)

	// 2) Redelivery after the crash: the new process (empty memory) starts from 150, with different batch boundaries (150..219, 220..299).
	w2 := newWorker()
	for _, rg := range [][2]int{{150, 220}, {220, 300}} {
		b := copyRows(rg[0], rg[1])
		if err := w2.flushBatch(ctx, b, nil); err != nil {
			t.Fatal(err)
		}
		commit(w2, b)
	}
	_ = conn.Exec(ctx, "OPTIMIZE TABLE global_db_activity_logs FINAL")
	rows2, events2, sums2, other2 := totals()
	if events2 != 300 || other2 != 30 {
		t.Fatalf("yeniden teslim sonrası olay %d (beklenen 300), kural dışı %d; satır %d özet %d", events2, other2, rows2, sums2)
	}
	t.Logf("yeniden teslim: %d satır (%d özet) = %d olay", rows2, sums2, events2)
	if w2.noise.recovering[0] {
		t.Log("bölüm 0 hâlâ kurtarmada (beklenen: önceki sürecin aralığı bittiğinde çıkar)")
	}

	// 2b) The same process continues with new messages the earlier process never saw (300..359): recovery ends, new rows fold normally.
	var fresh []RawLog
	for i := 300; i < 360; i++ {
		ts := base.Add(3 * time.Minute).Add(time.Duration(i-300) * 500 * time.Millisecond)
		fresh = append(fresh, noiseRow(0, int64(i), ts, "batch_user", "10.9.9.9", "etl", fmt.Sprintf("SELECT * FROM orders WHERE id = %d", i)))
	}
	if err := w2.flushBatch(ctx, fresh, nil); err != nil {
		t.Fatal(err)
	}
	commit(w2, fresh)
	if w2.noise.recovering[0] {
		t.Fatal("yeni iletilerden sonra bölüm hâlâ kurtarmada")
	}
	_ = conn.Exec(ctx, "OPTIMIZE TABLE global_db_activity_logs FINAL")
	if _, ev, _, _ := totals(); ev != 360 {
		t.Fatalf("yeni iletilerden sonra olay %d, beklenen 360", ev)
	}

	// 3) A retry of the same batch within the process (ClickHouse wrote, the commit failed): the same rows, the same summary identities.
	w3 := newWorker()
	extra := []RawLog{}
	for i := 0; i < 40; i++ {
		r := noiseRow(2, int64(i), base.Add(5*time.Minute).Add(time.Duration(i)*time.Second/2), "batch_user", "10.9.9.9", "etl", fmt.Sprintf("SELECT * FROM orders WHERE id = %d", i))
		extra = append(extra, r)
	}
	if err := w3.flushBatch(ctx, extra, nil); err != nil {
		t.Fatal(err)
	}
	if err := w3.flushBatch(ctx, extra, nil); err != nil {
		t.Fatal(err)
	}
	_ = conn.Exec(ctx, "OPTIMIZE TABLE global_db_activity_logs FINAL")
	_, events3, _, _ := totals()
	if events3 != 400 {
		t.Fatalf("yeniden deneme sonrası olay %d, beklenen 400", events3)
	}
}

// Worker cost: decision + summary (including fingerprint) per row that fits a rule, and the cost of a row that does not fit a rule.
func BenchmarkNoiseDecideMatching(b *testing.B) {
	n := noiseTestState([]noiseRule{{ID: 1, DBUser: "app_user", ClientIP: "10.1.1.1", Keep: 20}}, nil)
	p := newPlan(n)
	ts := time.Date(2026, 11, 10, 10, 0, 0, 0, time.UTC)
	r := noiseRow(0, 0, ts, "app_user", "10.1.1.1", "java", "SELECT o.id, o.total FROM orders o JOIN customers c ON c.id = o.customer_id WHERE c.region = 'EU' AND o.id = 42")
	f := facts(&r)
	args := make([]any, 70)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		x := r
		x.kOff = int64(i)
		if p.decide(&x, f) {
			p.add(&x, f, args)
		}
	}
}

func BenchmarkNoiseDecideNonMatching(b *testing.B) {
	n := noiseTestState([]noiseRule{{ID: 1, DBUser: "app_user", ClientIP: "10.1.1.1", Keep: 20}}, nil)
	p := newPlan(n)
	ts := time.Date(2026, 11, 10, 10, 0, 0, 0, time.UTC)
	r := noiseRow(0, 0, ts, "other_user", "10.9.9.9", "java", "SELECT 1 FROM t")
	f := facts(&r)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		x := r
		_ = p.decide(&x, f)
	}
}

// If the configuration cannot be read no row is folded but recovery is still done on a fresh partition (so a message summarised by the earlier process is not counted twice).
func TestNoiseConfigUnreadableStillRecovers(t *testing.T) {
	n := &noiseState{counts: map[string]int{}, next: map[int]int64{}}
	n.loadConfig = func(context.Context) (noiseConfig, error) { return noiseConfig{}, fmt.Errorf("pg yok") }
	n.ecCol.Store(true)
	ts := time.Date(2026, 11, 10, 14, 0, 0, 0, time.UTC)
	rows := []RawLog{noiseRow(3, 7, ts, "app_user", "1.1.1.1", "p", "SELECT * FROM orders WHERE id = 1")}
	key := noisePatternKey(&rows[0], noisefp.Of(rows[0].SqlQuery), ts)
	n.lookup = &fakeNoiseLookup{refs: []noiseSummaryRef{{Key: key, Part: 3, O1: 5, O2: 9}}}
	w := &IngestionWorker{noise: n}
	plan, err := w.noisePrepare(context.Background(), rows, []int{0}, true)
	if err != nil || plan == nil || plan.active {
		t.Fatalf("plan: %+v %v", plan, err)
	}
	if rows[0].noise != noiseSkip {
		t.Fatalf("özetin kapsadığı ileti atlanmadı: %d", rows[0].noise)
	}
}
