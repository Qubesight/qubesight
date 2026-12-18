// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/testutil"
)

type fakeRetention struct {
	mu           sync.Mutex
	calls        int
	kinesisHours int
	kinesisErr   error
	groupHours   int
	groupErr     error
}

func (f *fakeRetention) Kinesis(context.Context, endSource) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return f.kinesisHours, f.kinesisErr
}
func (f *fakeRetention) LogGroups(context.Context, endSource) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return f.groupHours, f.groupErr
}

func useFakeRetention(t *testing.T, f *fakeRetention) {
	t.Helper()
	old := licEndRetain
	licEndRetain = f
	retMu.Lock()
	retCache = map[string]retEntry{}
	retMu.Unlock()
	t.Cleanup(func() {
		licEndRetain = old
		SetLicenseEndSource(nil)
		licEndNow = time.Now
	})
}

var leT0 = time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

func TestLicenseEndPhase(t *testing.T) {
	end := leT0.Add(30 * 24 * time.Hour)
	in := func(active bool, e time.Time) LicenseEndInfo {
		return LicenseEndInfo{EndsAt: e, Kind: "licence", Active: active, OK: true}
	}
	for name, c := range map[string]struct {
		in   LicenseEndInfo
		now  time.Time
		want string
	}{
		"30 days":                     {in(true, end), leT0, endPhaseNone},
		"exactly 7 days":              {in(true, end), end.Add(-7 * 24 * time.Hour), endPhase7d},
		"6 days":                      {in(true, end), end.Add(-6 * 24 * time.Hour), endPhase7d},
		"exactly 1 day":               {in(true, end), end.Add(-24 * time.Hour), endPhase1d},
		"1 hour":                      {in(true, end), end.Add(-time.Hour), endPhase1d},
		"ended and inactive = paused": {in(false, end), end, endPhasePaused},
		"long after = still paused":   {in(false, end), end.Add(90 * 24 * time.Hour), endPhasePaused},
		"licence arrived":             {in(true, end.Add(365*24*time.Hour)), end.Add(time.Hour), endPhaseNone},
		"inactive before end (not loaded yet) never warns": {in(false, end), end.Add(-time.Hour), endPhaseNone},
		"no entitlement": {LicenseEndInfo{}, leT0, endPhaseNone},
	} {
		if got := licenseEndPhase(c.in, c.now); got != c.want {
			t.Errorf("%s: %s, want %s", name, got, c.want)
		}
	}
}

func TestEndWarningsTextsNameSourceRetentionAndLossMoment(t *testing.T) {
	f := &fakeRetention{kinesisHours: 24, groupHours: 24 * 7}
	useFakeRetention(t, f)
	end := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	srcs := []endSource{{Kind: "kinesis", Name: "das", Label: "kinesis:das", Stream: "s"}, {Kind: "cloudwatch", Name: "rds", Label: "cloudwatch:rds"}, {Kind: "eventhub", Name: "hub", Label: "eventhub:hub"}}
	in := LicenseEndInfo{EndsAt: end, Kind: "licence", Active: true, OK: true}
	w := buildEndWarnings(context.Background(), srcs, nil, in, end.Add(-6*24*time.Hour))
	if w.Phase != endPhase7d || len(w.Sources) != 3 || w.EndsAt == nil {
		t.Fatalf("%+v", w)
	}
	title, titleEN, sum, sumEN := endAlertTexts(w, end)
	for _, want := range []string{"kinesis:das", "24 saat", "cloudwatch:rds", "7 gün", "eventhub:hub", "varsayılan", "01 Ocak"} {
		_ = want
	}
	for _, want := range []string{"kinesis:das", "cloudwatch:rds", "eventhub:hub", "24 saat saklıyor", "7 gün saklıyor", "varsayılan", "veri kaybı"} {
		if !strings.Contains(sum, want) {
			t.Errorf("TR summary lacks %q:\n%s", want, sum)
		}
	}
	for _, want := range []string{"kinesis:das", "cloudwatch:rds", "eventhub:hub", "keeps 24 hours", "keeps 7 days", "assumed", "data loss starts after"} {
		if !strings.Contains(sumEN, want) {
			t.Errorf("EN summary lacks %q:\n%s", want, sumEN)
		}
	}
	if !strings.Contains(title, "7 gün") || !strings.Contains(titleEN, "7 day") {
		t.Errorf("titles: %q / %q", title, titleEN)
	}
	// the loss moment is end + retention before the pause (Kinesis 24 h -> 2027-01-01 12:00)
	for _, s := range w.Sources {
		if s.Kind == "kinesis" && (s.LossStartsAt == nil || !s.LossStartsAt.Equal(end.Add(24*time.Hour))) {
			t.Errorf("kinesis loss moment: %+v", s.LossStartsAt)
		}
	}
	// at the pause the loss moment counts from the moment the worker paused the source
	ps := end.Add(5 * time.Minute)
	w = buildEndWarnings(context.Background(), srcs, map[string]time.Time{"kinesis:das": ps}, LicenseEndInfo{EndsAt: end, Kind: "licence", OK: true}, end.Add(time.Hour))
	if w.Phase != endPhasePaused {
		t.Fatalf("phase %s", w.Phase)
	}
	for _, s := range w.Sources {
		if s.Kind == "kinesis" && (s.PausedSince == nil || !s.PausedSince.Equal(ps) || !s.LossStartsAt.Equal(ps.Add(24*time.Hour))) {
			t.Errorf("paused kinesis: %+v", s)
		}
	}
	_, _, sum, sumEN = endAlertTexts(w, end)
	if !strings.Contains(sum, "duraklatıldı") || !strings.Contains(sumEN, "paused without loss") {
		t.Errorf("paused texts: %s / %s", sum, sumEN)
	}
	// a missing permission is said in the text
	f.kinesisErr = errors.New("AccessDeniedException")
	retMu.Lock()
	retCache = map[string]retEntry{}
	retMu.Unlock()
	w = buildEndWarnings(context.Background(), srcs[:1], nil, in, end.Add(-time.Hour))
	_, _, sum, sumEN = endAlertTexts(w, end)
	if !strings.Contains(sum, "kinesis:DescribeStreamSummary") || !strings.Contains(sumEN, "missing kinesis:DescribeStreamSummary") {
		t.Errorf("missing permission not named: %s / %s", sum, sumEN)
	}
}

func seedSources(t *testing.T, e *AlertEngine) {
	t.Helper()
	pg := e.pg()
	for _, q := range []string{
		`INSERT INTO kinesis_integrations (id, name, region, stream, enabled) VALUES ('k1','das','eu-central-1','aws-rds-das-x',TRUE)`,
		`INSERT INTO cloudwatch_logs_integrations (id, name, region, log_groups, enabled) VALUES ('c1','rds','eu-central-1','{/aws/rds/a/audit}',TRUE)`,
		`INSERT INTO eventhub_integrations (id, name, bootstrap, topic, enabled) VALUES ('e1','hub','x.servicebus.windows.net:9093','t',TRUE)`,
		`INSERT INTO kinesis_integrations (id, name, region, stream, enabled) VALUES ('k2','off','eu-central-1','s2',FALSE)`,
	} {
		if _, err := pg.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
}

func TestEvalHealthLicenseEndTransitionsDedupeResolveAndRestart(t *testing.T) {
	f := &fakeRetention{kinesisHours: 24, groupHours: 24 * 7}
	useFakeRetention(t, f)
	pg := testutil.Postgres(t)
	gm := NewGuardiumManager(nil)
	gm.SetDB(pg)
	eng := &AlertEngine{gm: gm, assurance: &Assurance{GM: gm}}
	ctx := context.Background()
	end := leT0.Add(30 * 24 * time.Hour)
	info := LicenseEndInfo{EndsAt: end, Kind: "licence", Active: true, OK: true}
	SetLicenseEndSource(func(time.Time) LicenseEndInfo { return info })
	run := func(now time.Time) []Match {
		ev, err := evalHealthLicenseEnd(ctx, eng, evalContext{Now: now})
		if err != nil {
			t.Fatal(err)
		}
		return ev.Matches
	}
	// No source configured: nothing, in any phase (documented decision).
	if m := run(end.Add(-time.Hour)); len(m) != 0 {
		t.Fatalf("no sources: %+v", m)
	}
	seedSources(t, eng)

	// Normal restart of a licensed install: 30 days left, then 8 days left - nothing fires.
	for _, now := range []time.Time{leT0, end.Add(-8 * 24 * time.Hour)} {
		if m := run(now); len(m) != 0 {
			t.Fatalf("a licensed install with time left must fire nothing: %+v", m)
		}
	}
	m7 := run(end.Add(-7 * 24 * time.Hour))
	if len(m7) != 1 || m7[0].Severity != "medium" || !strings.HasSuffix(m7[0].Fingerprint, "|before_7d") || strings.Contains(m7[0].Summary, "off") {
		t.Fatalf("7 days: %+v", m7)
	}
	// Same period and phase on every round (and on every node): one fingerprint = one alert.
	if again := run(end.Add(-6 * 24 * time.Hour)); len(again) != 1 || again[0].Fingerprint != m7[0].Fingerprint {
		t.Fatalf("dedupe: %+v vs %+v", again, m7)
	}
	// Disabled integrations are not named; the three enabled ones are.
	for _, want := range []string{"kinesis:das", "cloudwatch:rds", "eventhub:hub"} {
		if !strings.Contains(m7[0].SummaryEN, want) {
			t.Errorf("source %s missing", want)
		}
	}
	if strings.Contains(m7[0].SummaryEN, "kinesis:off") {
		t.Error("a disabled source must not be named")
	}
	m1 := run(end.Add(-3 * time.Hour))
	if len(m1) != 1 || m1[0].Severity != "high" || m1[0].Fingerprint == m7[0].Fingerprint {
		t.Fatalf("1 day: %+v", m1)
	}
	// The licence ends and the gate pauses (Active=false): third alert, critical.
	info.Active = false
	mp := run(end.Add(time.Minute))
	if len(mp) != 1 || mp[0].Severity != "critical" || !strings.HasSuffix(mp[0].Fingerprint, "|paused") {
		t.Fatalf("pause: %+v", mp)
	}
	// A licence arrives (or the period is extended): no match -> the engine resolves the open alert.
	info = LicenseEndInfo{EndsAt: end.Add(365 * 24 * time.Hour), Kind: "licence", Active: true, OK: true}
	if m := run(end.Add(2 * time.Minute)); len(m) != 0 {
		t.Fatalf("licence arrived: %+v", m)
	}
	// Extended period: later end = new period key, fresh warnings later (not now).
	info = LicenseEndInfo{EndsAt: end.Add(60 * 24 * time.Hour), Kind: "licence", Active: true, OK: true}
	if m := run(end.Add(-time.Hour)); len(m) != 0 {
		t.Fatalf("extended: %+v", m)
	}
	// Marketplace period (kind period) uses the same path.
	info = LicenseEndInfo{EndsAt: leT0.Add(20 * time.Hour), Kind: "period", Active: true, OK: true}
	if m := run(leT0); len(m) != 1 || !strings.Contains(m[0].Fingerprint, "license-end|period|") || !strings.Contains(m[0].SummaryEN, "period") {
		t.Fatalf("period: %+v", m)
	}
	// No entitlement at all (never licensed): nothing.
	info = LicenseEndInfo{}
	if m := run(leT0); len(m) != 0 {
		t.Fatalf("community: %+v", m)
	}
}

func TestLicenseEndWarningsEndpointShape(t *testing.T) {
	f := &fakeRetention{kinesisHours: 48, groupHours: 0}
	useFakeRetention(t, f)
	pg := testutil.Postgres(t)
	gm := NewGuardiumManager(nil)
	gm.SetDB(pg)
	a := &Assurance{GM: gm}
	eng := &AlertEngine{gm: gm, assurance: a}
	seedSources(t, eng)
	end := leT0.Add(24 * time.Hour)
	SetLicenseEndSource(func(time.Time) LicenseEndInfo {
		return LicenseEndInfo{EndsAt: end, Kind: "period", Active: true, OK: true}
	})
	licEndNow = func() time.Time { return leT0 }
	// worker pause list (the cloud readers paused 3 hours ago)
	if _, err := pg.Exec(`INSERT INTO system_settings (key, value) VALUES ('ingest_license_pause/w1', $1::jsonb)`,
		`{"sources":[{"source":"kinesis:das/shardId-1","since":"2026-12-20T07:00:00Z"},{"source":"kinesis:das/shardId-2","since":"2026-12-20T08:00:00Z"}],"seen_at":"2026-12-20T09:59:00Z"}`); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	a.handleLicenseEndWarnings(rec, httptest.NewRequest(http.MethodGet, "/api/v1/license/end-warnings", nil))
	if rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	var raw map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &raw)
	for _, k := range []string{"ends_at", "kind", "phase", "sources", "alert_active"} {
		if _, ok := raw[k]; !ok {
			t.Errorf("missing key %s: %s", k, rec.Body)
		}
	}
	var got LicenseEndWarnings
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	if got.Kind != "period" || got.Phase != endPhase1d || len(got.Sources) != 3 || got.AlertActive {
		t.Fatalf("%+v", got)
	}
	for _, s := range got.Sources {
		if s.Kind == "kinesis" && (s.PausedSince == nil || !s.PausedSince.Equal(time.Date(2026, 12, 20, 7, 0, 0, 0, time.UTC)) || s.RetentionHours != 48 || s.RetentionSource != "read") {
			t.Errorf("kinesis row (earliest pause wins): %+v", s)
		}
		if s.Kind == "cloudwatch" && (s.RetentionHours != 0 || s.LossStartsAt != nil) {
			t.Errorf("no-expiry log group has no loss moment: %+v", s)
		}
	}
	// no entitlement: ends_at null, empty list (not null)
	SetLicenseEndSource(nil)
	rec = httptest.NewRecorder()
	a.handleLicenseEndWarnings(rec, httptest.NewRequest(http.MethodGet, "/x", nil))
	if !strings.Contains(rec.Body.String(), `"ends_at":null`) || !strings.Contains(rec.Body.String(), `"sources":[]`) || !strings.Contains(rec.Body.String(), `"phase":"none"`) {
		t.Fatalf("empty answer: %s", rec.Body)
	}
}
