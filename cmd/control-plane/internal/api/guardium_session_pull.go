// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"

	"strings"
	"time"
)

// Pulling Guardium session information read-only from the REST API (2.0.101).
//
// Why: on some installations Guardium's daily archive exports GDM_SESSION empty (see guardium_session_fields.go). The session record
// lives in Guardium's live database; the product reads it per collector with Guardium's own report API (POST /restAPI/online_report, same OAuth token
// as the health collector) and writes it to the guardium_sessions table. The session fields of archive rows (Session Start/End, DB Name, OS User,
// Source Program, Service Name, Server Type, Client Host, Login Succeeded) are completed from here (one of the backfillEnrichment sources).
// Nothing is changed in Guardium; the report is a session report the user defined in Guardium (docs/plans/GUARDIUM_SESSION_PULL.md).
//
// Setting: system_settings 'guardium_session_pull' (JSON). Off by default.

const (
	settingGuardiumSessionPull = "guardium_session_pull"
	// lockGuardiumSessions: the session pull round is single in the cluster (so the same window is not requested on two copies).
	lockGuardiumSessions int64 = 0x5153475353531313 // "QSGSSS"

	guardiumSessionPullFetchSize = 2000
	guardiumSessionPullMaxPages  = 500
	guardiumSessionPullCallTO    = 60 * time.Second
	guardiumSessionPullTurnTO    = 20 * time.Minute
	guardiumSessionPullWindow    = 24 * time.Hour
)

// guardiumSessionPullConfig is the user's setting.
type guardiumSessionPullConfig struct {
	Enabled bool `json:"enabled"`
	// ReportName: the session report defined in Guardium (Access Tracking domain, Session entity).
	ReportName string `json:"report_name"`
	// Collectors: collector host names to query as REMOTE_SOURCE; if empty, the devices that come from the archive (restore:<device>).
	Collectors []string `json:"collectors"`
	// BackfillDays: how many days to go back in the first round (Guardium keeps sessions long; execution records ~60 days).
	BackfillDays    int `json:"backfill_days"`
	IntervalMinutes int `json:"interval_minutes"`
}

func (c guardiumSessionPullConfig) normalized() guardiumSessionPullConfig {
	c.ReportName = strings.TrimSpace(c.ReportName)
	if c.ReportName == "" {
		c.ReportName = "QubeSight Session Details"
	}
	if c.BackfillDays <= 0 {
		c.BackfillDays = 60
	}
	if c.BackfillDays > 3650 {
		c.BackfillDays = 3650
	}
	if c.IntervalMinutes <= 0 {
		c.IntervalMinutes = 60
	}
	if c.IntervalMinutes < 10 {
		c.IntervalMinutes = 10
	}
	out := make([]string, 0, len(c.Collectors))
	seen := map[string]bool{}
	for _, h := range c.Collectors {
		h = strings.TrimSpace(h)
		if h != "" && !seen[strings.ToLower(h)] {
			seen[strings.ToLower(h)] = true
			out = append(out, h)
		}
	}
	c.Collectors = out
	return c
}

var guardiumSessionDDL = []string{
	`CREATE TABLE IF NOT EXISTS guardium_sessions (
		collector String, session_id String, session_start String, session_end String,
		client_ip String, server_ip String, sender_ip String, client_port String, server_port String,
		db_user String, os_user String, source_program String, service_name String, server_type String,
		client_hostname String, server_hostname String, db_name String, login_succeeded LowCardinality(String),
		cm_ip String, pulled_at DateTime64(3, 'UTC')
	) ENGINE = ReplacingMergeTree(pulled_at) ORDER BY (collector, session_id, session_start)`,
	`CREATE TABLE IF NOT EXISTS guardium_session_pull_cursor (
		cm_ip String, collector String, next_from DateTime64(3, 'UTC'), rows UInt64, error String, updated_at DateTime64(3, 'UTC')
	) ENGINE = ReplacingMergeTree(updated_at) ORDER BY (cm_ip, collector)`,
}

func (gm *GuardiumManager) ensureGuardiumSessionTables(ctx context.Context) error {
	for _, ddl := range guardiumSessionDDL {
		if err := gm.Repo.Conn.Exec(ctx, ddl); err != nil {
			return fmt.Errorf("Guardium oturum tabloları oluşturulamadı: %w", err)
		}
	}
	return nil
}

func (gm *GuardiumManager) loadSessionPullConfig(ctx context.Context) (guardiumSessionPullConfig, error) {
	var c guardiumSessionPullConfig
	db := gm.getDB()
	if db == nil {
		return c.normalized(), nil
	}
	var raw []byte
	err := db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE key = $1`, settingGuardiumSessionPull).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return c.normalized(), nil
	}
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		return c, err
	}
	return c.normalized(), nil
}

// guardiumSessionRow is a session read from a report row.
type guardiumSessionRow struct {
	SessionID, SessionStart, SessionEnd, ClientIP, ServerIP, SenderIP, ClientPort, ServerPort                      string
	DBUser, OSUser, SourceProgram, ServiceName, ServerType, ClientHostname, ServerHostname, DBName, LoginSucceeded string
}

// reportCaller is the function that makes the report request (a fake Guardium in tests).
type reportCaller func(ctx context.Context, address, token, endpoint, method string, body []byte) ([]byte, int, error)

// pulledSessionFacts returns the enrichment information from the pulled sessions for the given session numbers. If the same number maps to more than one
// session (number reuse), all are returned; the selection is made by event time (enrichWindowMatches).
func (gm *GuardiumManager) pulledSessionFacts(ctx context.Context, sids []string) map[string][]*enrichFields {
	out := map[string][]*enrichFields{}
	if len(sids) == 0 || !gm.mirrorTableExists(ctx, "guardium_sessions") {
		return out
	}
	rows, err := gm.Repo.Conn.Query(ctx, `SELECT collector, session_id, session_start, session_end, client_ip, server_ip, sender_ip, client_port, server_port,
		db_user, os_user, source_program, service_name, server_type, client_hostname, server_hostname, db_name, login_succeeded
		FROM guardium_sessions FINAL WHERE session_id IN (?)`, sids)
	if err != nil {
		log.Printf("[backfill] could not read the pulled sessions: %v", err)
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var coll, sid string
		f := &enrichFields{}
		if err := rows.Scan(&coll, &sid, &f.sessionStart, &f.sessionEnd, &f.clientIP, &f.serverIP, &f.senderIP, &f.clientPort, &f.serverPort,
			&f.dbUser, &f.osUser, &f.sourceProg, &f.serviceName, &f.serverType, &f.clientHostname, &f.serverHostname, &f.dbName, &f.loginSucceeded); err != nil {
			continue
		}
		f.collector = coll
		out[sid] = append(out[sid], f)
	}
	return out
}

// pickPulledSession selects the single session that covers the event time and comes from the same device; nil if there are several candidates or none.
func pickPulledSession(cands []*enrichFields, at time.Time, device string) *enrichFields {
	var hit *enrichFields
	for _, f := range cands {
		if device != "" && f.collector != "" && !strings.EqualFold(f.collector, device) {
			continue
		}
		if !enrichWindowMatches(at, f.sessionStart, f.sessionEnd) {
			continue
		}
		if hit != nil {
			return nil
		}
		hit = f
	}
	return hit
}

// ---- API ----

// sessionRowFromReport converts a Guardium report row (column names may vary by report: aliases) to a session. false if there is no session number.
func sessionRowFromReport(r guardiumReportRow) (guardiumSessionRow, bool) {
	s := guardiumSessionRow{
		SessionID:      r.get("Session Id", "Session ID", "SESSION_ID", "Global ID"),
		SessionStart:   r.get("Session Start", "SESSION_START", "Session Start Time"),
		SessionEnd:     r.get("Session End", "SESSION_END", "Session End Time"),
		ClientIP:       r.get("Client IP", "CLIENT_IP"),
		ServerIP:       r.get("Server IP", "SERVER_IP"),
		SenderIP:       r.get("Sender IP", "SENDER_IP"),
		ClientPort:     r.get("Client Port", "CLIENT_PORT"),
		ServerPort:     r.get("Server Port", "SERVER_PORT"),
		DBUser:         r.get("DB User Name", "DB User", "DB_USER"),
		OSUser:         r.get("OS User", "OS_USER"),
		SourceProgram:  r.get("Source Program", "SOURCE_PROGRAM"),
		ServiceName:    r.get("Service Name", "SERVICE_NAME"),
		ServerType:     r.get("Server Type", "SERVER_TYPE"),
		ClientHostname: r.get("Client Host Name", "Client Hostname", "CLIENT_HOSTNAME"),
		ServerHostname: r.get("Server Host Name", "Server Hostname", "SERVER_HOSTNAME"),
		DBName:         r.get("Database Name", "DB Name", "DB_NAME"),
		LoginSucceeded: r.get("Login Succeeded", "LOGIN_SUCCEEDED"),
	}
	s.LoginSucceeded = normalizeLoginFlag(s.LoginSucceeded)
	return s, strings.TrimSpace(s.SessionID) != ""
}

// normalizeLoginFlag converts the value in the report (1/0, true/false, Yes/No) to TRUE/FALSE.
func normalizeLoginFlag(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "":
		return ""
	case "0", "false", "no", "n", "failed":
		return "FALSE"
	default:
		return "TRUE"
	}
}
