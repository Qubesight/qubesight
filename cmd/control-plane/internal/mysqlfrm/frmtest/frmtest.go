// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package frmtest produces small synthetic .frm files in MySQL 5.7 format (form version 10) for the mysqlfrm tests. Used only in tests;
// real Guardium .frm files are not stored in the repo (IBM table definitions).
package frmtest

import "encoding/binary"

// MySQL field types and pack_flag bits (same values as mysqlfrm).
const (
	TypeTiny       = 1
	TypeLong       = 3
	TypeDouble     = 5
	TypeLongLong   = 8
	TypeDatetime   = 12 // old format (not supported)
	TypeNewDate    = 14
	TypeVarchar    = 15
	TypeTimestamp2 = 17
	TypeDatetime2  = 18
	TypeNewDecimal = 246
	TypeBlob       = 252
	TypeString     = 254

	FlagSigned    = 1
	FlagNumber    = 2
	FlagInterval  = 256
	FlagBlob      = 1024
	FlagMaybeNull = 32768
	DecShift      = 8
	PackShift     = 3
)

// Col is a column to be generated. Len is field_length in bytes; PackLen is the storage length in the record.
type Col struct {
	Name      string
	Type      int
	Len       int
	PackLen   int
	PackFlag  int
	Charset   int
	Interval  int // 1-based ENUM/SET list number; 0 = none
	BadRecPos int // if >0, recpos is written with this value (corrupt layout test)
}

// Spec is the table to be generated.
type Spec struct {
	FormVersion byte // 0 -> 10
	Engine      string
	Options     int // db_create_options; 0 -> 9 (PACK_RECORD|LONG_BLOB_PTR)
	Charset     int // table character set; 0 -> 33
	Cols        []Col
	Intervals   [][]string
	KeyCols     []int // primary key columns (1-based); if empty, no index
	GcolLen     int
	NullFields  int // if <0 it is computed; otherwise this value is written
}

// Build produces .frm content from a Spec.
func Build(s Spec) []byte {
	if s.FormVersion == 0 {
		s.FormVersion = 10
	}
	if s.Engine == "" {
		s.Engine = "MyISAM"
	}
	if s.Options == 0 {
		s.Options = 9
	}
	if s.Charset == 0 {
		s.Charset = 33
	}
	nulls := 0
	for _, c := range s.Cols {
		if c.PackFlag&FlagMaybeNull != 0 {
			nulls++
		}
	}
	nullFieldsHdr := nulls
	if s.NullFields > 0 {
		nullFieldsHdr = s.NullFields
	}
	bits := nulls
	if s.Options&1 == 0 {
		bits++
	}
	nullBytes := (bits + 7) / 8
	recLen := nullBytes
	for _, c := range s.Cols {
		recLen += c.PackLen
	}

	// Index section.
	var keys []byte
	if len(s.KeyCols) > 0 {
		keys = append(keys, 1, byte(len(s.KeyCols)), 0, 0, 0, 0)
		k := make([]byte, 8)
		binary.LittleEndian.PutUint16(k[0:], 0) // flags ^ HA_NOSAME -> unique
		k[4] = byte(len(s.KeyCols))
		keys = append(keys, k...)
		for _, nr := range s.KeyCols {
			p := make([]byte, 9)
			binary.LittleEndian.PutUint16(p[0:], uint16(nr|0x4000))
			c := s.Cols[nr-1]
			binary.LittleEndian.PutUint16(p[7:], uint16(c.Len))
			keys = append(keys, p...)
		}
		keys = append(keys, 0xFF)
		keys = append(keys, []byte("PRIMARY")...)
		keys = append(keys, 0xFF, 0)
	} else {
		keys = []byte{0, 0, 0, 0, 0, 0}
	}

	const ioSize = 4096
	extra := []byte{0, 0} // connection string length 0
	el := make([]byte, 2)
	binary.LittleEndian.PutUint16(el, uint16(len(s.Engine)))
	extra = append(extra, el...)
	extra = append(extra, []byte(s.Engine)...)

	recOff := ioSize + len(keys)
	formPos := recOff + recLen + len(extra)
	formPos = (formPos + 4095) / 4096 * 4096

	// Column section.
	var fields, names, ints []byte
	pos := nullBytes
	for _, c := range s.Cols {
		f := make([]byte, 17)
		binary.LittleEndian.PutUint16(f[3:], uint16(c.Len))
		rp := pos + 1
		if c.BadRecPos > 0 {
			rp = c.BadRecPos
		}
		f[5], f[6], f[7] = byte(rp), byte(rp>>8), byte(rp>>16)
		binary.LittleEndian.PutUint16(f[8:], uint16(c.PackFlag))
		f[11] = byte(c.Charset >> 8)
		f[12] = byte(c.Interval)
		f[13] = byte(c.Type)
		f[14] = byte(c.Charset)
		fields = append(fields, f...)
		pos += c.PackLen
	}
	names = append(names, 0xFF)
	for _, c := range s.Cols {
		names = append(names, []byte(c.Name)...)
		names = append(names, 0xFF)
	}
	names = append(names, 0)
	for _, iv := range s.Intervals {
		ints = append(ints, 0xFF)
		for _, v := range iv {
			ints = append(ints, []byte(v)...)
			ints = append(ints, 0xFF)
		}
		ints = append(ints, 0)
	}
	forminfo := make([]byte, 288)
	binary.LittleEndian.PutUint16(forminfo[258:], uint16(len(s.Cols)))
	binary.LittleEndian.PutUint16(forminfo[260:], 0) // no screen section
	binary.LittleEndian.PutUint16(forminfo[268:], uint16(len(names)))
	binary.LittleEndian.PutUint16(forminfo[270:], uint16(len(s.Intervals)))
	binary.LittleEndian.PutUint16(forminfo[274:], uint16(len(ints)))
	binary.LittleEndian.PutUint16(forminfo[282:], uint16(nullFieldsHdr))
	binary.LittleEndian.PutUint16(forminfo[286:], uint16(s.GcolLen))

	total := formPos + 288 + len(fields) + len(names) + len(ints)
	b := make([]byte, total)
	b[0], b[1], b[2], b[3] = 0xFE, 0x01, s.FormVersion, 9
	binary.LittleEndian.PutUint16(b[4:], 3)
	binary.LittleEndian.PutUint16(b[6:], ioSize)
	binary.LittleEndian.PutUint16(b[8:], 1)
	binary.LittleEndian.PutUint16(b[14:], uint16(len(keys)))
	binary.LittleEndian.PutUint16(b[16:], uint16(recLen))
	binary.LittleEndian.PutUint16(b[30:], uint16(s.Options))
	b[33] = 5
	b[38] = byte(s.Charset)
	b[41] = byte(s.Charset >> 8)
	binary.LittleEndian.PutUint32(b[51:], 50742)
	binary.LittleEndian.PutUint32(b[55:], uint32(len(extra)))
	b[64], b[65], b[66] = 0xFF, 0, 0
	binary.LittleEndian.PutUint32(b[67:], uint32(formPos))
	copy(b[ioSize:], keys)
	copy(b[recOff+recLen:], extra)
	copy(b[formPos:], forminfo)
	p := formPos + 288
	copy(b[p:], fields)
	p += len(fields)
	copy(b[p:], names)
	p += len(names)
	copy(b[p:], ints)
	return b
}
