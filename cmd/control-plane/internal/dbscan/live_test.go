// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package dbscan

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
	_ "github.com/lib/pq"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// Fake (but algorithm-passing) test data: not real person/card data.
var (
	fixCards  = []string{"4111111111111111", "5500005555555559", "378282246310005", "4012888888881881", "6011111111111117"}
	fixTCKN   = []string{"10000000146", "12345678950", "11111111110"}
	fixEmails = []string{"ali@example.com", "ayse.kaya@firma.com.tr", "x_y@sub.domain.org"}
)

// ---- PostgreSQL ----

type pgLive struct {
	admin    *sql.DB
	host     string
	port     int
	dbName   string
	role     string
	password string
}

func pgLiveFixture(t *testing.T) *pgLive {
	t.Helper()
	dsn := os.Getenv("QUBESIGHT_TEST_POSTGRES_ADMIN_DSN")
	if dsn == "" {
		t.Skip("QUBESIGHT_TEST_POSTGRES_ADMIN_DSN yok")
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	host, portStr, err := net.SplitHostPort(u.Host)
	if err != nil {
		host, portStr = u.Host, "5432"
	}
	port, _ := strconv.Atoi(portStr)
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if err := admin.PingContext(ctx); err != nil {
		t.Skipf("PostgreSQL erişilemiyor: %v", err)
	}
	f := &pgLive{admin: admin, host: host, port: port, dbName: "qs_scan_" + randHex(4), role: "qs_scan_ro_" + randHex(4), password: "Pw-" + randHex(10)}
	if _, err := admin.ExecContext(ctx, `CREATE DATABASE `+f.dbName); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		_, _ = admin.ExecContext(c, `DROP DATABASE IF EXISTS `+f.dbName+` WITH (FORCE)`)
		_, _ = admin.ExecContext(c, `DROP ROLE IF EXISTS `+f.role)
		admin.Close()
	})
	// Connect to the database as administrator and set up the schema
	adminURL := *u
	adminURL.Path = "/" + f.dbName
	db, err := sql.Open("postgres", adminURL.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	stmts := []string{
		`CREATE TABLE public.customers (id serial PRIMARY KEY, full_name text, email text, tckn text, card_no varchar(32), notes text, created_at timestamptz DEFAULT now())`,
		`CREATE TABLE public.orders (id serial PRIMARY KEY, total numeric(12,2), status text, created_at timestamptz DEFAULT now())`,
		`CREATE SCHEMA finance`,
		`CREATE TABLE finance.accounts (id serial PRIMARY KEY, iban text, balance numeric(14,2))`,
		`CREATE TABLE public.secret_table (id int, v text)`, // role SELECT yetkisi verilmeyecek
		`CREATE VIEW public.v_customers AS SELECT id, email FROM public.customers`,
		`CREATE MATERIALIZED VIEW public.mv_customers AS SELECT id, email FROM public.customers`,
	}
	for _, s := range stmts {
		if _, err := db.ExecContext(ctx, s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	for i := 0; i < 30; i++ {
		card, tc, mail := fixCards[i%len(fixCards)], fixTCKN[i%len(fixTCKN)], fixEmails[i%len(fixEmails)]
		if _, err := db.ExecContext(ctx, `INSERT INTO public.customers (full_name, email, tckn, card_no, notes) VALUES ($1,$2,$3,$4,$5)`,
			fmt.Sprintf("Ali Yılmaz %d", i), mail, tc, card, "serbest metin "+fmt.Sprint(i)); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, `INSERT INTO public.orders (total, status) VALUES ($1, 'NEW')`, 10+i); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, `INSERT INTO finance.accounts (iban, balance) VALUES ('TR330006100519786457841326', $1)`, 100*i); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO public.secret_table VALUES (1, 'x')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `REFRESH MATERIALIZED VIEW public.mv_customers`); err != nil {
		t.Fatal(err)
	}
	grants := []string{
		fmt.Sprintf(`CREATE ROLE %s LOGIN PASSWORD '%s'`, f.role, f.password),
		fmt.Sprintf(`GRANT CONNECT ON DATABASE %s TO %s`, f.dbName, f.role),
		fmt.Sprintf(`GRANT USAGE ON SCHEMA public, finance TO %s`, f.role),
		fmt.Sprintf(`GRANT SELECT ON public.customers, public.orders, public.v_customers, public.mv_customers, finance.accounts TO %s`, f.role),
	}
	for _, g := range grants {
		if _, err := f.admin.ExecContext(ctx, g); err != nil && !strings.Contains(g, "GRANT SELECT") && !strings.Contains(g, "GRANT USAGE") {
			t.Fatalf("%s: %v", g, err)
		}
	}
	// The GRANTs must work in the new database: retry with the administrator connection
	for _, g := range grants[2:] {
		if _, err := db.ExecContext(ctx, g); err != nil {
			t.Fatalf("%s: %v", g, err)
		}
	}
	return f
}

// The live test servers have no TLS: because prefer does not fall back to a plain connection when there is a password (SEC-02 R2), the plain connection is chosen explicitly.
func (f *pgLive) params() Params {
	return Params{Engine: PostgreSQL, Host: f.host, Port: f.port, Username: f.role, Password: f.password, TLS: TLSDisable, Timeout: 20 * time.Second}
}

func TestPostgresConnectorAgainstLiveServer(t *testing.T) {
	f := pgLiveFixture(t)
	ctx := context.Background()
	s, err := Open(ctx, f.params())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if v, err := s.Version(ctx); err != nil || !strings.Contains(v, "PostgreSQL") {
		t.Fatalf("sürüm: %q %v", v, err)
	}
	if s.Schemaless() {
		t.Fatal("PostgreSQL şemalıdır")
	}
	dbs, err := s.Databases(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, d := range dbs {
		if d == f.dbName {
			found = true
		}
		if d == "template0" || d == "template1" {
			t.Fatalf("şablon veritabanı listelenmemeli: %v", dbs)
		}
	}
	if !found {
		t.Fatalf("%s veritabanı listede yok: %v", f.dbName, dbs)
	}
	tables, err := s.Tables(ctx, f.dbName)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]Table{}
	for _, tb := range tables {
		byName[tb.Qualified()] = tb
	}
	for _, want := range []string{"public.customers", "public.orders", "public.v_customers", "public.mv_customers", "finance.accounts"} {
		if _, ok := byName[want]; !ok {
			t.Fatalf("%s listelenmedi: %v", want, keys(byName))
		}
	}
	if _, ok := byName["public.secret_table"]; ok {
		t.Fatal("SELECT yetkisi olmayan tablo üst veride görünmemeli (yetki farkındalığı)")
	}
	if mv := byName["public.mv_customers"]; mv.Type != "VIEW" || len(mv.Columns) != 2 || mv.Columns[1].Name != "email" {
		t.Fatalf("gerçekleştirilmiş görünüm listelenmeli (görünüm olarak): %+v", mv)
	}
	if msmp, err := s.Sample(ctx, f.dbName, byName["public.mv_customers"], byName["public.mv_customers"].Columns, 5); err != nil || len(msmp.Rows) != 5 || !strings.Contains(msmp.Rows[0][1], "@") {
		t.Fatalf("gerçekleştirilmiş görünüm örneklenebilmeli: %+v %v", msmp, err)
	}
	cust := byName["public.customers"]
	if cust.Type != "TABLE" || byName["public.v_customers"].Type != "VIEW" || len(cust.Columns) != 7 || cust.Columns[3].Name != "tckn" || cust.Columns[4].Type != "character varying" {
		t.Fatalf("customers üst verisi: %+v", cust)
	}
	smp, err := s.Sample(ctx, f.dbName, cust, cust.Columns[:6], 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(smp.Rows) != 10 || len(smp.Rows[0]) != 6 || smp.Rows[0][3] != "10000000146" || !strings.Contains(smp.Rows[0][2], "@") {
		t.Fatalf("örnek: %+v", smp.Rows)
	}
	if smp, _ = s.Sample(ctx, f.dbName, cust, cust.Columns, 0); len(smp.Rows) != 0 {
		t.Fatal("limit 0 satır dönmemeli")
	}
	// an unauthorized table cannot be sampled -> privilege error class
	_, err = s.Sample(ctx, f.dbName, Table{Schema: "public", Name: "secret_table"}, []Column{{Name: "v", Type: "text"}}, 5)
	if KindOf(Wrap(err)) != KindPermission {
		t.Fatalf("yetkisiz tablo: %v", err)
	}
	// write attempt (the connector does not write; verify the read-only transaction mode)
	c, _ := s.(*pgSession).conn(ctx, f.dbName)
	if _, err := c.ExecContext(ctx, `INSERT INTO public.orders (total) VALUES (1)`); err == nil {
		t.Fatal("oturum salt okunur olmalı (default_transaction_read_only)")
	}
}

// Scanning on a server with hundreds of databases must not fill the server's connection limit: when a database is finished its connection is released.
func TestPostgresReleasesConnectionsBetweenDatabases(t *testing.T) {
	f := pgLiveFixture(t)
	ctx := context.Background()
	var extra []string
	for i := 0; i < 4; i++ {
		name := fmt.Sprintf("qs_scan_x%d_%s", i, randHex(3))
		if _, err := f.admin.ExecContext(ctx, `CREATE DATABASE `+name); err != nil {
			t.Fatal(err)
		}
		extra = append(extra, name)
	}
	t.Cleanup(func() {
		for _, n := range extra {
			_, _ = f.admin.Exec(`DROP DATABASE IF EXISTS ` + n + ` WITH (FORCE)`)
		}
	})
	s, err := Open(ctx, f.params())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	open := func() int {
		var n int
		for i := 0; i < 20; i++ { // it may take a while for the server to notice the closed socket
			if err := f.admin.QueryRowContext(ctx, `SELECT count(*) FROM pg_stat_activity WHERE usename = $1 AND application_name = 'qubesight-scan'`, f.role).Scan(&n); err != nil {
				t.Fatal(err)
			}
			if n <= 2 {
				return n
			}
			time.Sleep(250 * time.Millisecond)
		}
		return n
	}
	for _, db := range append([]string{f.dbName}, extra...) {
		if _, err := s.Tables(ctx, db); err != nil {
			t.Fatalf("%s: %v", db, err)
		}
		if n := open(); n > 2 {
			t.Fatalf("%s tablolarından sonra %d açık bağlantı var: yalnızca ilk (bakım) ve şu an taranan açık kalmalı", db, n)
		}
	}
}

func TestPostgresErrorClasses(t *testing.T) {
	f := pgLiveFixture(t)
	ctx := context.Background()
	bad := f.params()
	bad.Password = "yanlis-parola-xyz"
	_, err := Open(ctx, bad)
	if KindOf(err) != KindAuth || strings.Contains(err.Error(), "yanlis-parola-xyz") {
		t.Fatalf("yanlış parola auth olmalı ve parolayı sızdırmamalı: %v", err)
	}
	dead := f.params()
	dead.Port = 1 // a port nobody is listening on
	dead.Timeout = 3 * time.Second
	if _, err := Open(ctx, dead); KindOf(err) != KindNetwork && KindOf(err) != KindTimeout {
		t.Fatalf("ulaşılamayan bağlantı noktası: %v", err)
	}
}

func keys[T any](m map[string]T) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

// ---- MySQL ----

type myLive struct {
	admin    *sql.DB
	host     string
	port     int
	schema   string
	user     string
	password string
}

func mysqlLiveFixture(t *testing.T) *myLive {
	t.Helper()
	dsn := os.Getenv("QUBESIGHT_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("QUBESIGHT_TEST_MYSQL_DSN yok")
	}
	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.DBName = ""
	cfg.Timeout = 8 * time.Second
	admin, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	if err := admin.PingContext(ctx); err != nil {
		t.Skipf("MySQL erişilemiyor: %v", err)
	}
	host, portStr, _ := net.SplitHostPort(cfg.Addr)
	port, _ := strconv.Atoi(portStr)
	f := &myLive{admin: admin, host: host, port: port, schema: "qs_scan_" + randHex(4), user: "qs_scan_" + randHex(4), password: "Pw-" + randHex(10)}
	t.Cleanup(func() {
		c, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		_, _ = admin.ExecContext(c, "DROP SCHEMA IF EXISTS `"+f.schema+"`")
		_, _ = admin.ExecContext(c, fmt.Sprintf("DROP USER IF EXISTS '%s'@'%%'", f.user))
		admin.Close()
	})
	stmts := []string{
		"CREATE SCHEMA `" + f.schema + "`",
		"CREATE TABLE `" + f.schema + "`.customers (id int AUTO_INCREMENT PRIMARY KEY, full_name varchar(80), email varchar(120), tckn varchar(11), card_no varchar(32), notes text)",
		"CREATE TABLE `" + f.schema + "`.orders (id int AUTO_INCREMENT PRIMARY KEY, total decimal(12,2), status varchar(10))",
		"CREATE TABLE `" + f.schema + "`.secret_table (id int, v text)",
	}
	for _, s := range stmts {
		if _, err := admin.ExecContext(ctx, s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	for i := 0; i < 30; i++ {
		if _, err := admin.ExecContext(ctx, "INSERT INTO `"+f.schema+"`.customers (full_name, email, tckn, card_no, notes) VALUES (?,?,?,?,?)",
			fmt.Sprintf("Ali Yılmaz %d", i), fixEmails[i%len(fixEmails)], fixTCKN[i%len(fixTCKN)], fixCards[i%len(fixCards)], "serbest metin"); err != nil {
			t.Fatal(err)
		}
		if _, err := admin.ExecContext(ctx, "INSERT INTO `"+f.schema+"`.orders (total, status) VALUES (?, 'NEW')", 10+i); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := admin.ExecContext(ctx, "INSERT INTO `"+f.schema+"`.secret_table VALUES (1, 'x')"); err != nil {
		t.Fatal(err)
	}
	for _, g := range []string{
		fmt.Sprintf("CREATE USER '%s'@'%%' IDENTIFIED BY '%s'", f.user, f.password),
		fmt.Sprintf("GRANT SELECT ON `%s`.customers TO '%s'@'%%'", f.schema, f.user),
		fmt.Sprintf("GRANT SELECT ON `%s`.orders TO '%s'@'%%'", f.schema, f.user),
	} {
		if _, err := admin.ExecContext(ctx, g); err != nil {
			t.Fatalf("%s: %v", g, err)
		}
	}
	return f
}

func (f *myLive) params() Params {
	return Params{Engine: MySQL, Host: f.host, Port: f.port, Username: f.user, Password: f.password, TLS: TLSDisable, Timeout: 15 * time.Second}
}

func TestMySQLConnectorAgainstLiveServer(t *testing.T) {
	f := mysqlLiveFixture(t)
	ctx := context.Background()
	s, err := Open(ctx, f.params())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if v, err := s.Version(ctx); err != nil || v == "" {
		t.Fatalf("sürüm: %q %v", v, err)
	}
	dbs, err := s.Databases(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, d := range dbs {
		if d == f.schema {
			found = true
		}
		if d == "mysql" || d == "information_schema" || d == "performance_schema" || d == "sys" {
			t.Fatalf("sistem şeması listelenmemeli: %v", dbs)
		}
	}
	if !found {
		t.Fatalf("%s listede yok: %v", f.schema, dbs)
	}
	tables, err := s.Tables(ctx, f.schema)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]Table{}
	for _, tb := range tables {
		byName[tb.Name] = tb
	}
	if _, ok := byName["secret_table"]; ok {
		t.Fatal("yetkisiz tablo görünmemeli")
	}
	cust, ok := byName["customers"]
	if !ok || cust.Type != "TABLE" || len(cust.Columns) != 6 || cust.Columns[3].Name != "tckn" || cust.Columns[3].Type != "varchar" {
		t.Fatalf("customers: %+v (%v)", cust, keys(byName))
	}
	smp, err := s.Sample(ctx, f.schema, cust, cust.Columns, 7)
	if err != nil {
		t.Fatal(err)
	}
	if len(smp.Rows) != 7 || len(smp.Rows[0]) != 6 || !strings.Contains(smp.Rows[0][2], "@") || len(smp.Rows[0][3]) != 11 {
		t.Fatalf("örnek: %+v", smp.Rows)
	}
	if _, err := s.Sample(ctx, f.schema, Table{Name: "secret_table"}, []Column{{Name: "v", Type: "text"}}, 5); KindOf(Wrap(err)) != KindPermission {
		t.Fatalf("yetkisiz tablo: %v", err)
	}
	// salt-okunur oturum
	if _, err := s.(*mysqlSession).conn.ExecContext(ctx, "INSERT INTO `"+f.schema+"`.orders (total) VALUES (1)"); err == nil {
		t.Fatal("oturum salt okunur olmalı")
	}
	bad := f.params()
	bad.Password = "yanlis-parola-xyz"
	if _, err := Open(ctx, bad); KindOf(err) != KindAuth || strings.Contains(err.Error(), "yanlis-parola-xyz") {
		t.Fatalf("yanlış parola: %v", err)
	}
}

// ---- MongoDB ----
//
// Optional live test: QUBESIGHT_TEST_MONGODB_FIXTURE is the JSON file of the environment produced with "go run ./tools/scanfixture -engine mongodb -out file.json"
// (a disposable database + a read-only account with the roles in the help: readAnyDatabase + clusterMonitor).

type mongoFixture struct {
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Database string `json:"database"`
	Username string `json:"username"`
	Password string `json:"password"`
}

func TestMongoConnectorAgainstLiveServer(t *testing.T) {
	path := os.Getenv("QUBESIGHT_TEST_MONGODB_FIXTURE")
	if path == "" {
		t.Skip("QUBESIGHT_TEST_MONGODB_FIXTURE yok (go run ./tools/scanfixture -engine mongodb -out dosya.json)")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var f mongoFixture
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	p := Params{Engine: MongoDB, Host: f.Host, Port: f.Port, Username: f.Username, Password: f.Password, TLS: TLSDisable, Timeout: 20 * time.Second}

	// Connecting to a server without TLS in "prefer" mode must be short (the TLS attempt is limited to 6 s), then it falls back to a plain connection.
	started := time.Now()
	s, err := Open(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	el := time.Since(started)
	t.Logf("prefer kipinde düz sunucuya bağlanma süresi: %v", el.Round(10*time.Millisecond))
	if el > 12*time.Second {
		t.Fatalf("prefer kipinde düz sunucuya bağlanma %v sürdü (TLS denemesi sınırlı olmalı)", el)
	}
	if v, err := s.Version(ctx); err != nil || !strings.HasPrefix(v, "MongoDB ") {
		t.Fatalf("sürüm: %q %v", v, err)
	}
	if !s.Schemaless() {
		t.Fatal("MongoDB şemasızdır")
	}
	dbs, err := s.Databases(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, d := range dbs {
		found = found || d == f.Database
		if d == "admin" || d == "local" || d == "config" {
			t.Fatalf("sistem veritabanı listelenmemeli: %v", dbs)
		}
	}
	if !found {
		t.Fatalf("%s veritabanı listede yok: %v", f.Database, dbs)
	}
	tables, err := s.Tables(ctx, f.Database)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]Table{}
	for _, tb := range tables {
		byName[tb.Name] = tb
	}
	for _, want := range []string{"customers", "orders", "notes", "empty"} {
		if tb, ok := byName[want]; !ok || tb.Type != "COLLECTION" {
			t.Fatalf("%s koleksiyonu listelenmedi: %+v", want, byName)
		}
	}
	if byName["customers"].RowEstimate != 30 || byName["empty"].RowEstimate != 0 {
		t.Fatalf("satır tahmini: customers=%d empty=%d", byName["customers"].RowEstimate, byName["empty"].RowEstimate)
	}
	smp, err := s.Sample(ctx, f.Database, byName["customers"], nil, 10)
	if err != nil {
		t.Fatal(err)
	}
	idx := map[string]int{}
	typ := map[string]string{}
	for i, c := range smp.Columns {
		idx[c.Name], typ[c.Name] = i, c.Type
	}
	for _, want := range []string{"full_name", "contact.email", "contact.phones", "card.number", "tckn", "emails", "created"} {
		if _, ok := idx[want]; !ok {
			t.Fatalf("%s alanı çıkarılmadı: %+v", want, smp.Columns)
		}
	}
	if len(smp.Rows) != 10 || typ["contact.phones"] != "array" || typ["emails"] != "array" || typ["created"] != "timestamp" || typ["tckn"] != "string" {
		t.Fatalf("örnek/tür çıkarımı: rows=%d types=%v", len(smp.Rows), typ)
	}
	// The Mongo sample is randomly ordered with $sample: instead of the first document, the row that carries the fields of the known first document is searched for in the sample (2.0.138: the test was flaky because it assumed an order).
	knownDoc := false
	for _, row := range smp.Rows {
		if row[idx["tckn"]] == "10000000146" && row[idx["card.number"]] == "4111111111111111" && row[idx["contact.phones"]] == "0532 111 22 33,0533 222 33 44" &&
			strings.Contains(row[idx["contact.email"]], "@") {
			knownDoc = true
			break
		}
	}
	if !knownDoc {
		t.Fatalf("bilinen belge örnekte yok: %v", smp.Rows)
	}
	for _, row := range smp.Rows {
		if !strings.Contains(row[idx["contact.email"]], "@") {
			t.Fatalf("e-postasız belge: %v", row)
		}
	}
	// document array: the fields of the first element under "path.field"
	osmp, err := s.Sample(ctx, f.Database, byName["orders"], nil, 5)
	if err != nil {
		t.Fatal(err)
	}
	oidx := map[string]int{}
	for i, c := range osmp.Columns {
		oidx[c.Name] = i
	}
	if _, ok := oidx["items.sku"]; !ok || osmp.Rows[0][oidx["items.sku"]] != "A1" {
		t.Fatalf("iç içe belge dizisi: %+v %v", osmp.Columns, osmp.Rows)
	}
	if esmp, err := s.Sample(ctx, f.Database, byName["empty"], nil, 5); err != nil || len(esmp.Rows) != 0 {
		t.Fatalf("boş koleksiyon: %+v %v", esmp, err)
	}

	// A server without TLS while TLS is mandatory: reported as a TLS error, not a timeout (the UI shows the TLS guidance).
	tlsReq := p
	tlsReq.TLS, tlsReq.Timeout = TLSRequire, 4*time.Second
	if _, err := Open(ctx, tlsReq); err == nil || KindOf(err) != KindTLS {
		t.Fatalf("require + düz sunucu TLS hatası olmalı: %v (%s)", err, KindOf(err))
	}
	// Wrong password: authentication error (it does not fall back to a plain connection and hide the real cause); the password does not appear in the message.
	bad := p
	bad.Password = "yanlis-parola-123"
	if _, err := Open(ctx, bad); err == nil || KindOf(err) != KindAuth || strings.Contains(err.Error(), bad.Password) {
		t.Fatalf("yanlış parola: %v (%s)", err, KindOf(err))
	}
	// The roles in the help are really read-only: a write with the same account is rejected.
	rw, err := mongo.Connect(options.Client().SetHosts([]string{net.JoinHostPort(f.Host, fmt.Sprint(f.Port))}).SetDirect(true).
		SetAuth(options.Credential{Username: f.Username, Password: f.Password, AuthSource: "admin"}))
	if err != nil {
		t.Fatal(err)
	}
	defer rw.Disconnect(ctx)
	if _, err := rw.Database(f.Database).Collection("customers").InsertOne(ctx, bson.D{{Key: "x", Value: 1}}); err == nil {
		t.Fatal("readAnyDatabase + clusterMonitor hesabı yazamamalı")
	}
}
