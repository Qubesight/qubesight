// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package dbscan

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

// Login-only mode (AM1) on real servers: no statement is run even on a successful login; the returned session is closed.
// Environment: QUBESIGHT_TEST_HB_PG_ADDR / _ADMIN / _LOG (PostgreSQL), QUBESIGHT_TEST_HB_MYSQL_ADDR / _ADMIN (MySQL). Skipped if absent.

func hostPort(t *testing.T, addr string) (string, int) {
	t.Helper()
	i := strings.LastIndex(addr, ":")
	var p int
	if _, err := fmt.Sscan(addr[i+1:], &p); err != nil || i < 0 {
		t.Fatalf("adres: %s", addr)
	}
	return addr[:i], p
}

func TestLoginOnlyRunsNoStatementPostgres(t *testing.T) {
	addr, admin, logPath := os.Getenv("QUBESIGHT_TEST_HB_PG_ADDR"), os.Getenv("QUBESIGHT_TEST_HB_PG_ADMIN"), os.Getenv("QUBESIGHT_TEST_HB_PG_LOG")
	if addr == "" || admin == "" || logPath == "" {
		t.Skip("QUBESIGHT_TEST_HB_PG_* tanımlı değil")
	}
	adb, err := sql.Open("postgres", admin)
	if err != nil {
		t.Fatal(err)
	}
	defer adb.Close()
	user := fmt.Sprintf("hbprobe%d", time.Now().UnixNano()%1e6)
	for _, q := range []string{
		`CREATE ROLE ` + user + ` LOGIN PASSWORD 'probe-pw-1'`,
		`ALTER ROLE ` + user + ` SET log_statement = 'all'`, // every statement of this user goes to the log
	} {
		if _, err := adb.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { _, _ = adb.Exec(`DROP ROLE IF EXISTS ` + user) })
	host, port := hostPort(t, addr)
	p := Params{Engine: PostgreSQL, Host: host, Port: port, Service: "postgres", TLS: TLSDisable, Username: user, Password: "probe-pw-1", Timeout: 5 * time.Second}
	// First the usual Open: the statements go to the log (proof that the check itself works correctly).
	s, err := Open(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	time.Sleep(300 * time.Millisecond)
	if n := countLines(t, logPath, user+"@", "statement:"); n == 0 {
		t.Fatal("sınama düzeneği: olağan Open'ın ifadeleri günlükte görünmeli")
	}
	before := countLines(t, logPath, user+"@", "statement:")
	p.LoginOnly = true
	s, err = Open(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Version(context.Background()); err == nil {
		t.Fatal("yalnız giriş oturumu kullanılamamalı")
	}
	_ = s.Close()
	time.Sleep(300 * time.Millisecond)
	if after := countLines(t, logPath, user+"@", "statement:"); after != before {
		t.Fatalf("yalnız giriş kipi ifade çalıştırdı: %d → %d", before, after)
	}
}

func TestLoginOnlyRunsNoStatementMySQL(t *testing.T) {
	addr, admin := os.Getenv("QUBESIGHT_TEST_HB_MYSQL_ADDR"), os.Getenv("QUBESIGHT_TEST_HB_MYSQL_ADMIN")
	if addr == "" || admin == "" {
		t.Skip("QUBESIGHT_TEST_HB_MYSQL_* tanımlı değil")
	}
	adb, err := sql.Open("mysql", admin)
	if err != nil {
		t.Fatal(err)
	}
	defer adb.Close()
	adb.SetMaxOpenConns(1)
	user := fmt.Sprintf("hbprobe%d", time.Now().UnixNano()%1e6)
	for _, q := range []string{
		`CREATE USER '` + user + `'@'%' IDENTIFIED BY 'probe-pw-1'`,
		`SET GLOBAL log_output = 'TABLE'`, `SET GLOBAL general_log = 'ON'`,
	} {
		if _, err := adb.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		_, _ = adb.Exec(`SET GLOBAL general_log = 'OFF'`)
		_, _ = adb.Exec(`DROP USER IF EXISTS '` + user + `'@'%'`)
	})
	host, port := hostPort(t, addr)
	count := func(kind string) int {
		var n int
		if err := adb.QueryRow(`SELECT count(*) FROM mysql.general_log WHERE command_type = ? AND (user_host LIKE ? OR CONVERT(argument USING utf8mb4) LIKE ?)`,
			kind, user+"[%", user+"@%").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	p := Params{Engine: MySQL, Host: host, Port: port, TLS: TLSDisable, Username: user, Password: "probe-pw-1", Timeout: 5 * time.Second}
	s, err := Open(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	if count("Query") == 0 {
		t.Fatal("sınama düzeneği: olağan Open'ın ifadeleri genel günlükte görünmeli")
	}
	q0, c0 := count("Query"), count("Connect")
	p.LoginOnly = true
	s, err = Open(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	time.Sleep(200 * time.Millisecond)
	if q1, c1 := count("Query"), count("Connect"); q1 != q0 || c1 != c0+1 {
		t.Fatalf("yalnız giriş: Query %d→%d (değişmemeli), Connect %d→%d (bir artmalı)", q0, q1, c0, c1)
	}
}

func countLines(t *testing.T, path, a, b string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, l := range strings.Split(string(data), "\n") {
		if strings.Contains(l, a) && strings.Contains(l, b) {
			n++
		}
	}
	return n
}
