// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package dbscan

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
)

func init() { Register(MySQL, mysqlConnector{}) }

type mysqlConnector struct{}

type mysqlSession struct {
	db   *sql.DB
	conn *sql.Conn // the whole session on a single connection: the SET SESSION settings are preserved
}

// mysqlTLS builds the driver's TLS setting. In require, verify and (when there is a password) prefer modes TLS is mandatory: if the server does not support TLS the driver returns ErrNoTLS
// and it does not fall back to a plain connection (AllowFallbackToPlaintext is opened only with "preferred"). In require/prefer the certificate is not verified: in caching_sha2/sha256
// full authentication the password goes in the clear inside TLS, that is, someone who gets in between can take it; these modes are shown as "unprotected". In verify the target's CA PEM is applied.
func mysqlTLS(cfg *mysql.Config, p Params) error {
	switch {
	case p.tlsMode() == TLSDisable:
		cfg.TLSConfig = "false"
	case p.tlsMode() == TLSPrefer && !p.noPlainFallback():
		cfg.TLSConfig = "preferred" // no password: nothing to protect is sent
	default:
		c, err := p.clientTLS()
		if err != nil {
			return err
		}
		cfg.TLS = c
	}
	return nil
}

func (mysqlConnector) Open(ctx context.Context, p Params) (Session, error) {
	cfg := mysql.NewConfig()
	cfg.User, cfg.Passwd = p.Username, p.Password
	cfg.Net, cfg.Addr = "tcp", p.addr()
	cfg.Timeout = p.timeout()
	cfg.ReadTimeout = queryTimeout + 15*time.Second
	cfg.WriteTimeout = 30 * time.Second
	cfg.InterpolateParams = true
	if err := mysqlTLS(cfg, p); err != nil {
		return nil, err
	}
	cfg.AllowCleartextPasswords = false  // mysql_clear_password is not used in any mode
	cfg.Collation = "utf8mb4_general_ci" // this is also the driver default (client-server character set utf8mb4)
	// The connection address (DSN) text is not built: since the credential is not embedded in a text it cannot leak into the driver's error messages either.
	connector, err := mysql.NewConnector(cfg)
	if err != nil {
		return nil, err
	}
	db := sql.OpenDB(connector)
	db.SetMaxOpenConns(1)
	pctx, cancel := context.WithTimeout(ctx, p.timeout())
	defer cancel()
	conn, err := db.Conn(pctx)
	if err != nil {
		db.Close()
		if errors.Is(err, mysql.ErrNoTLS) {
			return nil, errNoServerTLS
		}
		return nil, err
	}
	// Writing off + query time limit (MySQL >= 5.7.8: max_execution_time ms; MariaDB: max_statement_time s). A failure is unimportant.
	_, _ = conn.ExecContext(pctx, "SET SESSION TRANSACTION READ ONLY")
	if _, err := conn.ExecContext(pctx, fmt.Sprintf("SET SESSION max_execution_time=%d", queryTimeout.Milliseconds())); err != nil {
		_, _ = conn.ExecContext(pctx, fmt.Sprintf("SET SESSION max_statement_time=%d", int(queryTimeout.Seconds())))
	}
	return &mysqlSession{db: db, conn: conn}, nil
}

func (s *mysqlSession) Schemaless() bool { return false }

func (s *mysqlSession) Close() error {
	_ = s.conn.Close()
	return s.db.Close()
}

func (s *mysqlSession) Version(ctx context.Context) (string, error) {
	var v string
	qctx, cancel := withTimeout(ctx)
	defer cancel()
	if err := s.conn.QueryRowContext(qctx, `SELECT VERSION()`).Scan(&v); err != nil {
		return "", err
	}
	return v, nil
}

func (s *mysqlSession) Databases(ctx context.Context) ([]string, error) {
	qctx, cancel := withTimeout(ctx)
	defer cancel()
	rows, err := s.conn.QueryContext(qctx, `SELECT schema_name FROM information_schema.schemata WHERE schema_name NOT IN ('mysql','sys','information_schema','performance_schema') ORDER BY 1`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

func (s *mysqlSession) Tables(ctx context.Context, db string) ([]Table, error) {
	qctx, cancel := withTimeout(ctx)
	defer cancel()
	rows, err := s.conn.QueryContext(qctx, `SELECT c.table_name, t.table_type, c.column_name, c.data_type, c.is_nullable, COALESCE(t.table_rows, -1)
		FROM information_schema.columns c
		JOIN information_schema.tables t ON t.table_schema = c.table_schema AND t.table_name = c.table_name
		WHERE c.table_schema = ? AND t.table_type IN ('BASE TABLE','VIEW')
		ORDER BY c.table_name, c.ordinal_position`, db)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var raw []colRow
	est := map[string]int64{}
	for rows.Next() {
		var r colRow
		var n int64
		if err := rows.Scan(&r.table, &r.ttype, &r.col, &r.dtype, &r.nullable, &n); err != nil {
			return nil, err
		}
		raw = append(raw, r)
		est[r.table] = n
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	tables := groupTables(raw, func(t string) string {
		if strings.EqualFold(t, "VIEW") {
			return "VIEW"
		}
		return "TABLE"
	})
	for i := range tables {
		tables[i].RowEstimate = est[tables[i].Name]
	}
	return tables, nil
}

func (s *mysqlSession) Sample(ctx context.Context, db string, t Table, cols []Column, limit int) (Sample, error) {
	cols = limitCols(cols)
	out := Sample{Columns: cols}
	if len(cols) == 0 || limit <= 0 {
		return out, nil
	}
	sel := make([]string, len(cols))
	for i, col := range cols {
		sel[i] = fmt.Sprintf("LEFT(CAST(%s AS CHAR), %d)", quoteBacktick(col.Name), cellCap)
	}
	from := quoteBacktick(db) + "." + quoteBacktick(t.Name)
	run := func(q string) ([][]string, error) {
		qctx, cancel := withTimeout(ctx)
		defer cancel()
		rows, err := s.conn.QueryContext(qctx, q)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		return scanStrings(rows, len(cols))
	}
	selStr := strings.Join(sel, ", ")
	if mode, _ := sampleModeFor(t, limit, false); mode == sampleShuffle {
		if got, err := run(mysqlSampleQuery(selStr, from, limit, mode)); err == nil {
			out.Rows = got
			return out, nil
		} else if ctx.Err() != nil {
			return out, err
		}
	}
	rows, err := run(mysqlSampleQuery(selStr, from, limit, sampleFirst))
	out.Rows = rows
	return out, err
}
