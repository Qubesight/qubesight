// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/coldtier"
	"github.com/qubesight/control-plane/internal/testutil"
)

// coldTestRunner is a cold tier process running in the same test process with a separate identity (node, container).
func coldTestRunner(gm *GuardiumManager, kind, node, host, version string, now *time.Time) *ColdTierService {
	s := NewColdTierService(&Assurance{GM: gm})
	if kind == runnerWorker {
		s.runner = runnerWorker
	}
	s.now = func() time.Time { return *now }
	s.ident = &coldRunnerIdent{ID: kind + "@" + host + "#1", Kind: kind, Node: node, Host: host, Version: version}
	return s
}

func coldRunnerByHost(view []ColdRunnerNode, host string) (ColdRunnerNode, bool) {
	for _, r := range view {
		if r.Host == host {
			return r, true
		}
	}
	return ColdRunnerNode{}, false
}

// #19: two workers were writing the same record (the last writer wins): the heartbeat showed the wrong node, an idle worker's round reset the last transfer moment.
// Now each process writes its own node record; only the process that transfers writes the last transfer moment; the screen shows every worker and the one running the round;
// the old readers' shared records (cold_tier_runner, cold_tier_runtime) continue and a worker that is not running does not corrupt them.
func TestColdTierRunnerPerNodeStatus(t *testing.T) {
	pg := testutil.Postgres(t)
	gm := NewGuardiumManager(nil)
	gm.SetDB(pg)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	w1 := coldTestRunner(gm, runnerWorker, "node-1", "aaaaaaaaaaaa", "2.0.4", &now)
	w2 := coldTestRunner(gm, runnerWorker, "node-2", "bbbbbbbbbbbb", "2.0.4", &now)
	cp := coldTestRunner(gm, runnerControlPlane, "node-1", "cccccccccccc", "2.0.4", &now)

	w1.beat(ctx)
	w2.beat(ctx)
	if !cp.workerActive(ctx) {
		t.Fatal("taze worker kalp atışında control-plane geri çekilmeli")
	}

	// node-1 takes the lock, transfers a block, the round ends without error.
	t1 := now
	w1.claimRun(ctx)
	w1.noteExport(ctx)
	w1.recordRun(ctx, nil)

	// A minute later node-2 writes an idle heartbeat, then takes the lock but there is no block to transfer (the round is without error).
	now = now.Add(time.Minute)
	w2.beat(ctx)
	if b, ok := cp.runnerBeat(ctx); !ok || b.Host != "aaaaaaaaaaaa" {
		t.Fatalf("ortak kalp atışını turu yürüten worker tutmalı, boştaki worker almamalı: %+v", b)
	}
	w2.claimRun(ctx)
	w2.recordRun(ctx, nil)
	if b, _ := cp.runnerBeat(ctx); b.Host != "bbbbbbbbbbbb" || b.Node != "node-2" || b.Version != "2.0.4" {
		t.Fatalf("ortak kalp atışı turu yürüten worker'ı göstermeli: %+v", b)
	}

	var st ColdTierStatus
	cp.fillRunners(ctx, &st)
	if !st.LastExportAt.Equal(t1) {
		t.Fatalf("aktarmayan worker'ın turu son aktarım anını değiştirmemeli: %v, beklenen %v", st.LastExportAt, t1)
	}
	var rt coldRuntime
	var raw []byte
	if err := pg.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = 'cold_tier_runtime'`).Scan(&raw); err != nil || json.Unmarshal(raw, &rt) != nil || !rt.LastExport.Equal(t1) {
		t.Fatalf("ortak cold_tier_runtime son aktarım anı korunmalı (eski okuyucular): %s %v", raw, err)
	}
	if len(st.Runners) != 2 {
		t.Fatalf("iki worker da görünmeli: %+v", st.Runners)
	}
	r1, _ := coldRunnerByHost(st.Runners, "aaaaaaaaaaaa")
	r2, _ := coldRunnerByHost(st.Runners, "bbbbbbbbbbbb")
	if r1.Node != "node-1" || !r1.Fresh || r1.Active || !r1.LastExportAt.Equal(t1) || r1.Version != "2.0.4" {
		t.Fatalf("node-1 satırı: %+v", r1)
	}
	if r2.Node != "node-2" || !r2.Fresh || !r2.Active || !r2.LastExportAt.IsZero() || r2.LastRunAt.IsZero() {
		t.Fatalf("node-2 satırı (turu en son o yürüttü, hiç aktarmadı): %+v", r2)
	}
	if st.Runners[0].Host != "bbbbbbbbbbbb" {
		t.Fatalf("yürüten önce gelmeli: %+v", st.Runners)
	}
	if st.Runner != "worker · node-2" || st.RunnerInfo.Kind != runnerWorker || st.RunnerInfo.Node != "node-2" || st.RunnerInfo.Host != "bbbbbbbbbbbb" {
		t.Fatalf("eski alanlar (runner, runner_info) turu yürüteni göstermeli: %q %+v", st.Runner, st.RunnerInfo)
	}
	js, _ := json.Marshal(st)
	for _, k := range []string{`"runner":"worker · node-2"`, `"runner_info":{"kind":"worker","node":"node-2"`, `"runners":[{`, `"last_export_at":"`} {
		if !strings.Contains(string(js), k) {
			t.Fatalf("JSON %s içermeli: %s", k, js)
		}
	}

	// When the restarted worker (the same container) writes a heartbeat its own last transfer moment is not deleted.
	w1b := coldTestRunner(gm, runnerWorker, "node-1", "aaaaaaaaaaaa", "2.0.4", &now)
	w1b.beat(ctx)
	view, _ := cp.runnersView(ctx)
	if r, _ := coldRunnerByHost(view, "aaaaaaaaaaaa"); !r.LastExportAt.Equal(t1) {
		t.Fatalf("yeniden başlayan süreç kaydındaki aktarım anını silmemeli: %+v", r)
	}

	// node-2's round errors; node-1 then runs a round without error. The shared error is cleared but node-2's last round is still in error:
	// the ongoing error is node-2's (before, another worker's round without error would delete the error and put the alarm out and on again).
	now = now.Add(time.Minute)
	w2.claimRun(ctx)
	w2.recordRun(ctx, errors.New("depoya ulaşılamıyor"))
	errAt := now
	now = now.Add(time.Minute)
	w1.claimRun(ctx)
	w1.recordRun(ctx, nil)
	st = ColdTierStatus{}
	cp.fillRunners(ctx, &st)
	if st.LastError != "depoya ulaşılamıyor" || !st.LastErrorAt.Equal(errAt) {
		t.Fatalf("süren hata node-2'nin hatası olmalı: %q %v", st.LastError, st.LastErrorAt)
	}
	if r, _ := coldRunnerByHost(st.Runners, "bbbbbbbbbbbb"); !r.Failing || r.LastError == "" {
		t.Fatalf("node-2 hatalı görünmeli: %+v", r)
	}
	if r, _ := coldRunnerByHost(st.Runners, "aaaaaaaaaaaa"); r.Failing || !r.Active {
		t.Fatalf("node-1 hatasız ve yürüten görünmeli: %+v", r)
	}
	// When node-2 runs a round without error the error clears.
	now = now.Add(time.Minute)
	w2.claimRun(ctx)
	w2.recordRun(ctx, nil)
	st = ColdTierStatus{}
	cp.fillRunners(ctx, &st)
	if st.LastError != "" {
		t.Fatalf("bütün süreçlerin son turu hatasızken hata görünmemeli: %q", st.LastError)
	}

	// When the shared heartbeat is about to go stale the idle worker refreshes it (so that old control-planes do not try to take over).
	if _, err := pg.ExecContext(ctx, `UPDATE system_settings SET updated_at = NOW() - interval '2 minutes' WHERE key = 'cold_tier_runner'`); err != nil {
		t.Fatal(err)
	}
	now = now.Add(30 * time.Second)
	w1.beat(ctx)
	if b, _ := cp.runnerBeat(ctx); b.Host != "aaaaaaaaaaaa" || !b.At.Equal(now) {
		t.Fatalf("eskiyen ortak kalp atışını boştaki worker tazelemeli: %+v", b)
	}

	// The workers stop: the control-plane takes over.
	cp.now = func() time.Time { return now.Add(coldRunnerFresh + time.Minute) }
	if cp.workerActive(ctx) {
		t.Fatal("kalp atışları eskiyince control-plane devralmalı")
	}
	cp.claimRun(ctx)
	cp.recordRun(ctx, nil)
	st = ColdTierStatus{}
	cp.fillRunners(ctx, &st)
	if st.RunnerInfo.Kind != runnerControlPlane || st.RunnerInfo.Host != "cccccccccccc" || st.Runner != runnerControlPlane {
		t.Fatalf("yedek olarak yürüten control-plane görünmeli: %q %+v", st.Runner, st.RunnerInfo)
	}
	if cp.workerActive(ctx) {
		t.Fatal("control-plane'in kendi kaydı worker kalp atışı sayılmamalı")
	}
	for _, r := range st.Runners {
		if r.Kind == runnerWorker && (r.Fresh || r.Active) {
			t.Fatalf("duran worker taze ya da yürüten görünmemeli: %+v", r)
		}
	}
}

// Screen: records that another has replaced are hidden (a renewed container, a control-plane that stepped back); only an old-version worker that wrote just the shared record is a separate
// row; node records not written for 24 hours are deleted.
func TestColdTierRunnerViewReplacedLegacyAndPrune(t *testing.T) {
	pg := testutil.Postgres(t)
	gm := NewGuardiumManager(nil)
	gm.SetDB(pg)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	old := coldTestRunner(gm, runnerWorker, "node-1", "111111111111", "2.0.3", &now)
	cp := coldTestRunner(gm, runnerControlPlane, "node-1", "cccccccccccc", "2.0.4", &now)
	cp.claimRun(ctx)
	old.beat(ctx)
	now = now.Add(coldRunnerFresh + time.Minute)
	repl := coldTestRunner(gm, runnerWorker, "node-1", "222222222222", "2.0.4", &now)
	repl.beat(ctx)

	view, rows := cp.runnersView(ctx)
	if len(rows) != 3 || len(view) != 1 || view[0].Host != "222222222222" || !view[0].Active {
		t.Fatalf("yalnız yeni kap görünmeli (eski kap ve geri çekilen control-plane gizli): %+v", view)
	}

	// An old-version worker that wrote only the shared record (node-2, no identity field): a separate row, Legacy.
	legacy, _ := json.Marshal(map[string]any{"node": "node-2", "host": "333333333333", "at": now, "version": ""})
	if _, err := pg.ExecContext(ctx, `UPDATE system_settings SET value = $1::jsonb WHERE key = 'cold_tier_runner'`, string(legacy)); err != nil {
		t.Fatal(err)
	}
	view, _ = cp.runnersView(ctx)
	if r, ok := coldRunnerByHost(view, "333333333333"); !ok || !r.Legacy || r.Node != "node-2" || !r.Fresh || r.Kind != runnerWorker {
		t.Fatalf("eski sürüm worker ayrı satır olmalı: %+v", view)
	}
	if len(view) != 2 {
		t.Fatalf("iki satır beklenir: %+v", view)
	}

	// A stopped worker that has not been replaced stays "unresponsive".
	now = now.Add(coldRunnerFresh + time.Minute)
	view, _ = cp.runnersView(ctx)
	for _, r := range view {
		if r.Fresh || r.Active {
			t.Fatalf("hepsi durmuş görünmeli: %+v", r)
		}
	}
	if _, ok := coldRunnerByHost(view, "222222222222"); !ok {
		t.Fatalf("yeri dolmamış durmuş worker gösterilmeli: %+v", view)
	}

	if _, err := pg.ExecContext(ctx, `UPDATE system_settings SET updated_at = NOW() - interval '25 hours' WHERE key LIKE 'cold\_tier\_runner:%' AND value->>'host' <> '222222222222'`); err != nil {
		t.Fatal(err)
	}
	repl.beat(ctx)
	var n int
	if err := pg.QueryRowContext(ctx, `SELECT count(*) FROM system_settings WHERE key LIKE 'cold\_tier\_runner:%'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("24 saattir yazılmayan düğüm kayıtları silinmeli: %d %v", n, err)
	}
	var shared int
	_ = pg.QueryRowContext(ctx, `SELECT count(*) FROM system_settings WHERE key = 'cold_tier_runner'`).Scan(&shared)
	if shared != 1 {
		t.Fatal("ortak kalp atışı temizlikte silinmemeli")
	}
}

// A real round (locked MinIO): the round that transfers rows writes the last transfer moment to its own node record and the shared record; the
// next round, which has no block to transfer, does not change it; the manifest carries the product version.
func TestColdTierTickRecordsExportOnItsOwnRow(t *testing.T) {
	month := time.Now().UTC().AddDate(0, -2, 0)
	at := time.Date(month.Year(), month.Month(), 12, 9, 0, 0, 0, time.UTC)
	now := at.Add(72 * time.Hour)
	e := newColdEnv(t, now)
	old := BuildVersion
	BuildVersion = "9.9.9"
	defer func() { BuildVersion = old }()
	e.s.now = func() time.Time { return now }
	e.s.ident = &coldRunnerIdent{ID: "worker@dddddddddddd#1", Kind: runnerWorker, Node: "node-1", Host: "dddddddddddd", Version: runningVersion()}
	e.s.runner = runnerWorker
	e.insert(t, "00000000-0000-4000-8000-000000000019", "syslog", "Oracle", "A", "SELECT 19", at, at.Add(time.Minute))

	e.s.claimRun(e.ctx)
	if err := e.s.tick(e.ctx, e.cfg); err != nil {
		t.Fatal(err)
	}
	exportedAt := now
	var m coldtier.Manifest
	if ok, err := e.st.GetJSON(e.ctx, coldtier.ManifestKey(coldtier.BlockStart(at), coldtier.KindBlock), &m); !ok || err != nil || m.Product != "9.9.9" {
		t.Fatalf("manifest ürün sürümünü taşımalı: %+v %v %v", m, ok, err)
	}
	now = now.Add(time.Minute)
	e.s.claimRun(e.ctx)
	if err := e.s.tick(e.ctx, e.cfg); err != nil {
		t.Fatal(err)
	}
	var st ColdTierStatus
	e.s.fillRunners(e.ctx, &st)
	r, ok := coldRunnerByHost(st.Runners, "dddddddddddd")
	if !ok || !r.LastExportAt.Equal(exportedAt) || !r.LastOKAt.Equal(now) || r.Failing || !r.Active || r.Version != "9.9.9" {
		t.Fatalf("düğüm kaydı: %+v (beklenen aktarım %v, hatasız tur %v)", r, exportedAt, now)
	}
	if !st.LastExportAt.Equal(exportedAt) || st.LastError != "" {
		t.Fatalf("son aktarım ilk turun anı kalmalı: %v %q", st.LastExportAt, st.LastError)
	}
}

// Version: the binary's own version (given at build) comes first; if not given at build, QUBESIGHT_VERSION in the image's environment.
func TestColdTierRunningVersion(t *testing.T) {
	old := BuildVersion
	defer func() { BuildVersion = old }()
	t.Setenv("QUBESIGHT_VERSION", "2.0.3")
	BuildVersion = "2.0.4"
	if v := runningVersion(); v != "2.0.4" {
		t.Fatalf("derleme sürümü önce gelmeli: %q", v)
	}
	BuildVersion = "dev"
	if v := runningVersion(); v != "2.0.3" {
		t.Fatalf("derlemede sürüm yoksa ortamdaki sürüm: %q", v)
	}
	t.Setenv("QUBESIGHT_VERSION", "")
	if v := runningVersion(); v != "dev" {
		t.Fatalf("hiçbiri yoksa dev: %q", v)
	}
	BuildVersion = "2.0.4"
	s := NewColdTierService(&Assurance{GM: NewGuardiumManager(nil)})
	s.runner = runnerWorker
	if id := s.identity(); id.Version != "2.0.4" || id.Kind != runnerWorker || !strings.HasPrefix(id.ID, "worker@") {
		t.Fatalf("kimlik sürümü ve türü taşımalı: %+v", id)
	}
}
