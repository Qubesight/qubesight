// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package dirsync

// Live test: against a real PostgreSQL / MySQL server. Skipped if QS_TEST_PG_ADDR (host:port), QS_TEST_PG_USER, QS_TEST_PG_PASSWORD and
// QS_TEST_MYSQL_ADDR, QS_TEST_MYSQL_USER, QS_TEST_MYSQL_PASSWORD are not defined. The servers are disposable containers; the tests
// set up the `personel` table in the `hr` database. For the product's own PostgreSQL QUBESIGHT_TEST_POSTGRES_ADMIN_DSN is also needed.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"
	_ "github.com/lib/pq"

	"github.com/qubesight/control-plane/internal/dbscan"
	"github.com/qubesight/control-plane/internal/directory"
)

type liveSrv struct {
	engine, host string
	port         int
	user, pw     string
}

func liveFrom(t *testing.T, engine, prefix string) liveSrv {
	t.Helper()
	addr := os.Getenv(prefix + "_ADDR")
	if addr == "" {
		t.Skip(prefix + "_ADDR tanımlı değil; canlı sınama atlandı")
	}
	h, p, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(p)
	return liveSrv{engine, h, port, os.Getenv(prefix + "_USER"), os.Getenv(prefix + "_PASSWORD")}
}

func (l liveSrv) input(db, query string) Input {
	return Input{Name: "HR " + l.engine, Engine: l.engine, Host: l.host, Port: l.port, Database: db, Username: l.user, Password: l.pw,
		TLSMode: dbscan.TLSDisable, // deliberate: there is no TLS in the container (the administrator explicitly chooses the plain connection)
		Query:   query}
}

const personelQuery = "SELECT sicil, ad, soyad, eposta, bolum, yonetici_sicil FROM personel"

func seedPersonel(t *testing.T, db *sql.DB, engine string) {
	t.Helper()
	stmts := []string{
		`DROP TABLE IF EXISTS personel`,
		`CREATE TABLE personel (sicil VARCHAR(20) PRIMARY KEY, ad VARCHAR(50), soyad VARCHAR(50), eposta VARCHAR(100), bolum VARCHAR(50), yonetici_sicil VARCHAR(20))`,
		`INSERT INTO personel VALUES ('u1042','Ayşe','YÄ±lmaz','ayse.yilmaz@example.com','Finans','u0100')`,
		`INSERT INTO personel VALUES ('u0100','Mehmet','Kaya','mehmet.kaya@example.com','Finans',NULL)`,
		`INSERT INTO personel VALUES ('u0300','Zeynep','Şahin','zeynep.sahin@example.com','BT','u0100')`,
		`INSERT INTO personel VALUES ('u0400','Bozuk','Posta','bozuk-posta','BT','u0100')`,
		`INSERT INTO personel VALUES ('u0500','Giden','Kişi','giden@example.com','İK','u0100')`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	if engine == "postgresql" {
		if _, err := db.Exec(`DROP SEQUENCE IF EXISTS qs_seq`); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`CREATE SEQUENCE qs_seq`); err != nil {
			t.Fatal(err)
		}
	}
}

func openLivePG(t *testing.T, l liveSrv) *sql.DB {
	t.Helper()
	admin, err := sql.Open("postgres", fmt.Sprintf("host=%s port=%d user=%s password=%s dbname=postgres sslmode=disable", l.host, l.port, l.user, l.pw))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = admin.Exec(`CREATE DATABASE hr`)
	admin.Close()
	db, err := sql.Open("postgres", fmt.Sprintf("host=%s port=%d user=%s password=%s dbname=hr sslmode=disable", l.host, l.port, l.user, l.pw))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func count(t *testing.T, db *sql.DB, q string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(q).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestLivePostgresFlow(t *testing.T) {
	l := liveFrom(t, "postgresql", "QS_TEST_PG")
	hr := openLivePG(t, l)
	seedPersonel(t, hr, "postgresql")
	ctx := context.Background()
	svc, dir, _ := pgEnv(t) // the product's own PostgreSQL (QUBESIGHT_TEST_POSTGRES_ADMIN_DSN)

	// 1) connection test; the password does not enter the error message
	if r, err := svc.Test(ctx, 0, l.input("hr", personelQuery)); err != nil || !r.OK || !strings.Contains(r.Version, "PostgreSQL") {
		t.Fatalf("%v %+v", err, r)
	}
	bad := l.input("hr", personelQuery)
	bad.Password = "yanlis-parola-9"
	_, err := svc.Test(ctx, 0, bad)
	var se *SyncError
	if !errors.As(err, &se) || se.Kind != dbscan.KindAuth || strings.Contains(se.TR+se.EN, "yanlis-parola-9") {
		t.Fatalf("wrong password: %v", err)
	}
	// SEC-02: in the default (verify) mode the password does NOT GO to a server without TLS: the connection is rejected
	strict := l.input("hr", personelQuery)
	strict.TLSMode = dbscan.TLSVerify
	if _, err := svc.Test(ctx, 0, strict); err == nil {
		t.Fatal("verify mode against a server without TLS must fail")
	} else if se = Friendly(err, l.pw); strings.Contains(se.TR+se.EN, l.pw) {
		t.Fatal("password leaked")
	}

	// 2) preview: mapping, counts, a bad e-mail
	in := l.input("hr", personelQuery)
	p, err := svc.Preview(ctx, 0, in)
	if err != nil {
		t.Fatal(err)
	}
	if p.Counts.Read != 5 || p.Counts.Create != 4 || p.Counts.Errors != 1 || p.Mapping["employee_no"] != "sicil" || p.Mapping["manager_ref"] != "yonetici_sicil" {
		t.Fatalf("%+v %v", p.Counts, p.Mapping)
	}
	var u1042 directory.Account
	for _, r := range p.Rows {
		if r.Account.DBUser == "u1042" {
			u1042 = r.Account
		}
	}
	if u1042.Name != "Ayşe YÄ±lmaz" || u1042.ManagerMail != "mehmet.kaya@example.com" || u1042.Department != "Finans" {
		t.Fatalf("%+v", u1042)
	}
	if len(p.Errors) != 1 || p.Errors[0].Account.DBUser != "u0400" || p.Errors[0].Field != "mail" || p.Errors[0].ErrorEN == "" {
		t.Fatalf("%+v", p.Errors)
	}
	if n, _ := dir.All(ctx); len(n) != 0 {
		t.Fatal("preview must not write")
	}

	// 3) save + sync
	src, err := svc.Store.Create(ctx, in, "admin", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	res, err := svc.Sync(ctx, src.ID, "admin", TriggerManual)
	if err != nil || res.Counts.Create != 4 {
		t.Fatalf("%v %+v", err, res.Counts)
	}
	// 4) change in the source: one gone, one changed, the bad e-mail fixed; sync again
	for _, s := range []string{`DELETE FROM personel WHERE sicil='u0500'`, `UPDATE personel SET eposta='ayse.yeni@example.com' WHERE sicil='u1042'`, `UPDATE personel SET eposta='bozuk@example.com' WHERE sicil='u0400'`} {
		if _, err := hr.Exec(s); err != nil {
			t.Fatal(err)
		}
	}
	res, err = svc.Sync(ctx, src.ID, "admin", TriggerManual)
	if err != nil || res.Counts.Update != 1 || res.Counts.Create != 1 || res.Counts.Removed != 1 || res.Counts.Errors != 0 {
		t.Fatalf("%v %+v", err, res.Counts)
	}
	all, _ := dir.All(ctx)
	by := map[string]directory.Account{}
	for _, a := range all {
		by[a.DBUser] = a
	}
	if by["u0500"].SourceState != "gone" || by["u0500"].Mail != "giden@example.com" || by["u1042"].Mail != "ayse.yeni@example.com" || by["u0400"].Mail != "bozuk@example.com" {
		t.Fatalf("%+v", by)
	}

	// 5) read-only: even a direct connector call that bypasses the protection cannot write
	params := paramsFrom("postgresql", l.host, l.port, "hr", l.user, l.pw, dbscan.TLSDisable, "")
	for name, q := range map[string]string{
		"insert-in-cte": `WITH x AS (INSERT INTO personel VALUES ('u9','X','Y','x@y.io','Z',NULL) RETURNING sicil) SELECT sicil FROM x`,
		"nextval":       `SELECT nextval('qs_seq')`,
		"plain-insert":  `INSERT INTO personel VALUES ('u9','X','Y','x@y.io','Z',NULL)`,
		"two-statement": `SELECT 1; INSERT INTO personel VALUES ('u9','X','Y','x@y.io','Z',NULL)`,
	} {
		if _, err := dbscan.RunQuery(ctx, params, dbscan.QueryRequest{SQL: q}); err == nil {
			t.Errorf("%s must fail at the connector (read-only transaction)", name)
		}
	}
	if n := count(t, hr, `SELECT count(*) FROM personel WHERE sicil='u9'`); n != 0 {
		t.Fatalf("a hidden write got through: %d", n)
	}
	if v := count(t, hr, `SELECT last_value::int FROM qs_seq`); v != 1 {
		t.Fatalf("nextval advanced the sequence: %d", v)
	}
	// ... and in the product's protection an INSERT inside a CTE is rejected already at save time
	hidden := l.input("hr", `WITH x AS (INSERT INTO personel VALUES ('u9','X','Y','x@y.io','Z',NULL) RETURNING sicil) SELECT sicil FROM x`)
	var ve *ValidationError
	if _, err := svc.Store.Create(ctx, func() Input { h := hidden; h.Name = "hidden"; return h }(), "admin", time.Now()); !errors.As(err, &ve) || ve.Field != "query" {
		t.Fatalf("guard at save: %v", err)
	}
	// a query corrupted by hand in the database after saving: it is rejected again at run time
	if _, err := svc.Store.db().Exec(`UPDATE directory_db_sources SET query_sql=$2 WHERE id=$1`, src.ID, hidden.Query); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Sync(ctx, src.ID, "admin", TriggerManual); err == nil || count(t, hr, `SELECT count(*) FROM personel WHERE sicil='u9'`) != 0 {
		t.Fatalf("guard at run: %v", err)
	}
	if got, _ := svc.Store.Get(ctx, src.ID); got.LastState != StateFailed || got.LastErrorEN == "" {
		t.Fatalf("%+v", got)
	}

	// 6) timeout (a connector call without protection; pg_sleep is already forbidden on the product path)
	t0 := time.Now()
	_, err = dbscan.RunQuery(ctx, params, dbscan.QueryRequest{SQL: `SELECT count(*) FROM generate_series(1, 2000000000)`, Timeout: 1500 * time.Millisecond})
	if err == nil || time.Since(t0) > 15*time.Second {
		t.Fatalf("timeout must stop the query quickly: %v after %v", err, time.Since(t0))
	}
	if k := dbscan.KindOf(err); k != dbscan.KindTimeout {
		t.Logf("timeout error kind = %s (%v)", k, err)
	}

	// 7) column limit and value length
	if _, err := dbscan.RunQuery(ctx, params, dbscan.QueryRequest{SQL: `SELECT 1 a, 2 b, 3 c`, MaxCols: 2}); err == nil || dbscan.KindOf(err) != dbscan.KindConfig {
		t.Fatalf("column cap: %v", err)
	}
	r, err := dbscan.RunQuery(ctx, params, dbscan.QueryRequest{SQL: `SELECT repeat('ş', 1000) AS v`, MaxValueLen: 10})
	if err != nil || len([]rune(r.Rows[0][0])) != 10 || r.ValueTruncated != 1 {
		t.Fatalf("%v %+v", err, r)
	}
}

func TestLivePostgresRowCap(t *testing.T) {
	l := liveFrom(t, "postgresql", "QS_TEST_PG")
	hr := openLivePG(t, l)
	seedPersonel(t, hr, "postgresql")
	ctx := context.Background()
	params := paramsFrom("postgresql", l.host, l.port, "hr", l.user, l.pw, dbscan.TLSDisable, "")
	r, err := dbscan.RunQuery(ctx, params, dbscan.QueryRequest{SQL: `SELECT g AS n FROM generate_series(1, 500) g`, MaxRows: 100})
	if err != nil || len(r.Rows) != 100 || !r.Truncated {
		t.Fatalf("%v rows=%d trunc=%v", err, len(r.Rows), r.Truncated)
	}
	// the product's default limit is 200,000: a result of 200,100 rows is truncated and the PREVIEW says so
	svc := &Service{Query: dbscan.RunQuery, Open: dbscan.TestOpen, Now: time.Now,
		ExistingFn: func(ctx context.Context) (map[string]directory.Account, error) {
			return map[string]directory.Account{}, nil
		}}
	in := l.input("hr", `SELECT 'u' || g AS sicil, 'Ad' AS ad, 'Soyad' AS soyad, 'u' || g || '@example.com' AS eposta FROM generate_series(1, 200100) g`)
	p, err := svc.Preview(ctx, 0, in)
	if err != nil || p.Counts.Read != directory.SyncMaxRows || !p.Counts.Truncated || p.Counts.Create != directory.SyncMaxRows {
		t.Fatalf("%v %+v", err, p.Counts)
	}
}

func TestLiveMySQLFlow(t *testing.T) {
	l := liveFrom(t, "mysql", "QS_TEST_MYSQL")
	hr, err := sql.Open("mysql", fmt.Sprintf("%s:%s@tcp(%s:%d)/hr?charset=utf8mb4", l.user, l.pw, l.host, l.port))
	if err != nil {
		t.Fatal(err)
	}
	defer hr.Close()
	seedPersonel(t, hr, "mysql")
	ctx := context.Background()
	svc := &Service{Query: dbscan.RunQuery, Open: dbscan.TestOpen, Now: time.Now,
		ExistingFn: func(ctx context.Context) (map[string]directory.Account, error) {
			return map[string]directory.Account{}, nil
		}}
	in := l.input("hr", personelQuery)
	if r, err := svc.Test(ctx, 0, in); err != nil || !r.OK {
		t.Fatalf("%v %+v", err, r)
	}
	p, err := svc.Preview(ctx, 0, in)
	if err != nil || p.Counts.Read != 5 || p.Counts.Create != 4 || p.Counts.Errors != 1 {
		t.Fatalf("%v %+v", err, p.Counts)
	}
	for _, r := range p.Rows {
		if r.Account.DBUser == "u1042" && (r.Account.Name != "Ayşe YÄ±lmaz" || r.Account.ManagerMail != "mehmet.kaya@example.com") {
			t.Fatalf("%+v", r.Account)
		}
	}
	params := paramsFrom("mysql", l.host, l.port, "hr", l.user, l.pw, dbscan.TLSDisable, "")
	for name, q := range map[string]string{
		"insert":        `INSERT INTO personel VALUES ('u9','X','Y','x@y.io','Z',NULL)`,
		"two-statement": `SELECT 1; INSERT INTO personel VALUES ('u9','X','Y','x@y.io','Z',NULL)`,
		"create":        `CREATE TABLE qs_x (a INT)`,
	} {
		if _, err := dbscan.RunQuery(ctx, params, dbscan.QueryRequest{SQL: q}); err == nil {
			t.Errorf("%s must fail (read-only transaction / single statement)", name)
		}
	}
	if n := count(t, hr, `SELECT count(*) FROM personel WHERE sicil='u9'`); n != 0 {
		t.Fatalf("hidden write: %d", n)
	}
	t0 := time.Now()
	_, err = dbscan.RunQuery(ctx, params, dbscan.QueryRequest{SQL: `SELECT SLEEP(30)`, Timeout: 1500 * time.Millisecond})
	if time.Since(t0) > 15*time.Second {
		t.Fatalf("timeout did not stop the query: %v", time.Since(t0))
	}
	t.Logf("mysql sleep(30) with 1.5 s timeout: err=%v after %v", err, time.Since(t0))
	r, err := dbscan.RunQuery(ctx, params, dbscan.QueryRequest{SQL: `SELECT n FROM (SELECT 1 n UNION SELECT 2 UNION SELECT 3 UNION SELECT 4) t`, MaxRows: 2})
	if err != nil || len(r.Rows) != 2 || !r.Truncated {
		t.Fatalf("%v %+v", err, r)
	}
}
