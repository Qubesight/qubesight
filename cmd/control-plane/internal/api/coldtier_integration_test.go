// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/qubesight/control-plane/internal/coldtier"
	"github.com/qubesight/control-plane/internal/testutil"
)

// The locked-store tests need a real ClickHouse + PostgreSQL + MinIO with Object Lock support:
//   QUBESIGHT_TEST_WORM_S3_ENDPOINT (host:port that the ClickHouse server can also reach), QUBESIGHT_TEST_WORM_S3_ACCESS_KEY, QUBESIGHT_TEST_WORM_S3_SECRET_KEY.
// Each test opens its own bucket with a 1-day lock (the test objects can be deleted after a day).
//
// GATE: these tests CANNOT BE SKIPPED. When QUBESIGHT_REQUIRE_WORM_TESTS=1 and the endpoint is absent the test is not skipped, it FAILS; a skipped test counts as "did not run".
// The recipe for setting up the three required services (disposable containers) and the environment variables: docs/testing/2.0.138/cold-tier-ci.md
//   docker run -d --name qs138w-ci-minio -p 0.0.0.0:19905:9000 -e MINIO_ROOT_USER=... -e MINIO_ROOT_PASSWORD=... qubesight/minio:qs138w server /data
//   QUBESIGHT_TEST_WORM_S3_ENDPOINT=<the host's LAN address>:19905 (the ClickHouse container reaches the same address)
// Object-lock bucket recipe: the test applies the recipe itself (coldtier.Store.Ensure: if the bucket is absent it is opened with ObjectLockEnabled, default COMPLIANCE lock 1 day); no manual bucket is needed.

type coldEnv struct {
	gm  *GuardiumManager
	a   *Assurance
	s   *ColdTierService
	cfg coldtier.Config
	st  *coldtier.Store
	ctx context.Context
	// merges is set by stopMerges (shared by the copies of the env): while it is true a mutation needs merges switched on for its duration (see mutate).
	merges *bool
}

func newColdEnv(t *testing.T, now time.Time) coldEnv {
	t.Helper()
	return newColdEnvMode(t, now, "")
}

// newColdEnvMode selects the lock mode: "" (COMPLIANCE) or GOVERNANCE (only to imitate a deleted block file: it can really be deleted by bypassing the lock).
func newColdEnvMode(t *testing.T, now time.Time, lockMode string) coldEnv {
	t.Helper()
	return newColdEnvOn(t, now, lockMode, os.Getenv("QUBESIGHT_TEST_WORM_S3_ENDPOINT"), false, "")
}

// newColdEnvTLS is the cold-tier environment on a store served over https with a private CA (the shape of the witness archive: the cluster CA
// signs the store's certificate and the setting carries it in CAPEM). Needs QUBESIGHT_TEST_WORM_TLS_ENDPOINT (an address both this process
// and the ClickHouse server reach) and QUBESIGHT_TEST_WORM_TLS_CA_FILE; ClickHouse itself must trust that CA like the cluster nodes do
// (openSSL client caConfig). Skipped without them.
func newColdEnvTLS(t *testing.T, now time.Time) coldEnv {
	t.Helper()
	ep, caFile := os.Getenv("QUBESIGHT_TEST_WORM_TLS_ENDPOINT"), os.Getenv("QUBESIGHT_TEST_WORM_TLS_CA_FILE")
	if ep == "" || caFile == "" {
		t.Skip("QUBESIGHT_TEST_WORM_TLS_ENDPOINT / _CA_FILE yok (özel CA ile https sunan Object Lock MinIO gerekli)")
	}
	ca, err := os.ReadFile(caFile)
	if err != nil {
		t.Fatal(err)
	}
	return newColdEnvOn(t, now, "", ep, true, string(ca))
}

func newColdEnvOn(t *testing.T, now time.Time, lockMode, ep string, secure bool, caPEM string) coldEnv {
	t.Helper()
	if ep == "" {
		if os.Getenv("QUBESIGHT_REQUIRE_WORM_TESTS") == "1" {
			t.Fatal("QUBESIGHT_REQUIRE_WORM_TESTS=1 but QUBESIGHT_TEST_WORM_S3_ENDPOINT is not set: the WORM tests did NOT run (docs/testing/2.0.138/cold-tier-ci.md)")
		}
		t.Skip("QUBESIGHT_TEST_WORM_S3_ENDPOINT yok (Object Lock destekli MinIO gerekli)")
	}
	gm, conn := testGM(t)
	pg := testutil.Postgres(t)
	gm.SetDB(pg)
	ensureRestoreColumnsForTest(t, conn)
	a := NewAssurance(gm)
	s := a.ColdTier
	s.now = func() time.Time { return now }
	cfg := coldtier.Config{Mode: coldtier.ModeExternal, HotDays: 7, ColdYears: 1, Endpoint: ep, Secure: secure, CAPEM: caPEM, Bucket: "qs-coldtest-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:16],
		AccessKey: os.Getenv("QUBESIGHT_TEST_WORM_S3_ACCESS_KEY"), SecretKey: os.Getenv("QUBESIGHT_TEST_WORM_S3_SECRET_KEY"), LiveFinalizeHours: 12, LockDaysForTest: 1, LockMode: lockMode}.Normalize()
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	st, err := coldtier.Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	li, err := st.Ensure(ctx)
	wantMode := "COMPLIANCE"
	if lockMode != "" {
		wantMode = lockMode
	}
	if err != nil || !li.LockEnabled || li.Mode != wantMode || li.Days != 1 {
		t.Fatalf("kilitli test bucket'ı: %+v %v", li, err)
	}
	if err := s.save(ctx, cfg, false); err != nil {
		t.Fatal(err)
	}
	return coldEnv{gm: gm, a: a, s: s, cfg: cfg, st: st, ctx: ctx, merges: new(bool)}
}

func (e coldEnv) insert(t *testing.T, id, source, product, user, sql string, ts, recv time.Time) {
	t.Helper()
	if err := e.gm.Repo.Conn.Exec(e.ctx, `INSERT INTO global_db_activity_logs (log_id, received_at, log_source, sql_timestamp, client_ip, server_ip, db_user, sql_query, request_type, source, product)
		VALUES (?, ?, 'x', ?, '10.0.0.1', '10.0.0.9', ?, ?, 'DB_SQL', ?, ?)`, id, recv, ts, user, sql, source, product); err != nil {
		t.Fatal(err)
	}
}

func (e coldEnv) blockRows(t *testing.T, kind string, b time.Time) (int64, string) {
	t.Helper()
	var n int64
	var status string
	if err := e.s.db().QueryRowContext(e.ctx, `SELECT rows, status FROM cold_blocks WHERE kind = $1 AND block_start = $2`, kind, b).Scan(&n, &status); err != nil {
		t.Fatalf("%s %s kaydı yok: %v", kind, b, err)
	}
	return n, status
}

// Transfer -> lock -> verification -> daily merge (long lock) -> drop from the hot tier (only once transferred, merged and verified) -> querying the dropped month
// from the daily file -> a late row arriving for the dropped month (first from the block file, then from the second daily file; no double counting).
func TestColdTierExportVerifyDropAndColdQuery(t *testing.T) {
	month := time.Now().UTC().AddDate(0, -3, 0)
	old := time.Date(month.Year(), month.Month(), 10, 8, 0, 0, 0, time.UTC)
	e := newColdEnv(t, old.Add(72*time.Hour))
	e.stopMerges(t)
	b1, b3 := coldtier.BlockStart(old), coldtier.BlockStart(old.Add(25*time.Minute))
	e.insert(t, uuid.NewString(), "syslog", "Oracle", "A", "SELECT * FROM B", old, old.Add(time.Minute))
	e.insert(t, uuid.NewString(), "syslog", "Oracle", "A", "SELECT * FROM C", old.Add(time.Second), old.Add(2*time.Minute))
	live := uuid.NewString()
	e.insert(t, live, "kafka:raw-db-logs", "Guardium", "G", "SELECT 1", old.Add(2*time.Second), old.Add(3*time.Minute)) // Guardium live: temporary
	e.insert(t, uuid.NewString(), "filebeat", "MongoDB", "M", "db.x.find({})", old.Add(20*time.Minute), old.Add(25*time.Minute))

	// Before finalisation: the live row is not transferred, the merge may delete it.
	if !e.gm.coldFinalizedBefore(e.ctx).IsZero() {
		t.Fatal("henüz kesinleşme yok")
	}
	if err := e.s.tick(e.ctx, e.cfg); err != nil {
		t.Fatal(err)
	}
	if n, _ := e.blockRows(t, coldtier.KindBlock, b1); n != 2 {
		t.Fatalf("blk b1 = %d satır (canlı satır blk'ye girmemeli)", n)
	}
	if n, _ := e.blockRows(t, coldtier.KindBlock, b1.Add(coldtier.BlockDur)); n != 0 {
		t.Fatalf("boş blok kaydı: %d", n)
	}
	if n, _ := e.blockRows(t, coldtier.KindBlock, b3); n != 1 {
		t.Fatalf("blk b3 = %d", n)
	}
	if n, _ := e.blockRows(t, coldtier.KindFinal, b1); n != 1 {
		t.Fatalf("fin b1 = %d (kesinleşen canlı satır)", n)
	}
	if !e.gm.coldFinalizedBefore(e.ctx).After(old.Add(3 * time.Minute)) {
		t.Fatal("kesinleşen canlı satır birleştirmede korunmalı")
	}
	// Dosyalar ve manifest kilitli: silinemez.
	day := old.Format("20060102")
	for _, key := range []string{coldtier.DataKey(day, b1, coldtier.KindBlock), coldtier.ManifestKey(b1, coldtier.KindBlock), coldtier.DataKey(day, b1, coldtier.KindFinal)} {
		mode, until, err := e.st.Retention(e.ctx, key)
		if err != nil || mode != "COMPLIANCE" || !until.After(time.Now()) {
			t.Fatalf("%s kilitli değil: %s %v %v", key, mode, until, err)
		}
	}
	var m coldtier.Manifest
	if ok, err := e.st.GetJSON(e.ctx, coldtier.ManifestKey(b1, coldtier.KindBlock), &m); !ok || err != nil || m.Rows != 2 || len(m.Days) != 1 || m.Days[0] != day || m.Digest == "" {
		t.Fatalf("manifest: %+v %v %v", m, ok, err)
	}
	// Verification: all match.
	run, err := e.s.Verify(e.ctx, e.cfg, "manual", "test", time.Time{}, time.Time{})
	if err != nil || run.Violations != 0 || run.OK < 4 || run.Error != "" {
		t.Fatalf("doğrulama: %+v %v", run, err)
	}
	part := old.Format("200601")
	if ok, _ := e.s.HotDropAllowed(e.ctx, e.cfg, part); ok {
		t.Fatal("günlük dosyaya birleşmemiş ay düşürülmemeli")
	}
	// Daily merge: the day became final (day ended + finalisation + margin), blocks verified -> a single daily file, long lock.
	if err := e.s.tick(e.ctx, e.cfg); err != nil {
		t.Fatal(err)
	}
	var batch int
	var rows int64
	var dkey string
	var retain *time.Time
	if err := e.s.db().QueryRowContext(e.ctx, `SELECT batch, rows, data_key, retain_until FROM cold_days WHERE day = $1`, day).Scan(&batch, &rows, &dkey, &retain); err != nil || batch != 1 || rows != 4 || retain == nil {
		t.Fatalf("günlük dosya kaydı: %d %d %s %v %v", batch, rows, dkey, retain, err)
	}
	if dkey != coldtier.DailyKey(day, 1) {
		t.Fatal(dkey)
	}
	for _, key := range []string{dkey, coldtier.DailyManifestKey(day, 1)} {
		mode, until, err := e.st.Retention(e.ctx, key)
		if err != nil || mode != "COMPLIANCE" || until.Before(time.Now().Add(36*time.Hour)) {
			t.Fatalf("%s uzun kilitli değil: %s %v %v", key, mode, until, err)
		}
	}
	var dm coldtier.DailyManifest
	if ok, err := e.st.GetJSON(e.ctx, coldtier.DailyManifestKey(day, 1), &dm); !ok || err != nil || dm.Rows != 4 || len(dm.Sources) != 3 || dm.Digest == "" {
		t.Fatalf("günlük manifest: %+v %v %v", dm, ok, err)
	}
	var merged []string
	if err := e.s.db().QueryRowContext(e.ctx, `SELECT array_agg(kind || '-' || (merged_days @> days)::text ORDER BY block_start, kind) FROM cold_blocks WHERE rows > 0`).Scan(pq.Array(&merged)); err != nil ||
		strings.Join(merged, ",") != "blk-true,fin-true,blk-true" {
		t.Fatalf("birleşen bloklar: %v %v", merged, err)
	}
	if run, err := e.s.Verify(e.ctx, e.cfg, "manual", "test", time.Time{}, time.Time{}); err != nil || run.Days != 1 || run.Violations != 0 || run.Error != "" {
		t.Fatalf("gün doğrulaması: %+v %v", run, err)
	}
	// A block file whose short lock has not expired is not deleted (the store refuses; the lock end is refreshed, not counted as an error).
	if _, err := e.s.db().ExecContext(e.ctx, `UPDATE cold_blocks SET lock_until = $1 WHERE block_start = $2 AND kind = 'blk'`, old, b1); err != nil {
		t.Fatal(err)
	}
	if err := e.s.maintain(e.ctx, e.cfg, e.st, time.Now().Add(time.Minute)); err != nil {
		t.Fatalf("bakım: %v", err)
	}
	if ok, err := e.st.Exists(e.ctx, coldtier.DataKey(day, b1, coldtier.KindBlock)); err != nil || !ok {
		t.Fatalf("kilitli blok dosyası silinmemeli: %v %v", ok, err)
	}
	var purged bool
	var lockUntil time.Time
	if err := e.s.db().QueryRowContext(e.ctx, `SELECT purged_at IS NOT NULL, lock_until FROM cold_blocks WHERE block_start = $1 AND kind = 'blk'`, b1).Scan(&purged, &lockUntil); err != nil || purged || !lockUntil.After(time.Now()) {
		t.Fatalf("silinmemiş blok kaydı: %v %v %v", purged, lockUntil, err)
	}
	// Drop from the hot tier only for a month that was transferred, merged and verified.
	if ok, why := e.s.HotDropAllowed(e.ctx, e.cfg, part); !ok {
		t.Fatalf("aktarılıp birleşip doğrulanmış ay düşürülebilmeli: %s", why)
	}
	if err := e.gm.Repo.Conn.Exec(e.ctx, "ALTER TABLE global_db_activity_logs DROP PARTITION ?", part); err != nil {
		t.Fatal(err)
	}
	e.s.NoteHotDrop(e.ctx, part)
	if _, err := e.s.Verify(e.ctx, e.cfg, "manual", "test", b1, b3.Add(coldtier.BlockDur)); err != nil {
		t.Fatal(err)
	}
	if _, st := e.blockRows(t, coldtier.KindBlock, b1); st != "cold_only" {
		t.Fatalf("düşürülen ayın bloğu ihlal değil, yalnız-soğuk olmalı: %s", st)
	}
	// The dropped month is read from the locked files in the report query (including the final copy of the live row).
	from, to := old.Add(-time.Hour).Format("2006-01-02 15:04:05"), old.Add(time.Hour).Format("2006-01-02 15:04:05")
	qctx := e.gm.withColdRange(e.ctx, from, to)
	var n uint64
	q := "SELECT count() FROM global_db_activity_logs FINAL WHERE sql_timestamp >= toDateTime64(?, 3) AND sql_timestamp <= toDateTime64(?, 3)"
	if err := e.gm.Repo.Conn.QueryRow(qctx, coldSQL(qctx, q), from, to).Scan(&n); err != nil || n != 4 {
		t.Fatalf("soğuk sorgu: %d %v", n, err)
	}
	if !coldUsed(qctx) {
		t.Fatal("soğuk kaynak kullanıldı işareti")
	}
	if src := coldSQL(qctx, q); !strings.Contains(src, coldtier.DailyKey(day, 1)) || strings.Contains(src, "activity/v1") {
		t.Fatalf("soğuk sorgu yalnız günlük dosyayı okumalı: %s", src)
	}
	var users string
	if err := e.gm.Repo.Conn.QueryRow(qctx, coldSQL(qctx, "SELECT arrayStringConcat(arraySort(groupArray(db_user)), ',') FROM global_db_activity_logs WHERE sql_timestamp >= toDateTime64(?, 3) AND sql_timestamp <= toDateTime64(?, 3)"), from, to).Scan(&users); err != nil || users != "A,A,G,M" {
		t.Fatalf("soğuk satır içeriği: %q %v", users, err)
	}
	// Hot context only (the report page's first attempt): reads the hot part of the union, does not touch the cold files and cold is not counted as "used".
	hotOnly, ok := hotOnlyContext(e.gm.withColdRange(e.ctx, from, to))
	if !ok {
		t.Fatal("soğuk aralıkta yalnız-sıcak bağlam kurulmalı")
	}
	if src := coldSQL(hotOnly, q); strings.Contains(src, "s3(") || !strings.Contains(src, "toDateTime64('") {
		t.Fatalf("yalnız-sıcak sorgu soğuk dosya okumamalı, kesimi korumalı: %s", src)
	}
	if err := e.gm.Repo.Conn.QueryRow(hotOnly, coldSQL(hotOnly, q), from, to).Scan(&n); err != nil || n != 0 {
		t.Fatalf("düşen ayın satırları yalnız soğukta: sıcak sayım %d %v", n, err)
	}
	if coldUsed(hotOnly) {
		t.Fatal("yalnız-sıcak okuma soğuk kaynak kullanıldı sayılmamalı")
	}
	// Cold context only (the first attempt in ascending order): reads only the locked files, all the dropped month's rows are there.
	coldOnly, ok := coldOnlyContext(e.gm.withColdRange(e.ctx, from, to))
	if !ok {
		t.Fatal("soğuk aralıkta yalnız-soğuk bağlam kurulmalı")
	}
	if src := coldSQL(coldOnly, q); !strings.Contains(src, "s3(") || strings.Contains(src, "FINAL WHERE sql_timestamp >= toDateTime64('") {
		t.Fatalf("yalnız-soğuk sorgu sıcak katmanı okumamalı: %s", src)
	}
	if err := e.gm.Repo.Conn.QueryRow(coldOnly, coldSQL(coldOnly, q), from, to).Scan(&n); err != nil || n != 4 {
		t.Fatalf("yalnız-soğuk sayım: %d %v", n, err)
	}
	// Question-answering reads the same union: the newest events first from hot, the first event first from cold; the total is the sum of the two.
	e.insert(t, uuid.NewString(), "syslog", "Oracle", "A", "SELECT * FROM SICAK", time.Now().UTC().Add(-time.Hour), time.Now().UTC().Add(-time.Hour))
	plan := emptyPlan()
	plan.Users, plan.From, plan.To = []string{"A"}, old.AddDate(0, 0, -1).Format("2006-01-02"), time.Now().AddDate(0, 0, 1).Format("2006-01-02")
	askQ := "A " + plan.From + " ile " + plan.To + " arasında ne yapmış"
	llm := &fakeLLM{plans: map[string]assistantPlan{askQ: plan}}
	t.Setenv("QUBESIGHT_ASSISTANT_URL", llm.server(t).URL)
	t.Setenv("QUBESIGHT_MODELS_DIR", t.TempDir())
	res, err := NewAssistantService(e.a).ask(e.ctx, askQ, map[string]bool{}, 25)
	if err != nil || res.Summary || !res.Archive || res.Total != 3 || len(res.Events) != 3 || res.Events[0].SQL != "SELECT * FROM SICAK" ||
		res.First == nil || res.First.SQL != "SELECT * FROM B" {
		t.Fatalf("soğuk + sıcak cevap: arşiv=%v toplam=%d olay=%d ilk=%+v (%v)", res.Archive, res.Total, len(res.Events), res.First, err)
	}
	res, err = NewAssistantService(e.a).ask(e.ctx, askQ, map[string]bool{}, 1)
	if err != nil || len(res.Events) != 1 || res.Events[0].SQL != "SELECT * FROM SICAK" || res.First == nil || res.First.SQL != "SELECT * FROM B" {
		t.Fatalf("sınırlı liste (sıcak yeterli) ve ilk olay (soğuktan): olay=%+v ilk=%+v (%v)", res.Events, res.First, err)
	}
	// Report page: on the first page the hot and cold tiers are read separately and merged (descending: hot first, ascending: cold first); the same order as the union.
	e.gm.ReportCatalog = NewReportCatalog(staticDBProvider{db: e.gm.DB}, "")
	if err := e.gm.ReportCatalog.EnsureAuditTemplates(e.ctx); err != nil {
		t.Fatal(err)
	}
	page := func(order string, size int) []string {
		body, _ := json.Marshal(map[string]any{"target_ip": "qubesight", "datasource_type": "qubesight", "report_name": "SQL Aktivitesi (Tümü)",
			"from_date": old.Add(-24 * time.Hour).UTC().Format("2006-01-02T15:04:05.000Z"), "to_date": time.Now().UTC().Add(time.Hour).Format("2006-01-02T15:04:05.000Z"),
			"fetch_size": size, "index_from": 1, "parameters": map[string]any{"request_type": sqlOnly}, "sort_column": "time", "sort_order": order})
		w := httptest.NewRecorder()
		e.gm.GuardiumReportsExecuteHandler(w, httptest.NewRequest("POST", "/api/v1/guardium/reports/execute", strings.NewReader(string(body))))
		var out struct {
			Data []map[string]any `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("rapor: %v %s", err, w.Body.String())
		}
		var users []string
		for _, r := range out.Data {
			users = append(users, fmt.Sprint(r["DB User Name"]))
		}
		return users
	}
	if got := strings.Join(page("DESC", 2), ","); got != "A,M" {
		t.Fatalf("azalan ilk sayfa (sıcak A + en yeni soğuk M): %s", got)
	}
	if got := strings.Join(page("DESC", 10), ","); got != "A,M,G,A,A" {
		t.Fatalf("azalan bütün satırlar: %s", got)
	}
	if got := strings.Join(page("ASC", 10), ","); got != "A,A,G,M,A" {
		t.Fatalf("artan bütün satırlar: %s", got)
	}
	// A late row arrives for the dropped month (restore of an old archive): the partition is recreated but the boundary does not go back; the row is read first from the block file, once merged
	// from the second daily file. It is never double counted.
	e.s.now = func() time.Time { return old.Add(80 * time.Hour) }
	e.insert(t, uuid.NewString(), "restore:col", "Oracle", "LATE", "SELECT late", old.Add(3*time.Second), old.Add(79*time.Hour))
	if err := e.s.tick(e.ctx, e.cfg); err != nil {
		t.Fatal(err)
	}
	for _, step := range []string{"blok dosyasından", "ikinci günlük dosyadan"} {
		qctx := e.gm.withColdRange(e.ctx, from, to)
		if err := e.gm.Repo.Conn.QueryRow(qctx, coldSQL(qctx, q), from, to).Scan(&n); err != nil || n != 5 {
			t.Fatalf("geç satır %s: %d %v", step, n, err)
		}
		if step == "blok dosyasından" {
			// A fake clock produced hundreds of empty block records (the oldest 60 are checked per round): verify the late block with a range.
			lateB := coldtier.BlockStart(old.Add(79 * time.Hour))
			if _, err := e.s.Verify(e.ctx, e.cfg, "manual", "test", lateB, lateB.Add(coldtier.BlockDur)); err != nil {
				t.Fatal(err)
			}
			e.s.now = func() time.Time { return old.Add(82 * time.Hour) }
			if err := e.s.tick(e.ctx, e.cfg); err != nil {
				t.Fatal(err)
			}
			var batches int
			if err := e.s.db().QueryRowContext(e.ctx, `SELECT count(*) FROM cold_days WHERE day = $1 AND retain_until IS NOT NULL`, day).Scan(&batches); err != nil || batches != 2 {
				t.Fatalf("geç satırın günlük dosyası: %d %v", batches, err)
			}
		}
	}
	if run, err := e.s.Verify(e.ctx, e.cfg, "manual", "test", time.Time{}, time.Time{}); err != nil || run.Violations != 0 || run.Error != "" {
		t.Fatalf("geç satırdan sonra doğrulama: %+v %v", run, err)
	}
	// A hot range does not touch the cold source.
	recent := time.Now().UTC()
	hctx := e.gm.withColdRange(e.ctx, recent.Add(-time.Hour).Format("2006-01-02 15:04:05"), recent.Format("2006-01-02 15:04:05"))
	if coldSQL(hctx, q) != q {
		t.Fatal("sıcak aralık yeniden yazılmamalı")
	}
	// A question with an operation-type filter (the hot part keyed FINAL): the old version of a row whose new version does not match the filter is not counted, the new version
	// is counted in its own operation type.
	insVerb := func(id, verb, sql string, ts, recv time.Time) {
		if err := e.gm.Repo.Conn.Exec(e.ctx, `INSERT INTO global_db_activity_logs (log_id, received_at, log_source, sql_timestamp, client_ip, server_ip, db_user, verb, sql_query, request_type, source, product)
			VALUES (?, ?, 'x', ?, '10.0.0.1', '10.0.0.9', 'A', ?, ?, 'DB_SQL', 'syslog', 'Oracle')`, id, recv, ts, verb, sql); err != nil {
			t.Fatal(err)
		}
	}
	ver := uuid.NewString()
	vts := time.Now().UTC().Add(-30 * time.Minute)
	insVerb(ver, "SELECT", "SELECT * FROM ESKI", vts, vts)
	insVerb(ver, "UPDATE", "UPDATE t SET a = 1", vts, vts.Add(time.Minute))
	insVerb(uuid.NewString(), "SELECT", "SELECT * FROM YENI", vts.Add(time.Second), vts)
	for _, c := range []struct {
		op, q, sql string
	}{{"select", "A " + plan.From + " ile " + plan.To + " arasında hangi SELECT sorgularını çalıştırmış", "SELECT * FROM YENI"},
		{"update", "A " + plan.From + " ile " + plan.To + " arasında UPDATE yapmış mı", "UPDATE t SET a = 1"}} {
		p := plan
		p.Operations = []string{c.op}
		llm.plans[c.q] = p
		r, err := NewAssistantService(e.a).ask(e.ctx, c.q, map[string]bool{}, 25)
		if err != nil || r.Total != 1 || len(r.Events) != 1 || r.Events[0].SQL != c.sql {
			t.Fatalf("%s: toplam=%d olaylar=%+v (%v)", c.op, r.Total, r.Events, err)
		}
	}
	// The archive day's summary is built from the locked files: the day's raw rows are not in ClickHouse (the month was dropped, only the restored late row
	// is in hot). If the repair built it from the hot rows the summary would lose the rows in the archive. The dimension summary also fills from the same source.
	if err := e.gm.dashRefresh(e.ctx); err != nil {
		t.Fatal(err)
	}
	dayISO := old.Format("2006-01-02")
	if err := e.gm.Repo.Conn.Exec(e.ctx, "INSERT INTO dash_repair_queue (day, marked, reason) VALUES (toDate(?), now64(3), 'test')", dayISO); err != nil {
		t.Fatal(err)
	}
	if err := e.gm.dashRefresh(e.ctx); err != nil {
		t.Fatal(err)
	}
	dayN := func(q string) uint64 {
		t.Helper()
		var v uint64
		if err := e.gm.Repo.Conn.QueryRow(e.ctx, q, dayISO).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	// Security dashboard samples: the hit table holds the dropped month's events; the detail comes only from that day's locked files.
	var coldID string
	var coldTS time.Time
	qctx2 := e.gm.withColdRange(e.ctx, from, to)
	if err := e.gm.Repo.Conn.QueryRow(qctx2, coldSQL(qctx2, "SELECT toString(log_id), sql_timestamp FROM global_db_activity_logs WHERE sql_timestamp >= toDateTime64(?, 3) AND sql_timestamp <= toDateTime64(?, 3) AND sql_query = 'SELECT * FROM B'"), from, to).Scan(&coldID, &coldTS); err != nil {
		t.Fatal(err)
	}
	if got := e.gm.secFetchEvents(e.ctx, []uuid.UUID{uuid.MustParse(coldID)}, []time.Time{coldTS}, coldTS, coldTS, 500); got[uuid.MustParse(coldID)].SQL != "SELECT * FROM B" {
		t.Fatalf("arşivdeki olayın ayrıntısı gelmedi: %+v", got)
	}
	if n := dayN("SELECT toUInt64(sum(events)) FROM dash_facts_hourly WHERE toDate(hour) = toDate(?)"); n != 5 {
		t.Fatalf("arşiv günü onarımı: özette %d olay, kilitli dosyalarda 5", n)
	}
	dimsBackfillTried = map[string]time.Time{}
	e.gm.dimsBackfillRound(e.ctx, &dashRound{})
	if d, f := dayN("SELECT toUInt64(sum(events)) FROM dash_dims_hourly WHERE toDate(hour) = toDate(?)"),
		dayN("SELECT toUInt64(sum(events)) FROM dash_facts_hourly WHERE toDate(hour) = toDate(?) AND request_type IN ('DB_SQL','DB_ACCESS')"); d != f || f == 0 {
		t.Fatalf("arşiv günü boyut özeti %d, pano özeti (SQL) %d", d, f)
	}

}

// Tampering: rows that were changed, deleted and later added with a past date are found relative to the locked copy; the original and current states are shown;
// a violating month cannot be dropped from the hot tier.
func TestColdTierDetectsTampering(t *testing.T) {
	base := time.Now().UTC().Add(-5 * 24 * time.Hour).Truncate(time.Hour)
	e := newColdEnv(t, base.Add(2*time.Hour))
	idMod, idDel := uuid.NewString(), uuid.NewString()
	e.insert(t, idMod, "syslog", "Oracle", "A", "SELECT * FROM B", base, base.Add(time.Minute))
	e.insert(t, idDel, "syslog", "Oracle", "A", "SELECT * FROM X", base.Add(time.Second), base.Add(2*time.Minute))
	e.insert(t, uuid.NewString(), "syslog", "Oracle", "A", "SELECT 3", base.Add(2*time.Second), base.Add(3*time.Minute))
	// The same event arrived twice in the same block from two consecutive Guardium archives (lab 2026-10-14: only source_file differs). It is not tampering.
	dup := uuid.NewString()
	for i, file := range []string{"d2024-03-28.agg", "d2024-03-29.agg"} {
		if err := e.gm.Repo.Conn.Exec(e.ctx, `INSERT INTO global_db_activity_logs (log_id, received_at, log_source, sql_timestamp, db_user, sql_query, request_type, source, source_file)
			VALUES (?, ?, 'x', ?, 'G', 'SELECT dup', 'DB_SQL', 'restore:col', ?)`, dup, base.Add(time.Duration(4+i)*time.Minute), base.Add(5*time.Second), file); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.s.tick(e.ctx, e.cfg); err != nil {
		t.Fatal(err)
	}
	if run, err := e.s.Verify(e.ctx, e.cfg, "manual", "test", time.Time{}, time.Time{}); err != nil || run.Violations != 0 {
		t.Fatalf("temiz başlangıç (aynı olayın iki sürümü dahil): %+v %v", run, err)
	}
	conn := e.gm.Repo.Conn
	// Consistent also after the table reduces two versions to a single row.
	if err := conn.Exec(e.ctx, "OPTIMIZE TABLE global_db_activity_logs FINAL"); err != nil {
		t.Fatal(err)
	}
	if run, err := e.s.Verify(e.ctx, e.cfg, "manual", "test", time.Time{}, time.Time{}); err != nil || run.Violations != 0 {
		t.Fatalf("birleşmeden sonra: %+v %v", run, err)
	}
	// "User A to table B" -> changed to "table C"; a row was deleted; a back-dated row was added to the block.
	for _, q := range []string{
		fmt.Sprintf("ALTER TABLE global_db_activity_logs UPDATE sql_query = 'SELECT * FROM C' WHERE log_id = '%s' SETTINGS mutations_sync = 1", idMod),
		fmt.Sprintf("ALTER TABLE global_db_activity_logs DELETE WHERE log_id = '%s' SETTINGS mutations_sync = 1", idDel),
	} {
		if err := conn.Exec(e.ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	e.insert(t, uuid.NewString(), "syslog", "Oracle", "INTRUDER", "SELECT secret", base.Add(3*time.Second), base.Add(4*time.Minute))
	b := coldtier.BlockStart(base)
	run, err := e.s.Verify(e.ctx, e.cfg, "manual", "test", b, b.Add(coldtier.BlockDur))
	if err != nil || run.Violations != 1 {
		t.Fatalf("ihlal bulunmalı: %+v %v", run, err)
	}
	vs, err := e.s.Violations(e.ctx, 10)
	if err != nil || len(vs) != 1 {
		t.Fatalf("ihlaller: %+v %v", vs, err)
	}
	v := vs[0]
	if v.Modified != 1 || v.Missing != 1 || v.Extra != 1 {
		t.Fatalf("sayılar: %+v", v)
	}
	seen := map[string]ColdDiffSample{}
	for _, smp := range v.Samples {
		seen[smp.Change] = smp
	}
	if mod := seen["modified"]; mod.LogID != idMod || mod.Original["sql_query"] != "SELECT * FROM B" || mod.Current["sql_query"] != "SELECT * FROM C" {
		t.Fatalf("değiştirilen satırın asıl/güncel hâli: %+v", mod)
	}
	if del := seen["missing"]; del.LogID != idDel || del.Original["sql_query"] != "SELECT * FROM X" {
		t.Fatalf("silinen satırın asıl hâli: %+v", del)
	}
	if ex := seen["extra"]; ex.Current["db_user"] != "INTRUDER" {
		t.Fatalf("sonradan eklenen satır: %+v", ex)
	}
	if ok, why := e.s.HotDropAllowed(e.ctx, e.cfg, base.Format("200601")); ok {
		t.Fatal("ihlalli ay sıcak katmandan düşürülmemeli")
	} else if !strings.Contains(why, "ihlal") && !strings.Contains(why, "aktarılmadı") && !strings.Contains(why, "doğrulanmadı") {
		t.Fatalf("neden: %s", why)
	}
	// The alarm rule sees the violation.
	ms, err := evalColdTier(e.ctx, &AlertEngine{assurance: e.a}, evalContext{Rule: AlertRule{Params: map[string]any{"check": "violation"}}})
	if err != nil || len(ms.Matches) != 1 || !strings.Contains(ms.Matches[0].Summary, "1 silinmiş, 1 değiştirilmiş, 1 sonradan eklenmiş") {
		t.Fatalf("alarm: %+v %v", ms, err)
	}
}

// Day-level tampering: after blocks are merged into the daily file, a change, deletion and back-dated insert made in ClickHouse are found in the day
// check (block files are no longer re-checked on rotation); a violating month cannot be dropped from the hot tier.
func TestColdTierDailyDetectsTampering(t *testing.T) {
	base := time.Now().UTC().Add(-4 * 24 * time.Hour).Truncate(24 * time.Hour).Add(10 * time.Hour)
	e := newColdEnv(t, base.Add(40*time.Hour))
	e.stopMerges(t)
	idMod, idDel := uuid.NewString(), uuid.NewString()
	e.insert(t, idMod, "syslog", "Oracle", "A", "SELECT * FROM B", base, base.Add(time.Minute))
	e.insert(t, idDel, "syslog", "Oracle", "A", "SELECT * FROM X", base.Add(time.Second), base.Add(2*time.Minute))
	e.insert(t, uuid.NewString(), "filebeat", "MongoDB", "M", "db.x.find({})", base.Add(30*time.Minute), base.Add(31*time.Minute))
	if err := e.s.tick(e.ctx, e.cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.Verify(e.ctx, e.cfg, "manual", "test", time.Time{}, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if err := e.s.tick(e.ctx, e.cfg); err != nil {
		t.Fatal(err)
	}
	day := base.Format("20060102")
	var files int
	if err := e.s.db().QueryRowContext(e.ctx, `SELECT count(*) FROM cold_days WHERE day = $1 AND retain_until IS NOT NULL`, day).Scan(&files); err != nil || files != 1 {
		t.Fatalf("günlük dosya: %d %v", files, err)
	}
	if run, err := e.s.Verify(e.ctx, e.cfg, "manual", "test", time.Time{}, time.Time{}); err != nil || run.Days != 1 || run.Violations != 0 {
		t.Fatalf("temiz gün: %+v %v", run, err)
	}
	for _, q := range []string{
		fmt.Sprintf("ALTER TABLE global_db_activity_logs UPDATE sql_query = 'SELECT * FROM C' WHERE log_id = '%s' SETTINGS mutations_sync = 1", idMod),
		fmt.Sprintf("ALTER TABLE global_db_activity_logs DELETE WHERE log_id = '%s' SETTINGS mutations_sync = 1", idDel),
	} {
		if err := e.mutate(t, q); err != nil {
			t.Fatal(err)
		}
	}
	e.insert(t, uuid.NewString(), "syslog", "Oracle", "INTRUDER", "SELECT secret", base.Add(3*time.Second), base.Add(4*time.Minute))
	run, err := e.s.Verify(e.ctx, e.cfg, "manual", "test", time.Time{}, time.Time{})
	if err != nil || run.Violations != 1 {
		t.Fatalf("gün ihlali bulunmalı: %+v %v", run, err)
	}
	vs, err := e.s.Violations(e.ctx, 10)
	if err != nil || len(vs) != 1 || vs[0].Kind != "day" || vs[0].Modified != 1 || vs[0].Missing != 1 || vs[0].Extra != 1 {
		t.Fatalf("gün ihlali: %+v %v", vs, err)
	}
	seen := map[string]ColdDiffSample{}
	for _, smp := range vs[0].Samples {
		seen[smp.Change] = smp
	}
	if mod := seen["modified"]; mod.LogID != idMod || mod.Original["sql_query"] != "SELECT * FROM B" || mod.Current["sql_query"] != "SELECT * FROM C" {
		t.Fatalf("değiştirilen satırın asıl/güncel hâli: %+v", mod)
	}
	if del := seen["missing"]; del.LogID != idDel || del.Original["sql_query"] != "SELECT * FROM X" {
		t.Fatalf("silinen satırın asıl hâli: %+v", del)
	}
	if ex := seen["extra"]; ex.Current["db_user"] != "INTRUDER" {
		t.Fatalf("sonradan eklenen satır: %+v", ex)
	}
	if ok, _ := e.s.HotDropAllowed(e.ctx, e.cfg, base.Format("200601")); ok {
		t.Fatal("ihlalli gün içeren ay sıcak katmandan düşürülmemeli")
	}
	st, err := e.s.Status(e.ctx)
	if err != nil || st.Daily.Files != 1 || st.Daily.DayViolations != 1 || st.Verify.Violations < 1 || st.Daily.MergedThrough != day {
		t.Fatalf("durum: %+v %v", st.Daily, err)
	}
	ms, err := evalColdTier(e.ctx, &AlertEngine{assurance: e.a}, evalContext{Rule: AlertRule{Params: map[string]any{"check": "violation"}}})
	if err != nil || len(ms.Matches) != 1 || !strings.Contains(ms.Matches[0].Summary, "1 silinmiş, 1 değiştirilmiş, 1 sonradan eklenmiş") {
		t.Fatalf("alarm: %+v %v", ms, err)
	}
}

// Intervention in the store: a daily file is hidden with a delete marker or a forged version is written over it (a locked bucket allows this; the original version
// stays locked). The maintenance round finds both, makes the original version visible/topmost again, records the event and raises an alarm; reading and the day
// check see the original content again. A block file written over before the merge stops the merge.
func TestColdTierStoreTamperingIsHealed(t *testing.T) {
	base := time.Now().UTC().Add(-4 * 24 * time.Hour).Truncate(24 * time.Hour).Add(9 * time.Hour)
	e := newColdEnv(t, base.Add(40*time.Hour))
	e.insert(t, uuid.NewString(), "syslog", "Oracle", "A", "SELECT * FROM B", base, base.Add(time.Minute))
	e.insert(t, uuid.NewString(), "syslog", "Oracle", "A", "SELECT * FROM C", base.Add(time.Second), base.Add(2*time.Minute))
	b2 := base.Add(20 * time.Minute)
	e.insert(t, uuid.NewString(), "syslog", "Oracle", "B", "SELECT 2", b2, b2.Add(time.Minute))
	if err := e.s.tick(e.ctx, e.cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.Verify(e.ctx, e.cfg, "manual", "test", time.Time{}, time.Time{}); err != nil {
		t.Fatal(err)
	}
	day := base.Format("20060102")
	raw, err := minio.New(e.cfg.Endpoint, &minio.Options{Creds: credentials.NewStaticV4(e.cfg.AccessKey, e.cfg.SecretKey, ""), Region: e.cfg.Region})
	if err != nil {
		t.Fatal(err)
	}
	// Before the merge a forged version is written over a block file: the merge stops, the intervention is recorded.
	bkey := coldtier.DataKey(day, coldtier.BlockStart(b2), coldtier.KindBlock)
	fake := []byte("PAR1 not really parquet")
	if _, err := raw.PutObject(e.ctx, e.cfg.Bucket, bkey, bytes.NewReader(fake), int64(len(fake)), minio.PutObjectOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := e.s.tick(e.ctx, e.cfg); err == nil || !strings.Contains(err.Error(), "birleştirilemedi") {
		t.Fatalf("üstüne yazılmış blok dosyasıyla birleştirme durmalı: %v", err)
	}
	var changed int
	if err := e.s.db().QueryRowContext(e.ctx, `SELECT count(*) FROM cold_store_events WHERE kind = 'changed' AND object_key = $1`, bkey).Scan(&changed); err != nil || changed != 1 {
		t.Fatalf("blok müdahalesi kaydı: %d %v", changed, err)
	}
	// The forged version cannot be undone (it is locked too); the test does not replace this block with a clean day: copy the original version to the top and let the merge proceed.
	var versions []minio.ObjectInfo
	for o := range raw.ListObjects(e.ctx, e.cfg.Bucket, minio.ListObjectsOptions{Prefix: bkey, WithVersions: true}) {
		versions = append(versions, o)
	}
	if len(versions) != 2 {
		t.Fatalf("blok dosyasının iki sürümü olmalı: %d", len(versions))
	}
	orig := versions[len(versions)-1].VersionID // oldest: the one the product wrote
	if _, err := e.st.RestoreVersion(e.ctx, bkey, orig); err != nil {
		t.Fatal(err)
	}
	// A failed day is not retried until the retry interval (coldHealRetry) expires (so that faulty days do not starve healthy days): the clock is advanced.
	later := e.s.now().Add(coldHealRetry + time.Minute)
	e.s.now = func() time.Time { return later }
	if err := e.s.tick(e.ctx, e.cfg); err != nil {
		t.Fatalf("asıl sürüm geri gelince birleştirme: %v", err)
	}
	var dkey, mkey, dver, dread string
	var rows int64
	if err := e.s.db().QueryRowContext(e.ctx, `SELECT data_key, manifest_key, data_version, data_read_version, rows FROM cold_days WHERE day = $1 AND batch = 1`, day).Scan(&dkey, &mkey, &dver, &dread, &rows); err != nil || dver == "" || dver != dread || rows != 3 {
		t.Fatalf("günlük dosya sürümü kaydı: %q %q %d %v", dver, dread, rows, err)
	}
	// 1) Hiding: a versionless delete leaves a delete marker; the file becomes invisible.
	if err := raw.RemoveObject(e.ctx, e.cfg.Bucket, dkey, minio.RemoveObjectOptions{}); err != nil {
		t.Fatalf("sürümsüz silme işaret bırakmalı: %v", err)
	}
	if ok, _ := e.st.Exists(e.ctx, dkey); ok {
		t.Fatal("silme işaretinden sonra dosya görünmemeli")
	}
	if err := e.s.maintain(e.ctx, e.cfg, e.st, time.Now().Add(time.Minute)); err != nil {
		t.Fatalf("bakım: %v", err)
	}
	if ok, err := e.st.Exists(e.ctx, dkey); !ok || err != nil {
		t.Fatalf("gizlenen dosya geri görünmeli: %v %v", ok, err)
	}
	// 2) Overwriting: a forged version rises to the top; maintenance copies the original version to the top again.
	if _, err := raw.PutObject(e.ctx, e.cfg.Bucket, dkey, bytes.NewReader(fake), int64(len(fake)), minio.PutObjectOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := e.s.maintain(e.ctx, e.cfg, e.st, time.Now().Add(time.Minute)); err != nil {
		t.Fatalf("bakım: %v", err)
	}
	var newRead string
	if err := e.s.db().QueryRowContext(e.ctx, `SELECT data_read_version FROM cold_days WHERE day = $1 AND batch = 1`, day).Scan(&newRead); err != nil || newRead == dver {
		t.Fatalf("geri getirilen sürüm kaydı: %q %v", newRead, err)
	}
	if lv, err := e.st.LatestVersion(e.ctx, dkey); err != nil || lv != newRead {
		t.Fatalf("en üstteki sürüm geri getirilen kopya olmalı: %s %v", lv, err)
	}
	if mode, until, err := e.st.Retention(e.ctx, dkey); err != nil || mode != "COMPLIANCE" || until.Before(time.Now().Add(36*time.Hour)) {
		t.Fatalf("geri getirilen kopya uzun kilitli olmalı: %s %v %v", mode, until, err)
	}
	if run, err := e.s.Verify(e.ctx, e.cfg, "manual", "test", time.Time{}, time.Time{}); err != nil || run.Error != "" || run.Violations != 0 || run.Days != 1 {
		t.Fatalf("geri getirilen günlük dosya doğrulanmalı: %+v %v", run, err)
	}
	var hidden, overwritten int
	_ = e.s.db().QueryRowContext(e.ctx, `SELECT count(*) FILTER (WHERE kind = 'hidden' AND healed), count(*) FILTER (WHERE kind = 'overwritten' AND healed) FROM cold_store_events WHERE object_key = $1`, dkey).Scan(&hidden, &overwritten)
	if hidden != 1 || overwritten != 1 {
		t.Fatalf("müdahale kayıtları: gizleme %d, üstüne yazma %d", hidden, overwritten)
	}
	// The next round does not count the same state as an event again.
	if err := e.s.maintain(e.ctx, e.cfg, e.st, time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	var total int
	_ = e.s.db().QueryRowContext(e.ctx, `SELECT count(*) FROM cold_store_events`).Scan(&total)
	if total != 3 {
		t.Fatalf("toplam müdahale kaydı 3 olmalı (blok, gizleme, üstüne yazma): %d", total)
	}
	ms, err := evalColdTier(e.ctx, &AlertEngine{assurance: e.a}, evalContext{Rule: AlertRule{Params: map[string]any{"check": "tamper"}}})
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]bool{}
	for _, m := range ms.Matches {
		if strings.HasPrefix(m.Fingerprint, "cold_store|tamper|") {
			kinds[strings.Split(m.Fingerprint, "|")[2]] = true
		}
	}
	if !kinds["hidden"] || !kinds["overwritten"] || !kinds["changed"] {
		t.Fatalf("depo müdahalesi alarmları: %+v", ms.Matches)
	}
}
