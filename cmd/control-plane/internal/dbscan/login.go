// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package dbscan

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
	mssql "github.com/microsoft/go-mssqldb"
	goora "github.com/sijms/go-ora/v2"
)

// Login-only mode (Params.LoginOnly, 2.0.139 login heartbeat; docs/ALARMS_CLUSTER_SILENCE_AND_HOST.md AM1). The connection is opened, authenticated
// and closed IMMEDIATELY: no ping, no post-login statement (no session setting, version query, read-only transaction). Since the heartbeat works with a login that is
// deliberately going to fail, the usual result is a KindAuth error; if the login succeeds the returned session is already closed.
//
// By engine:
//   - PostgreSQL, MySQL, SQL Server: the driver's connector (driver.Connector.Connect) does only the handshake + authentication.
//   - Oracle: the go-ora connector; "SERVER LOCATION" is given as a constant (UTC), the driver skips the time zone query. If the login SUCCEEDS go-ora 2.9
//     reads the session's NLS settings once (nls_session_parameters); this happens only on unexpected success and the connection closes immediately.
//   - MongoDB: the driver verifies the identity in the connection handshake but opens the connection with the first command; for this reason a single harmless "ping" command is sent
//     (its result says only whether the identity was accepted).
//   - Couchbase: HTTP Basic authentication is in the request itself; a single harmless "SELECT 1" request is sent (401 = identity rejected).

// loginConnector is a connector that supports only login-only mode (the fake connectors in tests do not support it; they get Open with LoginOnly).
type loginConnector interface {
	Login(ctx context.Context, p Params) error
}

// loginSession is the closed session returned by a successful login-only attempt: none of its methods goes to the database.
type loginSession struct{}

var errLoginOnly = &Error{Kind: KindConfig, Msg: "yalnız giriş kipinde oturum kullanılamaz"}

func (loginSession) Version(context.Context) (string, error)         { return "", errLoginOnly }
func (loginSession) Databases(context.Context) ([]string, error)     { return nil, errLoginOnly }
func (loginSession) Schemaless() bool                                { return false }
func (loginSession) Close() error                                    { return nil }
func (loginSession) Tables(context.Context, string) ([]Table, error) { return nil, errLoginOnly }
func (loginSession) Sample(context.Context, string, Table, []Column, int) (Sample, error) {
	return Sample{}, errLoginOnly
}

func (pgConnector) Login(ctx context.Context, p Params) error {
	db := p.Service
	if db == "" {
		db = "postgres"
	}
	c, err := pgConnectorWith(p, db, nil, "qubesight-heartbeat")
	if err != nil {
		return err
	}
	cctx, cancel := context.WithTimeout(ctx, p.timeout())
	defer cancel()
	conn, err := c.Connect(cctx)
	if err != nil {
		return err
	}
	return conn.Close()
}

func (mysqlConnector) Login(ctx context.Context, p Params) error {
	cfg := mysql.NewConfig()
	cfg.User, cfg.Passwd = p.Username, p.Password
	cfg.Net, cfg.Addr = "tcp", p.addr()
	cfg.Timeout = p.timeout()
	cfg.ReadTimeout, cfg.WriteTimeout = p.timeout(), p.timeout()
	if err := mysqlTLS(cfg, p); err != nil {
		return err
	}
	cfg.AllowCleartextPasswords = false
	cfg.Collation = "utf8mb4_general_ci"
	// MaxAllowedPacket is constant in NewConfig (64 MiB): the driver does not make the @@max_allowed_packet query after login; Params is empty: no SET.
	connector, err := mysql.NewConnector(cfg)
	if err != nil {
		return err
	}
	cctx, cancel := context.WithTimeout(ctx, p.timeout())
	defer cancel()
	conn, err := connector.Connect(cctx)
	if err != nil {
		if errors.Is(err, mysql.ErrNoTLS) {
			return errNoServerTLS
		}
		return err
	}
	return conn.Close()
}

func (mssqlConnector) Login(ctx context.Context, p Params) error {
	enc := "true"
	if p.tlsMode() == TLSDisable {
		enc = "disable"
	}
	base := p.Service
	if base == "" {
		base = "master"
	}
	cfg, err := mssqlConfig(p, base, enc)
	if err != nil {
		return err
	}
	cctx, cancel := context.WithTimeout(ctx, p.timeout())
	defer cancel()
	conn, err := mssql.NewConnectorConfig(cfg).Connect(cctx)
	if err != nil {
		return err
	}
	return conn.Close()
}

func (oracleConnector) Login(ctx context.Context, p Params) error {
	if strings.TrimSpace(p.Service) == "" {
		return &Error{Kind: KindConfig, Msg: "Oracle servis adı gerekli"}
	}
	if err := CheckService(Oracle, p.Service); err != nil {
		return &Error{Kind: KindConfig, Msg: err.Error()}
	}
	opts := map[string]string{
		"CONNECT TIMEOUT": fmt.Sprint(int(p.timeout().Seconds())),
		"TIMEOUT":         fmt.Sprint(int(p.timeout().Seconds())),
		"SERVER LOCATION": "UTC", // constant server time zone: the driver skips the SYSTIMESTAMP query (AM1)
		"PROGRAM":         "qubesight-heartbeat",
	}
	switch p.tlsMode() {
	case TLSRequire:
		opts["SSL"], opts["SSL VERIFY"] = "true", "false"
	case TLSVerify:
		opts["SSL"], opts["SSL VERIFY"] = "true", "true"
	}
	dc, err := goora.GetDefaultDriver().OpenConnector(goora.BuildUrl(p.Host, p.Port, p.Service, p.Username, p.Password, opts))
	if err != nil {
		return err
	}
	oc, ok := dc.(*goora.OracleConnector)
	if !ok {
		return &Error{Kind: KindOther, Msg: "Oracle sürücüsü beklenmedik bağlayıcı döndürdü"}
	}
	if p.tlsMode() == TLSVerify && strings.TrimSpace(p.CAPEM) != "" {
		tc, err := p.clientTLS()
		if err != nil {
			return err
		}
		oc.WithTLSConfig(tc)
	}
	cctx, cancel := context.WithTimeout(ctx, p.timeout()+5*time.Second)
	defer cancel()
	conn, err := oc.Connect(cctx)
	if err != nil {
		return err
	}
	return conn.Close()
}

func (c mongoConnector) Login(ctx context.Context, p Params) error {
	// Open only connects and sends a single "ping" (authentication is in the connection handshake); there is no other command.
	s, err := c.Open(ctx, p)
	if err != nil {
		return err
	}
	return s.Close()
}

func (couchbaseConnector) Login(ctx context.Context, p Params) error {
	mode := p.tlsMode()
	if mode == TLSPrefer && p.noPlainFallback() {
		mode = TLSRequire
	}
	scheme, port := "http", p.Port
	var sess *couchbaseSession
	switch mode {
	case TLSRequire, TLSVerify:
		if port == DefaultPort(Couchbase) {
			port = 18093
		}
		tc, err := p.clientTLS()
		if err != nil {
			return err
		}
		scheme = "https"
		sess = &couchbaseSession{p: p, client: &http.Client{Transport: &http.Transport{TLSClientConfig: tc}, Timeout: p.timeout(),
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	default:
		sess = &couchbaseSession{p: p, client: &http.Client{Timeout: p.timeout(), CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	}
	sess.base = fmt.Sprintf("%s://%s", scheme, p.addrWith(port))
	defer sess.Close()
	cctx, cancel := context.WithTimeout(ctx, p.timeout())
	defer cancel()
	_, err := sess.query(cctx, "SELECT 1", nil)
	return err
}

// openLoginOnly: Open's login-only path.
func openLoginOnly(ctx context.Context, c Connector, p Params) (Session, error) {
	lc, ok := c.(loginConnector)
	if !ok {
		return c.Open(ctx, p) // fake connector: it sees the LoginOnly flag itself
	}
	if err := lc.Login(ctx, p); err != nil {
		return nil, err
	}
	return loginSession{}, nil
}
