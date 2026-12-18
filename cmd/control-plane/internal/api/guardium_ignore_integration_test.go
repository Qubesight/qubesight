// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/qubesight/control-plane/internal/capabilities"
	gohtml "html"
	"io"
	"mime"
	"mime/multipart"

	"net/mail"
	"regexp"
	"strings"

	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/notify"
)

// These tests need a real ClickHouse and PostgreSQL (testutil): the summary table, detector, suggestion store, notification queue and SMTP are real; only the
// Guardium CM (fake, stateful: fakeCM) is imitated. The mail link is read from the message sent to the real SMTP server and used through the real mux.

type ignoreEnv struct {
	alertEnv
	a   *Assurance
	svc *IgnoreService
	cm  *fakeCM
	h   httpHarness
}

var ignoreDetectParamsSmall = map[string]any{
	"window_hours": []any{float64(3)}, "baseline_days": float64(7), "min_events_per_hour": float64(500), "ratio": float64(5), "peak_factor": float64(2),
	"min_share_percent": float64(5), "max_candidates": float64(10), "interval_minutes": float64(10),
}

func newIgnoreEnv(t *testing.T) ignoreEnv {
	t.Helper()
	env := newAlertEnv(t, "guardium-excessive-activity")
	ctx := context.Background()
	a := &Assurance{GM: env.gm, Audit: env.audit, Notify: env.ns, Sensitive: env.sens, Alerts: env.eng}
	env.eng.assurance = a
	a.Ignore = NewIgnoreService(a)
	a.Notify.ActionResolver = a.Ignore.resolveActions
	// The assurance rule is active and with small thresholds for the test.
	params, _ := jsonMarshal(ignoreDetectParamsSmall)
	if _, err := env.pg.Exec(`UPDATE alert_rules SET enabled = TRUE, enabled_at = NOW(), params = $1, channel_ids = $2 WHERE id = 'guardium-excessive-activity'`, params, `["`+env.chID+`"]`); err != nil {
		t.Fatal(err)
	}
	// The Guardium CM integration (the token is stored encrypted) and the fake CM.
	token, err := encryptPassword("ignore-test-token")
	if err != nil {
		t.Fatal(err)
	}
	if err := env.gm.saveFullSettings(ctx, GuardiumFullSettings{CmIP: "192.0.2.7", Name: "central", Status: GuardiumStatusConnected, APITokenEnc: token}); err != nil {
		t.Fatal(err)
	}
	// The summary tables are created in the running product when the rollup starts; if there is no cursor row the summary means "not built yet" (the signals are ignored, see manualSignals).
	if err := env.gm.ensureDashTables(ctx); err != nil {
		t.Fatal(err)
	}
	cm := newFakeCM()
	env.gm.healthRESTCall = cm.call
	set := defaultIgnoreSettings()
	set.Enabled, set.PolicyName = true, "Policy A"
	if err := a.Ignore.store.saveSettings(ctx, set, "test"); err != nil {
		t.Fatal(err)
	}
	return ignoreEnv{alertEnv: env, a: a, svc: a.Ignore, cm: cm, h: newHTTPHarness(t, a)}
}

func jsonMarshal(v any) (string, error) {
	b, err := json.Marshal(v)
	return string(b), err
}

func newNotificationWithActions(acts []notify.Action) notify.Notification {
	return notify.Notification{Kind: "alert", Severity: "high", Title: "t", Actions: append([]notify.Action(nil), acts...)}
}

// ignoreAuditActions returns the self-audit records as an "action/result" count.
func ignoreAuditActions(t *testing.T, a *AuditService) map[string]int {
	t.Helper()
	_ = a.Flush(context.Background())
	evs, _, err := a.List(context.Background(), AuditFilter{Limit: 500})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]int{}
	for _, ev := range evs {
		out[ev.Action+"/"+ev.Outcome]++
	}
	return out
}

// tupleRows adds n raw rows for a bucket at a given hour (the live collector source, written 60 s ago).
func tupleRows(t *testing.T, conn clickhouse.Conn, tp IgnoreTuple, at time.Time, n int, requestType, severity, succeeded string) {
	t.Helper()
	if requestType == "" {
		requestType = "DB_SQL"
	}
	err := conn.Exec(context.Background(), `INSERT INTO global_db_activity_logs
		(log_id, received_at, sql_timestamp, request_type, db_user, client_ip, source_program, server_ip, service_name, source, event_count, sql_query, severity, succeeded)
		SELECT generateUUIDv4(), now64(3) - toIntervalSecond(60), toDateTime64(?, 3) + toIntervalMillisecond(number), ?, ?, ?, ?, ?, ?, 'live:192.0.2.8', 1, 'select 1', ?, ?
		FROM numbers(?)`, at.UTC(), requestType, tp.DBUser, tp.ClientIP, tp.SourceProgram, tp.ServerIP, tp.ServiceName, severity, succeeded, uint64(n))
	if err != nil {
		t.Fatal(err)
	}
}

var (
	tupleNoisy     = IgnoreTuple{DBUser: "APP_BATCH", SourceProgram: "java", ClientIP: "10.1.2.3", ServerIP: "10.0.0.50", ServiceName: "ORCL"}
	tupleSteady    = IgnoreTuple{DBUser: "ETL_USER", SourceProgram: "informatica", ClientIP: "10.9.9.9"}
	tupleTiny      = IgnoreTuple{DBUser: "REPORTER", SourceProgram: "excel", ClientIP: "10.4.4.4"}
	tupleProtected = IgnoreTuple{DBUser: "SYS", SourceProgram: "sqlplus", ClientIP: "10.2.2.2"}
	tupleViolating = IgnoreTuple{DBUser: "BATCH2", SourceProgram: "java", ClientIP: "10.3.3.3"}
)

// seedTupleWorld builds the detector scenario and feeds the summary table:
//   - APP_BATCH: 300 records one hour a day in the previous days; ~5000 per hour in the last hours -> NEW EXCESSIVE
//   - ETL_USER: 4000 per hour in the previous days (6 hours a day); ~4500 per hour in the last hours -> busy but STABLE (not excessive)
//   - REPORTER: 50 per hour -> very small
//   - SYS: new, ~6000 per hour -> excessive but a PROTECTED user (review)
//   - BATCH2: new, ~6000 per hour and with a policy violation -> excessive but REVIEW
func seedTupleWorld(t *testing.T, env ignoreEnv) {
	t.Helper()
	now := time.Now().UTC()
	for d := 2; d <= 6; d++ {
		day := now.AddDate(0, 0, -d).Truncate(time.Hour)
		tupleRows(t, env.conn, tupleNoisy, day.Add(-time.Duration(d)*time.Hour), 300, "", "", "")
		for h := 0; h < 6; h++ {
			tupleRows(t, env.conn, tupleSteady, day.Add(time.Duration(h)*time.Hour), 4000, "", "", "")
		}
	}
	for _, at := range []time.Time{now.Add(-100 * time.Minute), now.Add(-20 * time.Minute)} {
		tupleRows(t, env.conn, tupleNoisy, at, 7500, "", "", "")
		tupleRows(t, env.conn, tupleSteady, at, 6750, "", "", "")
		tupleRows(t, env.conn, tupleTiny, at, 75, "", "", "")
		tupleRows(t, env.conn, tupleProtected, at, 9000, "", "", "")
		tupleRows(t, env.conn, tupleViolating, at, 9000, "", "", "")
	}
	tupleRows(t, env.conn, tupleViolating, now.Add(-30*time.Minute), 40, "POLICY_VIOLATION", "2", "")
	if err := env.gm.dashRefresh(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// insertActiveRule adds an active ignore record directly without writing anything to Guardium (to set up a "bucket ignored by another path" in tests).
func insertActiveRule(ctx context.Context, s ignoreStore, r IgnoreRule) (int64, error) {
	db, err := s.conn()
	if err != nil {
		return 0, err
	}
	tuple, _ := json.Marshal(r.Tuple.normalized())
	var prop any
	if r.ProposalID != "" {
		prop = r.ProposalID
	}
	var id int64
	err = db.QueryRowContext(ctx, `INSERT INTO guardium_ignore_rules (proposal_id, tuple, tuple_key, member, mode, action_name, policy_name, group_desc, rule_desc, status, created_by, created_via)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,'active',$10,$11) RETURNING id`,
		prop, string(tuple), r.TupleKey, r.Member, r.Mode, r.ActionName, r.PolicyName, r.GroupDesc, r.RuleDesc, r.CreatedBy, r.CreatedVia).Scan(&id)
	return id, err
}

func detectedByKey(acts []tupleActivity) map[string]tupleActivity {
	out := map[string]tupleActivity{}
	for _, a := range acts {
		out[a.IgnoreTuple.key()] = a
	}
	return out
}

func TestIgnoreDetectorFindsNewlyExcessiveTuplesAndOnlyThose(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	env := newIgnoreEnv(t)
	seedTupleWorld(t, env)
	p := ignoreDetectParamsOf(ignoreDetectParamsSmall)
	det, err := env.svc.detectTuples(context.Background(), p, false, 10, nil)
	if err != nil {
		t.Fatal(err)
	}
	acts := det.Items
	if !det.DataSeen || det.Truncated {
		t.Fatalf("özet güncel ve veri görülmüş olmalı: %+v", det)
	}
	got := detectedByKey(acts)
	if _, ok := got[tupleNoisy.key()]; !ok {
		t.Fatalf("yeni aşırı demet (APP_BATCH) bulunmalı: %+v", acts)
	}
	if a, ok := got[tupleSteady.key()]; ok {
		t.Fatalf("kararlı yoğun demet (ETL_USER) aşırı sayılmamalı: %+v", a)
	}
	if _, ok := got[tupleTiny.key()]; ok {
		t.Fatal("küçük demet aşırı sayılmamalı")
	}
	for _, tp := range []IgnoreTuple{tupleProtected, tupleViolating} {
		if a, ok := got[tp.key()]; !ok || !a.NewTuple {
			t.Fatalf("%s: yeni ve aşırı demet bulunmalı: %+v", tp.display(), acts)
		}
	}
	a := got[tupleNoisy.key()]
	if a.RecentPerHour < 4000 || a.BaselineAvg < 250 || a.BaselineAvg > 350 || a.Ratio < 5 || a.SharePercent < 10 || a.NewTuple {
		t.Fatalf("APP_BATCH sayıları: %+v", a)
	}
	if got[tupleViolating.key()].Violations == 0 {
		t.Fatalf("ihlal sayısı özetten gelmeli: %+v", got[tupleViolating.key()])
	}
	// Dry-run mode: returns all the buckets, together with the reasons for those that do not pass the threshold.
	allDet, err := env.svc.detectTuples(context.Background(), p, true, 25, nil)
	if err != nil {
		t.Fatal(err)
	}
	gotAll := detectedByKey(allDet.Items)
	if st, ok := gotAll[tupleSteady.key()]; !ok || st.Excessive || st.WhyNot == "" {
		t.Fatalf("kararlı demet listede ama aşırı değil ve nedeni yazılı olmalı: %+v", st)
	}
	if ti, ok := gotAll[tupleTiny.key()]; !ok || ti.Excessive {
		t.Fatalf("küçük demet listede ama aşırı değil: %+v", ti)
	}
}

// tupleEvents is the summarised total row count of a DB user.
func tupleEvents(t *testing.T, env ignoreEnv, user string) uint64 {
	t.Helper()
	var n uint64
	if err := env.conn.QueryRow(context.Background(), `SELECT sum(events) FROM dash_tuple_hourly WHERE db_user = ?`, user).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// tupleRowsAt is like tupleRows but the raw rows' received_at is given (ms; to try the cursor/slice behaviour).
func tupleRowsAt(t *testing.T, conn clickhouse.Conn, tp IgnoreTuple, receivedAt time.Time, n int) {
	t.Helper()
	err := conn.Exec(context.Background(), `INSERT INTO global_db_activity_logs
		(log_id, received_at, sql_timestamp, request_type, db_user, client_ip, source_program, server_ip, service_name, source, event_count, sql_query, severity, succeeded)
		SELECT generateUUIDv4(), toDateTime64(?, 3), toDateTime64(?, 3) + toIntervalMillisecond(number), 'DB_SQL', ?, ?, ?, ?, ?, 'live:192.0.2.8', 1, 'select 1', '', ''
		FROM numbers(?)`, receivedAt.UTC(), receivedAt.UTC(), tp.DBUser, tp.ClientIP, tp.SourceProgram, tp.ServerIP, tp.ServiceName, uint64(n))
	if err != nil {
		t.Fatal(err)
	}
}

func TestIgnoreRollupCatchUpBuildsHistoryOnceAndResumesFromItsWatermark(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	env := newIgnoreEnv(t)
	ctx := context.Background()
	// Raw rows written before the feature arrived (with an old received_at) are also summarised; the cursor is independent of the main summary cursor.
	now := time.Now().UTC()
	tOld := now.Add(-5 * time.Hour)
	tMid := now.Add(-3 * time.Hour)
	tupleRowsAt(t, env.conn, tupleNoisy, tOld, 400)
	tupleRowsAt(t, env.conn, tupleNoisy, tMid, 250)
	if err := env.gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	if n := tupleEvents(t, env, "APP_BATCH"); n != 650 {
		t.Fatalf("ilk tur 650 satırı özetlemeli (eksik ya da çift değil): %d", n)
	}
	wm, werr := env.gm.tupleWatermark(ctx)
	if werr != nil {
		t.Fatal(werr)
	}
	// The current edge: the newest row in the table (the main summary cursor). It does not advance to "now - 20 s": it would skip rows not yet written (2.0.4 #28).
	var newest int64
	if err := env.conn.QueryRow(ctx, `SELECT max(toUnixTimestamp64Milli(received_at)) FROM global_db_activity_logs`).Scan(&newest); err != nil {
		t.Fatal(err)
	}
	if wm == 0 || wm != newest {
		t.Fatalf("imleç ham tablonun güncel ucuna ilerlemeli: %v (en yeni satır %v)", time.UnixMilli(wm), time.UnixMilli(newest))
	}
	// The cursor exists: an extra round does not change the table (no double counting).
	if err := env.gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	if n := tupleEvents(t, env, "APP_BATCH"); n != 650 {
		t.Fatalf("ikinci tur tabloyu değiştirmemeli: %d", n)
	}
	// CONTINUES: the cursor is pulled back to the moment the first group was processed and the table is reduced to the first group as if the second group had not been summarised yet -> only what is after the cursor is added.
	if err := env.conn.Exec(ctx, `TRUNCATE TABLE dash_tuple_hourly`); err != nil {
		t.Fatal(err)
	}
	resumeAt := tOld.Add(time.Minute).UnixMilli()
	if err := env.conn.Exec(ctx, `INSERT INTO dash_tuple_wm (k, watermark, updated) VALUES (1, ?, now64(3))`, resumeAt); err != nil {
		t.Fatal(err)
	}
	if err := env.gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	if n := tupleEvents(t, env, "APP_BATCH"); n != 250 {
		t.Fatalf("devam, yalnız imleçten sonraki satırları (250) eklemeli; baştan başlamamalı: %d", n)
	}
	// No cursor (the feature was just turned on / the summaries were reset): the table is emptied and built from scratch -> again exactly 650, not double.
	if err := env.conn.Exec(ctx, `TRUNCATE TABLE dash_tuple_wm`); err != nil {
		t.Fatal(err)
	}
	if err := env.gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	if n := tupleEvents(t, env, "APP_BATCH"); n != 650 {
		t.Fatalf("imleç yokken baştan kurulum tam 650 vermeli: %d", n)
	}
	// ResetDashRollup deletes the tables and the cursor; the next round rebuilds.
	if err := env.gm.ResetDashRollup(ctx); err != nil {
		t.Fatal(err)
	}
	if wm, werr := env.gm.tupleWatermark(ctx); werr != nil || wm != 0 {
		t.Fatalf("sıfırlama imleci silmeli: %d", wm)
	}
}

func TestIgnoreRollupFailureOfTheTupleSummaryDoesNotBlockTheDashboardRollup(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	env := newIgnoreEnv(t)
	ctx := context.Background()
	// Even if the activity bucket table is damaged (here: deleted) the main summaries keep updating and the round gives no error.
	if err := env.gm.ensureDashTables(ctx); err != nil { // the tables are created and marked "ready" (dashRefresh does not recreate a deleted table)
		t.Fatal(err)
	}
	if err := env.conn.Exec(ctx, `DROP TABLE dash_tuple_hourly`); err != nil {
		t.Fatal(err)
	}
	tupleRows(t, env.conn, tupleNoisy, time.Now().UTC().Add(-time.Hour), 300, "", "", "")
	if err := env.gm.dashRefresh(ctx); err != nil {
		t.Fatalf("demet özetinin hatası ana turu başarısız kılmamalı: %v", err)
	}
	var facts uint64
	if err := env.conn.QueryRow(ctx, `SELECT sum(events) FROM dash_facts_hourly WHERE db_user = 'APP_BATCH'`).Scan(&facts); err != nil || facts != 300 {
		t.Fatalf("ana özet güncellenmeliydi: %d %v", facts, err)
	}
}

func TestIgnoreEvaluateOpensProposalsClassifiesThemAndDryRunHasNoSideEffects(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	env := newIgnoreEnv(t)
	ctx := context.Background()
	seedTupleWorld(t, env)
	rule, err := env.eng.GetRule(ctx, "guardium-excessive-activity")
	if err != nil {
		t.Fatal(err)
	}
	// Dry run: matches return but no suggestion is opened.
	dry, err := env.svc.evaluate(ctx, evalContext{Rule: rule, DryRun: true})
	if err != nil || len(dry.Matches) != 3 {
		t.Fatalf("kuru çalıştırma 3 aşırı demet bulmalı: %d %v", len(dry.Matches), err)
	}
	if props, _ := env.svc.store.proposals(ctx, nil, 50); len(props) != 0 {
		t.Fatalf("kuru çalıştırma öneri açmamalı: %+v", props)
	}
	res, err := env.svc.evaluate(ctx, evalContext{Rule: rule})
	if err != nil || len(res.Matches) != 3 || !res.Stateful {
		t.Fatalf("değerlendirme: %d %v", len(res.Matches), err)
	}
	props, _ := env.svc.store.proposals(ctx, nil, 50)
	if len(props) != 3 {
		t.Fatalf("3 öneri açılmalı: %+v", props)
	}
	byUser := map[string]IgnoreProposal{}
	for _, p := range props {
		byUser[p.Tuple.DBUser] = p
		if p.Status != ignoreStatusPending || p.Source != "detector" || p.Mode != ignoreModeSTAPSession {
			t.Errorf("öneri durumu: %+v", p)
		}
	}
	if p := byUser["APP_BATCH"]; p.ReviewReq || len(p.ReviewReasons) != 0 {
		t.Fatalf("temiz demet tek tıkla uygulanabilir olmalı: %+v", p)
	}
	if p := byUser["SYS"]; !p.ReviewReq || !containsStr(p.ReviewReasons, "protected_user") {
		t.Fatalf("korumalı kullanıcı inceleme gerektirmeli: %+v", p)
	}
	if p := byUser["BATCH2"]; !p.ReviewReq || !containsStr(p.ReviewReasons, "policy_violations") {
		t.Fatalf("ihlalli demet inceleme gerektirmeli: %+v", p)
	}
	// Actions: a clean bucket carries ignore+dismiss+review, those needing review carry only review.
	for _, m := range res.Matches {
		kinds := []string{}
		for _, a := range m.Actions {
			kinds = append(kinds, a.Kind)
		}
		pid, _ := m.Evidence["proposal_id"].(string)
		p, _ := env.svc.store.proposal(ctx, pid)
		want := "review"
		if !p.ReviewReq {
			want = "ignore,dismiss,review"
		}
		if strings.Join(kinds, ",") != want {
			t.Errorf("%s eylemleri %v, beklenen %s", p.Tuple.display(), kinds, want)
		}
		if m.Severity == "" && m.Fingerprint == "" {
			t.Errorf("eşleşme parmak izi boş")
		}
	}
	// Re-evaluation comes from the cache and opens no new suggestion.
	again, _ := env.svc.evaluate(ctx, evalContext{Rule: rule})
	if len(again.Matches) != 3 {
		t.Fatalf("önbellekten aynı sonuç: %d", len(again.Matches))
	}
	if props, _ := env.svc.store.proposals(ctx, nil, 50); len(props) != 3 {
		t.Fatalf("öneri sayısı değişmemeli: %d", len(props))
	}
}

func TestIgnoreSnoozedAndRecentlyIgnoredTuplesAreNotProposedAgain(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	env := newIgnoreEnv(t)
	ctx := context.Background()
	seedTupleWorld(t, env)
	rule, _ := env.eng.GetRule(ctx, "guardium-excessive-activity")
	res, _ := env.svc.evaluate(ctx, evalContext{Rule: rule, DryRun: false})
	if len(res.Matches) != 3 {
		t.Fatalf("başlangıçta 3 aşırı demet: %d", len(res.Matches))
	}
	var noisy IgnoreProposal
	props, _ := env.svc.store.proposals(ctx, nil, 10)
	for _, p := range props {
		if p.Tuple.DBUser == "APP_BATCH" {
			noisy = p
		}
	}
	if _, e := env.svc.Decline(ctx, noisy.ID, ignoreActor{Name: "ali", Via: ignoreViaUI}, "bilinen iş yükü", 7); e != nil {
		t.Fatal(e)
	}
	env.svc.mu.Lock()
	env.svc.cache = map[string]ignoreDetectCache{} // empty the cache: a new round
	env.svc.mu.Unlock()
	res, _ = env.svc.evaluate(ctx, evalContext{Rule: rule})
	for _, m := range res.Matches {
		if strings.Contains(m.Title, "APP_BATCH") {
			t.Fatalf("reddedilen (ertelenen) demet yeniden önerilmemeli: %s", m.Title)
		}
	}
	if len(res.Matches) != 2 {
		t.Fatalf("2 demet kalmalı: %d", len(res.Matches))
	}
	// A bucket that has an applied (active) ignore is not suggested either.
	rec := IgnoreRule{Tuple: tupleProtected, TupleKey: tupleProtected.key(), Member: tupleProtected.member(""), Mode: ignoreModeSTAPSession, PolicyName: "Policy A", CreatedBy: "ali", CreatedVia: ignoreViaUI}
	if _, err := insertActiveRule(ctx, env.svc.store, rec); err != nil {
		t.Fatal(err)
	}
	env.svc.mu.Lock()
	env.svc.cache = map[string]ignoreDetectCache{}
	env.svc.mu.Unlock()
	res, _ = env.svc.evaluate(ctx, evalContext{Rule: rule})
	if len(res.Matches) != 1 || !strings.Contains(res.Matches[0].Title, "BATCH2") {
		t.Fatalf("yalnız BATCH2 kalmalı: %+v", res.Matches)
	}
	// Pending suggestions that are no longer excessive are closed.
	var open int
	_ = env.pg.QueryRow(`SELECT count(*) FROM guardium_ignore_proposals WHERE status = 'pending'`).Scan(&open)
	if open != 1 {
		t.Fatalf("yalnız BATCH2 önerisi bekliyor olmalı: %d", open)
	}
}

// ---- posta ----

var tokenURLRe = regexp.MustCompile(`https://qs\.example/a/(qsa_[A-Za-z0-9_-]{43})`)

func mailParts(t *testing.T, raw string) (text, html string) {
	t.Helper()
	msg, err := mail.ReadMessage(strings.NewReader(raw))
	if err != nil {
		t.Fatalf("posta okunamadı: %v", err)
	}
	mt, params, err := mime.ParseMediaType(msg.Header.Get("Content-Type"))
	if err != nil || !strings.HasPrefix(mt, "multipart/") {
		t.Fatalf("çok parçalı posta beklenir: %q %v", mt, err)
	}
	mr := multipart.NewReader(msg.Body, params["boundary"])
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(part)
		dec, derr := base64.StdEncoding.DecodeString(strings.NewReplacer("\r", "", "\n", "").Replace(string(b)))
		if derr != nil {
			t.Fatalf("base64: %v", derr)
		}
		if strings.HasPrefix(part.Header.Get("Content-Type"), "text/html") {
			html = string(dec)
		} else {
			text = string(dec)
		}
	}
	return text, html
}

// runAlertsAndMail runs the alarm round, drains the queue and returns the messages received.
func runAlertsAndMail(t *testing.T, env ignoreEnv) []string {
	t.Helper()
	if err := env.eng.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	env.drainOutbox(t)
	var out []string
	for _, m := range env.smtp.Mails() {
		out = append(out, m.Data)
	}
	return out
}

func TestIgnoreMailCarriesOneClickLinksAndTheOutboxHoldsNoTokens(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	env := newIgnoreEnv(t)
	ctx := context.Background()
	seedTupleWorld(t, env)
	mails := runAlertsAndMail(t, env)
	if len(mails) != 3 {
		t.Fatalf("3 alarm postası beklenir (her aşırı demet için): %d", len(mails))
	}
	var noisyHTML, noisyText, protHTML string
	for _, raw := range mails {
		text, html := mailParts(t, raw)
		switch {
		case strings.Contains(text, "APP_BATCH"):
			noisyHTML, noisyText = html, text
		case strings.Contains(text, "SYS"):
			protHTML = html
		}
	}
	links := tokenURLRe.FindAllStringSubmatch(noisyText, -1)
	if len(links) != 2 {
		t.Fatalf("temiz demet postasında 2 eylem bağlantısı (ignore, dismiss) olmalı: %d\n%s", len(links), noisyText)
	}
	for _, want := range []string{"Bu aktiviteyi ignore et", "İzlemeye devam et", "background:#2563eb", "APP_BATCH", "10.1.2.3", "java"} {
		if !strings.Contains(noisyHTML, want) {
			t.Errorf("HTML'de %q yok", want)
		}
	}
	if !strings.Contains(noisyText, "QubeSight'ta incele: https://qs.example/pipeline?tab=noise&proposal=ign_") {
		t.Errorf("inceleme bağlantısı yok:\n%s", noisyText)
	}
	// A bucket needing review: NO one-click button, only "Review in QubeSight"; the reason is written.
	protHTML = gohtml.UnescapeString(protHTML) // in HTML the apostrophe is escaped as &#39;
	if tokenURLRe.MatchString(protHTML) || !strings.Contains(protHTML, "QubeSight'ta incele") || !strings.Contains(protHTML, "korumalı") {
		t.Errorf("korumalı kullanıcı postasında düğme olmamalı ve neden yazmalı:\n%s", protHTML)
	}
	// There is no token in the queue payload (someone reading the Queue tab must not be able to use the link).
	var leaked int
	if err := env.pg.QueryRow(`SELECT count(*) FROM notification_outbox WHERE payload::text LIKE '%qsa_%' OR payload::text LIKE '%/a/%'`).Scan(&leaked); err != nil || leaked != 0 {
		t.Fatalf("kuyruk yükü belirteç içermemeli: %d %v", leaked, err)
	}
	// No plain token in the database; only a digest.
	var hits int
	_ = env.pg.QueryRow(`SELECT count(*) FROM guardium_ignore_tokens WHERE token_hash = $1`, hashActionToken(links[0][1])).Scan(&hits)
	if hits != 1 {
		t.Fatalf("belirtecin özeti kayıtlı olmalı: %d", hits)
	}
	var plain int
	_ = env.pg.QueryRow(`SELECT count(*) FROM guardium_ignore_tokens WHERE token_hash LIKE 'qsa_%'`).Scan(&plain)
	if plain != 0 {
		t.Fatal("belirteç düz metin saklanmamalı")
	}
	// It has a suggestion tied to an alarm.
	var linked int
	_ = env.pg.QueryRow(`SELECT count(*) FROM guardium_ignore_proposals WHERE alert_id IS NOT NULL`).Scan(&linked)
	if linked != 3 {
		t.Fatalf("öneriler alarmlarına bağlanmalı: %d", linked)
	}
	_ = ctx
}

func firstActionLinks(t *testing.T, env ignoreEnv) (ignoreTok, dismissTok string) {
	t.Helper()
	for _, raw := range runAlertsAndMail(t, env) {
		text, _ := mailParts(t, raw)
		if !strings.Contains(text, "APP_BATCH") {
			continue
		}
		// Order in plain text: ignore, dismiss.
		ms := tokenURLRe.FindAllStringSubmatch(text, -1)
		if len(ms) == 2 {
			return ms[0][1], ms[1][1]
		}
	}
	t.Fatal("APP_BATCH postası bulunamadı")
	return "", ""
}

func TestIgnoreSwitchesAndRateLimit(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	env := newIgnoreEnv(t)
	ctx := context.Background()
	admin := ignoreActor{Name: "ali", Role: "admin", Via: ignoreViaUI}
	p, _ := env.svc.CreateManual(ctx, IgnoreTuple{DBUser: "APP1", SourceProgram: "java", ClientIP: "10.5.5.1"}, "", admin)
	// While the global switch is off it is not applied by any path.
	set := defaultIgnoreSettings()
	set.PolicyName = "Policy A"
	_ = env.svc.store.saveSettings(ctx, set, "test")
	if _, e := env.svc.Apply(ctx, p.ID, IgnoreApplyRequest{Actor: admin}); e == nil || e.Code != "disabled" {
		t.Fatalf("kapalıyken uygulanmamalı: %v", e)
	}
	set.Enabled, set.PolicyName = true, ""
	_ = env.svc.store.saveSettings(ctx, set, "test")
	if _, e := env.svc.Apply(ctx, p.ID, IgnoreApplyRequest{Actor: admin}); e == nil || e.Code != "policy_not_set" {
		t.Fatalf("politika seçilmeden uygulanmamalı: %v", e)
	}
	// Hourly limit.
	set.PolicyName, set.MaxAppliesPerHour = "Policy A", 2
	_ = env.svc.store.saveSettings(ctx, set, "test")
	for i := 1; i <= 2; i++ {
		q, _ := env.svc.CreateManual(ctx, IgnoreTuple{DBUser: fmt.Sprintf("U%d", i), SourceProgram: "java", ClientIP: fmt.Sprintf("10.6.6.%d", i)}, "", admin)
		if _, e := env.svc.Apply(ctx, q.ID, IgnoreApplyRequest{Actor: admin}); e != nil {
			t.Fatalf("uygulama %d: %v", i, e)
		}
	}
	if _, e := env.svc.Apply(ctx, p.ID, IgnoreApplyRequest{Actor: admin}); e == nil || e.Code != "rate_limited" || !e.Transient {
		t.Fatalf("saatlik sınır aşılmamalı: %v", e)
	}
	// Unknown level and invalid duration.
	set.MaxAppliesPerHour = 50
	_ = env.svc.store.saveSettings(ctx, set, "test")
	if _, e := env.svc.Apply(ctx, p.ID, IgnoreApplyRequest{Mode: "yok", Actor: admin}); e == nil || e.Code != "bad_mode" {
		t.Fatalf("bilinmeyen düzey: %v", e)
	}
	bad := -3
	if _, e := env.svc.Apply(ctx, p.ID, IgnoreApplyRequest{TTL: &bad, Actor: admin}); e == nil || e.Code != "bad_ttl" {
		t.Fatalf("geçersiz süre: %v", e)
	}
	// SQL level: a separate group and a separate rule.
	if res, e := env.svc.Apply(ctx, p.ID, IgnoreApplyRequest{Mode: ignoreModeSQLSession, Actor: admin}); e != nil || res.Rule.ActionName != "IGNORE SQL PER SESSION" {
		t.Fatalf("SQL düzeyi uygulama: %+v %v", res, e)
	}
	if got := env.cm.groupMembers(set.groupDesc(ignoreModeSQLSession)); len(got) != 1 {
		t.Fatalf("SQL düzeyi grubunda üye olmalı: %v", got)
	}
	if names := env.cm.ruleNames("Policy A"); len(names) != 3 {
		t.Fatalf("iki ignore kuralı + özgün kural: %v", names)
	}
}

func TestIgnoreActionResolverOnlyEmailAndOnlyWhenEnabledAndConfigured(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	env := newIgnoreEnv(t)
	ctx := context.Background()
	p, _ := env.svc.CreateManual(ctx, IgnoreTuple{DBUser: "APP1", SourceProgram: "java", ClientIP: "10.5.5.1"}, "", ignoreActor{Name: "ali", Via: ignoreViaUI})
	acts := env.svc.notificationActions(p.ID, ignoreVerdict{})
	smtp := channelRuntime{NotifyChannel: NotifyChannel{ID: "c1", Type: ChanSMTP}}
	slack := channelRuntime{NotifyChannel: NotifyChannel{ID: "c2", Type: ChanSlack}}
	resolve := func(ch channelRuntime) []string {
		n := newNotificationWithActions(acts)
		env.svc.resolveActions(ctx, ch, 1, &n)
		var kinds []string
		for _, a := range n.Actions {
			kinds = append(kinds, a.Kind+":"+fmt.Sprint(a.URL != ""))
		}
		return kinds
	}
	if got := strings.Join(resolve(smtp), ","); got != "ignore:true,dismiss:true,review:true" {
		t.Fatalf("e-posta: %s", got)
	}
	if got := strings.Join(resolve(slack), ","); got != "ignore:false,dismiss:false,review:false" {
		t.Fatalf("sohbet kanalı bağlantı almamalı (belirteç yalnız e-postada); eylemler yalnız ref olarak kalır: %s", got)
	}
	// While the feature is off only "review" remains.
	set, _ := env.svc.store.settings(ctx)
	set.Enabled = false
	_ = env.svc.store.saveSettings(ctx, set, "test")
	if got := strings.Join(resolve(smtp), ","); got != "review:true" {
		t.Fatalf("kapalıyken: %s", got)
	}
	set.Enabled = true
	_ = env.svc.store.saveSettings(ctx, set, "test")
	// If there is no public address no link can be produced.
	env.svc.PublicURL = ""
	if got := strings.Join(resolve(smtp), ","); got != "ignore:false,dismiss:false,review:false" {
		t.Fatalf("genel adres yokken bağlantı olmamalı: %s", got)
	}
	// No link is produced for a suggestion that has been decided.
	env.svc.PublicURL = "https://qs.example"
	if _, e := env.svc.Decline(ctx, p.ID, ignoreActor{Name: "ali", Via: ignoreViaUI}, "", 1); e != nil {
		t.Fatal(e)
	}
	if got := strings.Join(resolve(smtp), ","); got != "review:true" {
		t.Fatalf("karar sonrası: %s", got)
	}
}

func TestIgnoreReinstallTargetsTheInstalledApplianceLiveAndFallsBackToTheSyncedCache(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	env := newIgnoreEnv(t)
	ctx := context.Background()
	freshPolicyTables(t, env.gm)
	// The synchronised cache is STALE (the policy was moved to another collector): the live list is the basis.
	if err := env.conn.Exec(ctx, `INSERT INTO guardium_policies (id, policy_name, is_installed, installed_appliances) VALUES (1, 'Policy A', 1, ['stale.corp'])`); err != nil {
		t.Fatal(err)
	}
	env.cm.installed = map[string][]string{"live.corp": {"Policy A"}}
	admin := ignoreActor{Name: "ali", Role: "admin", Via: ignoreViaUI}
	p, _ := env.svc.CreateManual(ctx, IgnoreTuple{DBUser: "APP1", SourceProgram: "java", ClientIP: "10.5.5.1"}, "", admin)
	if _, e := env.svc.Apply(ctx, p.ID, IgnoreApplyRequest{Actor: admin}); e != nil {
		t.Fatal(e)
	}
	if len(env.cm.reinstalled) != 1 || env.cm.reinstalled[0] != "Policy A|live.corp" {
		t.Fatalf("yeniden yükleme canlı listedeki cihazı hedeflemeli (önbellekteki eski cihazı değil): %v", env.cm.reinstalled)
	}
	// If the live list cannot be obtained (the CM gives an error on this endpoint) it falls back to the synchronised cache.
	env.cm.failOn["GET /restAPI/list_installed_policies*"] = "temporarily unavailable"
	q, _ := env.svc.CreateManual(ctx, IgnoreTuple{DBUser: "APP2", SourceProgram: "java", ClientIP: "10.5.5.2"}, "", admin)
	if _, e := env.svc.Apply(ctx, q.ID, IgnoreApplyRequest{Actor: admin}); e != nil {
		t.Fatal(e)
	}
	if last := env.cm.reinstalled[len(env.cm.reinstalled)-1]; last != "Policy A|stale.corp" {
		t.Fatalf("canlı liste yokken önbellek kullanılmalı: %v", env.cm.reinstalled)
	}
}

func TestIgnoreApplyIsRefusedBeforeAnyWriteWhenNoApplianceIsKnown(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	env := newIgnoreEnv(t)
	ctx := context.Background()
	env.cm.installed = map[string][]string{} // the policy does not appear installed on any appliance
	admin := ignoreActor{Name: "ali", Role: "admin", Via: ignoreViaUI}
	p, _ := env.svc.CreateManual(ctx, IgnoreTuple{DBUser: "APP1", SourceProgram: "java", ClientIP: "10.5.5.1"}, "", admin)
	_, e := env.svc.Apply(ctx, p.ID, IgnoreApplyRequest{Actor: admin})
	if e == nil || e.Code != "no_installed_appliance" || !e.Transient {
		t.Fatalf("kurulu cihaz yoksa uygulama reddedilmeli: %v", e)
	}
	if env.cm.callCount("POST") != 0 || env.cm.callCount("PUT") != 0 || env.cm.callCount("DELETE") != 0 {
		t.Fatalf("Guardium'a hiçbir şey yazılmamalı: %v", env.cm.calls)
	}
	if got, _ := env.svc.store.proposal(ctx, p.ID); got.Status != ignoreStatusPending {
		t.Fatalf("öneri bekleyen kalmalı: %+v", got)
	}
}

func TestIgnorePartialReinstallFailureRestoresEveryApplianceToThePreviousPolicy(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	env := newIgnoreEnv(t)
	ctx := context.Background()
	env.cm.installed = map[string][]string{"c1.corp": {"Policy A"}, "c2.corp": {"Policy A"}}
	p, _ := env.svc.CreateManual(ctx, IgnoreTuple{DBUser: "APP1", SourceProgram: "java", ClientIP: "10.5.5.1"}, "", ignoreActor{Name: "ali", Via: ignoreViaUI})
	env.cm.failHost = "c2.corp"
	_, e := env.svc.Apply(ctx, p.ID, IgnoreApplyRequest{Actor: ignoreActor{Name: "ali", Role: "admin", Via: ignoreViaUI}})
	if e == nil || e.Code != "guardium_failed" || !strings.Contains(e.Message, "c2.corp") {
		t.Fatalf("ikinci cihaza yeniden yükleme başarısız olunca uygulama hata vermeli: %v", e)
	}
	set := defaultIgnoreSettings()
	if got := env.cm.groupMembers(set.groupDesc(ignoreModeSTAPSession)); len(got) != 0 {
		t.Fatalf("üye geri alınmalı: %v", got)
	}
	// c1 had received the policy with the ignore: after the member is removed the policy is reinstalled and c1 returns to the old state (c1 twice: first with the ignore, then rolled back).
	c1 := 0
	for _, r := range env.cm.reinstalled {
		if r == "Policy A|c1.corp" {
			c1++
		}
	}
	if c1 != 2 {
		t.Fatalf("c1 geri alınmış politikayla yeniden yüklenmeli (2 yükleme bekleniyordu): %v", env.cm.reinstalled)
	}
	if names := env.cm.ruleNames("Policy A"); len(names) != 1 {
		t.Fatalf("tek üye geri alınınca ignore kuralı da kalkmalı: %v", names)
	}
	if u := env.cm.unsafeStates(); len(u) != 0 {
		t.Fatalf("güvensiz Guardium durumu: %v", u)
	}
	if st, _ := env.svc.store.proposal(ctx, p.ID); st.Status != ignoreStatusPending || !strings.Contains(st.LastError, "c2.corp") {
		t.Fatalf("öneri yeniden bekleyen olmalı ve nedeni yazmalı: %+v", st)
	}
	if live, _ := env.svc.store.rules(ctx, []string{ignoreRuleActive, ignoreRuleApplying, ignoreRuleRevertFailed}, 10); len(live) != 0 {
		t.Fatalf("canlı ignore kaydı olmamalı: %+v", live)
	}
	// c2 never received the new policy: the rollback is applied only to c1, which received the policy with the ignore; because of c2 (unreachable) the rollback is not counted as "could not be completed".
	if failed, _ := env.svc.store.rules(ctx, []string{ignoreRuleFailed}, 10); len(failed) != 1 {
		t.Fatalf("deneme izlenebilir bir failed kaydı olarak kalmalı: %+v", failed)
	}
}
