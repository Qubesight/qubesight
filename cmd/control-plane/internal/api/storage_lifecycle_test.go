// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/coldtier"
	"github.com/qubesight/control-plane/internal/lifecycle"
	"github.com/qubesight/control-plane/internal/testutil"
)

// Real ClickHouse: rows from different months are written to the managed event/log tables; disk fullness is injected.

func lifecycleFixture(t *testing.T) (*LifecycleService, *GuardiumManager, time.Time) {
	t.Helper()
	gm, conn := testGM(t)
	ctx := context.Background()
	if err := lifecycle.EnsureTables(ctx, conn); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
	for _, q := range []string{
		// The test database carries only the main event table; the log table is created with the definition in pipeline/clickhouse/init.sql.
		`CREATE TABLE IF NOT EXISTS unparsed_logs_queue (log_id UUID DEFAULT generateUUIDv4(), event_time DateTime64(3), source String, raw_payload String)
			ENGINE = MergeTree() PARTITION BY toYYYYMM(event_time) ORDER BY event_time`,
		// June, July, August and the current month (October); 100, 200, 300, 400 events respectively for each month
		`INSERT INTO global_db_activity_logs (source, db_user, received_at, sql_timestamp) SELECT 'kafka:raw-db-logs', 'u', toDateTime64('2026-06-10 00:00:00', 3), toDateTime64('2026-06-10 00:00:00', 3) FROM numbers(100)`,
		`INSERT INTO global_db_activity_logs (source, db_user, received_at, sql_timestamp) SELECT 'kafka:raw-db-logs', 'u', toDateTime64('2026-07-10 00:00:00', 3), toDateTime64('2026-07-10 00:00:00', 3) FROM numbers(200)`,
		`INSERT INTO global_db_activity_logs (source, db_user, received_at, sql_timestamp) SELECT 'kafka:raw-db-logs', 'u', toDateTime64('2026-08-10 00:00:00', 3), toDateTime64('2026-08-10 00:00:00', 3) FROM numbers(300)`,
		`INSERT INTO global_db_activity_logs (source, db_user, received_at, sql_timestamp) SELECT 'kafka:raw-db-logs', 'u', toDateTime64('2026-10-10 00:00:00', 3), toDateTime64('2026-10-10 00:00:00', 3) FROM numbers(400)`,
		`INSERT INTO unparsed_logs_queue (event_time, source, raw_payload) SELECT toDateTime64('2026-06-11 00:00:00', 3), 'syslog', 'x' FROM numbers(10)`,
	} {
		if err := conn.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	a := &Assurance{GM: gm}
	gm.SetDB(testutil.Postgres(t))
	a.Audit = NewAuditService(gm.getDB)
	s := NewLifecycleService(a)
	s.now = func() time.Time { return now }
	return s, gm, now
}

func monthsOf(t *testing.T, gm *GuardiumManager, table string) string {
	t.Helper()
	var out string
	if err := gm.Repo.Conn.QueryRow(context.Background(), "SELECT arrayStringConcat(arraySort(groupUniqArray(partition_id)), ',') FROM system.parts WHERE active AND database = currentDatabase() AND table = ?", table).Scan(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

// setDisk shows the "default" disk (the disk where the test data sits) at the given fullness. pending: bytes deleted, not yet removed.
func setDisk(s *LifecycleService, usedPercent float64, pending uint64) {
	const total = uint64(100_000) // the test data is ~10 KB per month: going from 91% to 84% needs ~7 KB (only the oldest month)
	s.disks = func(context.Context) ([]lifecycle.Disk, error) {
		return []lifecycle.Disk{{Name: "default", Total: total, Free: total - uint64(usedPercent/100*float64(total)), Inactive: pending}}, nil
	}
}

func useAction(t *testing.T, s *LifecycleService, action string, retention int) {
	t.Helper()
	c := lifecycle.Default()
	c.DiskGuard.Action, c.RetentionDays = action, retention
	if err := s.SaveConfig(context.Background(), c); err != nil {
		t.Fatal(err)
	}
}

const allMonths = "202606,202607,202608,202610"

func TestLifecycleUnlimitedRetentionDeletesNothingAndRetentionDeletesOnlyExpiredMonths(t *testing.T) {
	s, gm, _ := lifecycleFixture(t)
	ctx := context.Background()
	setDisk(s, 40, 0)
	if _, err := s.Cycle(ctx); err != nil { // default: unlimited
		t.Fatal(err)
	}
	if got := monthsOf(t, gm, "global_db_activity_logs"); got != allMonths {
		t.Fatalf("süresiz saklamada hiçbir şey silinmemeli: %s", got)
	}
	useAction(t, s, lifecycle.ActionPauseNew, 90) // cut 2026-07-22: only the whole of June is older than the cut
	res, err := s.Cycle(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := monthsOf(t, gm, "global_db_activity_logs"); got != "202607,202608,202610" {
		t.Fatalf("90 gün: yalnız Haziran silinmeli: %s", got)
	}
	if got := monthsOf(t, gm, "unparsed_logs_queue"); got != "" {
		t.Fatalf("aynı kural log tablolarına da uygulanmalı: %s", got)
	}
	if len(res.Deleted) != 2 {
		t.Fatalf("iki bölüm (olay + log) silinmeli: %+v", res.Deleted)
	}
	var n, rows uint64
	if err := gm.Repo.Conn.QueryRow(ctx, "SELECT count(), sum(rows) FROM storage_lifecycle_log WHERE reason = 'retention'").Scan(&n, &rows); err != nil || n != 2 || rows != 110 {
		t.Fatalf("işlem kaydı: %d bölüm, %d satır (%v)", n, rows, err)
	}
}

// Default "hold": above the threshold events are held at the source, nothing is deleted; hysteresis; dropped only when explicitly chosen.
func TestLifecyclePauseByDefaultWithHysteresisAndDropOnlyWhenChosen(t *testing.T) {
	s, gm, now := lifecycleFixture(t)
	ctx := context.Background()
	setDisk(s, 92, 0)
	res, err := s.Cycle(ctx)
	if err != nil || res.Status.Hold != lifecycle.HoldPause || len(res.Deleted) != 0 {
		t.Fatalf("varsayılan: eşik üstünde beklet, silme yok: %+v %v", res, err)
	}
	if st, err := lifecycle.ReadState(ctx, gm.Repo.Conn, now); err != nil || st.Hold != lifecycle.HoldPause {
		t.Fatalf("worker'ın okuduğu durum 'beklet' olmalı: %+v %v", st, err)
	}
	if st, _ := lifecycle.ReadState(ctx, gm.Repo.Conn, now.Add(lifecycle.StateTTL+time.Second)); st.Hold != lifecycle.HoldNone {
		t.Fatal("yenilenmeyen durumun süresi dolmalı")
	}
	setDisk(s, 87, 0)
	if res, _ := s.Cycle(ctx); res.Status.Hold != lifecycle.HoldPause {
		t.Fatal("bırakma düzeyine (%85) inene kadar sürmeli")
	}
	setDisk(s, 84, 0)
	if res, _ := s.Cycle(ctx); res.Status.Hold != lifecycle.HoldNone {
		t.Fatal("bırakma düzeyinin altında kalkmalı")
	}
	useAction(t, s, lifecycle.ActionDropNew, 0)
	setDisk(s, 95, 0)
	if res, _ := s.Cycle(ctx); res.Status.Hold != lifecycle.HoldDrop {
		t.Fatal("yalnız açıkça seçilince düşürülmeli")
	}
	if got := monthsOf(t, gm, "global_db_activity_logs"); got != allMonths {
		t.Fatalf("beklet ve düşür kipleri eski veriye dokunmamalı: %s", got)
	}
}

// Delete the oldest: the oldest month (all tables together) is deleted; incoming events while the space is being freed and afterwards are NEVER dropped, they are held;
// the wait time is valid across a restart too (from the persistent record); the space to be freed is taken into account; the current month is protected.
func TestLifecycleFreeOldestNeverDropsLiveEventsAndHonoursPendingSpaceAndPersistentCooldown(t *testing.T) {
	s, gm, now := lifecycleFixture(t)
	ctx := context.Background()
	useAction(t, s, lifecycle.ActionFreeOldest, 0)
	setDisk(s, 91, 0) // target 84%: a small need -> only the oldest month
	res, err := s.Cycle(ctx)
	if err != nil || len(res.Deleted) != 2 {
		t.Fatalf("en eski ay (olay + log) silinmeli: %+v %v", res.Deleted, err)
	}
	if res.Status.Hold == lifecycle.HoldDrop {
		t.Fatal("en eskiyi silme kipinde canlı olaylar düşürülmemeli")
	}
	if got := monthsOf(t, gm, "global_db_activity_logs"); got != "202607,202608,202610" {
		t.Fatalf("yalnız en eski ay silinmeli: %s", got)
	}
	// No delete during the wait time; if the disk is still full the incoming are held (not dropped).
	if res, _ := s.Cycle(ctx); len(res.Deleted) != 0 || res.Status.Hold != lifecycle.HoldPause {
		t.Fatalf("bekleme süresinde silme yok, beklet: %+v", res)
	}
	// Restart (new process): the wait time is read from the persistent record.
	s2 := NewLifecycleService(s.a)
	s2.now = s.now
	setDisk(s2, 91, 0)
	if res, _ := s2.Cycle(ctx); len(res.Deleted) != 0 {
		t.Fatalf("yeniden başlatma bekleme süresini sıfırlamamalı: %+v", res.Deleted)
	}
	// The wait is over but the deleted parts have not yet been removed (the space to be freed is enough): no new delete is made.
	s.now = func() time.Time { return now.Add(FreeCooldown + time.Minute) }
	setDisk(s, 91, 20_000) // 91% full but 20 KB will be freed -> effective 71%
	if res, _ := s.Cycle(ctx); len(res.Deleted) != 0 || res.Status.Hold != lifecycle.HoldNone {
		t.Fatalf("boşalacak alan yetiyorsa silme ve bekletme olmamalı: %+v", res)
	}
	// The wait is over, the disk is still full: the next oldest month.
	setDisk(s, 91, 0)
	if _, err := s.Cycle(ctx); err != nil {
		t.Fatal(err)
	}
	if got := monthsOf(t, gm, "global_db_activity_logs"); got != "202608,202610" {
		t.Fatalf("sıradaki en eski ay silinmeli: %s", got)
	}
	// When only the current month remains it is never deleted; the incoming are held (not dropped).
	s.now = func() time.Time { return now.Add(2*FreeCooldown + 2*time.Minute) }
	_, _ = s.Cycle(ctx)
	s.now = func() time.Time { return now.Add(3*FreeCooldown + 3*time.Minute) }
	res, _ = s.Cycle(ctx)
	if got := monthsOf(t, gm, "global_db_activity_logs"); got != "202610" {
		t.Fatalf("içinde bulunulan ay kalmalı: %s", got)
	}
	if res.Status.Hold != lifecycle.HoldPause || !strings.Contains(res.Status.Reason, "kalmadı") {
		t.Fatalf("silinecek eski ay kalmayınca gelenler bekletilmeli: %+v", res.Status)
	}

	e := &AlertEngine{gm: gm}
	r, err := evalHealthStorageLifecycle(ctx, e, evalContext{Rule: AlertRule{Params: map[string]any{}}, Now: s.now()})
	if err != nil {
		t.Fatal(err)
	}
	fps := map[string]bool{}
	for _, m := range r.Matches {
		fps[m.Fingerprint] = true
	}
	if !fps["lifecycle|disk_guard_deleted"] || !fps["lifecycle|hold"] {
		t.Fatalf("silme ve bekletme alarmları üretilmeli: %+v", r.Matches)
	}
}

// Review findings: (1) if the full disk is not the disk the old months are on nothing is deleted (it frees no space); (2) an inconsistent disk measurement deletes nothing;
// (3) retention deletion and disk protection do not overlap in the same round; (4) concurrent rounds run in sequence, the wait time is not skipped.
func TestLifecycleFreeOldestSafetyAgainstWrongDiskBadMeasurementStackingAndConcurrency(t *testing.T) {
	s, gm, _ := lifecycleFixture(t)
	ctx := context.Background()
	useAction(t, s, lifecycle.ActionFreeOldest, 0)

	// (1) The "hot2" disk is full; old months are on "default" (another file system) -> deleting frees no space.
	s.disks = func(context.Context) ([]lifecycle.Disk, error) {
		return []lifecycle.Disk{{Name: "hot2", Total: 1000, Free: 50}, {Name: "default", Total: 1_000_000, Free: 900_000}}, nil
	}
	if res, _ := s.Cycle(ctx); len(res.Deleted) != 0 || res.Status.Hold != lifecycle.HoldPause {
		t.Fatalf("yer açmayacak silme yapılmamalı, beklet: %+v", res)
	}
	// (2) Inconsistent measurement: free > total.
	s.disks = func(context.Context) ([]lifecycle.Disk, error) {
		return []lifecycle.Disk{{Name: "default", Total: 100, Free: 200}}, nil
	}
	if res, err := s.Cycle(ctx); err == nil || len(res.Deleted) != 0 {
		t.Fatalf("tutarsız ölçümde hata ve silme yok: %+v %v", res, err)
	}
	if got := monthsOf(t, gm, "global_db_activity_logs"); got != allMonths {
		t.Fatalf("hiçbir şey silinmemeli: %s", got)
	}
	// (3) Retention deleted in this round: no disk protection delete in the same round.
	useAction(t, s, lifecycle.ActionFreeOldest, 90)
	setDisk(s, 95, 0)
	res, _ := s.Cycle(ctx)
	if got := monthsOf(t, gm, "global_db_activity_logs"); got != "202607,202608,202610" {
		t.Fatalf("yalnız saklama süresi silmeli (Haziran), disk koruması aynı turda silmemeli: %s", got)
	}
	if res.Status.Hold != lifecycle.HoldPause {
		t.Fatalf("aynı turda alan beklenirken bekletilmeli: %+v", res.Status)
	}
	// (4) Two concurrent rounds (Save + the minute loop): at most one disk protection delete.
	s3, gm3, _ := lifecycleFixture(t)
	useAction(t, s3, lifecycle.ActionFreeOldest, 0)
	setDisk(s3, 91, 0)
	done := make(chan struct{}, 2)
	for i := 0; i < 2; i++ {
		go func() { _, _ = s3.Cycle(ctx); done <- struct{}{} }()
	}
	<-done
	<-done
	if got := monthsOf(t, gm3, "global_db_activity_logs"); got != "202607,202608,202610" {
		t.Fatalf("eşzamanlı turlar yalnız bir ay silmeli: %s", got)
	}
}

func TestLifecycleSettingsEndpointValidatesAndAppliesImmediately(t *testing.T) {
	s, gm, _ := lifecycleFixture(t)
	setDisk(s, 40, 0)
	a := s.a
	a.Lifecycle = s
	mux := http.NewServeMux()
	a.RegisterLifecycleRoutes(mux)
	call := func(method, body string, role auth.Role) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "/api/v1/admin/storage-lifecycle", strings.NewReader(body))
		req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{Username: "u", Role: role}))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}
	if rec := call(http.MethodPut, `{"retention_days":-5,"disk_guard":{"enabled":true,"threshold_percent":90,"action":"pause_new"}}`, auth.RoleAdmin); rec.Code != http.StatusBadRequest {
		t.Fatalf("geçersiz ayar reddedilmeli: %d %s", rec.Code, rec.Body)
	}
	if rec := call(http.MethodPut, `{"retention_days":30,"disk_guard":{"enabled":true,"threshold_percent":90,"action":"pause_new"},"x":1}`, auth.RoleAdmin); rec.Code != http.StatusBadRequest {
		t.Fatalf("bilinmeyen alan reddedilmeli: %d", rec.Code)
	}
	rec := call(http.MethodPut, `{"retention_days":90,"disk_guard":{"enabled":true,"threshold_percent":88,"action":"free_oldest"}}`, auth.RoleAdmin)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"deleted"`) {
		t.Fatalf("geçerli ayar kaydedilip hemen uygulanmalı: %d %s", rec.Code, rec.Body)
	}
	if got := monthsOf(t, gm, "global_db_activity_logs"); got != "202607,202608,202610" {
		t.Fatalf("kayıtla birlikte saklama hemen uygulanmalı: %s", got)
	}
	if rec := call(http.MethodGet, "", auth.RoleAdmin); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"threshold_percent":88`) || !strings.Contains(rec.Body.String(), `"history"`) {
		t.Fatalf("GET ayar + durum + geçmiş dönmeli: %d %s", rec.Code, rec.Body)
	}
	if rec := call(http.MethodGet, "", auth.RoleAnalyst); rec.Code != http.StatusForbidden {
		t.Fatalf("analist reddedilmeli: %d", rec.Code)
	}
	// A hand-corrupted record (threshold 0) is ignored, the default is used.
	if _, err := s.a.pg().ExecContext(context.Background(), `UPDATE system_settings SET value = '{"retention_days":0,"disk_guard":{"enabled":true,"threshold_percent":0,"action":"free_oldest"}}'::jsonb WHERE key = $1`, lifecycle.SettingKey); err != nil {
		t.Fatal(err)
	}
	if c := s.Config(context.Background()); c != lifecycle.Default() {
		t.Fatalf("geçersiz kayıt yerine varsayılan: %+v", c)
	}
}

// Hot data limit when the cold tier is on: in disk mode, when the ClickHouse disk exceeds the limit (85%) the oldest activity month transferred to the locked store
// is dropped from hot (other log tables and untransferred months are not touched). In day mode the same lossless drop is done if the disk protection threshold is exceeded
// (before holding the incoming). A month not transferred is not dropped in any mode.
func TestLifecycleHotTierDiskLimitDropsOnlyExportedActivityMonths(t *testing.T) {
	s, gm, now := lifecycleFixture(t)
	ctx := context.Background()
	useAction(t, s, lifecycle.ActionPauseNew, 0)
	exported := map[string]bool{"202606": true, "202607": true}
	cold := coldtier.Config{Mode: coldtier.ModeLocal, HotDays: 365, HotMode: coldtier.HotModeDisk, HotDiskPercent: 85, ColdYears: 5, Endpoint: "minio:9000"}
	s.coldConfig = func(context.Context) coldtier.Config { return cold }
	s.coldDroppable = func(_ context.Context, _ coldtier.Config, month string) bool { return exported[month] }

	// Below the limit: nothing is dropped.
	setDisk(s, 80, 0)
	if res, err := s.Cycle(ctx); err != nil || len(res.Deleted) != 0 {
		t.Fatalf("sınır altında silme olmamalı: %+v %v", res.Deleted, err)
	}
	// Disk mode, 87% (limit 85%, protection threshold 90%): only the oldest transferred activity month is dropped; the log table is not touched, no hold.
	setDisk(s, 87, 0)
	res, err := s.Cycle(ctx)
	if err != nil || len(res.Deleted) != 1 || res.Deleted[0].Table != coldActivityTbl || res.Deleted[0].ID != "202606" {
		t.Fatalf("en eski aktarılmış aktivite ayı düşmeli: %+v %v", res.Deleted, err)
	}
	if res.Status.Hold != lifecycle.HoldNone {
		t.Fatalf("koruma eşiği altında bekletme olmamalı: %+v", res.Status)
	}
	if got := monthsOf(t, gm, "unparsed_logs_queue"); got != "202606" {
		t.Fatalf("aktarılmayan log tablosuna dokunulmamalı: %s", got)
	}
	// Still above the limit after the wait time: the next transferred month; an untransferred month (202608) is never dropped.
	s.now = func() time.Time { return now.Add(FreeCooldown + time.Minute) }
	if res, _ := s.Cycle(ctx); len(res.Deleted) != 1 || res.Deleted[0].ID != "202607" {
		t.Fatalf("sıradaki aktarılmış ay düşmeli: %+v", res.Deleted)
	}
	s.now = func() time.Time { return now.Add(2*FreeCooldown + 2*time.Minute) }
	if res, _ := s.Cycle(ctx); len(res.Deleted) != 0 {
		t.Fatalf("aktarılmamış ay düşmemeli: %+v", res.Deleted)
	}
	if got := monthsOf(t, gm, "global_db_activity_logs"); got != "202608,202610" {
		t.Fatalf("aktarılmamış aylar sıcakta kalmalı: %s", got)
	}

	// Day mode: when the disk protection threshold (90%) is exceeded the oldest transferred month is dropped first (stays in cold), then wait until the space is freed.
	exported["202608"] = true
	cold.HotMode = coldtier.HotModeDays
	s.now = func() time.Time { return now.Add(3*FreeCooldown + 3*time.Minute) }
	setDisk(s, 87, 0)
	if res, _ := s.Cycle(ctx); len(res.Deleted) != 0 {
		t.Fatalf("gün kipinde koruma eşiği altında silme olmamalı: %+v", res.Deleted)
	}
	setDisk(s, 92, 0)
	res, _ = s.Cycle(ctx)
	if len(res.Deleted) != 1 || res.Deleted[0].ID != "202608" || res.Deleted[0].Table != coldActivityTbl {
		t.Fatalf("gün kipinde disk dolunca aktarılmış en eski ay düşmeli: %+v", res.Deleted)
	}
	if res.Status.Hold != lifecycle.HoldPause {
		t.Fatalf("alan boşalana kadar gelenler kayıpsız bekletilmeli: %+v", res.Status)
	}
}
