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
	goora "github.com/sijms/go-ora/v2"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

// This file is the deliberate single exception to the package's "SELECT only" rule: Sensitive Data -> Masking (internal/masking) asks for a WRITE connection to run the database's own
// masking commands (ALTER ... ADD MASKED, DBMS_REDACT, SECURITY LABEL, CREATE VIEW). These
// connections are opened NOT with the scan credential but with the masking credential entered separately for the target (scan_targets.masking_*); the TLS
// rules (tlsguard.go) are the same as in the scan. The application name is "qubesight-masking" so that it can be told apart in the DB-side audit records.

// WriteStatementTimeout is the maximum time of masking commands (the DDL lock wait is given to the driver separately).
const WriteStatementTimeout = 60 * time.Second

// OpenSQL opens a write-enabled connection pool (a single connection) in SQL engines (postgresql, mysql, sqlserver, oracle) and probes it.
// If db is empty the engine's default is used (SQL Server: Service or master; PostgreSQL: Service or postgres). In Oracle db is ignored
// (schema = user/owner).
func OpenSQL(ctx context.Context, p Params, db string) (*sql.DB, error) {
	if p.Host == "" {
		return nil, &Error{Kind: KindConfig, Msg: "sunucu adresi boş"}
	}
	if p.Port <= 0 {
		p.Port = DefaultPort(p.Engine)
	}
	var (
		conn *sql.DB
		err  error
	)
	switch p.Engine {
	case SQLServer:
		if db == "" {
			db = p.Service
		}
		if db == "" {
			db = "master"
		}
		enc := "true"
		if p.tlsMode() == TLSDisable {
			enc = "disable"
		}
		cfgConn, e := mssqlOpen(p, db, enc)
		conn, err = cfgConn, e
	case PostgreSQL:
		if db == "" {
			db = p.Service
		}
		if db == "" {
			db = "postgres"
		}
		conn, err = pgOpenWith(p, db, map[string]string{
			"statement_timeout":                   fmt.Sprint(int(WriteStatementTimeout.Milliseconds())),
			"lock_timeout":                        "5000",
			"idle_in_transaction_session_timeout": "120000",
			"application_name":                    "qubesight-masking",
		})
	case MySQL:
		cfg := mysql.NewConfig()
		cfg.User, cfg.Passwd = p.Username, p.Password
		cfg.Net, cfg.Addr = "tcp", p.addr()
		cfg.DBName = db
		cfg.Timeout = p.timeout()
		cfg.ReadTimeout = WriteStatementTimeout + 15*time.Second
		cfg.WriteTimeout = 30 * time.Second
		cfg.InterpolateParams = true
		cfg.AllowCleartextPasswords = false
		cfg.Collation = "utf8mb4_general_ci"
		if err = mysqlTLS(cfg, p); err != nil {
			return nil, err
		}
		if c, e := mysql.NewConnector(cfg); e == nil {
			conn = sql.OpenDB(c)
			conn.SetMaxOpenConns(1)
		} else {
			err = e
		}
	case Oracle:
		if strings.TrimSpace(p.Service) == "" {
			return nil, &Error{Kind: KindConfig, Msg: "Oracle servis adı gerekli"}
		}
		dc, e := goora.GetDefaultDriver().OpenConnector(oracleURL(p))
		if e != nil {
			return nil, Wrap(e, p.Password)
		}
		oc, ok := dc.(*goora.OracleConnector)
		if !ok {
			return nil, &Error{Kind: KindOther, Msg: "Oracle sürücüsü beklenmedik bağlayıcı döndürdü"}
		}
		if p.tlsMode() == TLSVerify && strings.TrimSpace(p.CAPEM) != "" {
			tc, e := p.clientTLS()
			if e != nil {
				return nil, e
			}
			oc.WithTLSConfig(tc)
		}
		conn = sql.OpenDB(oc)
		conn.SetMaxOpenConns(1)
	default:
		return nil, &Error{Kind: KindUnsupported, Msg: "bu motor için SQL yazma bağlantısı yok: " + p.Engine}
	}
	if err != nil {
		return nil, Wrap(err, p.Password)
	}
	pctx, cancel := context.WithTimeout(ctx, p.timeout()+5*time.Second)
	defer cancel()
	if err := conn.PingContext(pctx); err != nil {
		conn.Close()
		if errors.Is(err, mysql.ErrNoTLS) {
			return nil, errNoServerTLS
		}
		return nil, Wrap(err, p.Password)
	}
	return conn, nil
}

// OpenMongo connects to MongoDB with the TLS rules of the scan and returns the client (for masked views and role commands). The caller closes the client.
func OpenMongo(ctx context.Context, p Params) (*mongo.Client, error) {
	if p.Engine != MongoDB {
		return nil, &Error{Kind: KindUnsupported, Msg: "MongoDB değil: " + p.Engine}
	}
	s, err := Open(ctx, p)
	if err != nil {
		return nil, err
	}
	ms, ok := s.(*mongoSession)
	if !ok {
		_ = s.Close()
		return nil, &Error{Kind: KindOther, Msg: "MongoDB oturumu beklenmedik türde"}
	}
	return ms.client, nil
}
