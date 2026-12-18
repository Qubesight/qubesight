// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"reflect"
	"testing"
	"time"
)

// The sniffer PID transitions are computed in ClickHouse (the chart request does not carry the raw rows and their JSONs to the service). The result must be exactly the same as the Go
// reference algorithm (advanceBufferPIDState) row by row: the bucket levels, the transition times within the window, the level before the window
// and, for CSV, the "previous last PID". The data has rows without a PID, duplicate rows with the same time (ReplacingMergeTree FINAL) and transitions
// before the window.
func TestBufferPIDChangesMatchRowByRowReference(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	if err := gm.ensureBufferUsageV2Tables(ctx); err != nil {
		t.Fatal(err)
	}
	const cm, host = "192.0.2.7", "collector"
	base := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	rng := rand.New(rand.NewSource(7))
	type row struct {
		at  time.Time
		pid string
	}
	var all []row
	pid := 4200
	batch, err := conn.PrepareBatch(ctx, `INSERT INTO guardium_buffer_usage_samples_tz (report_time, ingested_at, report_at, cm_ip, collector_host, fields_json)`)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3000; i++ {
		at := base.Add(time.Duration(i) * time.Minute)
		if rng.Intn(60) == 0 {
			pid++
		}
		fields := map[string]string{"Free Buffer Space": "90"}
		value := fmt.Sprint(pid)
		switch r := rng.Intn(20); {
		case r == 0: // row without a PID
			value = ""
		case r == 1: // old field name
			fields["Sniffer Process ID"] = value
		default:
			fields["TID"] = " " + value + " "
		}
		if value == "" {
			fields["TID"] = ""
		}
		data, _ := json.Marshal(fields)
		if err := batch.Append(at, base, at.Format("2006-01-02 15:04:05"), cm, host, string(data)); err != nil {
			t.Fatal(err)
		}
		if i%250 == 0 { // the same row ingested again later (FINAL leaves a single row)
			if err := batch.Append(at, base.Add(time.Hour), at.Format("2006-01-02 15:04:05"), cm, host, string(data)); err != nil {
				t.Fatal(err)
			}
		}
		all = append(all, row{at, value})
	}
	// Another collector's rows must not affect the result.
	other, _ := json.Marshal(map[string]string{"TID": "1"})
	other2, _ := json.Marshal(map[string]string{"TID": "2"})
	_ = batch.Append(base.Add(10*time.Minute), base, "x", cm, "other", string(other))
	_ = batch.Append(base.Add(11*time.Minute), base, "x", cm, "other", string(other2))
	if err := batch.Send(); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		from, to time.Time
		minutes  int
	}{
		{base.Add(-time.Hour), base.Add(4000 * time.Minute), 7},
		{base.Add(700 * time.Minute), base.Add(1900 * time.Minute), 1},
		{base.Add(1203*time.Minute + 30*time.Second), base.Add(2999 * time.Minute), 48},
		{base.Add(2990 * time.Minute), base.Add(5000 * time.Minute), 1},
	} {
		name := fmt.Sprintf("%s..%s/%dm", tc.from.Format("01-02 15:04"), tc.to.Format("01-02 15:04"), tc.minutes)
		// Kovalar: grafik sorgusundaki ifadeyle (toStartOfInterval) ClickHouse'tan.
		interval := time.Duration(tc.minutes) * time.Minute
		var buckets []time.Time
		brows, err := conn.Query(ctx, fmt.Sprintf(`SELECT DISTINCT toStartOfInterval(report_time, INTERVAL %d MINUTE) AS b FROM guardium_buffer_usage_samples_tz FINAL
			WHERE cm_ip = ? AND collector_host = ? AND report_time >= ? AND report_time <= ? ORDER BY b`, tc.minutes), cm, host, tc.from, tc.to)
		if err != nil {
			t.Fatal(err)
		}
		for brows.Next() {
			var b time.Time
			if err := brows.Scan(&b); err != nil {
				t.Fatal(err)
			}
			buckets = append(buckets, b.UTC())
		}
		brows.Close()
		samples := make([]GuardiumBufferUsageHistory, len(buckets))
		want := make([]GuardiumBufferUsageHistory, len(buckets))
		for i, b := range buckets {
			samples[i] = GuardiumBufferUsageHistory{CollectedAt: b, Fields: map[string]string{}}
			want[i] = GuardiumBufferUsageHistory{CollectedAt: b, Fields: map[string]string{}}
		}
		// Reference: row by row.
		previous, state := "", uint8(0)
		for _, r := range all {
			if r.at.Before(tc.from) {
				advanceBufferPIDState(&previous, &state, r.pid)
			}
		}
		wantPrevious, wantInitial, wantKnown := previous, state, previous != ""
		for i := range want {
			want[i].Fields[bufferPIDChangeColumn] = "0"
		}
		wantEvents := []time.Time{}
		for _, r := range all {
			if r.at.Before(tc.from) || r.at.After(tc.to) {
				continue
			}
			if advanceBufferPIDState(&previous, &state, r.pid) {
				wantEvents = append(wantEvents, r.at)
			}
			if index := bufferSampleIndex(want, r.at, interval); index >= 0 {
				want[index].Fields[bufferPIDChangeColumn] = fmt.Sprint(state)
			}
		}

		events, initial, known, err := gm.applyBufferPIDChanges(ctx, cm, host, tc.from, tc.to, tc.minutes, samples)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if initial != wantInitial || known != wantKnown {
			t.Fatalf("%s: önceki düzey %d/%t, beklenen %d/%t", name, initial, known, wantInitial, wantKnown)
		}
		if len(events) != len(wantEvents) || (len(events) > 0 && !reflect.DeepEqual(events, wantEvents)) {
			t.Fatalf("%s: geçişler %v, beklenen %v", name, events, wantEvents)
		}
		for i := range want {
			if got, exp := samples[i].Fields[bufferPIDChangeColumn], want[i].Fields[bufferPIDChangeColumn]; got != exp {
				t.Fatalf("%s: kova %s düzeyi %s, beklenen %s", name, buckets[i].Format(time.RFC3339), got, exp)
			}
		}
		last, level, err := gm.bufferPIDStateBefore(ctx, cm, host, tc.from)
		if err != nil || last != wantPrevious || level != wantInitial {
			t.Fatalf("%s: CSV öncesi durum %q/%d (%v), beklenen %q/%d", name, last, level, err, wantPrevious, wantInitial)
		}
		t.Logf("%s: %d kova, %d geçiş, önceki düzey %d/%t", name, len(buckets), len(events), initial, known)
	}
}
