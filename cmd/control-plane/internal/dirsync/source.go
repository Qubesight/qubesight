// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package dirsync is the "people from a database" source (2.0.122): it fills the account directory by running a SINGLE read-only SELECT on a customer's database.
// The source record (connection, query, mapping, schedule, last run), the run logic (test, preview, sync), the scheduler and error simplification
// are here; the HTTP endpoints are in internal/api/directory_dbsync.go.
package dirsync

import (
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/qubesight/control-plane/internal/dbscan"
	"github.com/qubesight/control-plane/internal/directory"
)

// Zamanlama kipleri.
const (
	ScheduleOff   = "off"
	ScheduleDaily = "daily"
)

// Run / state values.
const (
	StateOK      = "ok"
	StateFailed  = "failed"
	StateRunning = "running"
)

// Run triggers.
const (
	TriggerManual   = "manual"
	TriggerSchedule = "schedule"
)

// Source is a database source. The password is never returned anywhere.
type Source struct {
	ID            int64                `json:"id"`
	Name          string               `json:"name"`
	Engine        string               `json:"engine"`
	Host          string               `json:"host"`
	Port          int                  `json:"port"`
	Database      string               `json:"database"`
	Username      string               `json:"username"`
	HasPassword   bool                 `json:"has_password"`
	TLSMode       string               `json:"tls_mode"`
	TLSUnprot     bool                 `json:"tls_unprotected"`
	TLSCAPEM      string               `json:"tls_ca_pem"`
	Query         string               `json:"query"`
	Mapping       map[string]string    `json:"mapping"`
	SourceWins    bool                 `json:"source_wins"`
	ScheduleMode  string               `json:"schedule_mode"`
	ScheduleTime  string               `json:"schedule_time"`
	NextRunAt     *time.Time           `json:"next_run_at"`
	LastRunAt     *time.Time           `json:"last_run_at"`
	LastState     string               `json:"last_state"`
	LastError     string               `json:"last_error"`
	LastErrorEN   string               `json:"last_error_en"`
	LastCounts    directory.SyncCounts `json:"last_counts"`
	DirectoryRows int                  `json:"directory_rows"` // this source's rows in the directory
	GoneRows      int                  `json:"gone_rows"`
	CreatedBy     string               `json:"created_by"`
	CreatedAt     time.Time            `json:"created_at"`
	UpdatedBy     string               `json:"updated_by"`
	UpdatedAt     time.Time            `json:"updated_at"`

	passwordEnc string
}

// Redacted gives the record without connection and query detail for roles that have no permission to edit it.
func (s Source) Redacted() Source {
	s.Host, s.Port, s.Database, s.Username, s.Query, s.TLSCAPEM = "", 0, "", "", "", ""
	s.Mapping = map[string]string{}
	s.LastError, s.LastErrorEN = "", ""
	return s
}

// Input is the save / test / preview body (a full draft). If Password is empty the saved password is kept (only if the connection identity has not changed, see ResolveDraft).
type Input struct {
	Name         string            `json:"name"`
	Engine       string            `json:"engine"`
	Host         string            `json:"host"`
	Port         int               `json:"port"`
	Database     string            `json:"database"`
	Username     string            `json:"username"`
	Password     string            `json:"password"`
	TLSMode      string            `json:"tls_mode"`
	TLSCAPEM     string            `json:"tls_ca_pem"`
	Query        string            `json:"query"`
	Mapping      map[string]string `json:"mapping"`
	SourceWins   bool              `json:"source_wins"`
	ScheduleMode string            `json:"schedule_mode"`
	ScheduleTime string            `json:"schedule_time"`
}

// ValidationError is a bilingual validation error.
type ValidationError struct {
	Field string
	TR    string
	EN    string
}

func (e *ValidationError) Error() string { return e.TR }

func verr(field, tr, en string) error { return &ValidationError{Field: field, TR: tr, EN: en} }

var timeRE = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)

// Normalize trims and validates the draft (no network access; address rules with dbscan.CheckTarget). The query goes through directory.ValidateSelect.
// The saved query is the original (trimmed) text; it is also sanitized when it is run.
func (in *Input) Normalize() error {
	in.Name = strings.TrimSpace(in.Name)
	in.Engine = dbscan.Normalize(in.Engine)
	in.Host = strings.TrimSpace(in.Host)
	in.Database = strings.TrimSpace(in.Database)
	in.Username = strings.TrimSpace(in.Username)
	in.Query = strings.TrimSpace(in.Query)
	in.TLSCAPEM = strings.TrimSpace(in.TLSCAPEM)
	in.ScheduleMode = strings.ToLower(strings.TrimSpace(in.ScheduleMode))
	in.ScheduleTime = strings.TrimSpace(in.ScheduleTime)
	if in.Name == "" || utf8.RuneCountInString(in.Name) > 120 || strings.ContainsAny(in.Name, "\r\n\x00") {
		return verr("name", "ad zorunlu (en çok 120 karakter)", "the name is required (120 characters at most)")
	}
	if !dbscan.QuerySupported(in.Engine) {
		return verr("engine", "bu veritabanı motoru için kişi eşitleme desteklenmiyor (PostgreSQL, MySQL, SQL Server, Oracle)", "people sync is not supported for this database engine (PostgreSQL, MySQL, SQL Server, Oracle)")
	}
	if in.Port <= 0 {
		in.Port = dbscan.DefaultPort(in.Engine)
	}
	if err := dbscan.CheckTarget(in.Host, in.Port); err != nil {
		return verr("host", "sunucu adresi kullanılamaz: "+err.Error(), "the server address cannot be used (it must be a host name or IP and a port; unspecified, multicast and link-local addresses are refused)")
	}
	if err := dbscan.CheckService(in.Engine, in.Database); err != nil {
		return verr("database", err.Error(), "the database / service name is not valid")
	}
	if in.Engine == dbscan.Oracle && in.Database == "" {
		return verr("database", "Oracle servis adı zorunlu", "the Oracle service name is required")
	}
	if in.Username == "" || len(in.Username) > 128 {
		return verr("username", "kullanıcı adı zorunlu (en çok 128 karakter)", "the user name is required (128 characters at most)")
	}
	if len(in.Password) > 512 {
		return verr("password", "parola en çok 512 karakter olabilir", "the password can be 512 characters at most")
	}
	if in.TLSMode == "" {
		in.TLSMode = dbscan.DefaultTLS
	}
	switch in.TLSMode {
	case dbscan.TLSDisable, dbscan.TLSPrefer, dbscan.TLSRequire, dbscan.TLSVerify:
	default:
		return verr("tls_mode", "TLS kipi disable, prefer, require ya da verify olmalı", "the TLS mode must be disable, prefer, require or verify")
	}
	if err := dbscan.CheckCAPEM(in.TLSCAPEM); err != nil {
		return verr("tls_ca_pem", "CA sertifikası (PEM) geçersiz", "the CA certificate (PEM) is not valid")
	}
	if _, tr, en, ok := directory.ValidateSelect(in.Query); !ok {
		return verr("query", "sorgu: "+tr, "query: "+en)
	}
	if in.Mapping == nil {
		in.Mapping = map[string]string{}
	}
	clean := map[string]string{}
	for f, c := range in.Mapping {
		c = strings.TrimSpace(c)
		if utf8.RuneCountInString(c) > 128 {
			return verr("mapping", "sütun adı çok uzun", "a column name is too long")
		}
		clean[f] = c
	}
	in.Mapping = clean
	switch in.ScheduleMode {
	case "":
		in.ScheduleMode = ScheduleOff
	case ScheduleOff, ScheduleDaily:
	default:
		return verr("schedule_mode", "zamanlama off ya da daily olmalı", "the schedule must be off or daily")
	}
	if in.ScheduleTime == "" {
		in.ScheduleTime = "03:00"
	}
	if !timeRE.MatchString(in.ScheduleTime) {
		return verr("schedule_time", "saat SS:DD biçiminde olmalı (UTC)", "the time must be HH:MM (UTC)")
	}
	return nil
}

// NextDaily is the first HH:MM (UTC) moment AFTER now.
func NextDaily(now time.Time, hhmm string) time.Time {
	now = now.UTC()
	h, m := 3, 0
	if len(hhmm) == 5 {
		h = int(hhmm[0]-'0')*10 + int(hhmm[1]-'0')
		m = int(hhmm[3]-'0')*10 + int(hhmm[4]-'0')
	}
	t := time.Date(now.Year(), now.Month(), now.Day(), h, m, 0, 0, time.UTC)
	if !t.After(now) {
		t = t.AddDate(0, 0, 1)
	}
	return t
}
