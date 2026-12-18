// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package dbscan

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	goora "github.com/sijms/go-ora/v2"
)

func init() { Register(Oracle, oracleConnector{}) }

type oracleConnector struct{}

type oracleSession struct {
	db         *sql.DB
	maintained map[string]bool // Oracle's own schemas (not scanned)
}

// oracleSystemOwners are the known system schemas for versions without an ORACLE_MAINTAINED column (11g).
var oracleSystemOwners = []string{"ANONYMOUS", "APPQOSSYS", "AUDSYS", "CTXSYS", "DBSNMP", "DIP", "DVF", "DVSYS", "EXFSYS", "FLOWS_FILES", "GGSYS", "GSMADMIN_INTERNAL", "GSMCATUSER",
	"GSMUSER", "LBACSYS", "MDDATA", "MDSYS", "MGMT_VIEW", "OJVMSYS", "OLAPSYS", "ORACLE_OCM", "ORDDATA", "ORDPLUGINS", "ORDSYS", "OUTLN", "OWBSYS", "PUBLIC", "REMOTE_SCHEDULER_AGENT",
	"SI_INFORMTN_SCHEMA", "SPATIAL_CSW_ADMIN_USR", "SPATIAL_WFS_ADMIN_USR", "SYS", "SYSBACKUP", "SYSDG", "SYSKM", "SYSMAN", "SYSRAC", "SYSTEM", "WMSYS", "XDB", "XS$NULL"}

func oracleURL(p Params) string {
	opts := map[string]string{
		"CONNECT TIMEOUT": fmt.Sprint(int(p.timeout().Seconds())),
		"TIMEOUT":         fmt.Sprint(int(queryTimeout.Seconds()) + 15),
	}
	switch p.tlsMode() {
	case TLSRequire:
		opts["SSL"], opts["SSL VERIFY"] = "true", "false"
	case TLSVerify:
		opts["SSL"], opts["SSL VERIFY"] = "true", "true"
	}
	return goora.BuildUrl(p.Host, p.Port, p.Service, p.Username, p.Password, opts)
}

func (oracleConnector) Open(ctx context.Context, p Params) (Session, error) {
	if strings.TrimSpace(p.Service) == "" {
		return nil, &Error{Kind: KindConfig, Msg: "Oracle servis adı gerekli"}
	}
	if err := CheckService(Oracle, p.Service); err != nil {
		return nil, &Error{Kind: KindConfig, Msg: err.Error()}
	}
	dc, err := goora.GetDefaultDriver().OpenConnector(oracleURL(p)) // the same driver instance as with sql.Open("oracle", ...)
	if err != nil {
		return nil, err
	}
	conn, ok := dc.(*goora.OracleConnector)
	if !ok {
		return nil, &Error{Kind: KindOther, Msg: "Oracle sürücüsü beklenmedik bağlayıcı döndürdü"}
	}
	// verify + the target's CA: the driver builds TLS with this setting (it fills in the server name itself). If there is no CA the driver verifies with the system trust store (SSL VERIFY).
	if p.tlsMode() == TLSVerify && strings.TrimSpace(p.CAPEM) != "" {
		tc, err := p.clientTLS()
		if err != nil {
			return nil, err
		}
		conn.WithTLSConfig(tc)
	}
	db := sql.OpenDB(conn)
	db.SetMaxOpenConns(1)
	db.SetConnMaxLifetime(time.Hour)
	pctx, cancel := context.WithTimeout(ctx, p.timeout()+5*time.Second)
	defer cancel()
	if err := db.PingContext(pctx); err != nil {
		db.Close()
		return nil, err
	}
	s := &oracleSession{db: db, maintained: map[string]bool{}}
	for _, o := range oracleSystemOwners {
		s.maintained[o] = true
	}
	// 12c+: the exact list is taken from the ORACLE_MAINTAINED column; in versions without it the static list remains.
	qctx, cancel2 := withTimeout(ctx)
	defer cancel2()
	if rows, err := db.QueryContext(qctx, `SELECT username FROM all_users WHERE oracle_maintained = 'Y'`); err == nil {
		for rows.Next() {
			var u string
			if rows.Scan(&u) == nil {
				s.maintained[u] = true
			}
		}
		rows.Close()
	}
	return s, nil
}

func (s *oracleSession) Schemaless() bool { return false }
func (s *oracleSession) Close() error     { return s.db.Close() }

func (s *oracleSession) Version(ctx context.Context) (string, error) {
	qctx, cancel := withTimeout(ctx)
	defer cancel()
	var v string
	if err := s.db.QueryRowContext(qctx, `SELECT banner FROM v$version WHERE ROWNUM = 1`).Scan(&v); err != nil {
		// If there is no v$version privilege: the product version (product_component_version is open to everyone)
		if err2 := s.db.QueryRowContext(qctx, `SELECT version FROM product_component_version WHERE ROWNUM = 1`).Scan(&v); err2 != nil {
			return "", err
		}
		v = "Oracle Database " + v
	}
	return v, nil
}

// Databases returns, as the "database" unit in Oracle, the schemas (owners) that have accessible tables/views.
func (s *oracleSession) Databases(ctx context.Context) ([]string, error) {
	qctx, cancel := withTimeout(ctx)
	defer cancel()
	rows, err := s.db.QueryContext(qctx, `SELECT DISTINCT owner FROM all_objects WHERE object_type IN ('TABLE','VIEW') ORDER BY owner`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var o string
		if err := rows.Scan(&o); err != nil {
			return nil, err
		}
		if s.maintained[o] || strings.HasPrefix(o, "APEX_") || strings.HasPrefix(o, "FLOWS_") {
			continue
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

func (s *oracleSession) Tables(ctx context.Context, owner string) ([]Table, error) {
	qctx, cancel := withTimeout(ctx)
	defer cancel()
	rows, err := s.db.QueryContext(qctx, `SELECT c.table_name, o.object_type, c.column_name, c.data_type, c.nullable
		FROM all_tab_columns c
		JOIN all_objects o ON o.owner = c.owner AND o.object_name = c.table_name AND o.object_type IN ('TABLE','VIEW')
		WHERE c.owner = :1 AND c.table_name NOT LIKE 'BIN$%' AND c.table_name NOT LIKE 'DR$%' AND c.table_name NOT LIKE 'MLOG$%' AND c.table_name NOT LIKE 'RUPD$%'
		ORDER BY c.table_name, c.column_id`, owner)
	if err != nil {
		return nil, err
	}
	var raw []colRow
	for rows.Next() {
		var r colRow
		if err := rows.Scan(&r.table, &r.ttype, &r.col, &r.dtype, &r.nullable); err != nil {
			rows.Close()
			return nil, err
		}
		r.schema = ""
		raw = append(raw, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	tables := groupTables(raw, func(t string) string {
		if strings.EqualFold(t, "VIEW") {
			return "VIEW"
		}
		return "TABLE"
	})
	est := map[string]int64{}
	if er, err := s.db.QueryContext(qctx, `SELECT table_name, NVL(num_rows, -1) FROM all_tables WHERE owner = :1`, owner); err == nil {
		for er.Next() {
			var tb string
			var n int64
			if er.Scan(&tb, &n) == nil {
				est[tb] = n
			}
		}
		er.Close()
	}
	for i := range tables {
		tables[i].Schema = owner // In Oracle schema = owner; the "database" unit is also the owner
		if n, ok := est[tables[i].Name]; ok {
			tables[i].RowEstimate = n
		}
	}
	return tables, nil
}

func oracleCell(col Column) string {
	q := quoteDouble(col.Name)
	switch strings.ToUpper(col.Type) {
	case "CLOB", "NCLOB":
		return fmt.Sprintf("DBMS_LOB.SUBSTR(%s, %d, 1)", q, cellCap)
	}
	return fmt.Sprintf("SUBSTR(TO_CHAR(%s), 1, %d)", q, cellCap)
}

func (s *oracleSession) Sample(ctx context.Context, owner string, t Table, cols []Column, limit int) (Sample, error) {
	cols = limitCols(cols)
	out := Sample{Columns: cols}
	if len(cols) == 0 || limit <= 0 {
		return out, nil
	}
	sel := make([]string, len(cols))
	for i, col := range cols {
		sel[i] = oracleCell(col)
	}
	schema := t.Schema
	if schema == "" {
		schema = owner
	}
	from := quoteDouble(schema) + "." + quoteDouble(t.Name)
	run := func(q string) ([][]string, error) {
		qctx, cancel := withTimeout(ctx)
		defer cancel()
		rows, err := s.db.QueryContext(qctx, q)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		return scanStrings(rows, len(cols))
	}
	selStr := strings.Join(sel, ", ")
	if mode, p := sampleModeFor(t, limit, true); mode != sampleFirst {
		got, err := run(oracleSampleQuery(selStr, from, limit, mode, p))
		if err == nil && (len(got) > 0 || mode == sampleShuffle) {
			out.Rows = got
			return out, nil
		}
		if err != nil && ctx.Err() != nil {
			return out, err
		}
	}
	rows, err := run(oracleSampleQuery(selStr, from, limit, sampleFirst, 0))
	out.Rows = rows
	return out, err
}
