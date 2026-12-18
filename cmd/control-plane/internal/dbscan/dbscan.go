// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package dbscan connects to the monitored database servers for read-only purposes and reads the schema metadata (database, table, column) and a limited
// number of sample values from the columns. There is one connector for each engine; classification (which column is sensitive) is not the job of this package,
// it belongs to internal/sensitive. The package only runs SELECT; identifiers come from the source (the engine's own
// catalog) and are still quoted. Credentials are removed from error messages.
package dbscan

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Motor kimlikleri.
const (
	PostgreSQL = "postgresql"
	MySQL      = "mysql"
	SQLServer  = "sqlserver"
	Oracle     = "oracle"
	MongoDB    = "mongodb"
	Couchbase  = "couchbase"
)

// TLS modes. Only verify protects against a man in the middle (MITM) on the network. prefer/require encrypt the connection but do not verify the certificate: someone in the middle can
// terminate TLS with their own certificate and see the scan account's authentication (the password itself, depending on the engine); for this reason they count as "unprotected".
// disable is deliberately a plain connection. On a target with a password entered no mode falls back to a plain (non-TLS) connection by itself: prefer behaves like require when there is a password
// (in Oracle prefer is a plain connection anyway). Detail: tlsguard.go.
const (
	TLSDisable = "disable" // plain connection
	TLSPrefer  = "prefer"  // TLS if the server supports it (the certificate is not verified, open to MITM); it does not fall back to a plain connection when there is a password
	TLSRequire = "require" // TLS mandatory (the certificate is not verified, open to MITM)
	TLSVerify  = "verify"  // TLS mandatory; the certificate is verified with the target's CA PEM (the system trust store if none) and the address
)

// DefaultTLS is the TLS mode of newly added targets and targets discovered from logs. Old records (prefer) are not changed automatically.
const DefaultTLS = TLSVerify

// Unprotected says that the mode does not verify the certificate, that is, that the connection (and the credential) is open to a man in the middle on the network.
func Unprotected(mode string) bool { return (Params{TLS: mode}).tlsMode() != TLSVerify }

// Engines are the supported engines (in the order of the UI selection list).
func Engines() []string {
	return []string{PostgreSQL, MySQL, SQLServer, Oracle, MongoDB, Couchbase}
}

// IsSystemDB: is it the engine's own system database (the scan deliberately skips these: they hold no user data).
func IsSystemDB(engine, name string) bool {
	n := strings.ToLower(strings.TrimSpace(name))
	switch engine {
	case MongoDB:
		return n == "admin" || n == "local" || n == "config"
	case MySQL:
		return n == "mysql" || n == "sys" || n == "information_schema" || n == "performance_schema"
	case SQLServer:
		return n == "master" || n == "tempdb" || n == "model" || n == "msdb"
	case PostgreSQL:
		return n == "template0" || n == "template1"
	}
	return false
}

// Supported says whether the engine can be scanned.
func Supported(engine string) bool {
	for _, e := range Engines() {
		if e == engine {
			return true
		}
	}
	return false
}

// Normalize converts the engine names in the records (POSTGRESQL, MS SQL SERVER, MONGODB...) to the connector ID; if not recognized the lowercase name is returned.
func Normalize(engine string) string {
	e := strings.ToLower(strings.TrimSpace(engine))
	switch {
	case strings.Contains(e, "postgre"):
		return PostgreSQL
	case strings.Contains(e, "mysql"), strings.Contains(e, "mariadb"):
		return MySQL
	case strings.Contains(e, "sqlserver"), strings.Contains(e, "sql server"), strings.Contains(e, "mssql"), strings.Contains(e, "azure sql"):
		return SQLServer
	case strings.Contains(e, "oracle"):
		return Oracle
	case strings.Contains(e, "mongo"):
		return MongoDB
	case strings.Contains(e, "couchbase"):
		return Couchbase
	}
	return e
}

// DefaultPort is the engine's default connection port (for Couchbase the N1QL query service).
func DefaultPort(engine string) int {
	switch engine {
	case PostgreSQL:
		return 5432
	case MySQL:
		return 3306
	case SQLServer:
		return 1433
	case Oracle:
		return 1521
	case MongoDB:
		return 27017
	case Couchbase:
		return 8093
	}
	return 0
}

// Params is the connection information to a server.
type Params struct {
	Engine   string
	Host     string
	Port     int
	Username string
	Password string
	// Service: Oracle service name; PostgreSQL maintenance database; SQL Server initial database; MongoDB authentication database (authSource).
	Service string
	TLS     string
	// CAPEM: the CA that verifies the server certificate in verify mode (PEM; for in-house / self-signed CAs). If empty the system trust store is used.
	CAPEM   string
	Timeout time.Duration // connect/login timeout (default 15 s)
	// LoginOnly: only connect and authenticate; no ping and no post-login statement, on success the connection is closed immediately and a closed session is returned
	// (login heartbeat, login.go).
	LoginOnly bool
}

func (p Params) timeout() time.Duration {
	if p.Timeout <= 0 {
		return 15 * time.Second
	}
	return p.Timeout
}

func (p Params) addr() string { return p.addrWith(p.Port) }

func (p Params) addrWith(port int) string { return net.JoinHostPort(p.Host, fmt.Sprint(port)) }

func (p Params) tlsMode() string {
	switch p.TLS {
	case TLSDisable, TLSRequire, TLSVerify:
		return p.TLS
	}
	return TLSPrefer
}

// noPlainFallback says that in "prefer" mode when the server does not support TLS it must not fall back to a plain connection: if there is a password it would go in the clear and be open even to passive
// eavesdropping on a plain connection, so prefer behaves like require when there is a password (unverified TLS is still open to an active MITM).
func (p Params) noPlainFallback() bool { return p.Password != "" }

// Column is the metadata of a column (document field).
type Column struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Nullable bool   `json:"nullable"`
}

// Table is the metadata of a table / view / collection.
type Table struct {
	Schema      string   `json:"schema"`
	Name        string   `json:"name"`
	Type        string   `json:"type"` // TABLE | VIEW | COLLECTION
	RowEstimate int64    `json:"row_estimate"`
	Columns     []Column `json:"columns"`
}

// Qualified gives the name "schema.table" ("table" if there is no schema).
func (t Table) Qualified() string {
	if t.Schema == "" {
		return t.Name
	}
	return t.Schema + "." + t.Name
}

// Sample is the sampled rows; Rows[i][j] is the value of column Columns[j] (NULL -> empty string).
type Sample struct {
	Columns []Column
	Rows    [][]string
}

// Session is an open server session. Methods are called one after another (not concurrently).
type Session interface {
	Version(ctx context.Context) (string, error)
	// Databases returns the non-system databases the account sees (Oracle: schemas; Couchbase: buckets).
	Databases(ctx context.Context) ([]string, error)
	// Tables returns the tables in the database with their columns (in schemaless engines the columns may be empty; Sample derives them).
	Tables(ctx context.Context, db string) ([]Table, error)
	// Sample reads at most limit rows from the table. If cols is empty (schemaless engines) the columns are derived from the sample.
	Sample(ctx context.Context, db string, t Table, cols []Column, limit int) (Sample, error)
	// Schemaless is true for engines (MongoDB, Couchbase) where the column metadata is derived only from the sample.
	Schemaless() bool
	Close() error
}

// Connector is an engine's session opener.
type Connector interface {
	Open(ctx context.Context, p Params) (Session, error)
}

var (
	regMu    sync.RWMutex
	registry = map[string]Connector{}
)

// Register registers an engine's connector (also used for a fake connector in tests).
func Register(engine string, c Connector) {
	regMu.Lock()
	defer regMu.Unlock()
	registry[engine] = c
}

// ConnectorFor returns the registered connector.
func ConnectorFor(engine string) (Connector, bool) {
	regMu.RLock()
	defer regMu.RUnlock()
	c, ok := registry[engine]
	return c, ok
}

// Open opens a session with the connector of the engine in the parameters. The password is removed from the error message and it is classified.
func Open(ctx context.Context, p Params) (Session, error) {
	if p.Host == "" {
		return nil, &Error{Kind: KindConfig, Msg: "sunucu adresi boş"}
	}
	c, ok := ConnectorFor(p.Engine)
	if !ok {
		return nil, &Error{Kind: KindUnsupported, Msg: "bu veritabanı motoru için tarama desteklenmiyor: " + p.Engine}
	}
	if p.Port <= 0 {
		p.Port = DefaultPort(p.Engine)
	}
	open := c.Open
	if p.LoginOnly {
		open = func(ctx context.Context, p Params) (Session, error) { return openLoginOnly(ctx, c, p) }
	}
	s, err := open(ctx, p)
	if err != nil {
		return nil, Wrap(err, p.Password)
	}
	return s, nil
}

// Error classes: the UI shows a separate guidance for each.
const (
	KindAuth        = "auth"        // user name/password invalid
	KindNetwork     = "network"     // the server cannot be reached / connection refused
	KindTLS         = "tls"         // TLS handshake / certificate
	KindPermission  = "permission"  // hesap yetkisiz
	KindTimeout     = "timeout"     // timeout
	KindConfig      = "config"      // wrong setting (address empty, no service name...)
	KindUnsupported = "unsupported" // engine/version not supported
	KindOther       = "other"
)

// Error is a classified scan error.
type Error struct {
	Kind string
	Msg  string
}

func (e *Error) Error() string { return e.Msg }

// Wrap classifies the raw error and makes it an *Error by removing the password.
func Wrap(err error, secrets ...string) error {
	if err == nil {
		return nil
	}
	var de *Error
	if errors.As(err, &de) {
		return &Error{Kind: de.Kind, Msg: Redact(de.Msg, secrets...)}
	}
	msg := Redact(err.Error(), secrets...)
	return &Error{Kind: classify(err, msg), Msg: msg}
}

// KindOf gives the class of the error (other if not classified).
func KindOf(err error) string {
	var de *Error
	if errors.As(err, &de) {
		return de.Kind
	}
	if err == nil {
		return ""
	}
	return classify(err, err.Error())
}

func classify(err error, msg string) string {
	l := strings.ToLower(msg)
	switch {
	// The TLS indications are tested before the timeout: drivers retry a failed TLS handshake until the timeout and the message contains "deadline exceeded";
	// if the real cause is TLS the user must see the TLS guidance instead of "timeout".
	case strings.Contains(l, "tls: "), strings.Contains(l, "x509:"), strings.Contains(l, "does not look like a tls handshake"), strings.Contains(l, "http response to https client"):
		return KindTLS
	case errors.Is(err, context.DeadlineExceeded), strings.Contains(l, "i/o timeout"), strings.Contains(l, "timed out"), strings.Contains(l, "deadline exceeded"), strings.Contains(l, "timeout"):
		return KindTimeout
	case strings.Contains(l, "password authentication failed"), strings.Contains(l, "access denied for user"), strings.Contains(l, "login failed for user"),
		strings.Contains(l, "ora-01017"), strings.Contains(l, "authentication failed"), strings.Contains(l, "auth error"), strings.Contains(l, "sasl"), strings.Contains(l, "invalid username or password"),
		strings.Contains(l, "no pg_hba.conf entry") && strings.Contains(l, "user"), strings.Contains(l, "unauthorized"), strings.Contains(l, "invalid credentials"):
		return KindAuth
	case strings.Contains(l, "ssl"), strings.Contains(l, "tls"), strings.Contains(l, "certificate"), strings.Contains(l, "x509"):
		return KindTLS
	case strings.Contains(l, "permission denied"), strings.Contains(l, "ora-00942"), strings.Contains(l, "ora-01031"), strings.Contains(l, "permission was denied"),
		strings.Contains(l, "command denied"), strings.Contains(l, "not authorized"), strings.Contains(l, "insufficient privileges"), strings.Contains(l, "select command denied"):
		return KindPermission
	case strings.Contains(l, "connection refused"), strings.Contains(l, "no route to host"), strings.Contains(l, "no such host"), strings.Contains(l, "network is unreachable"),
		strings.Contains(l, "connection reset"), strings.Contains(l, "dial tcp"), strings.Contains(l, "eof"), strings.Contains(l, "broken pipe"), strings.Contains(l, "server selection error"):
		return KindNetwork
	}
	return KindOther
}

// userinfoRE catches the "scheme://user:password@" pattern in the message. The authority part ends at the first '/', '?' or '#' character; like Go (url.Parse) it matches greedily up to the
// LAST '@' sign, so the part after an '@' inside the password is not left exposed either.
var userinfoRE = regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.\-]*://)[^/?#\s]*@`)

// secretVariants are the forms in which a password may be seen in error messages: raw, fully percent-encoded, query/path-encoded and URL userinfo-encoded
// (drivers write the connection address as it is in URL parse errors; Go leaves some symbols unencoded, which is why the forms differ).
func secretVariants(s string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(v string) {
		if len(v) >= 3 && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	add(s)
	add(urlEscape(s))
	add(url.QueryEscape(s))
	add(url.PathEscape(s))
	ui := url.UserPassword("u", s).String() // "u:<kodlu parola>"
	add(strings.TrimPrefix(ui, "u:"))
	return out
}

// Redact replaces the password in the message (and its URL-encoded forms) with "***"; it also masks the userinfo of every "scheme://user:password@" pattern.
func Redact(msg string, secrets ...string) string {
	for _, s := range secrets {
		if len(s) < 3 {
			continue // masking every letter of a very short password ("a") would make the message unreadable
		}
		for _, v := range secretVariants(s) {
			msg = strings.ReplaceAll(msg, v, "***")
		}
	}
	return userinfoRE.ReplaceAllString(msg, "${1}***@")
}

func urlEscape(s string) string {
	var b strings.Builder
	for _, c := range []byte(s) {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_', c == '.', c == '~':
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// ---- identifier quoting and helpers ----

func quoteDouble(s string) string   { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }
func quoteBacktick(s string) string { return "`" + strings.ReplaceAll(s, "`", "``") + "`" }
func quoteBracket(s string) string  { return "[" + strings.ReplaceAll(s, "]", "]]") + "]" }

// hostRE is the form accepted as a server name (RFC 1123 labels; the underscore is allowed for Windows names).
var hostRE = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9._-]{0,251}[A-Za-z0-9])?$`)

// resolveHost resolves the server name to addresses (replaceable in tests). If resolution fails the check is skipped: the real error shows when connecting.
var resolveHost = func(ctx context.Context, host string) []net.IP {
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil
	}
	out := make([]net.IP, 0, len(addrs))
	for _, a := range addrs {
		out = append(out, a.IP)
	}
	return out
}

func blockedIP(ip net.IP) bool {
	return ip.IsUnspecified() || ip.IsMulticast() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast()
}

// CheckTarget checks whether the target address can be scanned: only a server name or IP (no "address:port", brackets, whitespace or special characters;
// this form is strict because drivers may write the connection address in the error message); cloud metadata endpoints (169.254.0.0/16), the unspecified (0.0.0.0)
// and multicast addresses are rejected. Server names are resolved and names that resolve to these addresses are also rejected; names ending in a number (inet_aton forms:
// 2852039166, 0xa9fea9fe, 127.1) are not accepted, the IP must be written dotted. Private network addresses are allowed (scanning inside the customer network is normal use).
func CheckTarget(host string, port int) error {
	host = strings.TrimSpace(host)
	if host == "" {
		return errors.New("sunucu adresi zorunlu")
	}
	if port < 1 || port > 65535 {
		return errors.New("bağlantı noktası 1-65535 arasında olmalı")
	}
	if ip := net.ParseIP(host); ip != nil {
		if blockedIP(ip) {
			return errors.New("bu adres taranamaz (belirtilmemiş, çok noktalı yayın ya da bağlantı-yerel)")
		}
		return nil
	}
	if len(host) > 253 || !hostRE.MatchString(host) {
		return errors.New("sunucu adresi geçersiz: yalnızca sunucu adı ya da IP yazın (adres:port, boşluk ve özel karakter olmaz; bağlantı noktası ayrı alandadır)")
	}
	if last := host[strings.LastIndex(host, ".")+1:]; last == "" || last[0] < 'A' || (last[0] > 'Z' && last[0] < 'a') || last[0] > 'z' {
		return errors.New("sunucu adı bir harfle bitmeli (sayı biçimli adresler kabul edilmez); IP adresini noktalı biçimde yazın")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	for _, ip := range resolveHost(ctx, host) {
		if blockedIP(ip) {
			return fmt.Errorf("bu ad taranamayan bir adrese çözülüyor (%s): belirtilmemiş, çok noktalı yayın ya da bağlantı-yerel adresler taranamaz", ip)
		}
	}
	return nil
}

var serviceRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._$-]{0,127}$`)

// CheckService checks the form of the Oracle service name (it is restricted because it is embedded in the connection address). In other engines the name does not enter the connection address; only the length is limited.
func CheckService(engine, service string) error {
	service = strings.TrimSpace(service)
	if service == "" {
		return nil
	}
	if len(service) > 128 {
		return errors.New("servis/veritabanı adı en çok 128 karakter olabilir")
	}
	if engine == Oracle && !serviceRE.MatchString(service) {
		return errors.New("Oracle servis adı yalnızca harf, rakam, . _ - $ içerebilir")
	}
	return nil
}
