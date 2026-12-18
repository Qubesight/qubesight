// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package dbscan

import (
	"context"
	"crypto/tls"
	"database/sql"
	"fmt"
	"strings"
	"sync"

	"github.com/lib/pq"
)

func init() { Register(PostgreSQL, pgConnector{}) }

type pgConnector struct{}

type pgSession struct {
	p    Params
	mu   sync.Mutex
	dbs  map[string]*sql.DB // database name -> connection (a PostgreSQL connection is bound to a single database)
	base string
}

// pgOwnTLS says that TLS will be set up with pgTLSDialer instead of the driver: require, verify and (when there is a password) prefer. This way if the server does not support TLS it does not fall back to a plain
// connection and in verify the target's CA PEM is applied (lib/pq takes the CA only from a file or together with a client certificate). In require/prefer the
// certificate is not verified: the connection is encrypted but someone who gets in between can take the password (with a clear text/MD5 request); these modes are shown as "unprotected".
func pgOwnTLS(p Params) bool {
	switch p.tlsMode() {
	case TLSRequire, TLSVerify:
		return true
	case TLSPrefer:
		return p.noPlainFallback()
	}
	return false
}

func pgOpen(p Params, db string) (*sql.DB, error) {
	// Runtime parameters: writing off, query time limited.
	return pgOpenWith(p, db, map[string]string{
		"default_transaction_read_only":       "on",
		"statement_timeout":                   fmt.Sprint(int(queryTimeout.Milliseconds())),
		"idle_in_transaction_session_timeout": "120000",
	})
}

// pgOpenWith is the form of pgOpen that can be given runtime parameters (rawdb.go: the masking write connection is not read-only).
func pgOpenWith(p Params, db string, runtime map[string]string) (*sql.DB, error) {
	c, err := pgConnectorWith(p, db, runtime, "qubesight-scan")
	if err != nil {
		return nil, err
	}
	conn := sql.OpenDB(c)
	conn.SetMaxOpenConns(1)
	conn.SetConnMaxLifetime(0)
	return conn, nil
}

// pgConnectorWith builds the driver connector (the TLS mode according to pgOwnTLS). The login-only mode (login.go) uses this directly.
func pgConnectorWith(p Params, db string, runtime map[string]string, app string) (*pq.Connector, error) {
	sslMode := pq.SSLModeDisable
	var tlsCfg *tls.Config
	if pgOwnTLS(p) {
		c, err := p.clientTLS()
		if err != nil {
			return nil, err
		}
		tlsCfg = c // TLS is built by pgTLSDialer; the driver takes the connection as TLS (sslmode=disable)
	} else if p.tlsMode() == TLSPrefer {
		sslMode = pq.SSLModePrefer // no password: nothing to protect is sent, a plain connection if there is no TLS
	}
	// The connection address (URL/DSN) is not built: since the credential is not embedded in a text it cannot leak into the driver's error messages either.
	cfg := pq.Config{
		Host:            p.Host,
		Port:            uint16(p.Port),
		Database:        db,
		User:            p.Username,
		Password:        p.Password,
		SSLMode:         sslMode,
		ConnectTimeout:  p.timeout(),
		ApplicationName: app,
		Runtime:         runtime,
	}
	c, err := pq.NewConnectorConfig(cfg)
	if err != nil {
		return nil, err
	}
	if tlsCfg != nil {
		c.Dialer(pgTLSDialer{timeout: p.timeout(), cfg: tlsCfg})
	}
	return c, nil
}

func (pgConnector) Open(ctx context.Context, p Params) (Session, error) {
	var lastErr error
	for _, name := range sortedFirst(p.Service, "postgres", "template1") {
		db, err := pgOpen(p, name)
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
			if strings.Contains(err.Error(), "does not exist") { // no maintenance database: try the next one
				continue
			}
			return nil, err
		}
		return &pgSession{p: p, dbs: map[string]*sql.DB{name: db}, base: name}, nil
	}
	return nil, lastErr
}

// sortedFirst deduplicates the non-empty names preserving order.
func sortedFirst(names ...string) []string {
	var out []string
	seen := map[string]bool{}
	for _, n := range names {
		if n != "" && !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	return out
}

func (s *pgSession) Schemaless() bool { return false }

func (s *pgSession) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, db := range s.dbs {
		_ = db.Close()
	}
	s.dbs = map[string]*sql.DB{}
	return nil
}

func (s *pgSession) conn(ctx context.Context, db string) (*sql.DB, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c, ok := s.dbs[db]; ok {
		return c, nil
	}
	// When a database is finished its connection is released (the session accesses databases one after another): only the first (maintenance) connection and the one currently being scanned stay open;
	// scanning on a server with hundreds of databases does not fill the server's connection limit.
	for name, old := range s.dbs {
		if name != s.base {
			_ = old.Close()
			delete(s.dbs, name)
		}
	}
	c, err := pgOpen(s.p, db)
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

func (s *pgSession) Version(ctx context.Context) (string, error) {
	c, err := s.conn(ctx, s.base)
	if err != nil {
		return "", err
	}
	var v string
	qctx, cancel := withTimeout(ctx)
	defer cancel()
	if err := c.QueryRowContext(qctx, `SELECT version()`).Scan(&v); err != nil {
		return "", err
	}
	return v, nil
}

func (s *pgSession) Databases(ctx context.Context) ([]string, error) {
	c, err := s.conn(ctx, s.base)
	if err != nil {
		return nil, err
	}
	qctx, cancel := withTimeout(ctx)
	defer cancel()
	rows, err := c.QueryContext(qctx, `SELECT datname FROM pg_database WHERE datallowconn AND NOT datistemplate AND has_database_privilege(datname, 'CONNECT') ORDER BY datname`)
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

func (s *pgSession) Tables(ctx context.Context, db string) ([]Table, error) {
	c, err := s.conn(ctx, db)
	if err != nil {
		return nil, err
	}
	qctx, cancel := withTimeout(ctx)
	defer cancel()
	rows, err := c.QueryContext(qctx, `SELECT c.table_schema, c.table_name, t.table_type, c.column_name,
		CASE WHEN c.data_type IN ('USER-DEFINED','ARRAY') THEN c.udt_name ELSE c.data_type END, c.is_nullable
		FROM information_schema.columns c
		JOIN information_schema.tables t ON t.table_schema = c.table_schema AND t.table_name = c.table_name
		WHERE c.table_schema NOT IN ('pg_catalog','information_schema') AND c.table_schema NOT LIKE 'pg_toast%' AND c.table_schema NOT LIKE 'pg_temp_%'
		  AND t.table_type IN ('BASE TABLE','VIEW')
		ORDER BY c.table_schema, c.table_name, c.ordinal_position`)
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
	// Materialized views are not in information_schema: they are added from pg_catalog, those with SELECT privilege (counted as views).
	if mr, err := c.QueryContext(qctx, `SELECT n.nspname, c.relname, 'VIEW', a.attname, format_type(a.atttypid, a.atttypmod), CASE WHEN a.attnotnull THEN 'NO' ELSE 'YES' END
		FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped
		WHERE c.relkind = 'm' AND n.nspname NOT IN ('pg_catalog','information_schema') AND n.nspname NOT LIKE 'pg_toast%' AND has_table_privilege(c.oid, 'SELECT')
		ORDER BY n.nspname, c.relname, a.attnum`); err == nil {
		for mr.Next() {
			var r colRow
			if mr.Scan(&r.schema, &r.table, &r.ttype, &r.col, &r.dtype, &r.nullable) == nil {
				raw = append(raw, r)
			}
		}
		mr.Close()
	}
	tables := groupTables(raw, func(t string) string {
		if t == "VIEW" {
			return "VIEW"
		}
		return "TABLE"
	})
	// Row count estimate (statistics; no count is made)
	est := map[string]int64{}
	if er, err := c.QueryContext(qctx, `SELECT n.nspname, c.relname, c.reltuples::bigint FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE c.relkind IN ('r','p','m')`); err == nil {
		for er.Next() {
			var ns, rel string
			var n int64
			if er.Scan(&ns, &rel, &n) == nil {
				est[ns+"\x00"+rel] = n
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

func (s *pgSession) Sample(ctx context.Context, db string, t Table, cols []Column, limit int) (Sample, error) {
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
		sel[i] = fmt.Sprintf("left(%s::text, %d)", quoteDouble(col.Name), cellCap)
	}
	from := quoteDouble(t.Schema) + "." + quoteDouble(t.Name)
	run := func(q string) ([][]string, error) {
		qctx, cancel := withTimeout(ctx)
		defer cancel()
		tx, err := c.BeginTx(qctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			return nil, err
		}
		defer tx.Rollback()
		rows, err := tx.QueryContext(qctx, q)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		return scanStrings(rows, len(cols))
	}
	mode, p := sampleModeFor(t, limit, true)
	selStr := strings.Join(sel, ", ")
	if mode != sampleFirst {
		got, err := run(pgSampleQuery(selStr, from, limit, mode, p))
		if err == nil && mode == sampleBlocks && 2*len(got) < limit && p < 99 { // the selected pages are sparse: enlarge the percentage and once more
			if more, err2 := run(pgSampleQuery(selStr, from, limit, mode, min(99, p*10))); err2 == nil && len(more) > len(got) {
				got = more
			}
		}
		if err == nil && (len(got) > 0 || mode == sampleShuffle) {
			out.Rows = got
			return out, nil
		}
		if err != nil && ctx.Err() != nil {
			return out, err
		}
	}
	rows, err := run(pgSampleQuery(selStr, from, limit, sampleFirst, 0))
	out.Rows = rows
	return out, err
}
