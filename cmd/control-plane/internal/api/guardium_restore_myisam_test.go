// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/mysqlfrm"
	ft "github.com/qubesight/control-plane/internal/mysqlfrm/frmtest"
)

// 2026-11-17 lab: in old (MyISAM) Guardium archives (collector2, 102 files) only the .MYD of the core 6 tables was extracted;
// GDM_EXCEPTION, GUARD_USER_LOGIN, GUARD_USER_ACTIVITY_AUDIT, GDM_CONSTRUCT, MESSAGE, AGG_EXPORT_INFO ... never entered the mirror.

func TestArchiveMemberWantedExtractsEveryMyISAMDataFile(t *testing.T) {
	want := map[string]bool{
		"GDM_SESSION.MYD": true, "GDM_EXCEPTION.MYD": true, "GUARD_USER_LOGIN.MYD": true, "AGG_EXPORT_INFO.MYD": true,
		"MESSAGE.MYD": true, "GDM_SESSION_1.MYD": true, "GDM_EXCEPTION__0.ibd": true, "GDM_EXCEPTION__0.cfg": true,
		"CATALOG_ENTRY.ibd": true, "tmp_db_schema.sql": true,
		"GDM_EXCEPTION.MYI": false, "GDM_EXCEPTION.frm": true, "README.txt": false, "GDM_SESSION.MYI": false,
	}
	for name, exp := range want {
		if got := archiveMemberWanted(name); got != exp {
			t.Errorf("archiveMemberWanted(%q) = %v, beklenen %v", name, got, exp)
		}
	}
}

func TestExtraArchiveMyISAMTables(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []string{
		"GDM_EXCEPTION.MYD", "GUARD_USER_LOGIN.MYD", "MESSAGE.MYD", "AGG_EXPORT_INFO.MYD",
		"GDM_SESSION.MYD",                        // core: in importTablespaces
		"GDM_SESSION_1.MYD",                      // core MyISAM partition member
		"GDM_EXCEPTION_1.MYD",                    // non-core MyISAM partition member: not counted as a table
		"CATALOG_ENTRY.MYD", "CATALOG_ENTRY.ibd", // goes to the InnoDB flow that has an .ibd
		"GDM_EXCEPTION.MYI", "GDM_EXCEPTION.frm",
	} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	got := extraArchiveMyISAMTables(dir)
	exp := []string{"AGG_EXPORT_INFO", "GDM_EXCEPTION", "GUARD_USER_LOGIN", "MESSAGE"}
	if !reflect.DeepEqual(got, exp) {
		t.Fatalf("extraArchiveMyISAMTables = %v, beklenen %v", got, exp)
	}
	// The InnoDB list does not contain MyISAM tables (the two flows are disjoint).
	for _, n := range extraArchiveTables(dir) {
		if n != "CATALOG_ENTRY" {
			t.Fatalf("extraArchiveTables beklenmeyen %q", n)
		}
	}
}

func TestMyisamDDL(t *testing.T) {
	in := "CREATE TABLE `GDM_EXCEPTION` (\n  `EXCEPTION_ID` bigint NOT NULL\n) ENGINE=InnoDB DEFAULT CHARSET=utf8"
	got := myisamDDL(in, "GDM_EXCEPTION")
	if !strings.HasPrefix(got, "CREATE TABLE AGG_TMP.`GDM_EXCEPTION`") || !strings.Contains(got, "ENGINE=MyISAM DEFAULT CHARSET=utf8") || strings.Contains(got, "InnoDB") {
		t.Fatalf("myisamDDL = %q", got)
	}
	got = myisamDDL("CREATE TABLE `MESSAGE` (`A` int);", "MESSAGE")
	if got != "CREATE TABLE AGG_TMP.`MESSAGE` (`A` int) ENGINE=MyISAM" {
		t.Fatalf("myisamDDL (motorsuz) = %q", got)
	}
	got = myisamDDL("CREATE TABLE `X` (`A` int) engine = myisam", "X")
	if !strings.HasSuffix(got, "ENGINE=MyISAM") {
		t.Fatalf("myisamDDL (küçük harf) = %q", got)
	}
}

// E9 (2.0.101): in a schemaless old MyISAM archive the definition of a non-core table is produced from the .frm; if the .frm is missing, corrupt or unsupported
// an error is returned (the table is skipped, not read with a guessed schema).
func TestFrmMyISAMDDL(t *testing.T) {
	dir := t.TempDir()
	spec := ft.Spec{Cols: []ft.Col{
		{Name: "LOGIN_ID", Type: ft.TypeLongLong, Len: 20, PackLen: 8, PackFlag: ft.FlagNumber | ft.FlagSigned, Charset: 63},
		{Name: "USER_NAME", Type: ft.TypeVarchar, Len: 96, PackLen: 97, PackFlag: ft.FlagMaybeNull, Charset: 33},
	}}
	if err := os.WriteFile(filepath.Join(dir, "GUARD_USER_LOGIN.frm"), ft.Build(spec), 0600); err != nil {
		t.Fatal(err)
	}
	ddl, err := frmMyISAMDDL(dir, "GUARD_USER_LOGIN")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(ddl, "CREATE TABLE `AGG_TMP`.`GUARD_USER_LOGIN` (") || !strings.Contains(ddl, "`USER_NAME` varchar(32) CHARACTER SET utf8mb3") ||
		!strings.Contains(ddl, "ENGINE=MyISAM ROW_FORMAT=DYNAMIC") || strings.Contains(ddl, "KEY") {
		t.Fatalf("DDL: %s", ddl)
	}
	if _, err := frmMyISAMDDL(dir, "MESSAGE"); err == nil {
		t.Fatal(".frm yokken DDL üretildi")
	}
	bad := spec
	bad.Cols = append([]ft.Col(nil), spec.Cols...)
	bad.Cols[1].Type = ft.TypeDatetime // old datetime: MySQL 8 cannot create it
	bad.Cols[1].PackLen = 8
	if err := os.WriteFile(filepath.Join(dir, "OLD.frm"), ft.Build(bad), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := frmMyISAMDDL(dir, "OLD"); !errors.Is(err, mysqlfrm.ErrUnsupported) {
		t.Fatalf("desteklenmeyen tür: %v", err)
	}
}
