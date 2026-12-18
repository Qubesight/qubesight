// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/testutil"
	"github.com/segmentio/kafka-go"
)

// A test position in the Kinesis sequence number format (56 digits, increasing within a shard).
func kSeqN(i int) string { return fmt.Sprintf("49680087235764685445%036d", 1000+i*7) }

func TestNoiseSeqHelpers(t *testing.T) {
	if seqCmp("9", "10") >= 0 || seqCmp(kSeqN(2), kSeqN(10)) >= 0 || seqCmp(kSeqN(3), kSeqN(3)) != 0 {
		t.Fatal("seqCmp must compare numerically")
	}
	if !posLEs(0, kSeqN(1), 5, 0, kSeqN(2), 0) || posLEs(0, kSeqN(2), 0, 0, kSeqN(1), 9) || !posLEs(0, kSeqN(1), 1, 0, kSeqN(1), 2) {
		t.Fatal("posLEs ordering")
	}
	if !posLEs(5, "", 0, 6, "", 0) {
		t.Fatal("posLEs Kafka fallback")
	}
	a, b := noisePartID("kinesis:i1/shardId-000000000000"), noisePartID("kinesis:i1/shardId-000000000001")
	if a == b || a < 1<<30 || b < 1<<30 || a != noisePartID("kinesis:i1/shardId-000000000000") {
		t.Fatalf("part ids: %d %d", a, b)
	}
	if noiseSummaryID("k", 0, kSeqN(1), 0) == noiseSummaryID("k", 0, kSeqN(2), 0) || noiseSummaryID("k", 7, "", 0) != noiseSummaryID("k", 7, "", 0) {
		t.Fatal("summary id must follow the sequence number and stay stable")
	}
	evs := []RawLog{{}, {}}
	stampKinesis(evs, a, kSeqN(4))
	if !evs[1].kOK || evs[1].kIdx != 1 || evs[1].kSeq != kSeqN(4) || evs[1].kPart != a {
		t.Fatalf("stamp: %+v", evs[1])
	}
	none := []RawLog{{}}
	stampKinesis(none, a, "")
	if none[0].kOK {
		t.Fatal("record without sequence number must not be summarized")
	}
}

// Kinesis (and DAS) rows are summarised with the same rules as Kafka: per pattern/minute the first N in full, the rest in a single summary row; the total event count
// (sum(event_count)) stays the same as what was sent; records that are re-read (not checkpointed) are not counted twice.
func TestNoiseSummarizeKinesisClickHouseCountsAndReread(t *testing.T) {
	conn := testutil.ClickHouse(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	for _, ddl := range []string{"ALTER TABLE global_db_activity_logs ADD COLUMN IF NOT EXISTS event_count UInt32 DEFAULT 1",
		"ALTER TABLE global_db_activity_logs ADD COLUMN IF NOT EXISTS additional_info String"} {
		if err := conn.Exec(ctx, ddl); err != nil {
			t.Fatal(err)
		}
	}
	rules := []noiseRule{{ID: 77, DBUser: "das_app", ClientIP: "172.31.74.131", Keep: 4}}
	part := noisePartID("kinesis:test-integ/shardId-000000000001")
	newWorker := func() *IngestionWorker {
		w := &IngestionWorker{chConn: conn, keepSourceReceivedAt: true, sourceOverride: "kinesis:das-test"}
		w.additionalInfo.Store(true)
		w.noise = noiseTestState(rules, nil)
		w.noise.lookup = chNoiseLookup{conn: conn}
		return w
	}
	base := time.Now().UTC().Add(-4 * time.Hour).Truncate(time.Minute).Add(30 * time.Second)
	// 120 Kinesis records, each with 2 events (a DAS record carries several events): a rule user + a user outside the rule.
	var all []RawLog
	for i := 0; i < 120; i++ {
		ts := base.Add(time.Duration(i) * time.Second)
		evs := []RawLog{
			noiseRow(0, 0, ts, "das_app", "172.31.74.131", "qs-das-burst", fmt.Sprintf("SELECT * FROM t_orders WHERE id = %d", i)),
			noiseRow(0, 0, ts, "other_app", "172.31.74.131", "qs-das-burst", fmt.Sprintf("SELECT * FROM t_orders WHERE id = %d", i)),
		}
		for j := range evs {
			evs[j].kOK, evs[j].kOff = false, 0
			evs[j].Source = "kinesis:das-test"
		}
		stampKinesis(evs, part, kSeqN(i))
		all = append(all, evs...)
	}
	cp := func(lo, hi int) []RawLog { out := make([]RawLog, hi-lo); copy(out, all[lo:hi]); return out }
	totals := func() (rows, events, sums uint64) {
		t.Helper()
		if err := conn.QueryRow(ctx, `SELECT count(), sum(event_count), countIf(startsWith(additional_info, '{"qs_summary"'))
			FROM global_db_activity_logs FINAL WHERE source = 'kinesis:das-test'`).Scan(&rows, &events, &sums); err != nil {
			t.Fatal(err)
		}
		return
	}
	// 1) First read: 0..99 checkpointed, 100..239 written but the process stopped before the checkpoint.
	w1 := newWorker()
	b1 := cp(0, 100)
	if err := w1.flushBatch(ctx, b1, nil); err != nil {
		t.Fatal(err)
	}
	w1.noiseCommittedSeq(part, b1[len(b1)-1].kSeq)
	if err := w1.flushBatch(ctx, cp(100, 240), nil); err != nil {
		t.Fatal(err)
	}
	rows, events, sums := totals()
	if events != 240 || sums == 0 || rows >= 240 {
		t.Fatalf("first read: rows=%d events=%d summaries=%d (want 240 events, summaries > 0)", rows, events, sums)
	}
	var full uint64
	_ = conn.QueryRow(ctx, `SELECT count() FROM global_db_activity_logs FINAL WHERE source = 'kinesis:das-test' AND db_user = 'das_app'
		AND NOT startsWith(additional_info, '{"qs_summary"')`).Scan(&full)
	if full > 3*4 { // at most 3 minutes x 4 full rows
		t.Fatalf("more than 4 full rows per minute: %d", full)
	}
	var otherRows uint64
	_ = conn.QueryRow(ctx, `SELECT count() FROM global_db_activity_logs FINAL WHERE source = 'kinesis:das-test' AND db_user = 'other_app'`).Scan(&otherRows)
	if otherRows != 120 {
		t.Fatalf("rows outside the rule must stay full: %d", otherRows)
	}
	t.Logf("first read: %d rows (%d summaries, %d full rule rows) = %d events", rows, sums, full, events)

	// 2) A new shard consumer (new process, empty memory) re-reads from the checkpoint (from 100) with different batch boundaries.
	w2 := newWorker()
	for _, rg := range [][2]int{{100, 170}, {170, 240}} {
		b := cp(rg[0], rg[1])
		if err := w2.flushBatch(ctx, b, nil); err != nil {
			t.Fatal(err)
		}
		w2.noiseCommittedSeq(part, b[len(b)-1].kSeq)
	}
	_ = conn.Exec(ctx, "OPTIMIZE TABLE global_db_activity_logs FINAL")
	rows2, events2, sums2 := totals()
	if events2 != 240 {
		t.Fatalf("after re-read: events=%d (want 240), rows=%d summaries=%d", events2, rows2, sums2)
	}
	t.Logf("after re-read: %d rows (%d summaries) = %d events", rows2, sums2, events2)
}

func TestNoiseEventHubStampUsesOwnPartitionSpace(t *testing.T) {
	evs := []RawLog{{}, {}}
	stampEventHub(evs, "eh-1", kafka.Message{Partition: 0, Offset: 41})
	if !evs[0].kOK || evs[1].kIdx != 1 || evs[0].kOff != 41 || evs[0].kPart < 1<<30 || evs[0].kSeq != "" {
		t.Fatalf("event hub stamp: %+v", evs[0])
	}
	other := []RawLog{{}}
	stampEventHub(other, "eh-2", kafka.Message{Partition: 0, Offset: 41})
	if other[0].kPart == evs[0].kPart {
		t.Fatal("two Event Hubs must not share a summarization partition")
	}
}
