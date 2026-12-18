// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"strconv"
	"testing"

	"github.com/segmentio/kafka-go"
)

func dropsFor(kind, rule string) int64 {
	dropMu.Lock()
	defer dropMu.Unlock()
	var n int64
	for k, v := range dropPending {
		if k.Kind == kind && k.Rule == rule {
			n += v
		}
	}
	return n
}

// Raw-text rule: Vector marks the line with the rule name (qs_raw_ignore); the worker does NOT write it, it counts it by rule name. Whether parsed or unrecognised.
func TestRawIgnoreRuleIsDroppedAndCounted(t *testing.T) {
	_ = takeDrops()
	t.Cleanup(func() { _ = takeDrops() })
	w := &IngestionWorker{filebeatEnabled: true}
	parsed := `{"is_parsed":true,"db_user":"u","client_ip":"10.1.1.1","sql_query":"SELECT 1","received_at":"2026-11-10T18:00:00Z","time":"2026-11-10 18:00:00","qs_raw_ignore":"noisy-device"}`
	unparsed := `{"is_parsed":false,"raw_payload":"<134>junk","qs_raw_ignore":"noisy-device"}`
	batch := w.appendDecoded(nil, kafka.Message{Topic: "raw-db-logs", Value: []byte(parsed)})
	batch = w.appendDecoded(batch, kafka.Message{Topic: "raw-db-logs", Value: []byte(unparsed)})
	if len(batch) != 2 || !batch[0].Ignored || !batch[1].Ignored {
		t.Fatalf("ham metin kuralına uyan satırlar yazılmamalı: %+v", batch)
	}
	if n := dropsFor(DropKindRaw, "noisy-device"); n != 2 {
		t.Fatalf("sayaç = %d, 2 bekleniyordu", n)
	}
	// An unmarked line is not affected.
	clean := `{"is_parsed":true,"db_user":"u","client_ip":"10.1.1.1","sql_query":"SELECT 1","received_at":"2026-11-10T18:00:00Z","time":"2026-11-10 18:00:00"}`
	b := w.appendDecoded(nil, kafka.Message{Topic: "raw-db-logs", Value: []byte(clean)})
	if len(b) != 1 || b[0].Ignored {
		t.Fatalf("işaretsiz satır yazılmalı: %+v", b)
	}
}

// The benchmark's isolated worker applies the raw-text rule but does not write to production's counter.
func TestRawIgnoreIsNotCountedByTheIsolatedWorker(t *testing.T) {
	_ = takeDrops()
	t.Cleanup(func() { _ = takeDrops() })
	w := &IngestionWorker{filebeatEnabled: true, isolated: true}
	b := w.appendDecoded(nil, kafka.Message{Topic: "raw-db-logs", Value: []byte(`{"is_parsed":false,"raw_payload":"x","qs_raw_ignore":"r"}`)})
	if len(b) != 1 || !b[0].Ignored {
		t.Fatalf("%+v", b)
	}
	if n := dropsFor(DropKindRaw, "r"); n != 0 {
		t.Fatalf("yalıtılmış işçi saymamalı: %d", n)
	}
}

// The built-in rule counter is also written to the hourly table; a retry of the same batch does not count a second time.
func TestBuiltinDropIsCountedOncePerRow(t *testing.T) {
	_ = takeDrops()
	t.Cleanup(func() { _ = takeDrops() })
	prev := builtinEnabled.Load()
	t.Cleanup(func() { builtinEnabled.Store(prev) })
	setBuiltinEnabled(t, BuiltinRuleAWSRDSAdmin)
	b := []RawLog{{DbUser: "rdsadmin", ClientHostname: "[local]", Succeeded: "TRUE", awsRDSNative: true}}
	applyBuiltinIngestRules(b)
	applyBuiltinIngestRules(b)
	if n := dropsFor(DropKindBuiltin, BuiltinRuleAWSRDSAdmin); n != 1 {
		t.Fatalf("sayaç = %d, 1 bekleniyordu", n)
	}
}

// The counter accumulated in memory is bounded (if PostgreSQL cannot be written for a long time the oldest hours are dropped).
func TestDropCountersAreBoundedInMemory(t *testing.T) {
	_ = takeDrops()
	t.Cleanup(func() { _ = takeDrops() })
	for i := 0; i < 10050; i++ {
		countDrop(DropKindPolicy, "p #"+strconv.Itoa(i), 1)
	}
	trimDrops()
	dropMu.Lock()
	n := len(dropPending)
	dropMu.Unlock()
	if n > 10000 {
		t.Fatalf("bellekteki sayaç anahtarı %d > 10000", n)
	}
}
