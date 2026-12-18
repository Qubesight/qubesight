// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Fourth review H2: the version gate must not silently stop the archive.

// repoFile gives a file path from the repository root (internal/api -> repository root: four directories up).
func repoFile(rel string) string { return filepath.Join("..", "..", "..", "..", rel) }

// The VERSION file cannot be older than the cold-tier gate's lowest version: otherwise an image built from this source gets stuck on its own gate and every round is skipped.
// (Until the release version is raised this test is RED: that is deliberate, the version bump turns it green.)
func TestColdTierMinVersionIsNotAboveTheVERSIONFile(t *testing.T) {
	raw, err := os.ReadFile(repoFile("VERSION"))
	if err != nil {
		t.Fatal(err)
	}
	v := strings.TrimSpace(string(raw))
	if _, ok := parseVersion(v); !ok {
		t.Fatalf("VERSION çözülemedi: %q", v)
	}
	if versionBelow(v, coldTierMinVersion, false) {
		t.Fatalf("VERSION (%s) < coldTierMinVersion (%s): bu kaynaktan derlenen imaj kendi sürüm kapısına takılır, soğuk katman turu her turda atlanır ve arşive yeni veri yazılmaz. VERSION'u yükseltin.", v, coldTierMinVersion)
	}
}

// The release script does the same check (stops the build) and reads the gate constant from the Go source.
func TestReleaseScriptRefusesAVersionBelowTheColdTierGate(t *testing.T) {
	script := repoFile("scripts/release/check-cold-tier-min-version.sh")
	if _, err := os.Stat(script); err != nil {
		t.Skip("scripts/release is not part of this tree (the Community export drops it)")
	}
	run := func(args ...string) (string, error) {
		out, err := exec.Command("bash", append([]string{script}, args...)...).CombinedOutput()
		return string(out), err
	}
	below := []string{"2.0.137", "2.0.99", "1.9.999"}
	for _, v := range below {
		if out, err := run(v); err == nil || !strings.Contains(out, coldTierMinVersion) {
			t.Errorf("%s: betik reddetmeli (hata=%v, çıktı=%q)", v, err, out)
		}
	}
	for _, v := range []string{coldTierMinVersion, "2.0.139", "2.1.0", "3.0.0"} {
		if out, err := run(v); err != nil {
			t.Errorf("%s: betik kabul etmeli: %v %s", v, err, out)
		}
	}
	// make-release-patch.sh really calls the script and stops on failure.
	mk, err := os.ReadFile(repoFile("scripts/release/make-release-patch.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(mk), "check-cold-tier-min-version.sh\" \"$version\" || die") {
		t.Error("make-release-patch.sh sürüm kapısı denetimini çağırmıyor")
	}
}

// /healthz (control-plane and worker) reports the version embedded in the build: the image build embeds the version with -ldflags, both binaries give it on /healthz and the gate uses the same value.
func TestShippedImagesStampTheVersionTheHealthEndpointsAndTheGateReport(t *testing.T) {
	for _, df := range []string{"cmd/control-plane/Dockerfile", "cmd/worker/Dockerfile"} {
		raw, err := os.ReadFile(repoFile(df))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), `-X main.buildVersion=${QUBESIGHT_VERSION}`) {
			t.Errorf("%s: sürüm -ldflags ile gömülmüyor", df)
		}
	}
	for file, want := range map[string]string{"main.go": `"version": buildVersion`, "worker/main.go": `"version": buildVersion`} {
		raw, err := os.ReadFile(filepath.Join("..", "..", file))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), want) || !strings.Contains(string(raw), "api.BuildVersion = buildVersion") {
			t.Errorf("%s: /healthz sürümü ya da api.BuildVersion ayarı yok", file)
		}
	}
	// The gate counts dev builds (hot-deploy: dev-<sha>) as unknown and lets them pass; it counts an image version (2.0.137) as old, as it should.
	if versionBelow("dev-e7467a3c", coldTierMinVersion, false) || !versionBelow("2.0.137", coldTierMinVersion, false) {
		t.Error("sürüm karşılaştırması bozuldu")
	}
}

// While the gate holds the round it is visible in the check (fail), in the alarm (two languages) and in the status; as long as the old node keeps writing heartbeats the alarm names the node.
func TestColdTierGateReasonReachesTheAssuranceCheckAndTheAlarm(t *testing.T) {
	e := newLateEnv(t)
	e.lateTestRows(t, 2, e.old, e.old.Add(time.Minute), "A")
	e.setNow(e.old.Add(3 * time.Hour))
	var lv time.Time
	cold := func(t *testing.T) (AssuranceCheck, bool) {
		o, err := e.a.Backup.Overview(e.ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range o.Checks {
			if c.Key == "cold_tier" {
				return c, true
			}
		}
		return AssuranceCheck{}, false
	}
	gateAlarm := func() *Match {
		st, _ := e.s.Status(e.ctx)
		for _, m := range coldLagMatches(e.s, st, time.Hour) {
			if m.Fingerprint == "cold_lag|gate" {
				m := m
				return &m
			}
		}
		return nil
	}
	// 1) this binary is older than the schema: check fail, alarm in two languages, status the same reason.
	e.s.ident = &coldRunnerIdent{ID: "self", Kind: runnerControlPlane, Version: "2.0.137"}
	e.s.runOnce(e.ctx, &lv)
	c, ok := cold(t)
	if !ok || c.Status != "fail" || !strings.Contains(c.Detail.EN, "version gate") && !strings.Contains(c.Detail.EN, "older than the minimum") || !strings.Contains(c.Detail.TR, "2.0.137") || !strings.Contains(c.Detail.EN, "2.0.137") || c.Title.TR == "" || c.Title.EN == "" {
		t.Fatalf("cold_tier kontrolü kapı nedenini iki dilde söylemeli: %+v", c)
	}
	m := gateAlarm()
	if m == nil || m.Title == "" || m.TitleEN == "" || !strings.Contains(m.SummaryEN, "older than the minimum") || !strings.Contains(m.Summary, "2.0.137") {
		t.Fatalf("alarm kapı nedenini iki dilde söylemeli: %+v", m)
	}
	// 2) this node is current; the old peer node keeps writing heartbeats (even if the old node goes to waiting in local store mode the heartbeat continues): the round always waits, the alarm names the node.
	e.s.ident = &coldRunnerIdent{ID: "self", Kind: runnerControlPlane, Version: coldTierMinVersion}
	for i := 0; i < 3; i++ {
		e.beat(t, "node-old-2", "2.0.137", e.s.now())
		e.s.runOnce(e.ctx, &lv)
		e.setNow(e.s.now().Add(5 * time.Minute))
	}
	if n := e.s.mustCount(t, e.ctx, `SELECT count(*) FROM cold_blocks`); n != 0 {
		t.Fatalf("eski düğüm kalp atışı yazdıkça arşiv bekler (%d blok)", n)
	}
	c, _ = cold(t)
	if c.Status != "fail" || !strings.Contains(c.Detail.TR, "node-old-2@2.0.137") || !strings.Contains(c.Detail.EN, "node-old-2@2.0.137") {
		t.Fatalf("kontrol eski düğümü adıyla söylemeli: %+v", c)
	}
	m = gateAlarm()
	if m == nil || !strings.Contains(m.Summary, "node-old-2@2.0.137") || !strings.Contains(m.SummaryEN, "node-old-2@2.0.137") || m.Evidence["waiting_on"] == nil {
		t.Fatalf("alarm eski düğümü adıyla söylemeli: %+v", m)
	}
	// 3) the old node is upgraded (heartbeat with the new version): the round runs, the check and alarm clear.
	e.beat(t, "node-old-2", coldTierMinVersion, e.s.now())
	e.s.runOnce(e.ctx, &lv)
	if n := e.s.mustCount(t, e.ctx, `SELECT count(*) FROM cold_blocks`); n == 0 {
		t.Fatal("eski düğüm yükseltilince tur çalışmalı")
	}
	if c, _ = cold(t); c.Status == "fail" && strings.Contains(c.Title.EN, "version gate") {
		t.Fatalf("kapı kalkınca kontrol kalkmalı: %+v", c)
	}
	if gateAlarm() != nil {
		t.Fatal("kapı kalkınca alarm kalkmalı")
	}
}
