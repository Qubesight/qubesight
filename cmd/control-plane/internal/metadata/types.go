// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package metadata

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"hash"
	"strings"
	"time"

	"github.com/google/uuid"
)

// The 5 canonical data source types allowed in the Qubesight architecture
const (
	SourceTypeKinesis         = "kinesis"
	SourceTypeEventHub        = "eventhub"
	SourceTypeFilebeat        = "filebeat"
	SourceTypeGuardiumSNMP    = "guardium_snmp"
	SourceTypeGuardiumRestore = "guardium_restore"

	CurrentParserVersion = "v1.0.0"
)

// ValidSourceTypes is the set of allowed canonical source types.
var ValidSourceTypes = map[string]struct{}{
	SourceTypeKinesis:         {},
	SourceTypeEventHub:        {},
	SourceTypeFilebeat:        {},
	SourceTypeGuardiumSNMP:    {},
	SourceTypeGuardiumRestore: {},
}

// IsValidSourceType checks whether the given source type is in the canonical list.
func IsValidSourceType(st string) bool {
	_, ok := ValidSourceTypes[strings.ToLower(strings.TrimSpace(st))]
	return ok
}

// Asset represents a monitored or audited database asset.
type Asset struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	SourceType  string    `json:"source_type"` // kinesis, eventhub, filebeat, guardium_snmp, guardium_restore
	SourceID    string    `json:"source_id"`   // ID of the related integration
	Engine      string    `json:"engine"`      // postgresql, mysql, oracle, mssql, mongodb, couchbase, vb.
	Host        string    `json:"host"`
	Port        int       `json:"port"`
	DBName      string    `json:"db_name"`
	Environment string    `json:"environment"` // production, staging, development, qa
	Tags        []string  `json:"tags"`
	Status      string    `json:"status"` // active, degraded, inactive
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// AssetFilter defines the criteria for searching and listing assets.
type AssetFilter struct {
	SourceType  string `json:"source_type,omitempty"`
	SourceID    string `json:"source_id,omitempty"`
	Engine      string `json:"engine,omitempty"`
	Environment string `json:"environment,omitempty"`
	Status      string `json:"status,omitempty"`
	Search      string `json:"search,omitempty"`
	Limit       int    `json:"limit,omitempty"`
	Offset      int    `json:"offset,omitempty"`
}

// CanonicalEventEnvelope is the common envelope into which all events from the 5 sources are normalized.
type CanonicalEventEnvelope struct {
	EventID          string    `json:"event_id"`
	SignatureHash    string    `json:"signature_hash"`
	SourceType       string    `json:"source_type"`
	SourceID         string    `json:"source_id"`
	AssetID          string    `json:"asset_id"`
	SourceRecordID   string    `json:"source_record_id,omitempty"`
	StreamOrTopic    string    `json:"stream_or_topic,omitempty"`
	PartitionOrShard string    `json:"partition_or_shard,omitempty"`
	ParserVersion    string    `json:"parser_version"`
	Timestamp        time.Time `json:"timestamp"`
	ReceivedAt       time.Time `json:"received_at"`
	DBUser           string    `json:"db_user"`
	ClientIP         string    `json:"client_ip"`
	ClientPort       int       `json:"client_port"`
	ClientHostname   string    `json:"client_hostname"`
	ServerIP         string    `json:"server_ip"`
	ServerPort       int       `json:"server_port"`
	ServerHostname   string    `json:"server_hostname"`
	ServiceName      string    `json:"service_name"`
	DBName           string    `json:"db_name"`
	Action           string    `json:"action"` // SELECT, INSERT, UPDATE, DELETE, vb.
	SQLQuery         string    `json:"sql_query"`
	RowsAffected     uint64    `json:"rows_affected"`
	ErrorCode        string    `json:"error_code"`
	ErrorMessage     string    `json:"error_message"`
	SessionID        string    `json:"session_id"`
	RawPayloadRef    string    `json:"raw_payload_ref"` // Hash or quarantine pointer
}

func writeTaggedField(h hash.Hash, tag byte, val string) {
	var lenBuf [4]byte
	h.Write([]byte{tag})
	binary.BigEndian.PutUint32(lenBuf[:], uint32(len(val)))
	h.Write(lenBuf[:])
	if len(val) > 0 {
		h.Write([]byte(val))
	}
}

func writeTaggedTime(h hash.Hash, tag byte, t time.Time) {
	var buf [13]byte
	buf[0] = tag
	binary.BigEndian.PutUint32(buf[1:5], 8)
	binary.BigEndian.PutUint64(buf[5:13], uint64(t.UTC().UnixNano()))
	h.Write(buf[:])
}

// ComputeSignatureHash computes a deterministic SHA-256 hash from the canonical fields.
// To prevent delimiter collisions, a tagged
// and length-prefixed binary serialization is used.
// If the same event is sent again (replay), the Timestamp stays the same
// (since ReceivedAt is excluded), so the same signature is produced (idempotency).
func (e *CanonicalEventEnvelope) ComputeSignatureHash() string {
	h := sha256.New()
	writeTaggedField(h, 1, strings.ToLower(strings.TrimSpace(e.SourceType)))
	writeTaggedField(h, 2, strings.TrimSpace(e.SourceID))
	writeTaggedField(h, 3, strings.TrimSpace(e.AssetID))
	writeTaggedField(h, 4, strings.TrimSpace(e.StreamOrTopic))
	writeTaggedField(h, 5, strings.TrimSpace(e.PartitionOrShard))
	writeTaggedField(h, 6, strings.TrimSpace(e.SourceRecordID))
	writeTaggedTime(h, 7, e.Timestamp)
	writeTaggedField(h, 8, strings.TrimSpace(e.DBUser))
	writeTaggedField(h, 9, strings.TrimSpace(e.ClientIP))
	writeTaggedField(h, 10, strings.TrimSpace(e.ServerIP))
	writeTaggedField(h, 11, strings.TrimSpace(e.DBName))
	writeTaggedField(h, 12, strings.ToUpper(strings.TrimSpace(e.Action)))
	writeTaggedField(h, 13, strings.TrimSpace(e.SQLQuery))
	writeTaggedField(h, 14, strings.TrimSpace(e.SessionID))
	return hex.EncodeToString(h.Sum(nil))
}

// EnsureEventID ensures the signature and UUID fields are consistent.
func (e *CanonicalEventEnvelope) EnsureEventID() {
	if e.SignatureHash == "" {
		e.SignatureHash = e.ComputeSignatureHash()
	}
	if e.EventID == "" {
		// Deterministic UUID v5 is derived from signature_hash
		ns := uuid.MustParse("a1b2c3d4-e5f6-4a5b-8c9d-0e1f2a3b4c5d")
		e.EventID = uuid.NewSHA1(ns, []byte(e.SignatureHash)).String()
	}
	if e.ParserVersion == "" {
		e.ParserVersion = CurrentParserVersion
	}
	if e.ReceivedAt.IsZero() {
		e.ReceivedAt = time.Now().UTC()
	}
}

// Checkpoint is the offset position for stream sources (Kinesis, Event Hub, Kafka) and restore jobs.
type Checkpoint struct {
	SourceID         string    `json:"source_id"`
	StreamOrTopic    string    `json:"stream_or_topic"`
	PartitionOrShard string    `json:"partition_or_shard"`
	SequenceNumber   string    `json:"sequence_number"`
	Offset           int64     `json:"offset"`
	ConsumerID       string    `json:"consumer_id"`
	UpdatedAt        time.Time `json:"updated_at"`
}

// QuarantinedEvent is raw data that has a parse or contract error.
type QuarantinedEvent struct {
	ID            string    `json:"id"`
	SourceType    string    `json:"source_type"`
	SourceID      string    `json:"source_id"`
	RawPayload    string    `json:"raw_payload"`
	RawHash       string    `json:"raw_hash"`
	ErrorDetail   string    `json:"error_detail"`
	ParserVersion string    `json:"parser_version"`
	CreatedAt     time.Time `json:"created_at"`
}

// NewQuarantinedEvent creates a new quarantine record by taking a SHA-256 hash from the raw payload.
func NewQuarantinedEvent(sourceType, sourceID, rawPayload, errorDetail string) *QuarantinedEvent {
	h := sha256.Sum256([]byte(rawPayload))
	rawHash := hex.EncodeToString(h[:])
	return &QuarantinedEvent{
		ID:            uuid.NewString(),
		SourceType:    sourceType,
		SourceID:      sourceID,
		RawPayload:    rawPayload,
		RawHash:       rawHash,
		ErrorDetail:   errorDetail,
		ParserVersion: CurrentParserVersion,
		CreatedAt:     time.Now().UTC(),
	}
}

// StoredLicense is the active or archived license record stored in the database.
type StoredLicense struct {
	LicenseID  string    `json:"license_id"`
	CustomerID string    `json:"customer_id"`
	Edition    string    `json:"edition"`
	RawToken   string    `json:"raw_token"`
	ClaimsJSON string    `json:"claims_json"`
	IsActive   bool      `json:"is_active"`
	IssuedAt   time.Time `json:"issued_at"`
	NotBefore  time.Time `json:"not_before"`
	ExpiresAt  time.Time `json:"expires_at"`
	CreatedAt  time.Time `json:"created_at"`
}

// LicenseAuditEntry is the audit log that tracks license status changes.
type LicenseAuditEntry struct {
	ID        string    `json:"id"`
	LicenseID string    `json:"license_id"`
	Action    string    `json:"action"` // upload, activate, expire, reject
	Actor     string    `json:"actor"`
	Details   string    `json:"details"`
	CreatedAt time.Time `json:"created_at"`
}

// MarketplaceMeteringRecord tracks database usage events submitted or queued for cloud marketplace billing.
type MarketplaceMeteringRecord struct {
	RecordID        string     `json:"record_id"`
	Provider        string     `json:"provider"`
	SubscriptionID  string     `json:"subscription_id"`
	Dimension       string     `json:"dimension"`
	Quantity        int        `json:"quantity"`
	RecordTimestamp time.Time  `json:"record_timestamp"`
	Delivered       bool       `json:"delivered"`
	DeliveredAt     *time.Time `json:"delivered_at,omitempty"`
	Attempts        int        `json:"attempts"`
	LastError       string     `json:"last_error,omitempty"`
	CreatedAt       time.Time  `json:"created_at"`
}
