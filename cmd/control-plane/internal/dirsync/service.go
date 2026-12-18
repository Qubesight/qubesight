// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package dirsync

import (
	"context"
	"errors"
	"log"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/dbscan"
	"github.com/qubesight/control-plane/internal/directory"
)

// Row counts of the preview table.
const (
	PreviewRows   = 20
	PreviewErrors = 20
)

// QueryFunc and OpenFunc can be replaced in tests (default: dbscan.RunQuery / dbscan.TestOpen).
type (
	QueryFunc func(ctx context.Context, p dbscan.Params, req dbscan.QueryRequest) (dbscan.QueryResult, error)
	OpenFunc  func(ctx context.Context, p dbscan.Params) (string, error)
)

// AuditFunc writes an operation to the audit record (may be nil).
type AuditFunc func(ctx context.Context, actor, action string, target int64, ok bool, details map[string]any)

// Service is the run logic of the sources.
type Service struct {
	Store *Store
	Dir   *directory.Store
	Query QueryFunc
	Open  OpenFunc
	Now   func() time.Time
	Audit AuditFunc
	// If Enabled returns false the scheduler does not run (feature off); if nil it is on.
	Enabled func() bool
	Logf    func(format string, args ...any)
	// ExistingFn gives the active entries in the directory (if nil Dir.Existing); it can be replaced in tests for a preview without a database.
	ExistingFn func(ctx context.Context) (map[string]directory.Account, error)
}

// New, hizmeti kurar.
func New(store *Store, dir *directory.Store) *Service {
	return &Service{Store: store, Dir: dir, Query: dbscan.RunQuery, Open: dbscan.TestOpen, Now: time.Now}
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Service) logf(f string, a ...any) {
	if s.Logf != nil {
		s.Logf(f, a...)
	}
}

func (s *Service) audit(ctx context.Context, actor, action string, id int64, ok bool, d map[string]any) {
	if s.Audit != nil {
		s.Audit(ctx, actor, action, id, ok, d)
	}
}

// SyncError is a bilingual error to be shown to the user; it contains no password or connection string.
type SyncError struct {
	Kind string
	TR   string
	EN   string
}

func (e *SyncError) Error() string { return e.TR }

func trunc(s string, n int) string {
	r := []rune(strings.Join(strings.Fields(s), " "))
	if len(r) > n {
		return string(r[:n]) + "…"
	}
	return string(r)
}

// Friendly converts an error into a bilingual, classified message without a password. secrets are the values that will be turned into "***" if they appear in the message (the password).
func Friendly(err error, secrets ...string) *SyncError {
	if err == nil {
		return nil
	}
	var se *SyncError
	if errors.As(err, &se) {
		return se
	}
	var ve *ValidationError
	if errors.As(err, &ve) {
		return &SyncError{Kind: "config", TR: ve.TR, EN: ve.EN}
	}
	var dve *directory.ValidationError
	if errors.As(err, &dve) {
		return &SyncError{Kind: "config", TR: dve.TR, EN: dve.EN}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return &SyncError{Kind: dbscan.KindTimeout, TR: "Zaman aşımı: bağlantı ya da sorgu süresi doldu", EN: "Timed out: the connection or the query took too long"}
	}
	msg := dbscan.Redact(err.Error(), secrets...)
	kind := dbscan.KindOf(err)
	detail := trunc(msg, 300)
	type pair struct{ tr, en string }
	base := map[string]pair{
		dbscan.KindAuth:        {"Kullanıcı adı ya da parola kabul edilmedi", "The user name or password was not accepted"},
		dbscan.KindNetwork:     {"Sunucuya ulaşılamadı", "The server could not be reached"},
		dbscan.KindTLS:         {"TLS bağlantısı kurulamadı (sertifika ya da TLS kipi)", "The TLS connection could not be established (certificate or TLS mode)"},
		dbscan.KindPermission:  {"Hesabın bu sorguyu çalıştırma yetkisi yok", "The account is not allowed to run this query"},
		dbscan.KindTimeout:     {"Zaman aşımı: bağlantı ya da sorgu süresi doldu", "Timed out: the connection or the query took too long"},
		dbscan.KindConfig:      {detail, "The connection or query settings are not valid"},
		dbscan.KindUnsupported: {"Bu veritabanı motoru için desteklenmiyor", "Not supported for this database engine"},
		dbscan.KindOther:       {"Sorgu çalıştırılamadı", "The query could not be run"},
	}
	b, ok := base[kind]
	if !ok {
		b = base[dbscan.KindOther]
	}
	out := &SyncError{Kind: kind, TR: b.tr, EN: b.en}
	// The raw text of network, TLS and timeout errors carries the server address and port ("dial tcp host:port ... connection refused"): the user is shown only
	// the classified bilingual message (the sources window and the run history); the detail is only in the server log (2.0.124).
	switch kind {
	case dbscan.KindNetwork, dbscan.KindTLS, dbscan.KindTimeout:
		log.Printf("[dirsync] %s error (details only in the log): %s", kind, detail)
	default:
		if kind != dbscan.KindConfig && kind != dbscan.KindUnsupported && detail != "" {
			out.TR += ": " + detail
			out.EN += ": " + detail
		}
	}
	return out
}

func paramsFrom(engine, host string, port int, db, user, pass, tlsMode, ca string) dbscan.Params {
	return dbscan.Params{Engine: engine, Host: host, Port: port, Username: user, Password: pass, Service: db, TLS: tlsMode, CAPEM: ca, Timeout: 20 * time.Second}
}

// resolvePassword gives the draft's password: the one written if there is one; otherwise the saved one (only if the connection identity has not changed).
func (s *Service) resolvePassword(ctx context.Context, id int64, in Input) (string, error) {
	if in.Password != "" {
		return in.Password, nil
	}
	if id <= 0 {
		return "", verr("password", "parola zorunlu", "the password is required")
	}
	cur, err := s.Store.Get(ctx, id)
	if err != nil {
		return "", err
	}
	if connIdentityChanged(cur, in) {
		return "", verr("password", "adres, bağlantı noktası ya da kullanıcı değişti: parolayı yeniden girin", "the address, port or user changed: enter the password again")
	}
	pw, err := cur.StoredPassword()
	if err != nil {
		return "", verr("password", "kayıtlı parola çözülemedi (şifreleme anahtarı değişmiş olabilir): parolayı yeniden girin", "the stored password could not be decrypted (the encryption key may have changed): enter the password again")
	}
	return pw, nil
}

// TestResult is the result of the connection test.
type TestResult struct {
	OK      bool   `json:"ok"`
	Version string `json:"version"`
	Millis  int64  `json:"duration_ms"`
}

// Test tests the draft's connection (nothing is saved, no query is run).
func (s *Service) Test(ctx context.Context, id int64, in Input) (TestResult, error) {
	if err := in.Normalize(); err != nil {
		return TestResult{}, err
	}
	pw, err := s.resolvePassword(ctx, id, in)
	if err != nil {
		return TestResult{}, err
	}
	t0 := time.Now()
	v, err := s.Open(ctx, paramsFrom(in.Engine, in.Host, in.Port, in.Database, in.Username, pw, in.TLSMode, in.TLSCAPEM))
	if err != nil {
		return TestResult{}, Friendly(err, pw)
	}
	return TestResult{OK: true, Version: trunc(v, 160), Millis: time.Since(t0).Milliseconds()}, nil
}

// Preview is the preview: the first mapped rows, counts, row errors and those that will disappear.
type Preview struct {
	Version string               `json:"version,omitempty"`
	Columns []string             `json:"columns"`
	Mapping map[string]string    `json:"mapping"`
	Counts  directory.SyncCounts `json:"counts"`
	Rows    []directory.SyncRow  `json:"rows"`
	Errors  []directory.SyncRow  `json:"errors"`
	Removed []directory.Account  `json:"removed"`
	Empty   bool                 `json:"empty"`
	Millis  int64                `json:"duration_ms"`
	plan    directory.SyncPlan
}

type planned struct {
	res     dbscan.QueryResult
	mapping map[string]string
	plan    directory.SyncPlan
}

// runPlan runs the query and builds the plan. The preview and the sync use the SAME code; the statement is re-validated here (at run time).
func (s *Service) runPlan(ctx context.Context, srcID int64, in Input, pw string) (planned, error) {
	var pl planned
	clean, tr, en, ok := directory.ValidateSelect(in.Query)
	if !ok {
		return pl, verr("query", "sorgu: "+tr, "query: "+en)
	}
	if err := dbscan.CheckTarget(in.Host, in.Port); err != nil {
		return pl, verr("host", "sunucu adresi kullanılamaz: "+err.Error(), "the server address cannot be used")
	}
	res, err := s.Query(ctx, paramsFrom(in.Engine, in.Host, in.Port, in.Database, in.Username, pw, in.TLSMode, in.TLSCAPEM), dbscan.QueryRequest{SQL: clean, MaxRows: directory.SyncMaxRows})
	if err != nil {
		return pl, Friendly(err, pw)
	}
	pl.res = res
	m, err := directory.EffectiveMapping(res.Columns, in.Mapping)
	if err != nil {
		return pl, err
	}
	pl.mapping = m
	rows := directory.RowsFromTable(res.Columns, res.Rows, m)
	existing, err := s.existing(ctx)
	if err != nil {
		return pl, err
	}
	pl.plan = directory.PlanSync(rows, existing, srcID, in.SourceWins, res.Truncated)
	return pl, nil
}

// Preview previews the draft (an id is given for a saved source; if the password is empty the saved one is used). Nothing is written to the directory.
func (s *Service) Preview(ctx context.Context, id int64, in Input) (Preview, error) {
	if err := in.Normalize(); err != nil {
		return Preview{}, err
	}
	pw, err := s.resolvePassword(ctx, id, in)
	if err != nil {
		return Preview{}, err
	}
	t0 := time.Now()
	pl, err := s.runPlan(ctx, id, in, pw)
	if err != nil {
		return Preview{}, err
	}
	p := Preview{Columns: pl.res.Columns, Mapping: pl.mapping, Counts: pl.plan.Counts, Removed: pl.plan.Removed, Empty: len(pl.res.Rows) == 0,
		Rows: []directory.SyncRow{}, Errors: []directory.SyncRow{}, Millis: time.Since(t0).Milliseconds()}
	for _, r := range pl.plan.Rows {
		if len(p.Rows) < PreviewRows {
			p.Rows = append(p.Rows, r)
		}
		if r.Action == directory.ActionError && len(p.Errors) < PreviewErrors {
			p.Errors = append(p.Errors, r)
		}
	}
	if len(p.Removed) > PreviewRows {
		p.Removed = p.Removed[:PreviewRows]
	}
	if p.Columns == nil {
		p.Columns = []string{}
	}
	return p, nil
}

// RunTimeout is the total time limit of a sync run (the lease time is 20 min; see Claim).
const RunTimeout = 9 * time.Minute

// SyncResult is the result of "Sync now".
type SyncResult struct {
	Run    Run                  `json:"run"`
	Counts directory.SyncCounts `json:"counts"`
}

// Sync runs the source with its saved settings and applies it to the directory. Only one run at a time (across the cluster too); if busy, ErrBusy.
func (s *Service) Sync(ctx context.Context, id int64, actor, trigger string) (SyncResult, error) {
	src, err := s.Store.Get(ctx, id)
	if err != nil {
		return SyncResult{}, err
	}
	got, err := s.Store.Claim(ctx, id)
	if err != nil {
		return SyncResult{}, err
	}
	if !got {
		return SyncResult{}, ErrBusy
	}
	runID, err := s.Store.StartRun(ctx, id, trigger, actor)
	if err != nil {
		if db, e := s.Store.conn(); e == nil {
			_, _ = db.ExecContext(ctx, `UPDATE directory_db_sources SET lease_until=NULL, last_state=CASE WHEN last_state='running' THEN '' ELSE last_state END WHERE id=$1`, id)
		}
		return SyncResult{}, err
	}
	// The upper limit stays below the HTTP response time (control-plane WriteTimeout and the UI proxy time of 10 min): however long the run takes the
	// "Sync now" response returns without being cut (the query is already limited to 60 s, the connection to 20 s; the real time is the apply in a single transaction).
	rctx, cancel := context.WithTimeout(ctx, RunTimeout)
	defer cancel()
	var counts directory.SyncCounts
	var gone int
	var applied directory.ImportOutcome
	runErr := func() error {
		in := Input{Name: src.Name, Engine: src.Engine, Host: src.Host, Port: src.Port, Database: src.Database, Username: src.Username, TLSMode: src.TLSMode, TLSCAPEM: src.TLSCAPEM,
			Query: src.Query, Mapping: src.Mapping, SourceWins: src.SourceWins, ScheduleMode: src.ScheduleMode, ScheduleTime: src.ScheduleTime}
		pw, err := src.StoredPassword()
		if err != nil {
			return verr("password", "kayıtlı parola çözülemedi (şifreleme anahtarı değişmiş olabilir): parolayı yeniden girin", "the stored password could not be decrypted (the encryption key may have changed): enter the password again")
		}
		pl, err := s.runPlan(rctx, id, in, pw)
		if err != nil {
			return err
		}
		counts = pl.plan.Counts
		if len(pl.res.Rows) == 0 {
			// An empty result changes nothing: so that a broken view does not make the whole directory "lost".
			return &SyncError{Kind: "empty", TR: "Sorgu hiç satır döndürmedi: dizinde bir şey değişmedi", EN: "The query returned no rows: nothing was changed in the directory"}
		}
		applied, gone, err = s.Dir.ApplySync(rctx, id, pl.plan, actor)
		return err
	}()
	var trMsg, enMsg string
	if runErr != nil {
		fe := Friendly(runErr)
		trMsg, enMsg = fe.TR, fe.EN
		counts.Create, counts.Update, counts.Unchanged, counts.Removed = 0, 0, 0, 0
	} else {
		counts.Create, counts.Update, counts.Unchanged, counts.Removed = applied.Created, applied.Updated, applied.Unchanged, gone
	}
	if ferr := s.Store.FinishRun(context.WithoutCancel(ctx), id, runID, counts, trMsg, enMsg, s.now()); ferr != nil {
		s.logf("directory db sync: could not record run for source %d: %v", id, ferr)
	}
	d := map[string]any{"source": src.Name, "trigger": trigger, "rows_read": counts.Read, "created": counts.Create, "updated": counts.Update, "unchanged": counts.Unchanged,
		"gone": counts.Removed, "protected": counts.Protected, "row_errors": counts.Errors, "truncated": counts.Truncated}
	if runErr != nil {
		d["error"] = enMsg
	}
	s.audit(context.WithoutCancel(ctx), actor, "directory_db_sync", id, runErr == nil, d)
	runs, _ := s.Store.Runs(context.WithoutCancel(ctx), id, 1)
	res := SyncResult{Counts: counts}
	if len(runs) > 0 {
		res.Run = runs[0]
	}
	if runErr != nil {
		return res, Friendly(runErr)
	}
	return res, nil
}

// Tick runs the sources that are due, in order. Even if both nodes in the cluster call it each source runs only once thanks to the lease.
func (s *Service) Tick(ctx context.Context) {
	if s.Enabled != nil && !s.Enabled() {
		return
	}
	ids, err := s.Store.DueIDs(ctx)
	if err != nil {
		if !errors.Is(err, ErrNoDB) {
			s.logf("directory db sync: due list failed: %v", err)
		}
		return
	}
	for _, id := range ids {
		if ctx.Err() != nil {
			return
		}
		if _, err := s.Sync(ctx, id, "system", TriggerSchedule); err != nil && !errors.Is(err, ErrBusy) {
			var se *SyncError
			if errors.As(err, &se) {
				s.logf("directory db sync %d failed: %s", id, se.EN)
			} else {
				s.logf("directory db sync %d failed: %v", id, err)
			}
		}
	}
}

// Start starts the scheduler loop (once a minute; the first round after 90 s).
func (s *Service) Start(ctx context.Context) {
	go func() {
		select {
		case <-ctx.Done():
			return
		case <-time.After(90 * time.Second):
		}
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			s.Tick(ctx)
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
}

func (s *Service) existing(ctx context.Context) (map[string]directory.Account, error) {
	if s.ExistingFn != nil {
		return s.ExistingFn(ctx)
	}
	return s.Dir.Existing(ctx)
}
