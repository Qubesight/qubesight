// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package mysqlfrm reads MySQL 5.x table definition (.frm, form version 10) files and produces a
// CREATE TABLE ... ENGINE=MyISAM statement that rebuilds the table with the same record layout.
//
// Why: old Guardium archives (MySQL 5.7 MyISAM, e.g. collector2 2024-01..05) do not carry tmp_db_schema.sql; the table definition lives only in the .frm,
// and the restore MySQL (8.4) does not read .frm. A .MYD data file can be read correctly only with a table whose column order, types, lengths, NULLability, character set, row format
// (FIXED/DYNAMIC) and CHECKSUM are exactly the same. This package extracts that information from the .frm and compares the position of each column in the record (recpos)
// with the storage lengths it computes itself: on anything that does not match or is unsupported it returns an error - the table is skipped
// instead of silently corrupting data with a guessed schema.
//
// This package is an independent implementation written for interoperability: it only reads the documented and observed byte layout of the on-disk .frm file.
// It contains no MySQL source code, copies no code or data structures from MySQL, and links against no MySQL
// library (no external libraries). Against hostile/corrupt files, all reads are bounds-checked, size and count limits
// apply, and it never panics (fuzz test).
package mysqlfrm

import (
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
)

// Limits: slightly above MySQL's own limits; anything beyond them is treated as corrupt/hostile.
const (
	MaxFileSize = 4 << 20 // 4 MiB (real Guardium .frm files are 8-19 KB)
	maxFields   = 4096
	maxKeys     = 128
	maxKeyParts = 64 * 16
	maxNameLen  = 64
)

// ErrUnsupported indicates that the file is valid but carries a feature this package does not support (the table is skipped).
var ErrUnsupported = errors.New("desteklenmeyen .frm özelliği")

// MySQL field types (enum_field_types).
const (
	typeDecimalOld = 0
	typeTiny       = 1
	typeShort      = 2
	typeLong       = 3
	typeFloat      = 4
	typeDouble     = 5
	typeNull       = 6
	typeTimestamp  = 7
	typeLongLong   = 8
	typeInt24      = 9
	typeDate       = 10
	typeTime       = 11
	typeDatetime   = 12
	typeYear       = 13
	typeNewDate    = 14
	typeVarchar    = 15
	typeBit        = 16
	typeTimestamp2 = 17
	typeDatetime2  = 18
	typeTime2      = 19
	typeJSON       = 245
	typeNewDecimal = 246
	typeEnum       = 247
	typeSet        = 248
	typeTinyBlob   = 249
	typeMediumBlob = 250
	typeLongBlob   = 251
	typeBlob       = 252
	typeVarString  = 253
	typeString     = 254
	typeGeometry   = 255
)

// pack_flag bitleri (sql/field.h FIELDFLAG_*).
const (
	flagDecimal   = 1 // for numbers: signed
	flagZerofill  = 4
	flagInterval  = 256 // ENUM
	flagBitfield  = 512 // SET
	flagBlob      = 1024
	flagTreatBit  = 4096
	flagMaybeNull = 32768
	packShift     = 3
	decShift      = 8
	maxDecMarker  = 31 // NOT_FIXED_DEC
)

// db_create_options bitleri (HA_OPTION_*).
const (
	optPackRecord     = 1
	optCompressRecord = 4
	optChecksum       = 32
)

// Column, .frm'deki bir kolondur.
type Column struct {
	Name      string
	Type      int // enum_field_types
	Length    int // field_length (bytes; for character columns characters*mbmaxlen)
	RecPos    int // 0-based position in the record
	PackFlag  int
	Nullable  bool
	Unsigned  bool
	Zerofill  bool
	Decimals  int
	CharsetID int
	Interval  []string // ENUM/SET values
	sqlType   string
	packLen   int
}

// Key is an index (informational only; the generated DDL contains no indexes by default).
type Key struct {
	Name    string
	Unique  bool
	Columns []string
	Prefix  []int // 0 = whole column; >0 = character prefix (text/BLOB index)
}

// Table is the parsed table definition.
type Table struct {
	MySQLVersion  int // e.g. 50742
	Engine        string
	CreateOptions int
	RowType       int
	CharsetID     int
	RecLength     int
	MaxRows       uint32
	AvgRowLength  uint32
	Columns       []Column
	Keys          []Key
	nullBytes     int
}

type reader struct{ b []byte }

func (r reader) u1(off int) (int, error) {
	if off < 0 || off >= len(r.b) {
		return 0, fmt.Errorf("bozuk .frm: %d konumu dosya dışında (boyut %d)", off, len(r.b))
	}
	return int(r.b[off]), nil
}

func (r reader) u2(off int) (int, error) {
	if off < 0 || off+2 > len(r.b) {
		return 0, fmt.Errorf("bozuk .frm: %d konumu dosya dışında (boyut %d)", off, len(r.b))
	}
	return int(binary.LittleEndian.Uint16(r.b[off:])), nil
}

func (r reader) u3(off int) (int, error) {
	if off < 0 || off+3 > len(r.b) {
		return 0, fmt.Errorf("bozuk .frm: %d konumu dosya dışında (boyut %d)", off, len(r.b))
	}
	return int(r.b[off]) | int(r.b[off+1])<<8 | int(r.b[off+2])<<16, nil
}

func (r reader) u4(off int) (uint32, error) {
	if off < 0 || off+4 > len(r.b) {
		return 0, fmt.Errorf("bozuk .frm: %d konumu dosya dışında (boyut %d)", off, len(r.b))
	}
	return binary.LittleEndian.Uint32(r.b[off:]), nil
}

func (r reader) slice(off, n int) ([]byte, error) {
	if off < 0 || n < 0 || off > len(r.b) || n > len(r.b)-off {
		return nil, fmt.Errorf("bozuk .frm: [%d,+%d) dosya dışında (boyut %d)", off, n, len(r.b))
	}
	return r.b[off : off+n], nil
}

// Parse parses the contents of a .frm file.
func Parse(b []byte) (t *Table, err error) {
	// Bounds checks are done on every read; even so, the process must not crash on an unexpected condition.
	defer func() {
		if p := recover(); p != nil {
			t, err = nil, fmt.Errorf("bozuk .frm: %v", p)
		}
	}()
	if len(b) > MaxFileSize {
		return nil, fmt.Errorf("bozuk .frm: %d bayt, sınır %d", len(b), MaxFileSize)
	}
	if len(b) < 64 {
		return nil, fmt.Errorf("bozuk .frm: %d bayt, başlık 64 bayt", len(b))
	}
	if b[0] != 0xFE || b[1] != 0x01 {
		return nil, errors.New("bir .frm dosyası değil (sihirli bayt FE 01 yok)")
	}
	// 10 = FRM_VER_TRUE_VARCHAR (MySQL 5.0+); 9 = same layout, may have old VAR_STRING varchar (that column type is not supported).
	if b[2] != 10 && b[2] != 9 {
		return nil, fmt.Errorf("%w: form sürümü %d (yalnız 9/10 — MySQL 5.x)", ErrUnsupported, b[2])
	}
	r := reader{b}
	t = &Table{}
	ioSize, _ := r.u2(6)
	namesLen, _ := r.u2(4)
	forms, _ := r.u2(8)
	if forms != 1 {
		return nil, fmt.Errorf("bozuk .frm: form sayısı %d", forms)
	}
	keyLen, _ := r.u2(14)
	if keyLen == 0xFFFF {
		k, err := r.u4(47)
		if err != nil {
			return nil, err
		}
		keyLen = int(k)
	}
	t.RecLength, _ = r.u2(16)
	t.MaxRows, _ = r.u4(18)
	t.CreateOptions, _ = r.u2(30)
	frmFileVer, _ := r.u1(33)
	t.AvgRowLength, _ = r.u4(34)
	csLow, _ := r.u1(38)
	csHigh, _ := r.u1(41)
	t.CharsetID = csLow | csHigh<<8
	t.RowType, _ = r.u1(40)
	mv, _ := r.u4(51)
	t.MySQLVersion = int(mv)
	extraSize, _ := r.u4(55)
	if frmFileVer < 5 {
		return nil, fmt.Errorf("%w: .frm dosya sürümü %d (MySQL 5.0 öncesi)", ErrUnsupported, frmFileVer)
	}
	if t.CreateOptions&optCompressRecord != 0 || t.RowType == 3 {
		return nil, fmt.Errorf("%w: sıkıştırılmış (myisampack) tablo", ErrUnsupported)
	}

	formPos32, err := r.u4(64 + namesLen)
	if err != nil {
		return nil, err
	}
	formPos := int(formPos32)
	if formPos <= 0 || formPos > len(b) {
		return nil, fmt.Errorf("bozuk .frm: form konumu %d", formPos)
	}
	forminfo, err := r.slice(formPos, 288)
	if err != nil {
		return nil, err
	}
	fi := reader{forminfo}

	// --- Record and extra section: engine name ---
	recOff := ioSize + keyLen
	if _, err := r.slice(recOff, t.RecLength); err != nil {
		return nil, fmt.Errorf("varsayılan kayıt: %w", err)
	}
	t.Engine = ""
	if extraSize > 0 {
		extraOff := recOff + t.RecLength
		extra, err := r.slice(extraOff, int(extraSize))
		if err != nil {
			return nil, fmt.Errorf("ek bölüm: %w", err)
		}
		er := reader{extra}
		connLen, err := er.u2(0)
		if err == nil {
			p := 2 + connLen
			if engLen, err := er.u2(p); err == nil {
				if eng, err := er.slice(p+2, engLen); err == nil {
					t.Engine = string(eng)
				}
			}
		}
	}
	legacy, _ := r.u1(3)
	if t.Engine == "" {
		if legacy == 9 {
			t.Engine = "MyISAM"
		}
	}
	if !strings.EqualFold(t.Engine, "MyISAM") {
		return nil, fmt.Errorf("%w: motor %q (yalnız MyISAM)", ErrUnsupported, t.Engine)
	}

	// --- Kolonlar ---
	fields, _ := fi.u2(258)
	screens, _ := fi.u2(260)
	nLength, _ := fi.u2(268)
	intervalCount, _ := fi.u2(270)
	intLength, _ := fi.u2(274)
	nullFields, _ := fi.u2(282)
	comLength, _ := fi.u2(284)
	gcolLen, _ := fi.u2(286)
	if fields <= 0 || fields > maxFields {
		return nil, fmt.Errorf("bozuk .frm: sütun sayısı %d", fields)
	}
	if gcolLen > 0 {
		return nil, fmt.Errorf("%w: üretilmiş (generated) sütun", ErrUnsupported)
	}
	const fieldPack = 17
	base := formPos + 288 + screens
	fieldBuf, err := r.slice(base, fields*fieldPack)
	if err != nil {
		return nil, fmt.Errorf("sütun tanımları: %w", err)
	}
	namesBuf, err := r.slice(base+fields*fieldPack, nLength)
	if err != nil {
		return nil, fmt.Errorf("sütun adları: %w", err)
	}
	intBuf, err := r.slice(base+fields*fieldPack+nLength, intLength)
	if err != nil {
		return nil, fmt.Errorf("ENUM/SET değerleri: %w", err)
	}
	if _, err := r.slice(base+fields*fieldPack+nLength+intLength, comLength); err != nil {
		return nil, fmt.Errorf("sütun açıklamaları: %w", err)
	}
	names, err := splitNames(namesBuf, fields)
	if err != nil {
		return nil, fmt.Errorf("sütun adları: %w", err)
	}
	intervals, err := splitIntervals(intBuf, intervalCount)
	if err != nil {
		return nil, err
	}
	fr := reader{fieldBuf}
	seen := map[string]bool{}
	for i := 0; i < fields; i++ {
		o := i * fieldPack
		c := Column{Name: names[i]}
		c.Length, _ = fr.u2(o + 3)
		rp, _ := fr.u3(o + 5)
		c.PackFlag, _ = fr.u2(o + 8)
		intervalNr, _ := fr.u1(o + 12)
		c.Type, _ = fr.u1(o + 13)
		csl, _ := fr.u1(o + 14)
		csh, _ := fr.u1(o + 11)
		c.CharsetID = csl | csh<<8
		if rp < 1 || rp > t.RecLength {
			return nil, fmt.Errorf("bozuk .frm: %q kayıt konumu %d", c.Name, rp)
		}
		c.RecPos = rp - 1
		c.Nullable = c.PackFlag&flagMaybeNull != 0
		low := strings.ToLower(c.Name)
		if seen[low] {
			return nil, fmt.Errorf("bozuk .frm: yinelenen sütun adı %q", c.Name)
		}
		seen[low] = true
		if intervalNr > 0 {
			if intervalNr > len(intervals) {
				return nil, fmt.Errorf("bozuk .frm: %q ENUM/SET listesi %d yok", c.Name, intervalNr)
			}
			c.Interval = intervals[intervalNr-1]
		}
		if err := c.resolve(); err != nil {
			return nil, err
		}
		t.Columns = append(t.Columns, c)
	}
	if err := t.checkLayout(nullFields); err != nil {
		return nil, err
	}

	// --- Dizinler (bilgi) ---
	keys, err := parseKeys(r, ioSize, keyLen, t.Columns)
	if err != nil {
		return nil, fmt.Errorf("dizinler: %w", err)
	}
	t.Keys = keys
	return t, nil
}

// splitNames splits a column name list that starts with 0xFF, is separated by 0xFF and ends with 0x00.
func splitNames(b []byte, want int) ([]string, error) {
	if len(b) < 2 || b[0] != 0xFF {
		return nil, errors.New("ad listesi 0xFF ile başlamıyor")
	}
	end := len(b)
	for i, x := range b {
		if x == 0 {
			end = i
			break
		}
	}
	body := b[1:end]
	if len(body) > 0 && body[len(body)-1] == 0xFF {
		body = body[:len(body)-1]
	}
	parts := strings.Split(string(body), "\xff")
	if len(parts) != want {
		return nil, fmt.Errorf("%d ad var, %d bekleniyordu", len(parts), want)
	}
	for _, p := range parts {
		if err := validName(p); err != nil {
			return nil, err
		}
	}
	return parts, nil
}

func validName(p string) error {
	if p == "" || len(p) > maxNameLen*4 {
		return fmt.Errorf("geçersiz ad uzunluğu %d", len(p))
	}
	for _, r := range p {
		if r < 0x20 || r == 0x7f || r == 0xFFFD {
			return fmt.Errorf("adda geçersiz karakter %q", p)
		}
	}
	return nil
}

// splitIntervals reads ENUM/SET value lists: each list starts with a separator character, values are separated by that character, and it ends with 0x00.
func splitIntervals(b []byte, count int) ([][]string, error) {
	if count < 0 || count > maxFields {
		return nil, fmt.Errorf("bozuk .frm: ENUM/SET liste sayısı %d", count)
	}
	out := make([][]string, 0, count)
	p := 0
	for i := 0; i < count; i++ {
		if p >= len(b) {
			return nil, fmt.Errorf("bozuk .frm: ENUM/SET listesi %d eksik", i+1)
		}
		sep := b[p]
		p++
		end := -1
		for j := p; j < len(b); j++ {
			if b[j] == 0 {
				end = j
				break
			}
		}
		if end < 0 {
			return nil, fmt.Errorf("bozuk .frm: ENUM/SET listesi %d bitmiyor", i+1)
		}
		body := b[p:end]
		if len(body) > 0 && body[len(body)-1] == sep {
			body = body[:len(body)-1]
		}
		vals := strings.Split(string(body), string([]byte{sep}))
		if len(vals) == 0 || len(vals) > 65535 {
			return nil, fmt.Errorf("bozuk .frm: ENUM/SET listesi %d boyutu %d", i+1, len(vals))
		}
		out = append(out, vals)
		p = end + 1
	}
	return out, nil
}

// Character sets: id -> (character set, collation, largest character byte count). Only the common ones seen in Guardium/MySQL 5.7;
// an unknown id makes the table be skipped (wrong byte length = corrupt read).
type charsetInfo struct {
	cs, coll string
	mbmax    int
}

var charsets = map[int]charsetInfo{
	8:   {"latin1", "latin1_swedish_ci", 1},
	47:  {"latin1", "latin1_bin", 1},
	48:  {"latin1", "latin1_general_ci", 1},
	11:  {"ascii", "ascii_general_ci", 1},
	65:  {"ascii", "ascii_bin", 1},
	33:  {"utf8mb3", "utf8mb3_general_ci", 3},
	83:  {"utf8mb3", "utf8mb3_bin", 3},
	192: {"utf8mb3", "utf8mb3_unicode_ci", 3},
	45:  {"utf8mb4", "utf8mb4_general_ci", 4},
	46:  {"utf8mb4", "utf8mb4_bin", 4},
	224: {"utf8mb4", "utf8mb4_unicode_ci", 4},
	63:  {"binary", "binary", 1},
}

// CharsetName returns the character set name for the id ("" if unknown).
func CharsetName(id int) string { return charsets[id].cs }

var dig2bytes = [10]int{0, 1, 1, 2, 2, 3, 3, 4, 4, 4}

func decimalBinSize(precision, scale int) int {
	intg := precision - scale
	return (intg/9)*4 + dig2bytes[intg%9] + (scale/9)*4 + dig2bytes[scale%9]
}

// resolve determines the column's SQL type and its storage length in the record.
func (c *Column) resolve() error {
	isNum := c.PackFlag&2 != 0 // FIELDFLAG_NUMBER
	c.Decimals = (c.PackFlag >> decShift) & maxDecMarker
	if isNum {
		c.Unsigned = c.PackFlag&flagDecimal == 0
		c.Zerofill = c.PackFlag&flagZerofill != 0
	}
	sign := func(s string) string {
		if c.Unsigned {
			s += " unsigned"
		}
		if c.Zerofill {
			s += " zerofill"
		}
		return s
	}
	unsupported := func(what string) error {
		return fmt.Errorf("%w: %q sütunu (%s)", ErrUnsupported, c.Name, what)
	}
	textual := func() (charsetInfo, error) {
		ci, ok := charsets[c.CharsetID]
		if !ok {
			return ci, unsupported(fmt.Sprintf("karakter seti kimliği %d", c.CharsetID))
		}
		return ci, nil
	}
	switch {
	case !isNum && (c.PackFlag&flagBlob != 0 || c.Type == typeBlob || c.Type == typeTinyBlob || c.Type == typeMediumBlob || c.Type == typeLongBlob):
		if c.Type == typeGeometry || c.Type == typeJSON {
			return unsupported(fmt.Sprintf("tür %d", c.Type))
		}
		// Type code in pack_flag (pack_length_to_packflag): TINY=1 byte, SHORT=2, INT24=3, LONG=4 length bytes.
		pl := map[int]int{typeTiny: 1, typeShort: 2, typeInt24: 3, typeLong: 4}[(c.PackFlag>>packShift)&15]
		ci, err := textual()
		if err != nil {
			return err
		}
		names := map[int][2]string{1: {"tinyblob", "tinytext"}, 2: {"blob", "text"}, 3: {"mediumblob", "mediumtext"}, 4: {"longblob", "longtext"}}
		n, ok := names[pl]
		if !ok {
			return unsupported(fmt.Sprintf("BLOB uzunluk baytı %d", pl))
		}
		if ci.cs == "binary" {
			c.sqlType = n[0]
		} else {
			c.sqlType = n[1] + charsetClause(ci)
		}
		c.packLen = pl + 8
		return nil
	case !isNum && c.Interval != nil:
		ci, err := textual()
		if err != nil {
			return err
		}
		vals := make([]string, len(c.Interval))
		for i, v := range c.Interval {
			vals[i] = quoteString(v)
		}
		if c.PackFlag&flagBitfield != 0 && c.PackFlag&flagInterval == 0 {
			if len(vals) > 64 {
				return unsupported("SET 64'ten çok değer")
			}
			c.sqlType = "set(" + strings.Join(vals, ",") + ")" + charsetClause(ci)
			n := (len(vals) + 7) / 8
			if n > 4 {
				n = 8
			}
			c.packLen = n
		} else {
			c.sqlType = "enum(" + strings.Join(vals, ",") + ")" + charsetClause(ci)
			c.packLen = 1
			if len(vals) > 255 {
				c.packLen = 2
			}
		}
		return nil
	}
	switch c.Type {
	case typeTiny:
		c.sqlType, c.packLen = sign(fmt.Sprintf("tinyint(%d)", c.Length)), 1
	case typeShort:
		c.sqlType, c.packLen = sign(fmt.Sprintf("smallint(%d)", c.Length)), 2
	case typeInt24:
		c.sqlType, c.packLen = sign(fmt.Sprintf("mediumint(%d)", c.Length)), 3
	case typeLong:
		c.sqlType, c.packLen = sign(fmt.Sprintf("int(%d)", c.Length)), 4
	case typeLongLong:
		c.sqlType, c.packLen = sign(fmt.Sprintf("bigint(%d)", c.Length)), 8
	case typeFloat, typeDouble:
		name := "float"
		c.packLen = 4
		if c.Type == typeDouble {
			name, c.packLen = "double", 8
		}
		if c.Decimals != maxDecMarker {
			name = fmt.Sprintf("%s(%d,%d)", name, c.Length, c.Decimals)
		}
		c.sqlType = sign(name)
	case typeNewDecimal:
		prec := c.Length
		if c.Decimals > 0 {
			prec--
		}
		if !c.Unsigned && c.Length > 0 {
			prec--
		}
		if prec < 1 || prec > 65 || c.Decimals > 30 || c.Decimals > prec {
			return unsupported(fmt.Sprintf("decimal(%d,%d)", prec, c.Decimals))
		}
		c.sqlType = sign(fmt.Sprintf("decimal(%d,%d)", prec, c.Decimals))
		c.packLen = decimalBinSize(prec, c.Decimals)
	case typeYear:
		c.sqlType, c.packLen = "year", 1
	case typeNewDate:
		c.sqlType, c.packLen = "date", 3
	case typeTime2:
		fsp := fspFromWidth(c.Length, 10)
		c.sqlType, c.packLen = timeWithFsp("time", fsp), 3+(fsp+1)/2
	case typeDatetime2:
		fsp := fspFromWidth(c.Length, 19)
		c.sqlType, c.packLen = timeWithFsp("datetime", fsp), 5+(fsp+1)/2
	case typeTimestamp2:
		fsp := fspFromWidth(c.Length, 19)
		c.sqlType, c.packLen = timeWithFsp("timestamp", fsp), 4+(fsp+1)/2
	case typeVarchar:
		ci, err := textual()
		if err != nil {
			return err
		}
		if c.Length%ci.mbmax != 0 {
			return unsupported(fmt.Sprintf("varchar bayt uzunluğu %d, karakter boyu %d", c.Length, ci.mbmax))
		}
		lenBytes := 1
		if c.Length > 255 {
			lenBytes = 2
		}
		if ci.cs == "binary" {
			c.sqlType = fmt.Sprintf("varbinary(%d)", c.Length)
		} else {
			c.sqlType = fmt.Sprintf("varchar(%d)", c.Length/ci.mbmax) + charsetClause(ci)
		}
		c.packLen = c.Length + lenBytes
	case typeString:
		ci, err := textual()
		if err != nil {
			return err
		}
		if c.Length%ci.mbmax != 0 {
			return unsupported(fmt.Sprintf("char bayt uzunluğu %d, karakter boyu %d", c.Length, ci.mbmax))
		}
		if ci.cs == "binary" {
			c.sqlType = fmt.Sprintf("binary(%d)", c.Length)
		} else {
			c.sqlType = fmt.Sprintf("char(%d)", c.Length/ci.mbmax) + charsetClause(ci)
		}
		c.packLen = c.Length
	case typeDecimalOld, typeTimestamp, typeDate, typeTime, typeDatetime:
		return unsupported(fmt.Sprintf("MySQL 5.6 öncesi eski tür %d; MySQL 8 bu biçimi oluşturamaz", c.Type))
	default:
		return unsupported(fmt.Sprintf("tür %d", c.Type))
	}
	return nil
}

func fspFromWidth(width, base int) int {
	if width > base+1 && width-base-1 <= 6 {
		return width - base - 1
	}
	return 0
}

func timeWithFsp(name string, fsp int) string {
	if fsp > 0 {
		return fmt.Sprintf("%s(%d)", name, fsp)
	}
	return name
}

func charsetClause(ci charsetInfo) string {
	return " CHARACTER SET " + ci.cs + " COLLATE " + ci.coll
}

func quoteString(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `''`).Replace(s) + "'"
}

func quoteIdent(s string) string { return "`" + strings.ReplaceAll(s, "`", "``") + "`" }

// checkLayout verifies that each column's position in the record matches the computed storage lengths: NULL bytes + columns = record
// length. If it does not match it returns an error, because the generated table would read the .MYD wrongly.
func (t *Table) checkLayout(nullFields int) error {
	countNull := 0
	for _, c := range t.Columns {
		if c.Nullable {
			countNull++
		}
	}
	if countNull != nullFields {
		return fmt.Errorf("bozuk .frm: NULL olabilen sütun sayısı %d, başlıkta %d", countNull, nullFields)
	}
	bits := nullFields
	if t.CreateOptions&optPackRecord == 0 {
		bits++
	}
	t.nullBytes = (bits + 7) / 8
	pos := t.nullBytes
	for _, c := range t.Columns {
		if c.RecPos != pos {
			return fmt.Errorf("%w: %q sütunu kayıtta %d konumunda, hesaplanan %d (tür eşlemesi kayıt düzenini tutmuyor)", ErrUnsupported, c.Name, c.RecPos, pos)
		}
		pos += c.packLen
	}
	if pos != t.RecLength {
		return fmt.Errorf("%w: hesaplanan kayıt uzunluğu %d, .frm'de %d", ErrUnsupported, pos, t.RecLength)
	}
	return nil
}

// parseKeys reads the index section (informational).
func parseKeys(r reader, off, length int, cols []Column) ([]Key, error) {
	if length == 0 {
		return nil, nil
	}
	kb, err := r.slice(off, length)
	if err != nil {
		return nil, err
	}
	k := reader{kb}
	b0, _ := k.u1(0)
	b1, _ := k.u1(1)
	var nKeys, nParts int
	if b0&0x80 != 0 {
		nKeys = b1<<7 | b0&0x7f
		nParts, _ = k.u2(2)
	} else {
		nKeys, nParts = b0, b1
	}
	if nKeys > maxKeys || nParts > maxKeyParts {
		return nil, fmt.Errorf("bozuk .frm: %d dizin, %d parça", nKeys, nParts)
	}
	p := 6
	type rawKey struct {
		unique bool
		cols   []string
		prefix []int
	}
	raws := make([]rawKey, 0, nKeys)
	for i := 0; i < nKeys; i++ {
		flags, err := k.u2(p)
		if err != nil {
			return nil, err
		}
		parts, err := k.u1(p + 4)
		if err != nil {
			return nil, err
		}
		p += 8
		rk := rawKey{unique: (flags^1)&1 != 0}
		for j := 0; j < parts; j++ {
			fnr, err := k.u2(p)
			if err != nil {
				return nil, err
			}
			fnr &= 0x3fff
			if fnr < 1 || fnr > len(cols) {
				return nil, fmt.Errorf("bozuk .frm: dizin sütunu %d", fnr)
			}
			plen, err := k.u2(p + 7)
			if err != nil {
				return nil, err
			}
			col := cols[fnr-1]
			pre := 0
			if ci, ok := charsets[col.CharsetID]; ok && (col.packLen > col.Length || plen < col.Length) && (strings.Contains(col.sqlType, "char") || strings.Contains(col.sqlType, "text") || strings.Contains(col.sqlType, "blob") || strings.Contains(col.sqlType, "binary")) {
				pre = plen / ci.mbmax
				if strings.Contains(col.sqlType, "char") && plen >= col.Length {
					pre = 0
				}
			}
			rk.cols = append(rk.cols, col.Name)
			rk.prefix = append(rk.prefix, pre)
			p += 9
		}
		raws = append(raws, rk)
	}
	// Index names: a list that starts with 0xFF, is separated by 0xFF and ends with 0x00.
	if nKeys == 0 {
		return nil, nil
	}
	rest, err := k.slice(p, len(kb)-p)
	if err != nil {
		return nil, err
	}
	names, err := splitNames(rest, nKeys)
	if err != nil {
		return nil, fmt.Errorf("dizin adları: %w", err)
	}
	out := make([]Key, nKeys)
	for i, rk := range raws {
		out[i] = Key{Name: names[i], Unique: rk.unique, Columns: rk.cols, Prefix: rk.prefix}
	}
	return out, nil
}

// DDLOptions are the options of the CREATE TABLE statement to be generated.
type DDLOptions struct {
	// Schema is the database the table will be created in (e.g. AGG_TMP); if empty, names are not qualified.
	Schema string
	// WithKeys also adds the indexes. Off by default: if the .MYD in the archive has duplicate keys, REPAIR may delete rows; reading does
	// not need an index.
	WithKeys bool
}

// CreateTable produces the CREATE TABLE ... ENGINE=MyISAM statement that rebuilds the table with the same record layout.
func (t *Table) CreateTable(table string, o DDLOptions) (string, error) {
	if err := validName(table); err != nil {
		return "", fmt.Errorf("tablo adı: %w", err)
	}
	var sb strings.Builder
	sb.WriteString("CREATE TABLE ")
	if o.Schema != "" {
		sb.WriteString(quoteIdent(o.Schema) + ".")
	}
	sb.WriteString(quoteIdent(table) + " (\n")
	for i, c := range t.Columns {
		if i > 0 {
			sb.WriteString(",\n")
		}
		sb.WriteString("  " + quoteIdent(c.Name) + " " + c.sqlType)
		if c.Nullable {
			sb.WriteString(" NULL")
		} else {
			sb.WriteString(" NOT NULL")
		}
	}
	if o.WithKeys {
		for _, k := range t.Keys {
			cols := make([]string, len(k.Columns))
			for i, c := range k.Columns {
				cols[i] = quoteIdent(c)
				if i < len(k.Prefix) && k.Prefix[i] > 0 {
					cols[i] += fmt.Sprintf("(%d)", k.Prefix[i])
				}
			}
			sb.WriteString(",\n  ")
			switch {
			case k.Name == "PRIMARY":
				sb.WriteString("PRIMARY KEY")
			case k.Unique:
				sb.WriteString("UNIQUE KEY " + quoteIdent(k.Name))
			default:
				sb.WriteString("KEY " + quoteIdent(k.Name))
			}
			sb.WriteString(" (" + strings.Join(cols, ",") + ")")
		}
	}
	sb.WriteString("\n) ENGINE=MyISAM")
	if t.CreateOptions&optPackRecord != 0 {
		sb.WriteString(" ROW_FORMAT=DYNAMIC")
	} else {
		sb.WriteString(" ROW_FORMAT=FIXED")
	}
	if t.CreateOptions&optChecksum != 0 {
		sb.WriteString(" CHECKSUM=1")
	}
	if ci, ok := charsets[t.CharsetID]; ok {
		sb.WriteString(" DEFAULT CHARSET=" + ci.cs + " COLLATE=" + ci.coll)
	}
	return sb.String(), nil
}
