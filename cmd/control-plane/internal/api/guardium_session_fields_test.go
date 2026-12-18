// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"strings"
	"testing"
	"time"
)

func TestMergeFieldOriginAndLoginFlags(t *testing.T) {
	if got := mergeFieldOrigin("", "access", []string{"os_user", "server_type"}); got != "access:os_user,server_type" {
		t.Fatalf("ilk köken: %q", got)
	}
	if got := mergeFieldOrigin("access:server_type", "access", []string{"os_user", "server_type"}); got != "access:os_user,server_type" {
		t.Fatalf("birleştirme: %q", got)
	}
	if got := mergeFieldOrigin("pull:db_name", "access", []string{"os_user"}); got != "access:os_user;pull:db_name" {
		t.Fatalf("iki tür: %q", got)
	}
	for in, want := range map[string]string{"": "", "0": "FALSE", "1": "TRUE", "false": "FALSE", "Yes": "TRUE", "No": "FALSE"} {
		if got := normalizeLoginFlag(in); got != want {
			t.Fatalf("normalizeLoginFlag(%q) = %q, beklenen %q", in, got, want)
		}
	}
	for in, want := range map[string]string{"": "", "0": "FALSE", "1": "TRUE", "TRUE": "TRUE"} {
		if got := loginFlagText(in); got != want {
			t.Fatalf("loginFlagText(%q) = %q", in, got)
		}
	}
}

func TestLoginSucceededExprUsesSessionLoginNotSQLResult(t *testing.T) {
	old := fidelityColumnsReady.Load()
	t.Cleanup(func() { fidelityColumnsReady.Store(old) })
	fidelityColumnsReady.Store(false)
	if loginSucceededExpr() != "succeeded" {
		t.Fatal("kolon yokken eski davranış sürmeli")
	}
	fidelityColumnsReady.Store(true)
	e := loginSucceededExpr()
	if !strings.Contains(e, "login_succeeded") || !strings.Contains(e, "SESSION_CONNECT") {
		t.Fatalf("Login Succeeded ifadesi: %s", e)
	}
	if sanitizeReportColumnKey("Login Succeeded") != "login_succeeded" || sanitizeReportColumnKey("succeeded") != "succeeded" {
		t.Fatal("rapor sütunu eşlemesi: Login Succeeded SQL'in succeeded kolonuna gidiyor")
	}
	cols := sessionCols("")
	found := false
	for _, c := range cols {
		if c.col == "login_succeeded" {
			found = true
		}
	}
	if !found {
		t.Fatal("türetilen olaylar oturumun giriş sonucunu yazmıyor")
	}
}

func TestSessionRowFromReportAndPick(t *testing.T) {
	row := guardiumReportRow{}
	for k, v := range map[string]string{"Session Id": "741384000000173481", "Session Start": "2026-11-16 23:59:34", "Session End": "2026-11-17 00:00:02",
		"OS User": "TOMCAT", "Source Program": "COM.IBM.GUARDIUM.JDBC.ORACLE.BASE.AH", "Service Name": "ORCL", "Server Type": "ORACLE",
		"Client Host Name": "COLLECTOR1.CORP.EXAMPLE/192.0.2.135", "Database Name": "ORCL", "Login Succeeded": "1", "Client IP": "192.0.2.135"} {
		row[normalizeReportKey(k)] = v
	}
	s, ok := sessionRowFromReport(row)
	if !ok || s.OSUser != "TOMCAT" || s.ServiceName != "ORCL" || s.LoginSucceeded != "TRUE" || s.SessionStart == "" {
		t.Fatalf("rapor satırı: %+v %v", s, ok)
	}
	if _, ok := sessionRowFromReport(guardiumReportRow{}); ok {
		t.Fatal("oturum numarası olmayan satır kabul edildi")
	}
	at := time.Date(2026, 11, 16, 20, 59, 36, 0, time.UTC)
	a := &enrichFields{collector: "collector1.corp.example", sessionStart: "2026-11-16 20:59:30", sessionEnd: "2026-11-16 21:00:02", osUser: "TOMCAT"}
	b := &enrichFields{collector: "collector1.corp.example", sessionStart: "2026-11-19 10:00:00", sessionEnd: "2026-11-19 10:05:00", osUser: "OTHER"}
	c := &enrichFields{collector: "other.corp.example", sessionStart: "2026-11-16 20:59:30", sessionEnd: "2026-11-16 21:00:02", osUser: "X"}
	if got := pickPulledSession([]*enrichFields{a, b, c}, at, "collector1.corp.example"); got != a {
		t.Fatalf("doğru oturum seçilmedi: %+v", got)
	}
	if got := pickPulledSession([]*enrichFields{b}, at, "collector1.corp.example"); got != nil {
		t.Fatal("olay zamanını kapsamayan (yeniden kullanılan numara) oturum seçildi")
	}
	a2 := *a
	if got := pickPulledSession([]*enrichFields{a, &a2}, at, "collector1.corp.example"); got != nil {
		t.Fatal("belirsiz (iki aday) oturum seçildi")
	}
}

// Guardium's Records Affected -1 ("not applicable") is written as "-1" as in the live path and the Guardium report; only a value that is absent
// (NULL) in the source stays empty. Previously -1 was written empty and a NULL execution record was counted as 0.
func TestRecordsAffectedKeepsGuardiumMinusOne(t *testing.T) {
	for v, want := range map[int64]string{-1: "-1", 0: "0", 5: "5", recordsAffectedUnset: ""} {
		if got := fmtRecordsAffected(v); got != want {
			t.Fatalf("fmtRecordsAffected(%d) = %q, beklenen %q", v, got, want)
		}
	}
}
