// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package awsdas decodes Amazon RDS / Aurora Database Activity Streams (DAS) Kinesis records.
//
// Every DAS record in Kinesis is a JSON envelope:
//
//	{"type":"DatabaseActivityMonitoringRecords","version":"1.x","databaseActivityEvents":"<base64>","key":"<base64>"}
//
// "key" is a data key encrypted with the customer KMS key chosen when the stream was started; the RDS resource ID must be given to KMS Decrypt
// as the encryption context (Aurora: {"aws:rds:dbc-id": "cluster-..."}, RDS for Oracle/SQL Server: {"aws:rds:db-id": "db-..."}).
// "databaseActivityEvents" is a gzipped JSON encrypted with this key (raw AES keyring, AWS Encryption SDK message format):
//
//	{"type":"DatabaseActivityMonitoringRecord","clusterId":"...","instanceId":"...","databaseActivityEventList":[{...},...]}
//
// Source: the AWS documentation "Processing a database activity stream using the AWS SDK" and "Audit log contents and examples" (Aurora and RDS
// user guides). Since the stream name is always "aws-rds-das-<resource-id>", the context is derived from the stream name.
package awsdas

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/kms"
	"github.com/aws/smithy-go"
)

const (
	RecordsType = "DatabaseActivityMonitoringRecords"
	RecordType  = "DatabaseActivityMonitoringRecord"

	// maxInflated: the upper limit of the inflated event list (gzip bomb protection).
	maxInflated = 64 << 20
)

var recordsTypeMarker = []byte(`"` + RecordsType + `"`)

// LooksLikeRecord cheaply says that the data may be a DAS envelope (the final decision is in ParseEnvelope).
func LooksLikeRecord(data []byte) bool {
	d := bytes.TrimSpace(data)
	return len(d) > 0 && d[0] == '{' && bytes.Contains(d, recordsTypeMarker)
}

// Envelope is the DAS envelope in a Kinesis record.
type Envelope struct {
	Type                   string `json:"type"`
	Version                string `json:"version"`
	DatabaseActivityEvents string `json:"databaseActivityEvents"`
	Key                    string `json:"key"`
}

// ParseEnvelope decodes the record as a DAS envelope. ok=false: the record is not a DAS envelope (it is left to another decoder).
func ParseEnvelope(data []byte) (Envelope, bool, error) {
	if !LooksLikeRecord(data) {
		return Envelope{}, false, nil
	}
	var env Envelope
	if err := json.Unmarshal(bytes.TrimSpace(data), &env); err != nil {
		return Envelope{}, false, nil
	}
	if env.Type != RecordsType {
		return Envelope{}, false, nil
	}
	if env.DatabaseActivityEvents == "" || env.Key == "" {
		return env, true, fmt.Errorf("%w: zarfta databaseActivityEvents ya da key yok", ErrPayload)
	}
	return env, true, nil
}

// EncryptionContextForStream derives the KMS encryption context from the stream name (or its ARN):
// "aws-rds-das-cluster-ABC" -> {"aws:rds:dbc-id":"cluster-ABC"}, "aws-rds-das-db-ABC" -> {"aws:rds:db-id":"db-ABC"}.
func EncryptionContextForStream(stream string) (map[string]string, string, error) {
	s := strings.TrimSpace(stream)
	if i := strings.LastIndex(s, ":stream/"); i >= 0 {
		s = s[i+len(":stream/"):]
	}
	const prefix = "aws-rds-das-"
	if !strings.HasPrefix(s, prefix) {
		return nil, "", fmt.Errorf("akış adı %q DAS biçiminde değil (aws-rds-das-<kaynak-kimliği>); KMS şifreleme bağlamı çıkarılamıyor", stream)
	}
	id := s[len(prefix):]
	switch {
	case strings.HasPrefix(id, "cluster-") && len(id) > len("cluster-"):
		return map[string]string{"aws:rds:dbc-id": id}, id, nil
	case strings.HasPrefix(id, "db-") && len(id) > len("db-"):
		return map[string]string{"aws:rds:db-id": id}, id, nil
	}
	return nil, "", fmt.Errorf("akış adındaki kaynak kimliği %q tanınmadı (cluster-… ya da db-… beklenir)", id)
}

// Batch is a decoded DAS record. The events are generic JSON objects (numbers are json.Number); the field mapping is the caller's job.
type Batch struct {
	Type       string           `json:"type"`
	ClusterID  string           `json:"clusterId"`
	InstanceID string           `json:"instanceId"`
	Events     []map[string]any `json:"-"`
	Version    string           `json:"-"`
	// ClusterName / InstanceName: the RDS identifiers of the resource IDs (DBClusterIdentifier / DBInstanceIdentifier). They are not in the record;
	// the worker resolves them with rds:Describe* ("" = unknown, the ID is written).
	ClusterName  string `json:"-"`
	InstanceName string `json:"-"`
}

// ErrPayload: a permanent error specific to the record (envelope, base64, ESDK, gzip or JSON is corrupt). The record goes to quarantine; the stream does not stop.
var ErrPayload = errors.New("DAS kaydı çözülemedi")

// KMSError: the data key could not be decrypted in KMS.
//   - Blocking=true: a permission/key state/reachability problem (AccessDenied, key disabled or pending deletion, throttling, network).
//     This is a configuration or transient problem: the record is NOT quarantined, the read position is not advanced and once the problem is fixed processing continues from the same
//     records (no data is lost within the Kinesis retention period).
//   - Blocking=false: specific to the record (InvalidCiphertextException...); the record goes to quarantine.
type KMSError struct {
	Code     string
	Blocking bool
	Err      error
}

func (e *KMSError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("KMS Decrypt (%s): %v", e.Code, e.Err)
	}
	return fmt.Sprintf("KMS Decrypt: %v", e.Err)
}

func (e *KMSError) Unwrap() error { return e.Err }

// IsAccessDenied: a KMS permission error (shown to the user as "the role has no kms:Decrypt permission").
func (e *KMSError) IsAccessDenied() bool {
	return e != nil && (e.Code == "AccessDeniedException" || e.Code == "AccessDenied")
}

// kmsPermanentCodes: KMS errors specific to the record. Everything else (unknown codes included) is treated as blocking: waiting does not lose data, unlike quarantining
// by mistake.
var kmsPermanentCodes = map[string]bool{
	"InvalidCiphertextException": true,
	"IncorrectKeyException":      true,
	"InvalidKeyUsageException":   true,
}

func classifyKMSError(err error) *KMSError {
	var ae smithy.APIError
	if errors.As(err, &ae) {
		code := ae.ErrorCode()
		return &KMSError{Code: code, Blocking: !kmsPermanentCodes[code], Err: err}
	}
	var ne net.Error
	if errors.As(err, &ne) {
		return &KMSError{Code: "Network", Blocking: true, Err: err}
	}
	return &KMSError{Blocking: true, Err: err}
}

// KMSAPI is the used part of the KMS client (fake in tests).
type KMSAPI interface {
	Decrypt(ctx context.Context, params *kms.DecryptInput, optFns ...func(*kms.Options)) (*kms.DecryptOutput, error)
}

type cacheEntry struct {
	key     []byte
	expires time.Time
}

// Decryptor decrypts the records of a DAS stream. It is safe for concurrent use (all shards of a stream share it).
// The data keys decrypted from KMS are kept in a bounded, time-limited cache: RDS reuses the same data key in consecutive records;
// calling KMS Decrypt for every record is both slow and billed.
type Decryptor struct {
	kms     KMSAPI
	encCtx  map[string]string
	ttl     time.Duration
	maxKeys int
	now     func() time.Time

	mu    sync.Mutex
	cache map[[32]byte]cacheEntry
	order [][32]byte

	statsMu sync.Mutex
	stats   DecryptStats
}

// DecryptStats: KMS call and cache counters.
type DecryptStats struct {
	KMSCalls  uint64
	CacheHits uint64
}

// NewDecryptor: encCtx is the context returned by EncryptionContextForStream.
func NewDecryptor(k KMSAPI, encCtx map[string]string) *Decryptor {
	return &Decryptor{kms: k, encCtx: encCtx, ttl: 6 * time.Hour, maxKeys: 512, now: time.Now, cache: map[[32]byte]cacheEntry{}}
}

// Stats is a snapshot of the counters.
func (d *Decryptor) Stats() DecryptStats {
	d.statsMu.Lock()
	defer d.statsMu.Unlock()
	return d.stats
}

func (d *Decryptor) dataKey(ctx context.Context, encKey []byte) ([]byte, error) {
	id := sha256.Sum256(encKey)
	now := d.now()
	d.mu.Lock()
	if e, ok := d.cache[id]; ok && now.Before(e.expires) {
		d.mu.Unlock()
		d.statsMu.Lock()
		d.stats.CacheHits++
		d.statsMu.Unlock()
		return e.key, nil
	}
	d.mu.Unlock()

	d.statsMu.Lock()
	d.stats.KMSCalls++
	d.statsMu.Unlock()
	out, err := d.kms.Decrypt(ctx, &kms.DecryptInput{CiphertextBlob: encKey, EncryptionContext: d.encCtx})
	if err != nil {
		return nil, classifyKMSError(err)
	}
	if out == nil || len(out.Plaintext) == 0 {
		return nil, &KMSError{Blocking: false, Err: errors.New("KMS boş düz metin döndürdü")}
	}
	key := append([]byte(nil), out.Plaintext...)

	d.mu.Lock()
	if _, ok := d.cache[id]; !ok {
		d.order = append(d.order, id)
	}
	d.cache[id] = cacheEntry{key: key, expires: now.Add(d.ttl)}
	for len(d.order) > d.maxKeys {
		old := d.order[0]
		d.order = d.order[1:]
		delete(d.cache, old)
	}
	d.mu.Unlock()
	return key, nil
}

// Decode decodes a DAS envelope: KMS (cached) -> ESDK -> gzip -> JSON. The returned error is *KMSError or an error wrapping ErrPayload.
func (d *Decryptor) Decode(ctx context.Context, env Envelope) (*Batch, error) {
	encKey, err := base64.StdEncoding.DecodeString(strings.TrimSpace(env.Key))
	if err != nil {
		return nil, fmt.Errorf("%w: key base64 değil: %v", ErrPayload, err)
	}
	payload, err := base64.StdEncoding.DecodeString(strings.TrimSpace(env.DatabaseActivityEvents))
	if err != nil {
		return nil, fmt.Errorf("%w: databaseActivityEvents base64 değil: %v", ErrPayload, err)
	}
	wrapping, err := d.dataKey(ctx, encKey)
	if err != nil {
		return nil, err
	}
	return DecodePayload(payload, wrapping, env.Version)
}

// DecodePayload opens the encrypted event payload with the key decrypted from KMS (ESDK -> gzip -> JSON).
func DecodePayload(payload, wrappingKey []byte, version string) (*Batch, error) {
	plain, err := DecryptMessage(payload, wrappingKey)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrPayload, err)
	}
	inflated, err := gunzip(plain)
	if err != nil {
		return nil, fmt.Errorf("%w: gzip açılamadı: %v", ErrPayload, err)
	}
	b, err := ParseBatch(inflated)
	if err != nil {
		return nil, err
	}
	b.Version = version
	return b, nil
}

// ParseBatch decodes the opened DatabaseActivityMonitoringRecord JSON (numbers stay json.Number).
func ParseBatch(inflated []byte) (*Batch, error) {
	dec := json.NewDecoder(bytes.NewReader(inflated))
	dec.UseNumber()
	var raw map[string]any
	if err := dec.Decode(&raw); err != nil {
		return nil, fmt.Errorf("%w: olay JSON'u çözülemedi: %v", ErrPayload, err)
	}
	b := &Batch{}
	b.Type, _ = raw["type"].(string)
	b.ClusterID, _ = raw["clusterId"].(string)
	b.InstanceID, _ = raw["instanceId"].(string)
	list, ok := raw["databaseActivityEventList"].([]any)
	if !ok {
		return nil, fmt.Errorf("%w: databaseActivityEventList yok", ErrPayload)
	}
	for _, e := range list {
		m, ok := e.(map[string]any)
		if !ok {
			m = map[string]any{"type": "invalid", "_raw": e}
		}
		b.Events = append(b.Events, m)
	}
	return b, nil
}

func gunzip(b []byte) ([]byte, error) {
	zr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	out, err := io.ReadAll(io.LimitReader(zr, maxInflated+1))
	if err != nil {
		return nil, err
	}
	if len(out) > maxInflated {
		return nil, errors.New("açılmış yük boyut sınırını aşıyor")
	}
	return out, nil
}
