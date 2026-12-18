// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestBufferTargetsIncludeCentralManagerAndManagedAppliances(t *testing.T) {
	gm := NewGuardiumManager(nil)
	gm.healthRESTCall = func(_ context.Context, address, _, endpoint, method string, _ []byte) ([]byte, int, error) {
		if address != "192.0.2.10" || endpoint != "/restAPI/managed_units?verbose=1" || method != http.MethodGet {
			t.Fatalf("unexpected discovery call: %s %s %s", method, address, endpoint)
		}
		return []byte(`[{"Type":"Managed Collector","Unit Host":"collector.example","IP":"192.0.2.11","online":true},{"Type":"App Node","Unit Host":"app.example","IP":"192.0.2.12","online":true},{"Type":"Managed Aggregator","Unit Host":"agg.example","IP":"192.0.2.13","online":true},{"Type":"Managed Collector","Unit Host":"offline.example","IP":"192.0.2.14","online":false}]`), http.StatusOK, nil
	}
	targets, err := gm.discoverBufferTargets(context.Background(), "192.0.2.10", "token")
	if err != nil {
		t.Fatal(err)
	}
	if len(targets) != 5 {
		t.Fatalf("targets = %#v, want CM + all four managed units", targets)
	}
	for _, host := range []string{"192.0.2.10", "collector.example", "app.example", "agg.example", "offline.example"} {
		found := false
		for _, target := range targets {
			found = found || target.Host == host
		}
		if !found {
			t.Fatalf("missing %s in %#v", host, targets)
		}
	}
}

func TestBufferUsageOnlineReportRows(t *testing.T) {
	rows, err := parseBufferUsageRows([]byte(`[{"Timestamp":"2026-09-29 19:51:50","Free Buffer Space":"100","Session Not Opened (string)":"0"}]`))
	if err != nil || len(rows) != 1 {
		t.Fatalf("online_report rows = %d, err = %v", len(rows), err)
	}
	sample := normalizeBufferUsageRow("192.0.2.1", "collector.example", rows[0])
	if sample.Fields["Free Buffer Space"] != "100" || sample.Fields["Session Not Opened (string)"] != "0" {
		t.Fatalf("report columns lost: %#v", sample.Fields)
	}
	location, _ := time.LoadLocation("Europe/Istanbul")
	stamp, err := parseBufferReportTime(sample.ReportAt, location)
	if err != nil || !stamp.Equal(time.Date(2026, 9, 29, 16, 51, 50, 0, time.UTC)) {
		t.Fatalf("report time = %s, err = %v", stamp, err)
	}
}

func TestBufferReportParametersUseSelectedTimeZone(t *testing.T) {
	location, err := time.LoadLocation("Europe/Istanbul")
	if err != nil {
		t.Fatal(err)
	}
	to := time.Date(2026, 9, 30, 7, 40, 0, 0, time.UTC)
	parameters := bufferReportParameters(to.Add(-10*time.Minute), to, location)
	if parameters["QUERY_FROM_DATE"] != "2026-09-30 10:30:00" || parameters["QUERY_TO_DATE"] != "2026-09-30 10:40:00" {
		t.Fatalf("unexpected Guardium local query window: %#v", parameters)
	}
	reportAt, err := parseBufferReportTime("2026-09-30 10:35:42", location)
	if err != nil || !reportAt.Equal(time.Date(2026, 9, 30, 7, 35, 42, 0, time.UTC)) {
		t.Fatalf("wrong persisted UTC report instant: %s, %v", reportAt, err)
	}
}

func TestBufferLiveWindowStartRecoversMissedRuns(t *testing.T) {
	now := time.Date(2026, 9, 30, 10, 0, 0, 0, time.UTC)
	if got := bufferLiveWindowStart(now, time.Time{}); !got.Equal(now.Add(-20 * time.Minute)) {
		t.Fatalf("first read begins at %s", got)
	}
	if got := bufferLiveWindowStart(now, time.Unix(86400, 0)); !got.Equal(now.Add(-20 * time.Minute)) {
		t.Fatalf("empty ClickHouse max poisoned cursor: %s", got)
	}
	if got := bufferLiveWindowStart(now, now.Add(-3*time.Hour)); !got.Equal(now.Add(-3*time.Hour - 2*time.Minute)) {
		t.Fatalf("missed runs skipped: %s", got)
	}
	if got := bufferLiveWindowStart(now, now.Add(-10*time.Minute)); !got.Equal(now.Add(-20 * time.Minute)) {
		t.Fatalf("overlap lost: %s", got)
	}
}

func TestBufferUsageOnlineReportEmptyAndError(t *testing.T) {
	rows, err := parseBufferUsageRows([]byte(`{"Message":"No more records"}`))
	if err != nil || len(rows) != 0 {
		t.Fatalf("empty page rows = %d, err = %v", len(rows), err)
	}
	_, err = parseBufferUsageRows([]byte(`{"ErrorCode":"1","ErrorMessage":"create_online_report: One or more report parameters missing - SHOW_ALIASES"}`))
	if err == nil || !strings.Contains(err.Error(), "SHOW_ALIASES") {
		t.Fatalf("missing parameter error not preserved: %v", err)
	}
}

func TestBufferPIDChangeSignal(t *testing.T) {
	if got := bufferPID(map[string]string{"TID": " 4201 ", "Sniffer Process ID": "9999"}); got != "4201" {
		t.Fatalf("TID must identify the sniffer process: %q", got)
	}
	previous := ""
	var state uint8
	for index, step := range []struct {
		pid     string
		changed bool
		state   uint8
	}{
		{"4201", false, 0}, {"4201", false, 0}, {"4202", true, 1},
		{"4202", false, 1}, {"", false, 1}, {"4203", true, 0},
		{"4203", false, 0},
	} {
		changed := advanceBufferPIDState(&previous, &state, step.pid)
		if changed != step.changed || state != step.state {
			t.Fatalf("step %d PID=%q: changed=%t state=%d, want %t/%d", index, step.pid, changed, state, step.changed, step.state)
		}
	}
}

func TestBufferSampleIndexUsesDatabaseBucketStart(t *testing.T) {
	base := time.Date(2026, 9, 30, 0, 7, 0, 0, time.UTC)
	samples := []GuardiumBufferUsageHistory{
		{CollectedAt: base}, {CollectedAt: base.Add(7 * time.Minute)},
	}
	if got := bufferSampleIndex(samples, base.Add(4*time.Minute), 7*time.Minute); got != 0 {
		t.Fatalf("first seven-minute bucket index = %d", got)
	}
	if got := bufferSampleIndex(samples, base.Add(7*time.Minute), 7*time.Minute); got != 1 {
		t.Fatalf("second seven-minute bucket index = %d", got)
	}
}

// Reconcile reads every hour not the last 24 hours but from 20 minutes before the end of the previous reconcile up to now; the first read or the read after an outage
// longer than 24 hours goes back at most 24 hours.
func TestBufferReconcileReadsSinceThePreviousRun(t *testing.T) {
	to := time.Date(2026, 11, 4, 13, 25, 0, 0, time.UTC)
	if got := bufferReconcileStart(to, time.Time{}, false); !got.Equal(to.Add(-24 * time.Hour)) {
		t.Fatalf("ilk uzlaştırma: %v", got)
	}
	prev := to.Add(-70 * time.Minute)
	if got := bufferReconcileStart(to, prev, true); !got.Equal(prev.Add(-20 * time.Minute)) {
		t.Fatalf("önceki uzlaştırmadan sonra: %v (beklenen %v)", got, prev.Add(-20*time.Minute))
	}
	if got := bufferReconcileStart(to, to.Add(-30*time.Hour), true); !got.Equal(to.Add(-24 * time.Hour)) {
		t.Fatalf("24 saati aşan kesintiden sonra en çok 24 saat: %v", got)
	}
	if got := bufferWindowText(prev.Add(-20*time.Minute), to); got != "Son 1 sa 30 dk" {
		t.Fatalf("pencere metni: %q", got)
	}
	if got := bufferWindowText(to.Add(-24*time.Hour), to); got != "Son 24 saat" {
		t.Fatalf("pencere metni: %q", got)
	}
}
