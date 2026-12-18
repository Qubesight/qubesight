// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package guardiumsync

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"
)

// AuditLogger records before/after mutation logs for compliance and traceability.
type AuditLogger struct {
	db       *sql.DB
	provider DBProvider
	dbMu     sync.RWMutex
	mu       sync.RWMutex
	logs     []*AuditRecord
}

func NewAuditLogger() *AuditLogger {
	return NewAuditLoggerWithDB(nil)
}

func NewAuditLoggerWithDB(db *sql.DB) *AuditLogger {
	return &AuditLogger{db: db, logs: make([]*AuditRecord, 0)}
}

func NewAuditLoggerWithProvider(provider DBProvider) *AuditLogger {
	var db *sql.DB
	if provider != nil {
		db = provider.DB()
	}
	return &AuditLogger{db: db, provider: provider, logs: make([]*AuditRecord, 0)}
}

func (l *AuditLogger) getDB() *sql.DB {
	l.dbMu.RLock()
	defer l.dbMu.RUnlock()
	if l.provider != nil {
		return l.provider.DB()
	}
	return l.db
}

func (l *AuditLogger) UpdateDB(newDB *sql.DB) {
	l.dbMu.Lock()
	defer l.dbMu.Unlock()
	l.db = newDB
	if l.provider == nil {
		l.provider = staticDBProvider{db: newDB}
	}
}

// validJSONOrRaw returns valid JSON as it is and invalid text as a {"raw": "<text>"} object.
func validJSONOrRaw(s string) string {
	if json.Valid([]byte(s)) {
		return s
	}
	b, _ := json.Marshal(map[string]string{"raw": s})
	return string(b)
}

func generateAuditID() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return fmt.Sprintf("aud-%s", hex.EncodeToString(b))
}

// Log records a mutation audit event.
func (l *AuditLogger) Log(
	ctx context.Context,
	actor string,
	actorRole string,
	action string,
	targetType TargetType,
	targetID string,
	beforeJSON string,
	afterJSON string,
	status string,
	clientIP string,
) (*AuditRecord, error) {
	record := &AuditRecord{
		ID:         generateAuditID(),
		Actor:      actor,
		ActorRole:  actorRole,
		Action:     action,
		TargetType: targetType,
		TargetID:   targetID,
		BeforeJSON: beforeJSON,
		AfterJSON:  afterJSON,
		Status:     status,
		ClientIP:   clientIP,
		Timestamp:  time.Now().UTC(),
	}

	l.mu.Lock()
	l.logs = append(l.logs, record)
	l.mu.Unlock()

	if db := l.getDB(); db != nil {
		bJSON := record.BeforeJSON
		if bJSON == "" {
			bJSON = "{}"
		}
		aJSON := record.AfterJSON
		if aJSON == "" {
			aJSON = "{}"
		}
		// jsonb columns accept only valid JSON: invalid text (a value built by hand or with missing escaping) is stored as raw text so that it does not silently drop the record.
		bJSON, aJSON = validJSONOrRaw(bJSON), validJSONOrRaw(aJSON)
		if _, err := db.ExecContext(ctx, `
			INSERT INTO guardium_audit_logs (id, actor, actor_role, action, target_type, target_id, before_json, after_json, status, client_ip, created_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7::jsonb, $8::jsonb, $9, $10, $11)
		`, record.ID, record.Actor, record.ActorRole, record.Action, string(record.TargetType), record.TargetID, bJSON, aJSON, record.Status, record.ClientIP, record.Timestamp); err != nil {
			log.Printf("[guardium-audit] could not write the %s record to PostgreSQL: %v", record.Action, err)
		}
	}

	return record, nil
}

// Query returns audit records matching the specified filters.
func (l *AuditLogger) Query(ctx context.Context, targetType TargetType, targetID string, limit int) ([]*AuditRecord, error) {
	if limit <= 0 {
		limit = 50
	}

	l.mu.RLock()
	defer l.mu.RUnlock()

	var result []*AuditRecord
	for i := len(l.logs) - 1; i >= 0 && len(result) < limit; i-- {
		rec := l.logs[i]
		if (targetType == "" || rec.TargetType == targetType) &&
			(targetID == "" || rec.TargetID == targetID) {
			result = append(result, rec)
		}
	}

	if len(result) == 0 {
		if db := l.getDB(); db != nil {
			var whereClauses []string
			var args []interface{}
			argIdx := 1
			if targetType != "" {
				whereClauses = append(whereClauses, fmt.Sprintf("target_type = $%d", argIdx))
				args = append(args, string(targetType))
				argIdx++
			}
			if targetID != "" {
				whereClauses = append(whereClauses, fmt.Sprintf("target_id = $%d", argIdx))
				args = append(args, targetID)
				argIdx++
			}

			whereSQL := ""
			if len(whereClauses) > 0 {
				whereSQL = " WHERE " + strings.Join(whereClauses, " AND ")
			}

			querySQL := fmt.Sprintf(`
				SELECT id, actor, actor_role, action, target_type, target_id, coalesce(before_json::text, '{}'), coalesce(after_json::text, '{}'), status, client_ip, created_at
				FROM guardium_audit_logs%s
				ORDER BY created_at DESC
				LIMIT $%d
			`, whereSQL, argIdx)
			args = append(args, limit)

			rows, err := db.QueryContext(ctx, querySQL, args...)
			if err == nil {
				defer rows.Close()
				for rows.Next() {
					var rec AuditRecord
					var tType, status string
					if rows.Scan(&rec.ID, &rec.Actor, &rec.ActorRole, &rec.Action, &tType, &rec.TargetID, &rec.BeforeJSON, &rec.AfterJSON, &status, &rec.ClientIP, &rec.Timestamp) == nil {
						rec.TargetType = TargetType(tType)
						rec.Status = status
						result = append(result, &rec)
					}
				}
			}
		}
	}

	return result, nil
}
