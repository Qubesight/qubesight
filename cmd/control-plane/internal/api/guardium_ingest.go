// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/qubesight/control-plane/internal/chmem"
	"net/http"
	"strings"
	"sync"
	"time"
)

type IngestRecordCandidate struct {
	LogID      string
	Hash       string
	ReceivedAt time.Time
	LogSource  string
	Source     string
	SourceFile string // restore: the archive file the data came from
	// Restore: the archive key that produces log_id (for diagnostics; see archiveKeyText).
	AccessID, OriginalTZ       string // Guardium: GDM_SESSION.ACCESS_ID, ORIGINAL_TIMEZONE
	GID                        string // GDM_SESSION.G_ID: global id of the source Guardium unit
	CollectorID                string
	KeyKind                    byte
	KeyID, KeyTS, KeyCollector int64
	ClientIP                   string
	ServerIP                   string
	SenderIP                   string
	ClientPort                 string
	ServerPort                 string
	ServerType                 string
	DBUser                     string
	DBName                     string
	ServiceName                string
	SourceProg                 string
	OSUser                     string
	ClientHostname             string
	UIDChain                   string
	SessionID                  string
	SessionStart               string
	SessionEnd                 string
	SessionIgnored             string
	Time                       string
	TimeMills                  string
	SQLTimestamp               time.Time
	SQLQuery                   string
	Verb                       string
	SignatureVerb              string // Restore's historical signature only; display uses Verb.
	Objects                    string
	Succeeded                  string
	LoginSucceeded             string // GDM_SESSION.LOGIN_SUCCEEDED value of the session (separate from the SQL's Succeeded)
	RuleDesc                   string
	RequestType                string
	RawPayload                 string

	// Full Guardium archive / network / performance parameters
	SessionStartMills  string
	ProcessID          string
	CompressedUIDChain string
	DBProtocol         string
	DBProtocolVersion  string
	NetworkProtocol    string
	ServerHostname     string
	ClientMAC          string
	AnalyzedClientIP   string
	ResponseTime       string
	RecordsAffected    string
	ResponseLength     string
	ReturnedDataCount  string
	BindVarVal         string
	AppUserName        string
	ObjectType         string
	ConstructID        string
	// FieldOrigin: derived fields ("sqlmatch:construct_id"; the field_origin column, guardium_session_fields.go).
	FieldOrigin string
}

type CachedSessionInfo struct {
	// SessionTimestamp, GDM_SESSION.TIMESTAMP: the creation time of the session.
	// If SESSION_START is empty/epoch it is the only reliable source of the event time.
	SessionTimestamp   string
	ClientIP           string
	ServerIP           string
	SenderIP           string
	ClientPort         string
	ServerPort         string
	ServerType         string
	DBUser             string
	DBName             string
	ServiceName        string
	SourceProgram      string
	OSUser             string
	ClientHostname     string
	UIDChain           string
	SessionStart       string
	SessionEnd         string
	SessionIgnored     string
	LoginSucceeded     string
	SessionStartMills  string
	ProcessID          string
	CompressedUIDChain string
	DBProtocol         string
	DBProtocolVersion  string
	NetworkProtocol    string
	ServerHostname     string
	ClientMAC          string
	AnalyzedClientIP   string
}

var (
	sessionMetaCacheLock sync.RWMutex
	sessionMetaCache     = make(map[string]*CachedSessionInfo) // key: colIP + ":" + sid
)

func cacheSessionInfo(colIP, sid string, info *CachedSessionInfo) {
	if sid == "" || info == nil {
		return
	}
	sessionMetaCacheLock.Lock()
	defer sessionMetaCacheLock.Unlock()
	if len(sessionMetaCache) > 100000 {
		for k := range sessionMetaCache {
			delete(sessionMetaCache, k)
			if len(sessionMetaCache) <= 50000 {
				break
			}
		}
	}
	sessionMetaCache[colIP+":"+sid] = info
}

func getCachedSessionInfo(colIP, sid string) *CachedSessionInfo {
	if sid == "" {
		return nil
	}
	sessionMetaCacheLock.RLock()
	defer sessionMetaCacheLock.RUnlock()
	return sessionMetaCache[colIP+":"+sid]
}

func parseGuardiumTimestamp(s string) time.Time {
	s = strings.TrimSpace(s)
	if s == "" || strings.HasPrefix(s, "1970") || strings.HasPrefix(s, "0001") {
		return time.Unix(0, 0)
	}
	formats := []string{
		"2006-01-02 15:04:05.999999999",
		"2006-01-02 15:04:05.000",
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05.999999999Z07:00",
		"2006-01-02T15:04:05Z",
		"2006-01-02T15:04:05",
		"2006-01-02",
		"01/02/2006 15:04:05",
		"02-01-2006 15:04:05",
		time.RFC3339,
		time.RFC3339Nano,
	}
	for _, f := range formats {
		if t, err := time.Parse(f, s); err == nil {
			return t
		}
	}
	return time.Unix(0, 0)
}

func extractSQLTimestamp(q map[string]interface{}, fallbackSessionStart string) (string, string, time.Time) {
	possibleKeys := []string{
		"Timestamp",
		"timestamp",
		"SQL Timestamp",
		"Sql Timestamp",
		"Time",
		"time",
		"Date / Time",
		"Period Start",
	}
	var rawStr string
	if q != nil {
		for _, k := range possibleKeys {
			if val, ok := q[k]; ok && val != nil {
				if s, isStr := val.(string); isStr && strings.TrimSpace(s) != "" {
					rawStr = strings.TrimSpace(s)
					break
				}
			}
		}
	}

	if rawStr == "" && fallbackSessionStart != "" {
		rawStr = strings.TrimSpace(fallbackSessionStart)
	}

	if rawStr == "" {
		return "", "", time.Unix(0, 0)
	}

	t := parseGuardiumTimestamp(rawStr)
	mills := ""
	if !t.IsZero() && t.Unix() > 0 {
		mills = fmt.Sprintf("%d", t.UnixMilli())
	}
	return rawStr, mills, t
}

// GuardiumSignature carries the fields that form the record signature (the dedup identity):
// all 23 Guardium parameters of the "Qubesight Report" + the record type.
// It deliberately does NOT include collector/log_source: if the same log comes
// from a different device/collector (restore or live) the second copy is deduplicated; the real source
// is carried as metadata in the global_db_activity_logs.source column.
type GuardiumSignature struct {
	// Ortak anahtar (join key)
	SessionID string
	// From Full SQL (7)
	Time, FullSQL, Verb, Objects, Succeeded, RuleDesc, SQLTimestampMills string
	// From Sessions (15)
	ClientIP, DBUser, DBName, SessionStart, SessionEnd, ServerIP, SenderIP,
	ServiceName, SourceProgram, OSUser, ClientHostname, SessionIgnored,
	UIDChain, ClientPort, ServerPort string
	// Structural (not a Guardium parameter, the delimiter of the record identity)
	RequestType string
	// Ordinal is the n-th repeat of exactly the same signature in the same file (0 = first, not added to the signature).
	Ordinal int
}

// computeGuardiumLogSignature joins all 23 Guardium parameters with "|"
// and takes SHA-256. The returned hashHex is the signature itself (written to the row
// as the signature_hash column); logID is the UUID-like representation of the first 16
// bytes of the same digest (guardium_ingest_hashes dedup uses it).
func computeGuardiumLogSignature(s GuardiumSignature) (string, string) {
	sig := fmt.Sprintf("%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s",
		s.SessionID,
		s.Time, s.FullSQL, s.Verb, s.Objects, s.Succeeded, s.RuleDesc, s.SQLTimestampMills,
		s.ClientIP, s.DBUser, s.DBName, s.SessionStart, s.SessionEnd, s.ServerIP, s.SenderIP,
		s.ServiceName, s.SourceProgram, s.OSUser, s.ClientHostname, s.SessionIgnored,
		s.UIDChain, s.ClientPort, s.ServerPort,
		s.RequestType)
	if s.Ordinal > 0 {
		sig += fmt.Sprintf("|#%d", s.Ordinal)
	}

	sum := sha256.Sum256([]byte(sig))
	hashHex := hex.EncodeToString(sum[:])

	logID := fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		binary.BigEndian.Uint32(sum[0:4]),
		binary.BigEndian.Uint16(sum[4:6]),
		binary.BigEndian.Uint16(sum[6:8]),
		binary.BigEndian.Uint16(sum[8:10]),
		sum[10:16],
	)
	return hashHex, logID
}

// getExistingLogIDs returns which of the candidates already exist in the main table. No separate
// hash table is kept: since the sort key is (sql_timestamp, log_id) the query is limited to the candidate
// time range and touches only the relevant partitions/granules.
func (gm *GuardiumManager) getExistingLogIDs(ctx context.Context, candidates []IngestRecordCandidate) (map[string]bool, error) {
	existing := make(map[string]bool)
	if len(candidates) == 0 {
		return existing, nil
	}
	minTs, maxTs := time.Unix(1<<62-1, 0), time.Unix(0, 0)
	ids := make([]string, 0, len(candidates))
	for i := range candidates {
		ts := candidates[i].SQLTimestamp
		if ts.IsZero() || ts.Before(time.Unix(0, 0)) {
			ts = time.Unix(0, 0)
		}
		if ts.Before(minTs) {
			minTs = ts
		}
		if ts.After(maxTs) {
			maxTs = ts
		}
		ids = append(ids, candidates[i].LogID)
	}
	lookupCtx := chmem.WithSettings(ctx, clickhouse.Settings{
		"max_query_size":            16 << 20,
		"max_ast_elements":          1000000,
		"max_expanded_ast_elements": 1000000,
	})
	const chunkSize = 20000
	for i := 0; i < len(ids); i += chunkSize {
		end := i + chunkSize
		if end > len(ids) {
			end = len(ids)
		}
		rows, err := gm.Repo.Conn.Query(lookupCtx,
			"SELECT toString(log_id) FROM global_db_activity_logs WHERE sql_timestamp BETWEEN ? AND ? AND log_id IN (?)",
			minTs.Add(-time.Second), maxTs.Add(time.Second), ids[i:end])
		if err != nil {
			return existing, err
		}
		for rows.Next() {
			var id string
			if scanErr := rows.Scan(&id); scanErr == nil && id != "" {
				existing[id] = true
			}
		}
		rows.Close()
	}
	return existing, nil
}

// getLiveHashesNeedingEnrichment finds in ClickHouse the log_ids that were previously written by Live Ingest with 26 columns
// or whose performance/protocol columns are still empty.
// Restore enriches these records with the full 79 columns from the archive.
// The primary key (log_id) is used directly, FINAL is not used (600x faster).
func (gm *GuardiumManager) getLiveHashesNeedingEnrichment(ctx context.Context, hashes []string) (map[string]bool, error) {
	liveEnrichMap := make(map[string]bool)
	if len(hashes) == 0 {
		return liveEnrichMap, nil
	}

	chunkSize := 3000
	for i := 0; i < len(hashes); i += chunkSize {
		end := i + chunkSize
		if end > len(hashes) {
			end = len(hashes)
		}
		chunk := hashes[i:end]

		rows, err := gm.Repo.Conn.Query(ctx, `
			SELECT toString(log_id)
			FROM global_db_activity_logs
			WHERE log_id IN (?) 
			  AND (source LIKE 'live:%' OR source LIKE 'backfill:%' OR (response_time = '' AND db_protocol = ''))
		`, chunk)
		if err != nil {
			return liveEnrichMap, err
		}
		for rows.Next() {
			var id string
			if scanErr := rows.Scan(&id); scanErr == nil && id != "" {
				liveEnrichMap[id] = true
			}
		}
		rows.Close()
	}
	return liveEnrichMap, nil
}

// Retired endpoint: old clients must not silently change ingestion behavior.
func (gm *GuardiumManager) IngestModeHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusGone)
	json.NewEncoder(w).Encode(map[string]string{"error": "system_mode_removed", "message": "Canlı kaynaklar ve arşiv işleri bağımsız çalışır. Kaynak ayarlarını kullanın.",
		"message_en": "Live sources and archive jobs run independently. Use the source settings."})
}

// chSettingsCtx raises the ClickHouse query limits for large IN lists.
func chSettingsCtx(ctx context.Context) context.Context {
	return chmem.WithSettings(ctx, clickhouse.Settings{
		"max_query_size":            64 << 20,
		"max_ast_elements":          5000000,
		"max_expanded_ast_elements": 5000000,
	})
}
