// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package dbscan

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"testing"
)

func TestNormalizeAndDefaults(t *testing.T) {
	cases := map[string]string{
		"POSTGRESQL": PostgreSQL, "PostgreSQL 14": PostgreSQL, "MYSQL": MySQL, "MariaDB": MySQL, "MS SQL SERVER": SQLServer, "SQLSERVER": SQLServer, "Azure SQL": SQLServer,
		"ORACLE": Oracle, "MONGODB": MongoDB, "COUCHBASE": Couchbase, "DB2": "db2", " HANA ": "hana",
	}
	for in, want := range cases {
		if got := Normalize(in); got != want {
			t.Errorf("Normalize(%q) = %q, beklenen %q", in, got, want)
		}
	}
	for _, e := range Engines() {
		if DefaultPort(e) == 0 || !Supported(e) {
			t.Errorf("%s: varsayılan bağlantı noktası ve destek bildirimi beklenir", e)
		}
	}
	if Supported("db2") || DefaultPort("db2") != 0 {
		t.Fatal("desteklenmeyen motor")
	}
}

func TestCheckTarget(t *testing.T) {
	ok := [][2]any{{"192.0.2.10", 5432}, {"db.internal.example", 1433}, {"10.0.0.5", 3306}, {"localhost", 5432}, {"::1", 5432}}
	for _, c := range ok {
		if err := CheckTarget(c[0].(string), c[1].(int)); err != nil {
			t.Errorf("%v kabul edilmeli: %v", c, err)
		}
	}
	bad := [][2]any{{"", 5432}, {"169.254.169.254", 80}, {"0.0.0.0", 5432}, {"224.0.0.1", 80}, {"host name", 5432}, {"a/b", 5432}, {"u@host", 5432}, {"10.0.0.5", 0}, {"10.0.0.5", 70000}, {"fe80::1", 5432},
		// strict form because drivers may write the address in the error message: address:port, brackets, special characters and number-form names are rejected
		{"10.0.0.5:5432", 5432}, {"[10.0.0.5]", 5432}, {"[::1]", 5432}, {"db host", 5432}, {"db'host", 5432}, {"db;host", 5432}, {"host\\inst", 5432}, {"host?x=1", 5432}, {"host#1", 5432},
		{"2852039166", 80}, {"0xa9fea9fe", 80}, {"127.1", 80}, {"10.0.0", 80}, {"-host", 5432}, {"host-", 5432}, {"host.", 5432}, {"ho$t", 5432}}
	for _, c := range bad {
		if err := CheckTarget(c[0].(string), c[1].(int)); err == nil {
			t.Errorf("%v reddedilmeli", c)
		}
	}
}

func TestCheckTargetResolvesNames(t *testing.T) {
	old := resolveHost
	defer func() { resolveHost = old }()
	resolveHost = func(_ context.Context, host string) []net.IP {
		switch host {
		case "metadata.internal":
			return []net.IP{net.ParseIP("169.254.169.254")}
		case "mixed.example":
			return []net.IP{net.ParseIP("10.1.2.3"), net.ParseIP("0.0.0.0")}
		case "db.example":
			return []net.IP{net.ParseIP("10.1.2.3")}
		}
		return nil // could not be resolved: the check is skipped, the real error shows when connecting
	}
	for _, h := range []string{"metadata.internal", "mixed.example"} {
		if err := CheckTarget(h, 80); err == nil || !strings.Contains(err.Error(), "çözülüyor") {
			t.Errorf("%s bağlantı-yerel adrese çözüldüğü için reddedilmeli: %v", h, err)
		}
	}
	for _, h := range []string{"db.example", "unresolvable.example"} {
		if err := CheckTarget(h, 5432); err != nil {
			t.Errorf("%s kabul edilmeli: %v", h, err)
		}
	}
}

func TestCheckService(t *testing.T) {
	for _, ok := range []struct{ e, s string }{{Oracle, "ORCL"}, {Oracle, "XEPDB1"}, {Oracle, "orcl.example.com"}, {Oracle, "PDB_1$A"}, {Oracle, ""}, {PostgreSQL, "postgres"}, {PostgreSQL, "my db; drop"}, {MongoDB, "admin"}} {
		if err := CheckService(ok.e, ok.s); err != nil {
			t.Errorf("%s/%q kabul edilmeli: %v", ok.e, ok.s, err)
		}
	}
	for _, bad := range []struct{ e, s string }{{Oracle, "OR CL"}, {Oracle, "ORCL?x=1"}, {Oracle, "a/b"}, {Oracle, "a#b"}, {Oracle, "a@b"}, {Oracle, "-x"}, {PostgreSQL, strings.Repeat("a", 129)}} {
		if err := CheckService(bad.e, bad.s); err == nil {
			t.Errorf("%s/%q reddedilmeli", bad.e, bad.s)
		}
	}
}

// If drivers cannot parse the connection address they write the address (with user:password@) in the error message; no form of the password and no userinfo must remain in the message.
func TestRedactCoversEncodedFormsAndUserinfo(t *testing.T) {
	passwords := []string{"Qs$can#2024", "P@ssw0rd!", "a b&c=d+e", "p%41ss", "ü-ö-ç-ş", "sec/ret?x#y", "Pw-0123456789"}
	for _, pw := range passwords {
		for _, host := range []string{"bad host", "10.0.0.5:5432", "[10.0.0.5]", "ho\\st"} {
			for name, mk := range map[string]func() string{
				"postgres": func() string {
					return "postgres://" + url.UserPassword("scan", pw).String() + "@" + host + ":5432/x?sslmode=disable"
				},
				"oracle": func() string {
					return oracleURL(Params{Engine: Oracle, Host: host, Port: 1521, Username: "scan", Password: pw, Service: "ORCL"})
				},
			} {
				raw := mk()
				_, perr := url.Parse(raw)
				if perr == nil {
					continue // could be parsed: produces no message
				}
				msg := Wrap(perr, pw).Error()
				for _, v := range append(secretVariants(pw), pw) {
					if len(v) >= 3 && strings.Contains(msg, v) {
						t.Errorf("%s host=%q parola=%q: ileti parola biçimini (%q) içeriyor: %s", name, host, pw, v, msg)
					}
				}
				if strings.Contains(msg, "scan:") {
					t.Errorf("%s host=%q parola=%q: ileti kullanıcı bilgisini içeriyor: %s", name, host, pw, msg)
				}
			}
		}
	}
	// Even if the password is not known (e.g. another driver) the userinfo is masked; ordinary messages are not broken.
	if got := Redact(`dial "mysql://root:Sup3r@host:3306/db" failed`); strings.Contains(got, "Sup3r") || !strings.Contains(got, "mysql://***@host:3306/db") {
		t.Fatalf("kullanıcı bilgisi maskelenmeli: %s", got)
	}
	if got := Redact(`contact admin@example.com or visit https://example.com/a?b=c@d`); got != `contact admin@example.com or visit https://example.com/a?b=c@d` {
		t.Fatalf("sıradan metin bozulmamalı: %s", got)
	}
}

func TestClassifyAndRedact(t *testing.T) {
	cases := map[string]string{
		`pq: password authentication failed for user "scan"`:                     KindAuth,
		"Error 1045 (28000): Access denied for user 'scan'@'10.0.0.1'":           KindAuth,
		"mssql: Login failed for user 'scan'.":                                   KindAuth,
		"ORA-01017: invalid username/password; logon denied":                     KindAuth,
		"dial tcp 10.0.0.9:5432: connect: connection refused":                    KindNetwork,
		"dial tcp: lookup db.example: no such host":                              KindNetwork,
		"dial tcp 10.0.0.9:1433: i/o timeout":                                    KindTimeout,
		"context deadline exceeded":                                              KindTimeout,
		"pq: permission denied for table customers":                              KindPermission,
		"ORA-00942: table or view does not exist":                                KindPermission,
		"tls: failed to verify certificate: x509: certificate signed by unknown": KindTLS,
		"server selection error: context deadline exceeded, current topology: { Type: Single, Servers: [{ Addr: 10.0.0.9:27017, Type: Unknown, Last error: tls: first record does not look like a TLS handshake }, ] }": KindTLS,
		"server selection error: context deadline exceeded, current topology: { Type: Single, Servers: [{ Addr: 10.0.0.9:27017, Type: Unknown, Last error: dial tcp 10.0.0.9:27017: i/o timeout }, ] }":                 KindTimeout,
		"something odd": KindOther,
	}
	for msg, want := range cases {
		if got := KindOf(errors.New(msg)); got != want {
			t.Errorf("%q → %s, beklenen %s", msg, got, want)
		}
	}
	err := Wrap(errors.New("login failed with password S3cr3t!x and escaped S3cr3t%21x"), "S3cr3t!x")
	if strings.Contains(err.Error(), "S3cr3t") || !strings.Contains(err.Error(), "***") {
		t.Fatalf("parola ayıklanmalı: %v", err)
	}
	if got := Redact("abc", "a"); got != "abc" { // a very short password is not masked (it would break the message)
		t.Fatalf("kısa parola: %q", got)
	}
	var de *Error
	if !errors.As(Wrap(errors.New("connection refused")), &de) || de.Kind != KindNetwork {
		t.Fatal("Wrap *Error döndürmeli")
	}
	if _, err := Open(nil, Params{Engine: "db2", Host: "x"}); KindOf(err) != KindUnsupported { //nolint:staticcheck // bağlam kullanılmaz
		t.Fatalf("desteklenmeyen motor: %v", err)
	}
	if _, err := Open(nil, Params{Engine: PostgreSQL}); KindOf(err) != KindConfig { //nolint:staticcheck
		t.Fatalf("adres yok: %v", err)
	}
}

func TestQuoting(t *testing.T) {
	if quoteDouble(`a"b`) != `"a""b"` || quoteBacktick("a`b") != "`a``b`" || quoteBracket("a]b") != "[a]]b]" {
		t.Fatal("tırnaklama")
	}
	// identifier injection: the quote character is escaped, it cannot close the statement
	if got := quoteDouble(`x"; DROP TABLE t; --`); !strings.HasPrefix(got, `"x""`) || strings.Count(got, `"`)%2 != 0 {
		t.Fatalf("enjeksiyon: %s", got)
	}
}

func TestGroupTablesAndKinds(t *testing.T) {
	rows := []colRow{
		{"public", "a", "BASE TABLE", "id", "integer", "NO"}, {"public", "a", "BASE TABLE", "name", "text", "YES"},
		{"public", "v", "VIEW", "x", "text", "YES"}, {"other", "a", "BASE TABLE", "id", "integer", "NO"},
	}
	got := groupTables(rows, func(s string) string {
		if s == "VIEW" {
			return "VIEW"
		}
		return "TABLE"
	})
	if len(got) != 3 || got[0].Qualified() != "public.a" || len(got[0].Columns) != 2 || !got[0].Columns[1].Nullable || got[0].Columns[0].Nullable || got[1].Type != "VIEW" || got[2].Qualified() != "other.a" {
		t.Fatalf("groupTables: %+v", got)
	}
	if (Table{Name: "t"}).Qualified() != "t" {
		t.Fatal("şemasız ad")
	}
	if fmt.Sprint(limitCols(make([]Column, 200))) == "" || len(limitCols(make([]Column, 200))) != MaxSampleColumns || len(limitCols(make([]Column, 3))) != 3 {
		t.Fatal("limitCols")
	}
}
