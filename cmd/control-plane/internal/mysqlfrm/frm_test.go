// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package mysqlfrm

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	ft "github.com/qubesight/control-plane/internal/mysqlfrm/frmtest"
)

// guardiumLike, Guardium GDM_EXCEPTION benzeri bir tablodur: MySQL 5.7, utf8, DYNAMIC MyISAM.
func guardiumLike() ft.Spec {
	null := ft.FlagMaybeNull
	return ft.Spec{
		Cols: []ft.Col{
			{Name: "EXCEPTION_ID", Type: ft.TypeLongLong, Len: 20, PackLen: 8, PackFlag: ft.FlagNumber | ft.FlagSigned, Charset: 63},
			{Name: "EXCEPTION_TYPE_ID", Type: ft.TypeVarchar, Len: 192, PackLen: 193, Charset: 33},
			{Name: "SOURCE_PORT", Type: ft.TypeLong, Len: 11, PackLen: 4, PackFlag: ft.FlagNumber | ft.FlagSigned | null, Charset: 63},
			{Name: "SQL_STRING", Type: ft.TypeBlob, Len: 16777215, PackLen: 11, PackFlag: ft.FlagBlob | 9<<ft.PackShift | null, Charset: 33},
			{Name: "AMOUNT", Type: ft.TypeNewDecimal, Len: 12, PackLen: 5, PackFlag: ft.FlagNumber | ft.FlagSigned | 2<<ft.DecShift | null, Charset: 63},
			{Name: "RATIO", Type: ft.TypeDouble, Len: 22, PackLen: 8, PackFlag: ft.FlagNumber | ft.FlagSigned | 31<<ft.DecShift | null, Charset: 63},
			{Name: "KIND", Type: ft.TypeString, Len: 3, PackLen: 1, PackFlag: ft.FlagInterval | null, Charset: 33, Interval: 1},
			{Name: "TIMESTAMP", Type: ft.TypeTimestamp2, Len: 19, PackLen: 4, Charset: 63},
			{Name: "EVENT_TIME", Type: ft.TypeDatetime2, Len: 26, PackLen: 8, PackFlag: null, Charset: 63},
			{Name: "DAY", Type: ft.TypeNewDate, Len: 10, PackLen: 3, PackFlag: null, Charset: 63},
			{Name: "FLAG", Type: ft.TypeTiny, Len: 3, PackLen: 1, PackFlag: ft.FlagNumber, Charset: 63},
			{Name: "CODE", Type: ft.TypeString, Len: 24, PackLen: 24, Charset: 33},
		},
		Intervals: [][]string{{"a", "b's"}},
		KeyCols:   []int{1, 8},
	}
}

func TestParseGuardiumLikeTable(t *testing.T) {
	tb, err := Parse(ft.Build(guardiumLike()))
	if err != nil {
		t.Fatal(err)
	}
	ddl, err := tb.CreateTable("GDM_EXCEPTION", DDLOptions{Schema: "AGG_TMP"})
	if err != nil {
		t.Fatal(err)
	}
	want := "CREATE TABLE `AGG_TMP`.`GDM_EXCEPTION` (\n" +
		"  `EXCEPTION_ID` bigint(20) NOT NULL,\n" +
		"  `EXCEPTION_TYPE_ID` varchar(64) CHARACTER SET utf8mb3 COLLATE utf8mb3_general_ci NOT NULL,\n" +
		"  `SOURCE_PORT` int(11) NULL,\n" +
		"  `SQL_STRING` mediumtext CHARACTER SET utf8mb3 COLLATE utf8mb3_general_ci NULL,\n" +
		"  `AMOUNT` decimal(10,2) NULL,\n" +
		"  `RATIO` double NULL,\n" +
		"  `KIND` enum('a','b''s') CHARACTER SET utf8mb3 COLLATE utf8mb3_general_ci NULL,\n" +
		"  `TIMESTAMP` timestamp NOT NULL,\n" +
		"  `EVENT_TIME` datetime(6) NULL,\n" +
		"  `DAY` date NULL,\n" +
		"  `FLAG` tinyint(3) unsigned NOT NULL,\n" +
		"  `CODE` char(8) CHARACTER SET utf8mb3 COLLATE utf8mb3_general_ci NOT NULL\n" +
		") ENGINE=MyISAM ROW_FORMAT=DYNAMIC DEFAULT CHARSET=utf8mb3 COLLATE=utf8mb3_general_ci"
	if ddl != want {
		t.Fatalf("DDL:\n%s\nbeklenen:\n%s", ddl, want)
	}
	if tb.MySQLVersion != 50742 || tb.Engine != "MyISAM" || len(tb.Columns) != 12 {
		t.Fatalf("başlık: %+v", tb)
	}
	if len(tb.Keys) != 1 || tb.Keys[0].Name != "PRIMARY" || strings.Join(tb.Keys[0].Columns, ",") != "EXCEPTION_ID,TIMESTAMP" {
		t.Fatalf("dizinler: %+v", tb.Keys)
	}
	withKeys, _ := tb.CreateTable("GDM_EXCEPTION", DDLOptions{WithKeys: true})
	if !strings.Contains(withKeys, "PRIMARY KEY (`EXCEPTION_ID`,`TIMESTAMP`)") || strings.Contains(withKeys, "AGG_TMP") {
		t.Fatalf("dizinli DDL: %s", withKeys)
	}
}

func TestFixedRowFormatAndChecksum(t *testing.T) {
	s := ft.Spec{Options: 8 | 32, Cols: []ft.Col{{Name: "A", Type: ft.TypeLong, Len: 11, PackLen: 4, PackFlag: ft.FlagNumber | ft.FlagSigned, Charset: 63}}}
	tb, err := Parse(ft.Build(s))
	if err != nil {
		t.Fatal(err)
	}
	ddl, _ := tb.CreateTable("X", DDLOptions{})
	if !strings.Contains(ddl, "ROW_FORMAT=FIXED CHECKSUM=1") {
		t.Fatalf("satır biçimi/CHECKSUM: %s", ddl)
	}
}

// If the record layout does not match (e.g. a wrong type mapping), an error instead of silent corruption.
func TestLayoutMismatchIsRejected(t *testing.T) {
	s := guardiumLike()
	s.Cols[2].BadRecPos = 999
	if _, err := Parse(ft.Build(s)); err == nil {
		t.Fatal("bozuk kayıt konumu kabul edildi")
	}
	s = guardiumLike()
	s.Cols[3].PackFlag = ft.FlagBlob | 2<<ft.PackShift | ft.FlagMaybeNull // text (2+8) but 11 bytes in the record
	if _, err := Parse(ft.Build(s)); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("saklama uzunluğu uyuşmazlığı: %v", err)
	}
	s = guardiumLike()
	s.NullFields = 9
	if _, err := Parse(ft.Build(s)); err == nil {
		t.Fatal("NULL sayısı uyuşmazlığı kabul edildi")
	}
}

func TestUnsupportedFeatures(t *testing.T) {
	cases := map[string]func(*ft.Spec){
		"eski datetime": func(s *ft.Spec) {
			s.Cols[8] = ft.Col{Name: "E", Type: ft.TypeDatetime, Len: 19, PackLen: 8, PackFlag: ft.FlagMaybeNull, Charset: 63}
		},
		"bilinmeyen charset": func(s *ft.Spec) { s.Cols[1].Charset = 99 },
		"InnoDB":             func(s *ft.Spec) { s.Engine = "InnoDB" },
		"form sürümü 8":      func(s *ft.Spec) { s.FormVersion = 8 },
		"üretilmiş kolon":    func(s *ft.Spec) { s.GcolLen = 10 },
		"sıkıştırılmış":      func(s *ft.Spec) { s.Options = 9 | 4 },
	}
	for name, mut := range cases {
		s := guardiumLike()
		mut(&s)
		if _, err := Parse(ft.Build(s)); !errors.Is(err, ErrUnsupported) {
			t.Errorf("%s: ErrUnsupported beklenirken %v", name, err)
		}
	}
}

func TestHostileNames(t *testing.T) {
	s := guardiumLike()
	s.Cols[0].Name = "ID`; DROP TABLE x; --"
	tb, err := Parse(ft.Build(s))
	if err != nil {
		t.Fatal(err)
	}
	ddl, _ := tb.CreateTable("T`x", DDLOptions{Schema: "AGG_TMP"})
	if !strings.Contains(ddl, "`ID``; DROP TABLE x; --` bigint") || !strings.Contains(ddl, "`AGG_TMP`.`T``x`") {
		t.Fatalf("ters tırnak kaçırılmadı: %s", ddl)
	}
	s = guardiumLike()
	s.Cols[0].Name = "A\nB"
	if _, err := Parse(ft.Build(s)); err == nil {
		t.Fatal("denetim karakterli ad kabul edildi")
	}
	s = guardiumLike()
	s.Cols[1].Name = "exception_id" // duplicate differing only by letter case
	if _, err := Parse(ft.Build(s)); err == nil {
		t.Fatal("yinelenen kolon adı kabul edildi")
	}
}

// A corrupt/truncated file never causes a panic.
func TestTruncatedNeverPanics(t *testing.T) {
	b := ft.Build(guardiumLike())
	for n := 0; n < len(b); n += 7 {
		if _, err := Parse(b[:n]); err == nil {
			t.Fatalf("%d baytlık kesik dosya kabul edildi", n)
		}
	}
	if _, err := Parse(make([]byte, MaxFileSize+1)); err == nil {
		t.Fatal("sınırı aşan dosya kabul edildi")
	}
}

func FuzzParse(f *testing.F) {
	f.Add(ft.Build(guardiumLike()))
	s := guardiumLike()
	s.Options = 8
	f.Add(ft.Build(s))
	f.Add([]byte{0xFE, 0x01, 10, 9})
	f.Fuzz(func(t *testing.T, b []byte) {
		tb, err := Parse(b)
		if err != nil {
			return
		}
		if _, err := tb.CreateTable("T", DDLOptions{Schema: "AGG_TMP", WithKeys: true}); err != nil {
			return
		}
	})
}

// Real Guardium .frm files (not stored in the repo): if QS_FRM_DIR is given, all of them must parse.
func TestRealGuardiumFrmFiles(t *testing.T) {
	dir := os.Getenv("QS_FRM_DIR")
	if dir == "" {
		t.Skip("QS_FRM_DIR yok")
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*.frm"))
	if len(files) == 0 {
		t.Fatal("dizinde .frm yok")
	}
	for _, f := range files {
		b, _ := os.ReadFile(f)
		tb, err := Parse(b)
		if err != nil {
			t.Errorf("%s: %v", filepath.Base(f), err)
			continue
		}
		if _, err := tb.CreateTable(strings.TrimSuffix(filepath.Base(f), ".frm"), DDLOptions{}); err != nil {
			t.Errorf("%s: %v", filepath.Base(f), err)
		}
	}
}
