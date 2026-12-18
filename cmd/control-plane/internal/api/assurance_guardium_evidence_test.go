// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

func TestKVParsers(t *testing.T) {
	all := "TURBINE_USER.LOGIN_NAME = admin\nTURBINE_USER.DISABLED = F\nTURBINE_USER.OBJECTDATA = {SMARTCARDNAME=, USER_ID=20017, LDAP_CONFIG_ID=1, PWD_EXPIRE_DISABLED=false, API_ONLY=true}\nOTHER.X = y\nTURBINE_USER.EMAIL = \n"
	kv := kvLines(all, "TURBINE_USER")
	if kv["LOGIN_NAME"] != "admin" || kv["DISABLED"] != "F" || kv["EMAIL"] != "" || kv["X"] != "" {
		t.Fatalf("kvLines: %v", kv)
	}
	od := braceKV(kv["OBJECTDATA"])
	if od["LDAP_CONFIG_ID"] != "1" || od["API_ONLY"] != "true" || od["PWD_EXPIRE_DISABLED"] != "false" || od["USER_ID"] != "20017" {
		t.Fatalf("braceKV: %v", od)
	}
	if tm := parseGTime("2026-10-06 10:29:34.0"); tm == nil || tm.Hour() != 10 {
		t.Fatalf("parseGTime: %v", tm)
	}
}

func TestGuardiumBackupAndIdentityEvidenceFromArchiveTables(t *testing.T) {
	gm, conn := testGM(t)
	a := &Assurance{GM: gm}
	ctx := context.Background()
	for _, ddl := range []string{
		`CREATE TABLE ga_aggregator_activity_log (ACTIVITY_TYPE String, STATUS String, COMMENT Nullable(String), TIMESTAMP String) ENGINE = MergeTree ORDER BY TIMESTAMP`,
		`CREATE TABLE ga_catalog_entry (ENTRY_TYPE String, SOURCE_HOST Nullable(String), TIMESTAMP String, FROM_DATE String, TO_DATE String) ENGINE = MergeTree ORDER BY TIMESTAMP`,
		`CREATE TABLE ga_guard_user_activity_audit (USER_NAME String, TIMESTAMP String, ACTIVITY_TYPE String, OBJECT String, ID_VALUE Nullable(String), ALL_VALUES Nullable(String)) ENGINE = MergeTree ORDER BY TIMESTAMP`,
		`CREATE TABLE ga_guard_user_login (USER_NAME String, SUCCEDED String, TIMESTAMP String) ENGINE = MergeTree ORDER BY TIMESTAMP`,
	} {
		if err := conn.Exec(ctx, ddl); err != nil {
			t.Fatal(err)
		}
	}
	act := func(typ, status, comment, ts string) {
		if err := conn.Exec(ctx, `INSERT INTO ga_aggregator_activity_log VALUES (?, ?, ?, ?)`, typ, status, comment, ts); err != nil {
			t.Fatal(err)
		}
	}
	for d := 1; d <= 20; d++ {
		day := fmt.Sprintf("2026-09-%02d", d)
		act("2", "1", "ARCHIVE data - START", day+" 02:00:00")
		act("2", "1", "ARCHIVE data - DONE", day+" 02:09:00")
		if d <= 15 {
			act("3", "1", "Send Completed", day+" 02:11:00")
		}
	}
	act("2", "0", "", "2026-09-10 02:30:00")
	for _, d := range []int{16, 17, 18} {
		act("3", "0", "Copying file to one or more hosts failed.", fmt.Sprintf("2026-09-%02d 02:12:00", d))
	}
	act("44", "1", "Backup done. File=/x.tgz using=SCP", "2026-07-01 07:45:00")
	cat := func(typ, host, ts, from, to string) {
		if err := conn.Exec(ctx, `INSERT INTO ga_catalog_entry VALUES (?, ?, ?, ?, ?)`, typ, host, ts, from, to); err != nil {
			t.Fatal(err)
		}
	}
	for d := 1; d <= 20; d += 2 { // every second day: 50% coverage
		cat("Data Entry", "col1", fmt.Sprintf("2026-09-%02d 03:00:00", d), fmt.Sprintf("2026-09-%02d 00:00:00", d), fmt.Sprintf("2026-09-%02d 00:00:00", d))
	}
	cat("BACKUP_CONFIG", "cm1", "2026-07-01 07:45:00", "2026-07-01 00:00:00", "2026-07-01 00:00:00")

	audit := func(user, ts, typ, obj, id, all string) {
		if err := conn.Exec(ctx, `INSERT INTO ga_guard_user_activity_audit VALUES (?, ?, ?, ?, ?, ?)`, user, ts, typ, obj, id, all); err != nil {
			t.Fatal(err)
		}
	}
	audit("admin", "2026-09-20 08:00:00", "2", "ADMINCONSOLE_PARAMETER", "1", "ADMINCONSOLE_PARAMETER.ARCHIVE_DEST_HOST = null\nADMINCONSOLE_PARAMETER.ARCHIVE_TO_HOST = 0\nADMINCONSOLE_PARAMETER.RETENTION = 365\nADMINCONSOLE_PARAMETER.AUTH_SERV_TYPE = LDAP\n")
	user := func(id, login, disabled, pwChanged, objdata, actor, ts, typ string) {
		audit(actor, ts, typ, "TURBINE_USER", id, fmt.Sprintf("TURBINE_USER.CREATED = 2024-01-01 10:00:00.0\nTURBINE_USER.DISABLED = %s\nTURBINE_USER.LAST_LOGIN = Tue Sep 15 11:00:21 TRT 2026\nTURBINE_USER.LOGIN_NAME = %s\nTURBINE_USER.OBJECTDATA = %s\nTURBINE_USER.PASSWORD_CHANGED = %s\n", disabled, login, objdata, pwChanged))
	}
	// the admin updates their own profile (login) -> must not count as account management.
	user("1", "admin", "F", "2024-01-01 10:00:00.0", "{PWD_EXPIRE_DISABLED=true, API_ONLY=false}", "admin", "2026-09-19 08:00:00", "2")
	user("20017", "testuser1", "F", "2026-09-01 10:00:00.0", "{LDAP_CONFIG_ID=1, PWD_EXPIRE_DISABLED=false, API_ONLY=false}", "accessmgr", "2026-09-01 07:00:00", "1")
	user("20017", "testuser1", "F", "2026-09-01 10:00:00.0", "{LDAP_CONFIG_ID=1, PWD_EXPIRE_DISABLED=false, API_ONLY=false}", "accessmgr", "2026-09-02 07:00:00", "2")
	user("20018", "silinen", "F", "2026-09-01 10:00:00.0", "{PWD_EXPIRE_DISABLED=false, API_ONLY=false}", "accessmgr", "2026-09-03 07:00:00", "1")
	user("20018", "silinen", "F", "2026-09-01 10:00:00.0", "{PWD_EXPIRE_DISABLED=false, API_ONLY=false}", "accessmgr", "2026-09-04 07:00:00", "3")
	for i, ts := range []string{"2026-09-01 07:10:00", "2026-09-01 07:11:00", "2026-09-01 07:12:00"} {
		audit("accessmgr", ts, "1", "TURBINE_USER_GROUP_ROLE", fmt.Sprint(20017+i), "TURBINE_USER_GROUP_ROLE.ROLE_ID = 1\n")
	}
	audit("accessmgr", "2026-09-05 08:00:00", "2", "LDAP_CONFIG", "32", "LDAP_CONFIG.SOURCE_HOST = 192.0.2.36\nLDAP_CONFIG.SOURCE_PORT = 389\nLDAP_CONFIG.SOURCE_DNBASE = ou=users,dc=x\nLDAP_CONFIG.SECURE_CONNECTION = Simple\n")
	lg := func(user, ok, ts string, n int) {
		for i := 0; i < n; i++ {
			if err := conn.Exec(ctx, `INSERT INTO ga_guard_user_login VALUES (?, ?, ?)`, user, ok, ts); err != nil {
				t.Fatal(err)
			}
		}
	}
	lg("accessmgr", "1", "2026-09-18 09:00:00", 5)
	lg("accessmgr", "0", "2026-09-19 09:00:00", 2)
	lg("admin", "1", "2026-09-20 09:00:00", 10)

	bk, err := a.GuardiumBackup(ctx)
	if err != nil || !bk.Available || bk.DataHorizon == nil || bk.DataHorizon.Format("2006-01-02") != "2026-09-20" {
		t.Fatalf("yedek kanıtı: %+v %v", bk, err)
	}
	acts := map[string]ActivityStat{}
	for _, s := range bk.Activities {
		acts[s.Key] = s
	}
	ar := acts["archive"]
	if ar.Success != 20 || ar.Failed != 1 || ar.MedianHours != 24 || ar.TypicalHour != 2 || ar.LastSuccess == nil || ar.LastFailure == nil {
		t.Fatalf("arşivleme: %+v", ar)
	}
	if sd := acts["send"]; sd.Success != 15 || sd.Failed != 3 || !sd.LastFailure.After(*sd.LastSuccess) {
		t.Fatalf("gönderme: %+v", sd)
	}
	findings := map[string]Finding{}
	for _, f := range bk.Findings {
		findings[f.Key] = f
	}
	for _, k := range []string{"guardium_archive_failures", "guardium_send_failures", "guardium_no_archive_dest", "guardium_config_backup_stale_cm1", "guardium_gap_col1"} {
		if _, ok := findings[k]; !ok {
			t.Errorf("bulgu eksik: %s (var: %v)", k, keysOfFindings(findings))
		}
	}
	if findings["guardium_send_failures"].Severity != "high" {
		t.Fatalf("son kopyalama başarısız → yüksek önem: %+v", findings["guardium_send_failures"])
	}
	if len(bk.Hosts) != 1 || bk.Hosts[0].Host != "col1" || bk.Hosts[0].Days != 10 || bk.Hosts[0].CoveragePct < 50 || bk.Hosts[0].CoveragePct > 55 {
		t.Fatalf("cihaz kapsamı: %+v", bk.Hosts)
	}
	params := map[string]GuardiumParam{}
	for _, p := range bk.Params {
		params[p.Key] = p
	}
	if params["RETENTION"].Value != "365" || !params["ARCHIVE_DEST_HOST"].Concerning || !params["ARCHIVE_TO_HOST"].Concerning || params["AUTH_SERV_TYPE"].Value != "LDAP" {
		t.Fatalf("parametreler: %+v", params)
	}
	// Guardium's "null" text does not go to the screen as "null": it returns empty and the UI writes "not defined".
	if params["ARCHIVE_DEST_HOST"].Value != "" {
		t.Fatalf(`"null" boş dönmeli: %q`, params["ARCHIVE_DEST_HOST"].Value)
	}

	id, err := a.GuardiumIdentity(ctx)
	if err != nil || !id.Available {
		t.Fatalf("kimlik kanıtı: %+v %v", id, err)
	}
	logins := map[string]GuardiumAccount{}
	for _, ac := range id.Accounts {
		logins[ac.Login] = ac
	}
	if _, ok := logins["silinen"]; ok || len(id.Accounts) != 2 {
		t.Fatalf("silinen hesap listelenmemeli: %+v", id.Accounts)
	}
	if !logins["admin"].PwdExpireOff || logins["admin"].PasswordAgeDays == nil || *logins["admin"].PasswordAgeDays < 600 || !logins["testuser1"].Directory {
		t.Fatalf("hesaplar: %+v", logins)
	}
	// Account/role management was done only by accessmgr; the admin's own profile updates do not count -> separation of duties evidence.
	if len(id.Actors) != 1 || id.Actors[0].Actor != "accessmgr" || id.Actors[0].Accounts != 4 || id.Actors[0].Roles != 3 || id.Actors[0].LDAP != 1 {
		t.Fatalf("hesap yönetenler: %+v", id.Actors)
	}
	if !id.LDAP.Configured || id.LDAP.Host != "192.0.2.36" || !id.LDAP.Cleartext || id.LDAP.ChangedBy != "accessmgr" || id.LDAP.AuthSource != "LDAP" {
		t.Fatalf("LDAP: %+v", id.LDAP)
	}
	fk := map[string]Finding{}
	for _, f := range id.Findings {
		fk[f.Key] = f
	}
	if _, ok := fk["guardium_ldap_cleartext"]; !ok || len(fk["guardium_pwd_expiry_off"].Users) != 1 || fk["guardium_pwd_expiry_off"].Users[0] != "admin" {
		t.Fatalf("kimlik bulguları: %v", keysOfFindings(fk))
	}
	if len(id.Logins) != 2 || id.Logins[0].User != "admin" && id.Logins[0].User != "accessmgr" {
		t.Fatalf("girişler: %+v", id.Logins)
	}
	if !strings.Contains(fmt.Sprint(id.Logins), "2026-09-19") {
		t.Fatalf("başarısız giriş zamanı: %+v", id.Logins)
	}
}

func keysOfFindings(m map[string]Finding) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
