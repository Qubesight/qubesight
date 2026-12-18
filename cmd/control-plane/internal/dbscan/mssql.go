// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package dbscan

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"strings"
	"sync"

	mssql "github.com/microsoft/go-mssqldb"
	"github.com/microsoft/go-mssqldb/msdsn"
)

func init() { Register(SQLServer, mssqlConnector{}) }

type mssqlConnector struct{}

type mssqlSession struct {
	p    Params
	mu   sync.Mutex
	dbs  map[string]*sql.DB
	base string
	encr string // the encryption mode the session uses (prefer -> true; disable only if it fails when there is no password)
}

// mssqlConfig is the driver setting (the connection address text is built only for parsing).
func mssqlConfig(p Params, db, encrypt string) (msdsn.Config, error) {
	q := url.Values{}
	if db != "" {
		q.Set("database", db)
	}
	q.Set("app name", "qubesight-scan")
	q.Set("connection timeout", fmt.Sprint(int(p.timeout().Seconds())))
	q.Set("dial timeout", fmt.Sprint(int(p.timeout().Seconds())))
	q.Set("encrypt", encrypt)
	switch p.tlsMode() {
	case TLSVerify:
		q.Set("TrustServerCertificate", "false")
	default:
		q.Set("TrustServerCertificate", "true")
	}
	u := url.URL{Scheme: "sqlserver", User: url.UserPassword(p.Username, p.Password), Host: p.addr(), RawQuery: q.Encode()}
	cfg, err := msdsn.Parse(u.String())
	if err != nil {
		return cfg, err
	}
	// verify: the target's CA is added to the driver's verifying TLS setting (it fills the name with the driver connection address). require/prefer do not verify the certificate with TrustServerCertificate=true:
	// the Login7 packet (a password that is easily decoded) goes inside TLS, someone who gets in between can take it; these modes are shown as "unprotected".
	if p.tlsMode() == TLSVerify && cfg.TLSConfig != nil {
		tc, err := p.clientTLS()
		if err != nil {
			return cfg, err
		}
		cfg.TLSConfig.RootCAs = tc.RootCAs
	}
	return cfg, nil
}

func mssqlOpen(p Params, db, encrypt string) (*sql.DB, error) {
	cfg, err := mssqlConfig(p, db, encrypt)
	if err != nil {
		return nil, err
	}
	conn := sql.OpenDB(mssql.NewConnectorConfig(cfg))
	conn.SetMaxOpenConns(1)
	return conn, nil
}

func (mssqlConnector) Open(ctx context.Context, p Params) (Session, error) {
	modes := []string{"true"}
	switch p.tlsMode() {
	case TLSDisable:
		modes = []string{"disable"}
	case TLSPrefer:
		if !p.noPlainFallback() {
			modes = []string{"true", "disable"} // no password: try TLS, if the server does not support it fall back to a plain connection
		}
		// It is not retried with encrypt=disable when there is a password: someone in the middle could break TLS and get the (easily decoded) password in the Login7 packet.
	}
	base := p.Service
	if base == "" {
		base = "master"
	}
	var lastErr error
	for _, enc := range modes {
		db, err := mssqlOpen(p, base, enc)
		if err != nil {
			lastErr = err
			continue
		}
		pctx, cancel := context.WithTimeout(ctx, p.timeout())
		err = db.PingContext(pctx)
		cancel()
		if err != nil {
			db.Close()
			lastErr = err
			if enc == "true" && len(modes) > 1 && KindOf(Wrap(err)) == KindTLS {
				continue
			}
			if enc == "true" && len(modes) > 1 && KindOf(Wrap(err)) == KindNetwork && strings.Contains(strings.ToLower(err.Error()), "tls") {
				continue
			}
			return nil, err
		}
		return &mssqlSession{p: p, dbs: map[string]*sql.DB{base: db}, base: base, encr: enc}, nil
	}
	return nil, lastErr
}

func (s *mssqlSession) Schemaless() bool { return false }

func (s *mssqlSession) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, db := range s.dbs {
		_ = db.Close()
	}
	s.dbs = map[string]*sql.DB{}
	return nil
}

func (s *mssqlSession) conn(ctx context.Context, db string) (*sql.DB, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c, ok := s.dbs[db]; ok {
		return c, nil
	}
	// When a database is finished its connection is released: only the first connection and the one currently being scanned stay open (so as not to fill the server's connection limit).
	for name, old := range s.dbs {
		if name != s.base {
			_ = old.Close()
			delete(s.dbs, name)
		}
	}
	c, err := mssqlOpen(s.p, db, s.encr)
	if err != nil {
		return nil, err
	}
	pctx, cancel := context.WithTimeout(ctx, s.p.timeout())
	defer cancel()
	if err := c.PingContext(pctx); err != nil {
		c.Close()
		return nil, err
	}
	s.dbs[db] = c
	return c, nil
}

func (s *mssqlSession) Version(ctx context.Context) (string, error) {
	c, err := s.conn(ctx, s.base)
	if err != nil {
		return "", err
	}
	var v string
	qctx, cancel := withTimeout(ctx)
	defer cancel()
	if err := c.QueryRowContext(qctx, `SELECT CAST(SERVERPROPERTY('ProductVersion') AS NVARCHAR(64)) + ' ' + CAST(SERVERPROPERTY('Edition') AS NVARCHAR(128))`).Scan(&v); err != nil {
		return "", err
	}
	return "Microsoft SQL Server " + v, nil
}

func (s *mssqlSession) Databases(ctx context.Context) ([]string, error) {
	c, err := s.conn(ctx, s.base)
	if err != nil {
		return nil, err
	}
	qctx, cancel := withTimeout(ctx)
	defer cancel()
	rows, err := c.QueryContext(qctx, `SELECT name FROM sys.databases WHERE state = 0 AND HAS_DBACCESS(name) = 1 AND name NOT IN ('master','tempdb','model','msdb') ORDER BY name`)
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

func (s *mssqlSession) Tables(ctx context.Context, db string) ([]Table, error) {
	c, err := s.conn(ctx, db)
	if err != nil {
		return nil, err
	}
	qctx, cancel := withTimeout(ctx)
	defer cancel()
	rows, err := c.QueryContext(qctx, `SELECT c.TABLE_SCHEMA, c.TABLE_NAME, t.TABLE_TYPE, c.COLUMN_NAME, c.DATA_TYPE, c.IS_NULLABLE
		FROM INFORMATION_SCHEMA.COLUMNS c
		JOIN INFORMATION_SCHEMA.TABLES t ON t.TABLE_SCHEMA = c.TABLE_SCHEMA AND t.TABLE_NAME = c.TABLE_NAME AND t.TABLE_CATALOG = c.TABLE_CATALOG
		WHERE c.TABLE_SCHEMA NOT IN ('sys','INFORMATION_SCHEMA')
		ORDER BY c.TABLE_SCHEMA, c.TABLE_NAME, c.ORDINAL_POSITION`)
	if err != nil {
		return nil, err
	}
	var raw []colRow
	for rows.Next() {
		var r colRow
		if err := rows.Scan(&r.schema, &r.table, &r.ttype, &r.col, &r.dtype, &r.nullable); err != nil {
			rows.Close()
			return nil, err
		}
		raw = append(raw, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	tables := groupTables(raw, func(t string) string {
		if strings.Contains(strings.ToUpper(t), "VIEW") {
			return "VIEW"
		}
		return "TABLE"
	})
	est := map[string]int64{}
	if er, err := c.QueryContext(qctx, `SELECT s.name, t.name, SUM(p.rows) FROM sys.tables t JOIN sys.schemas s ON s.schema_id = t.schema_id
		JOIN sys.partitions p ON p.object_id = t.object_id AND p.index_id IN (0, 1) GROUP BY s.name, t.name`); err == nil {
		for er.Next() {
			var sch, tb string
			var n int64
			if er.Scan(&sch, &tb, &n) == nil {
				est[sch+"\x00"+tb] = n
			}
		}
		er.Close()
	}
	for i := range tables {
		if n, ok := est[tables[i].Schema+"\x00"+tables[i].Name]; ok {
			tables[i].RowEstimate = n
		}
	}
	return tables, nil
}

func (s *mssqlSession) Sample(ctx context.Context, db string, t Table, cols []Column, limit int) (Sample, error) {
	cols = limitCols(cols)
	out := Sample{Columns: cols}
	if len(cols) == 0 || limit <= 0 {
		return out, nil
	}
	c, err := s.conn(ctx, db)
	if err != nil {
		return out, err
	}
	sel := make([]string, len(cols))
	for i, col := range cols {
		sel[i] = fmt.Sprintf("LEFT(CAST(%s AS NVARCHAR(MAX)), %d)", quoteBracket(col.Name), cellCap)
	}
	// So as not to lock production systems: a lock wait limit and dirty read (sampling only; mssqlSampleQuery).
	from := quoteBracket(t.Schema) + "." + quoteBracket(t.Name)
	run := func(q string) ([][]string, error) {
		qctx, cancel := withTimeout(ctx)
		defer cancel()
		rows, err := c.QueryContext(qctx, q)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		return scanStrings(rows, len(cols))
	}
	selStr := strings.Join(sel, ", ")
	if mode, p := sampleModeFor(t, limit, true); mode != sampleFirst {
		got, err := run(mssqlSampleQuery(selStr, from, limit, mode, p))
		if err == nil && (len(got) > 0 || mode == sampleShuffle) {
			out.Rows = got
			return out, nil
		}
		if err != nil && ctx.Err() != nil {
			return out, err
		}
	}
	rows, err := run(mssqlSampleQuery(selStr, from, limit, sampleFirst, 0))
	out.Rows = rows
	return out, err
}
