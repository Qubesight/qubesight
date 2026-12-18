// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package dbscan

// The ability to run a single customer query (2.0.122, "person sync from database"). Scan sessions read only metadata and samples; this optional
// interface runs a SINGLE SELECT in the PostgreSQL, MySQL, SQL Server and Oracle connectors: if the engine supports it in a read-only transaction, with a time limit,
// with row / column / value length limits, values are read as text. The caller validates the statement beforehand (directory.ValidateSelect); the guarantee here
// is on the connection side (read-only transaction, multi-statement execution being off, the time limit).

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// Query defaults and upper limits.
const (
	DefaultQueryTimeout  = 60 * time.Second
	MaxQueryTimeout      = 10 * time.Minute
	DefaultQueryMaxRows  = 200000
	DefaultQueryMaxCols  = 40
	DefaultQueryMaxValue = 512
)

// QueryRequest is a single query request; zero values select the default.
type QueryRequest struct {
	SQL         string
	Timeout     time.Duration
	MaxRows     int // reading stops after this many rows (Truncated=true)
	MaxCols     int // rejected if the result returns more columns than this
	MaxValueLen int // characters; a long value is shortened (ValueTruncated counts)
}

func (r QueryRequest) norm() QueryRequest {
	if r.Timeout <= 0 {
		r.Timeout = DefaultQueryTimeout
	}
	if r.Timeout > MaxQueryTimeout {
		r.Timeout = MaxQueryTimeout
	}
	if r.MaxRows <= 0 {
		r.MaxRows = DefaultQueryMaxRows
	}
	if r.MaxCols <= 0 {
		r.MaxCols = DefaultQueryMaxCols
	}
	if r.MaxValueLen <= 0 {
		r.MaxValueLen = DefaultQueryMaxValue
	}
	return r
}

// QueryResult is the result of the query read as text (NULL -> empty string).
type QueryResult struct {
	Columns        []string
	Rows           [][]string
	Truncated      bool // cut at the row limit
	ValueTruncated int  // number of shortened values
}

// QuerySession is a session that can run queries (optional: not every connector that implements Session implements this).
type QuerySession interface {
	Session
	// QueryReadOnly runs a SINGLE statement in a read-only transaction. If db is empty the session's initial database is used.
	QueryReadOnly(ctx context.Context, db string, req QueryRequest) (QueryResult, error)
}

// QuerySupported says the engine's query capability.
func QuerySupported(engine string) bool {
	switch engine {
	case PostgreSQL, MySQL, SQLServer, Oracle:
		return true
	}
	return false
}

// ErrQueryUnsupported says that the engine/session does not support running queries.
func ErrQueryUnsupported(engine string) error {
	return &Error{Kind: KindUnsupported, Msg: "bu veritabanı motoru için sorgu çalıştırma desteklenmiyor: " + engine}
}

// RunQuery opens a session, runs a single query and closes the session. The password is removed from errors.
func RunQuery(ctx context.Context, p Params, req QueryRequest) (QueryResult, error) {
	p.Engine = Normalize(p.Engine)
	if !QuerySupported(p.Engine) {
		return QueryResult{}, ErrQueryUnsupported(p.Engine)
	}
	s, err := Open(ctx, p)
	if err != nil {
		return QueryResult{}, err
	}
	defer s.Close()
	qs, ok := s.(QuerySession)
	if !ok {
		return QueryResult{}, ErrQueryUnsupported(p.Engine)
	}
	db := ""
	if p.Engine == MySQL {
		db = p.Service // the MySQL connection is opened without a schema; the schema is selected with USE
	}
	res, err := qs.QueryReadOnly(ctx, db, req)
	if err != nil {
		return QueryResult{}, Wrap(err, p.Password)
	}
	return res, nil
}

// TestOpen connects and reads the version ("test the connection" for query sync).
func TestOpen(ctx context.Context, p Params) (string, error) {
	p.Engine = Normalize(p.Engine)
	if !QuerySupported(p.Engine) {
		return "", ErrQueryUnsupported(p.Engine)
	}
	s, err := Open(ctx, p)
	if err != nil {
		return "", err
	}
	defer s.Close()
	v, err := s.Version(ctx)
	if err != nil {
		return "", Wrap(err, p.Password)
	}
	return v, nil
}

// readCapped reads an open result with limits. cancel is called when the limit is reached (it cancels the query context so that the remaining rows are not pulled from the server).
func readCapped(rows *sql.Rows, req QueryRequest, cancel context.CancelFunc) (QueryResult, error) {
	cols, err := rows.Columns()
	if err != nil {
		return QueryResult{}, err
	}
	if len(cols) > req.MaxCols {
		return QueryResult{}, &Error{Kind: KindConfig, Msg: fmt.Sprintf("sorgu çok fazla sütun döndürüyor (%d; en çok %d): yalnız gerekli sütunları seçin", len(cols), req.MaxCols)}
	}
	res := QueryResult{Columns: cols}
	vals := make([]sql.NullString, len(cols))
	ptrs := make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	for rows.Next() {
		if len(res.Rows) >= req.MaxRows {
			res.Truncated = true
			if cancel != nil {
				cancel()
			}
			break
		}
		if err := rows.Scan(ptrs...); err != nil {
			return res, err
		}
		row := make([]string, len(cols))
		for i, v := range vals {
			if !v.Valid {
				continue
			}
			s := v.String
			if len([]rune(s)) > req.MaxValueLen {
				s = string([]rune(s)[:req.MaxValueLen])
				res.ValueTruncated++
			}
			row[i] = s
		}
		res.Rows = append(res.Rows, row)
	}
	if res.Truncated {
		return res, nil // an error that comes after the cancel is an expected result
	}
	return res, rows.Err()
}

// ---- PostgreSQL ----

func (s *pgSession) QueryReadOnly(ctx context.Context, db string, req QueryRequest) (QueryResult, error) {
	req = req.norm()
	if db == "" {
		db = s.base
	}
	c, err := s.conn(ctx, db)
	if err != nil {
		return QueryResult{}, err
	}
	qctx, cancel := context.WithTimeout(ctx, req.Timeout)
	defer cancel()
	tx, err := c.BeginTx(qctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return QueryResult{}, err
	}
	defer tx.Rollback() //nolint:errcheck
	if _, err := tx.ExecContext(qctx, fmt.Sprintf("SET LOCAL statement_timeout = %d", req.Timeout.Milliseconds())); err != nil {
		return QueryResult{}, err
	}
	// The statement is wrapped as a subquery: a second statement cannot be added with ';' (syntax error) and the row limit is also applied on the server.
	rows, err := tx.QueryContext(qctx, fmt.Sprintf("SELECT * FROM (%s\n) AS qs_q LIMIT %d", req.SQL, req.MaxRows+1))
	if err != nil {
		return QueryResult{}, err
	}
	defer rows.Close()
	return readCapped(rows, req, nil)
}

// ---- MySQL ----

func (s *mysqlSession) QueryReadOnly(ctx context.Context, db string, req QueryRequest) (QueryResult, error) {
	req = req.norm()
	qctx, cancel := context.WithTimeout(ctx, req.Timeout)
	defer cancel()
	if db != "" {
		if _, err := s.conn.ExecContext(qctx, "USE "+quoteBacktick(db)); err != nil {
			return QueryResult{}, err
		}
	}
	// Per-query time limit (MySQL ms, MariaDB s); a failure is unimportant (the context time is applied anyway).
	if _, err := s.conn.ExecContext(qctx, fmt.Sprintf("SET SESSION max_execution_time=%d", req.Timeout.Milliseconds())); err != nil {
		_, _ = s.conn.ExecContext(qctx, fmt.Sprintf("SET SESSION max_statement_time=%d", int(req.Timeout.Seconds())))
	}
	tx, err := s.conn.BeginTx(qctx, &sql.TxOptions{ReadOnly: true}) // START TRANSACTION READ ONLY
	if err != nil {
		return QueryResult{}, err
	}
	defer tx.Rollback() //nolint:errcheck
	rows, err := tx.QueryContext(qctx, req.SQL)
	if err != nil {
		return QueryResult{}, err
	}
	defer rows.Close()
	return readCapped(rows, req, cancel)
}

// ---- SQL Server ----

// The SQL Server driver does not support a read-only transaction: the guarantee is the statement check and the account's read-only privilege (the UI says this with the account recommendation).
func (s *mssqlSession) QueryReadOnly(ctx context.Context, db string, req QueryRequest) (QueryResult, error) {
	req = req.norm()
	if db == "" {
		db = s.base
	}
	c, err := s.conn(ctx, db)
	if err != nil {
		return QueryResult{}, err
	}
	qctx, cancel := context.WithTimeout(ctx, req.Timeout)
	defer cancel()
	rows, err := c.QueryContext(qctx, req.SQL)
	if err != nil {
		return QueryResult{}, err
	}
	defer rows.Close()
	return readCapped(rows, req, cancel)
}

// ---- Oracle ----

func (s *oracleSession) QueryReadOnly(ctx context.Context, db string, req QueryRequest) (QueryResult, error) {
	req = req.norm()
	qctx, cancel := context.WithTimeout(ctx, req.Timeout)
	defer cancel()
	tx, err := s.db.BeginTx(qctx, nil)
	if err != nil {
		return QueryResult{}, err
	}
	defer tx.Rollback() //nolint:errcheck
	// SET TRANSACTION READ ONLY must be the first statement of the transaction; if it fails the query is NOT RUN.
	if _, err := tx.ExecContext(qctx, "SET TRANSACTION READ ONLY"); err != nil {
		return QueryResult{}, err
	}
	rows, err := tx.QueryContext(qctx, req.SQL)
	if err != nil {
		return QueryResult{}, err
	}
	defer rows.Close()
	return readCapped(rows, req, cancel)
}
