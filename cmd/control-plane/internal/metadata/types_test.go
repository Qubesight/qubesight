// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package metadata

import (
	"testing"
	"time"
)

func TestSourceTypeValidation(t *testing.T) {
	canonical := []string{
		SourceTypeKinesis,
		SourceTypeEventHub,
		SourceTypeFilebeat,
		SourceTypeGuardiumSNMP,
		SourceTypeGuardiumRestore,
	}

	for _, src := range canonical {
		if !IsValidSourceType(src) {
			t.Errorf("expected canonical source %s to be valid", src)
		}
	}

	invalid := []string{"ebpf", "ktap", "syslog_generic", "unauthorized_cloud", "pubsub"}
	for _, inv := range invalid {
		if IsValidSourceType(inv) {
			t.Errorf("expected unauthorized source %s to be invalid", inv)
		}
	}
}

func TestCanonicalEventEnvelope_IdempotencyAndSignature(t *testing.T) {
	now := time.Date(2026, 9, 14, 12, 0, 0, 0, time.UTC)
	received1 := time.Date(2026, 9, 14, 12, 0, 5, 0, time.UTC)
	received2 := time.Date(2026, 9, 14, 15, 30, 0, 0, time.UTC) // 3.5 hours later replay

	env1 := CanonicalEventEnvelope{
		SourceType:       SourceTypeGuardiumSNMP,
		SourceID:         "snmp-collector-01",
		AssetID:          "ast-pg-prod-01",
		StreamOrTopic:    "leef-feed",
		PartitionOrShard: "0",
		SourceRecordID:   "rec-0019283",
		Timestamp:        now,
		ReceivedAt:       received1,
		DBUser:           "app_user",
		ClientIP:         "10.0.1.50",
		ServerIP:         "10.0.2.100",
		DBName:           "customer_db",
		Action:           "SELECT",
		SQLQuery:         "SELECT * FROM customers WHERE id = 123",
		SessionID:        "sess-98765",
	}
	env1.EnsureEventID()

	// Identical replay at a later time with different ReceivedAt
	env2 := CanonicalEventEnvelope{
		SourceType:       SourceTypeGuardiumSNMP,
		SourceID:         "snmp-collector-01",
		AssetID:          "ast-pg-prod-01",
		StreamOrTopic:    "leef-feed",
		PartitionOrShard: "0",
		SourceRecordID:   "rec-0019283",
		Timestamp:        now,
		ReceivedAt:       received2,
		DBUser:           "app_user",
		ClientIP:         "10.0.1.50",
		ServerIP:         "10.0.2.100",
		DBName:           "customer_db",
		Action:           "SELECT",
		SQLQuery:         "SELECT * FROM customers WHERE id = 123",
		SessionID:        "sess-98765",
	}
	env2.EnsureEventID()

	if env1.SignatureHash != env2.SignatureHash {
		t.Fatalf("expected identical signature hash for replay regardless of ReceivedAt: %s != %s", env1.SignatureHash, env2.SignatureHash)
	}
	if env1.EventID != env2.EventID {
		t.Fatalf("expected identical deterministic event ID for replay: %s != %s", env1.EventID, env2.EventID)
	}
	if env1.ParserVersion != CurrentParserVersion {
		t.Errorf("expected parser version %s, got %s", CurrentParserVersion, env1.ParserVersion)
	}
}

func TestCanonicalEventEnvelope_DelimiterCollisionResistance(t *testing.T) {
	now := time.Date(2026, 9, 14, 12, 0, 0, 0, time.UTC)

	// Case: In pipe-delimited format, "a|b" and "c" collides with "a" and "b|c"
	envA := CanonicalEventEnvelope{
		SourceType: SourceTypeFilebeat,
		SourceID:   "host1",
		AssetID:    "ast-1",
		Timestamp:  now,
		DBUser:     "user|admin",
		ClientIP:   "10.0.0.1",
		ServerIP:   "10.0.0.2",
		DBName:     "db1",
		Action:     "SELECT",
		SQLQuery:   "SELECT 1",
		SessionID:  "s1",
	}
	envA.EnsureEventID()

	envB := CanonicalEventEnvelope{
		SourceType: SourceTypeFilebeat,
		SourceID:   "host1",
		AssetID:    "ast-1",
		Timestamp:  now,
		DBUser:     "user",
		ClientIP:   "admin|10.0.0.1", // Delimiter shift across fields
		ServerIP:   "10.0.0.2",
		DBName:     "db1",
		Action:     "SELECT",
		SQLQuery:   "SELECT 1",
		SessionID:  "s1",
	}
	envB.EnsureEventID()

	if envA.SignatureHash == envB.SignatureHash {
		t.Fatalf("collision detected! Tagged length-prefixed serializer must produce distinct hashes for different field distributions: %s == %s", envA.SignatureHash, envB.SignatureHash)
	}
	if envA.EventID == envB.EventID {
		t.Fatalf("event ID collision detected: %s == %s", envA.EventID, envB.EventID)
	}
}

func TestCanonicalEventEnvelope_SourceCoordinatesSeparation(t *testing.T) {
	now := time.Date(2026, 9, 14, 12, 0, 0, 0, time.UTC)

	base := CanonicalEventEnvelope{
		SourceType:       SourceTypeKinesis,
		SourceID:         "kinesis-rds-01",
		StreamOrTopic:    "cw-rds-stream",
		PartitionOrShard: "shard-000001",
		SourceRecordID:   "seq-99881122",
		Timestamp:        now,
		DBUser:           "app_rw",
		ClientIP:         "10.10.1.5",
		ServerIP:         "10.10.2.20",
		DBName:           "orders",
		Action:           "INSERT",
		SQLQuery:         "INSERT INTO orders VALUES (1)",
		SessionID:        "sess-1",
	}
	base.EnsureEventID()

	// Different shard
	diffShard := base
	diffShard.PartitionOrShard = "shard-000002"
	diffShard.SignatureHash = ""
	diffShard.EventID = ""
	diffShard.EnsureEventID()

	if base.SignatureHash == diffShard.SignatureHash {
		t.Errorf("expected different signature hash for different partition/shard")
	}

	// Different sequence / record id
	diffSeq := base
	diffSeq.SourceRecordID = "seq-99881123"
	diffSeq.SignatureHash = ""
	diffSeq.EventID = ""
	diffSeq.EnsureEventID()

	if base.SignatureHash == diffSeq.SignatureHash {
		t.Errorf("expected different signature hash for different source record id")
	}
}

func TestQuarantinedEvent_HashGeneration(t *testing.T) {
	raw := "MALFORMED_LEEF:1.0|Corrupted|Header|NoDelimiter"
	q := NewQuarantinedEvent(SourceTypeFilebeat, "fb-integration-01", raw, "JSON parse syntax error at byte 14")

	if q.ID == "" {
		t.Errorf("expected non-empty quarantine ID")
	}
	if q.RawHash == "" {
		t.Errorf("expected non-empty RawHash")
	}
	if q.RawPayload != raw {
		t.Errorf("expected RawPayload preserved")
	}
	if q.ParserVersion != CurrentParserVersion {
		t.Errorf("expected parser version %s, got %s", CurrentParserVersion, q.ParserVersion)
	}
}
