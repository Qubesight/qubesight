// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package dirsync

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/lib/pq"

	"github.com/qubesight/control-plane/internal/dbscan"
	"github.com/qubesight/control-plane/internal/directory"
	"github.com/qubesight/control-plane/internal/secrets"
)

// Hatalar.
var (
	ErrNotFound  = errors.New("dirsync: not found")
	ErrDuplicate = errors.New("dirsync: duplicate name")
	ErrNoDB      = errors.New("dirsync: database not ready")
	ErrBusy      = errors.New("dirsync: a run is already in progress")
)

// leaseFor is the lease of a running run (if the process crashes the source can be taken again after this time).
const leaseFor = "20 minutes"

// RunsKept is the number of runs kept per source.
const RunsKept = 30

// Store is the PostgreSQL store of the sources and the run history.
type Store struct{ db func() *sql.DB }

// NewStore builds the store; db gives the current metadata connection on every call (may be nil).
func NewStore(db func() *sql.DB) *Store { return &Store{db: db} }

func (s *Store) conn() (*sql.DB, error) {
	if s == nil || s.db == nil || s.db() == nil {
		return nil, ErrNoDB
	}
	return s.db(), nil
}

const srcCols = `s.id, s.name, s.engine, s.host, s.port, s.database_name, s.username, s.password_enc, s.tls_mode, s.tls_ca_pem, s.query_sql, s.mapping, s.source_wins,
 s.schedule_mode, s.schedule_time, s.next_run_at, s.last_run_at, s.last_state, s.last_error, s.last_error_en, s.last_counts, s.created_by, s.created_at, s.updated_by, s.updated_at,
 (SELECT count(*) FROM account_directory d WHERE d.source_id = s.id AND d.deleted_at IS NULL),
 (SELECT count(*) FROM account_directory d WHERE d.source_id = s.id AND d.deleted_at IS NULL AND d.source_state = 'gone')`

type scanner interface{ Scan(...any) error }

func scanSource(r scanner) (Source, error) {
	var s Source
	var mapping, counts []byte
	var next, last sql.NullTime
	if err := r.Scan(&s.ID, &s.Name, &s.Engine, &s.Host, &s.Port, &s.Database, &s.Username, &s.passwordEnc, &s.TLSMode, &s.TLSCAPEM, &s.Query, &mapping, &s.SourceWins,
		&s.ScheduleMode, &s.ScheduleTime, &next, &last, &s.LastState, &s.LastError, &s.LastErrorEN, &counts, &s.CreatedBy, &s.CreatedAt, &s.UpdatedBy, &s.UpdatedAt,
		&s.DirectoryRows, &s.GoneRows); err != nil {
		return s, err
	}
	s.Mapping = map[string]string{}
	_ = json.Unmarshal(mapping, &s.Mapping)
	_ = json.Unmarshal(counts, &s.LastCounts)
	if next.Valid {
		v := next.Time.UTC()
		s.NextRunAt = &v
	}
	if last.Valid {
		v := last.Time.UTC()
		s.LastRunAt = &v
	}
	s.HasPassword = s.passwordEnc != ""
	s.TLSUnprot = dbscan.Unprotected(s.TLSMode)
	s.CreatedAt, s.UpdatedAt = s.CreatedAt.UTC(), s.UpdatedAt.UTC()
	return s, nil
}

func isUnique(err error) bool {
	var pe *pq.Error
	return errors.As(err, &pe) && pe.Code == "23505"
}

// List gives the sources sorted by name.
func (s *Store) List(ctx context.Context) ([]Source, error) {
	db, err := s.conn()
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `SELECT `+srcCols+` FROM directory_db_sources s ORDER BY lower(s.name), s.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Source{}
	for rows.Next() {
		src, err := scanSource(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, src)
	}
	return out, rows.Err()
}

// Get gives a single source.
func (s *Store) Get(ctx context.Context, id int64) (Source, error) {
	db, err := s.conn()
	if err != nil {
		return Source{}, err
	}
	src, err := scanSource(db.QueryRowContext(ctx, `SELECT `+srcCols+` FROM directory_db_sources s WHERE s.id=$1`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Source{}, ErrNotFound
	}
	return src, err
}

func mappingJSON(m map[string]string) string {
	b, _ := json.Marshal(m)
	return string(b)
}

func (in Input) nextRun(now time.Time) any {
	if in.ScheduleMode == ScheduleDaily {
		return NextDaily(now, in.ScheduleTime)
	}
	return nil
}

// Create adds a new source (in must have been Normalized beforehand, the password must be filled).
func (s *Store) Create(ctx context.Context, in Input, actor string, now time.Time) (Source, error) {
	if err := in.Normalize(); err != nil {
		return Source{}, err
	}
	if in.Password == "" {
		return Source{}, verr("password", "parola zorunlu", "the password is required")
	}
	enc, err := secrets.Encrypt(in.Password)
	if err != nil {
		return Source{}, err
	}
	db, err := s.conn()
	if err != nil {
		return Source{}, err
	}
	var id int64
	err = db.QueryRowContext(ctx, `INSERT INTO directory_db_sources(name, engine, host, port, database_name, username, password_enc, tls_mode, tls_ca_pem, query_sql, mapping, source_wins,
 schedule_mode, schedule_time, next_run_at, created_by, updated_by) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11::jsonb,$12,$13,$14,$15,$16,$16) RETURNING id`,
		in.Name, in.Engine, in.Host, in.Port, in.Database, in.Username, enc, in.TLSMode, in.TLSCAPEM, in.Query, mappingJSON(in.Mapping), in.SourceWins,
		in.ScheduleMode, in.ScheduleTime, in.nextRun(now), actor).Scan(&id)
	if err != nil {
		if isUnique(err) {
			return Source{}, ErrDuplicate
		}
		return Source{}, err
	}
	return s.Get(ctx, id)
}

// connIdentityChanged says whether the connection identity (engine, address, port, user) has changed. If it has, the saved password is not sent to the new
// endpoint: the administrator enters the password again (so that the saved password cannot be redirected to another endpoint and read with "Test connection").
func connIdentityChanged(cur Source, in Input) bool {
	return cur.Engine != in.Engine || !strings.EqualFold(cur.Host, in.Host) || cur.Port != in.Port || cur.Username != in.Username
}

// Update updates the source. If the password is empty the saved password stays (if the connection identity has not changed); if it changed the password is required.
func (s *Store) Update(ctx context.Context, id int64, in Input, actor string, now time.Time) (Source, error) {
	if err := in.Normalize(); err != nil {
		return Source{}, err
	}
	cur, err := s.Get(ctx, id)
	if err != nil {
		return Source{}, err
	}
	enc := cur.passwordEnc
	if in.Password != "" {
		if enc, err = secrets.Encrypt(in.Password); err != nil {
			return Source{}, err
		}
	} else if connIdentityChanged(cur, in) {
		return Source{}, verr("password", "adres, bağlantı noktası ya da kullanıcı değişti: parolayı yeniden girin", "the address, port or user changed: enter the password again")
	}
	db, err := s.conn()
	if err != nil {
		return Source{}, err
	}
	_, err = db.ExecContext(ctx, `UPDATE directory_db_sources SET name=$2, engine=$3, host=$4, port=$5, database_name=$6, username=$7, password_enc=$8, tls_mode=$9, tls_ca_pem=$10,
 query_sql=$11, mapping=$12::jsonb, source_wins=$13, schedule_mode=$14, schedule_time=$15,
 next_run_at=CASE WHEN $14::varchar = 'daily' THEN $16::timestamptz ELSE NULL END, updated_by=$17, updated_at=NOW() WHERE id=$1`,
		id, in.Name, in.Engine, in.Host, in.Port, in.Database, in.Username, enc, in.TLSMode, in.TLSCAPEM, in.Query, mappingJSON(in.Mapping), in.SourceWins,
		in.ScheduleMode, in.ScheduleTime, in.nextRun(now), actor)
	if err != nil {
		if isUnique(err) {
			return Source{}, ErrDuplicate
		}
		return Source{}, err
	}
	return s.Get(ctx, id)
}

// Delete deletes the source. Its rows in the directory STAY: they become manually managed entries (source "manual", the lost mark is removed); no person is deleted.
func (s *Store) Delete(ctx context.Context, id int64, actor string) (Source, int, error) {
	cur, err := s.Get(ctx, id)
	if err != nil {
		return Source{}, 0, err
	}
	db, err := s.conn()
	if err != nil {
		return Source{}, 0, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return Source{}, 0, err
	}
	defer tx.Rollback() //nolint:errcheck
	res, err := tx.ExecContext(ctx, `UPDATE account_directory SET source='manual', source_id=NULL, source_state='', source_checked_at=NULL, updated_by=$2, updated_at=NOW()
 WHERE source_id=$1 AND deleted_at IS NULL`, id, actor)
	if err != nil {
		return Source{}, 0, err
	}
	n, _ := res.RowsAffected()
	if _, err := tx.ExecContext(ctx, `DELETE FROM directory_db_sync_runs WHERE source_id=$1`, id); err != nil {
		return Source{}, 0, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM directory_db_sources WHERE id=$1`, id); err != nil {
		return Source{}, 0, err
	}
	return cur, int(n), tx.Commit()
}

// Claim leases the source for a run: only one gets it at a time (across both nodes). Half-finished runs whose lease expired are marked failed.
func (s *Store) Claim(ctx context.Context, id int64) (bool, error) {
	db, err := s.conn()
	if err != nil {
		return false, err
	}
	res, err := db.ExecContext(ctx, `UPDATE directory_db_sources SET lease_until = NOW() + interval '`+leaseFor+`', last_state='running'
 WHERE id=$1 AND (lease_until IS NULL OR lease_until < NOW())`, id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return false, nil
	}
	_, _ = db.ExecContext(ctx, `UPDATE directory_db_sync_runs SET state='failed', finished_at=NOW(), error='koşu kesintiye uğradı', error_en='the run was interrupted' WHERE source_id=$1 AND state='running'`, id)
	return true, nil
}

// Run is a run record.
type Run struct {
	ID         int64      `json:"id"`
	SourceID   int64      `json:"source_id"`
	Trigger    string     `json:"trigger"`
	Actor      string     `json:"actor"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at"`
	State      string     `json:"state"`
	RowsRead   int        `json:"rows_read"`
	Created    int        `json:"created"`
	Updated    int        `json:"updated"`
	Unchanged  int        `json:"unchanged"`
	Removed    int        `json:"removed"`
	Protected  int        `json:"protected"`
	RowErrors  int        `json:"row_errors"`
	Truncated  bool       `json:"truncated"`
	Error      string     `json:"error"`
	ErrorEN    string     `json:"error_en"`
}

// StartRun opens a run record.
func (s *Store) StartRun(ctx context.Context, id int64, trigger, actor string) (int64, error) {
	db, err := s.conn()
	if err != nil {
		return 0, err
	}
	var rid int64
	err = db.QueryRowContext(ctx, `INSERT INTO directory_db_sync_runs(source_id, trigger, actor) VALUES ($1,$2,$3) RETURNING id`, id, trigger, actor).Scan(&rid)
	return rid, err
}

// FinishRun closes the run, writes the source's last state, releases the lease and sets the next time; it prunes old runs.
func (s *Store) FinishRun(ctx context.Context, srcID, runID int64, c directory.SyncCounts, errTR, errEN string, now time.Time) error {
	db, err := s.conn()
	if err != nil {
		return err
	}
	state := StateOK
	if errTR != "" {
		state = StateFailed
	}
	if _, err := db.ExecContext(ctx, `UPDATE directory_db_sync_runs SET finished_at=NOW(), state=$2, rows_read=$3, created=$4, updated=$5, unchanged=$6, removed=$7, protected=$8, row_errors=$9,
 truncated=$10, error=$11, error_en=$12 WHERE id=$1`, runID, state, c.Read, c.Create, c.Update, c.Unchanged, c.Removed, c.Protected, c.Errors, c.Truncated, errTR, errEN); err != nil {
		return err
	}
	cj, _ := json.Marshal(c)
	var hhmm string
	_ = db.QueryRowContext(ctx, `SELECT schedule_time FROM directory_db_sources WHERE id=$1`, srcID).Scan(&hhmm)
	if _, err := db.ExecContext(ctx, `UPDATE directory_db_sources SET lease_until=NULL, last_state=$2, last_run_at=NOW(), last_error=$3, last_error_en=$4, last_counts=$5::jsonb,
 next_run_at=CASE WHEN schedule_mode='daily' THEN $6::timestamptz ELSE NULL END WHERE id=$1`, srcID, state, errTR, errEN, string(cj), NextDaily(now, hhmm)); err != nil {
		return err
	}
	_, _ = db.ExecContext(ctx, `DELETE FROM directory_db_sync_runs WHERE source_id=$1 AND id NOT IN (SELECT id FROM directory_db_sync_runs WHERE source_id=$1 ORDER BY started_at DESC, id DESC LIMIT $2)`, srcID, RunsKept)
	return nil
}

// Runs gives the source's last runs (newest first).
func (s *Store) Runs(ctx context.Context, id int64, limit int) ([]Run, error) {
	db, err := s.conn()
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > RunsKept {
		limit = 10
	}
	rows, err := db.QueryContext(ctx, `SELECT id, source_id, trigger, actor, started_at, finished_at, state, rows_read, created, updated, unchanged, removed, protected, row_errors, truncated, error, error_en
 FROM directory_db_sync_runs WHERE source_id=$1 ORDER BY started_at DESC, id DESC LIMIT $2`, id, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Run{}
	for rows.Next() {
		var r Run
		var fin sql.NullTime
		if err := rows.Scan(&r.ID, &r.SourceID, &r.Trigger, &r.Actor, &r.StartedAt, &fin, &r.State, &r.RowsRead, &r.Created, &r.Updated, &r.Unchanged, &r.Removed, &r.Protected, &r.RowErrors, &r.Truncated, &r.Error, &r.ErrorEN); err != nil {
			return nil, err
		}
		r.StartedAt = r.StartedAt.UTC()
		if fin.Valid {
			v := fin.Time.UTC()
			r.FinishedAt = &v
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// DueIDs are the IDs of the scheduled sources that are due and have no lease.
func (s *Store) DueIDs(ctx context.Context) ([]int64, error) {
	db, err := s.conn()
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `SELECT id FROM directory_db_sources WHERE schedule_mode='daily' AND next_run_at IS NOT NULL AND next_run_at <= NOW()
 AND (lease_until IS NULL OR lease_until < NOW()) ORDER BY next_run_at LIMIT 20`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// StoredPassword decrypts the saved password (only inside the server; it never enters any response).
func (s Source) StoredPassword() (string, error) {
	if s.passwordEnc == "" {
		return "", errors.New("no stored password")
	}
	return secrets.Decrypt(s.passwordEnc)
}
