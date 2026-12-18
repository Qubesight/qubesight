// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"io"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/db"
	"github.com/qubesight/control-plane/internal/testutil"
)

func pns(s string) sql.NullString { return sql.NullString{String: s, Valid: true} }

// The row hash is the SHA-256 of the canonical form in the document: NULL vs empty text and column boundaries are distinguished.
func TestCanonicalRowHashIsUnambiguous(t *testing.T) {
	want := sha256.Sum256([]byte("\x012:ab\x00\x010:"))
	if got := canonicalRowHash([]sql.NullString{pns("ab"), {}, pns("")}); got != want {
		t.Fatalf("kanonik biçim belgeyle uyuşmuyor")
	}
	a := canonicalRowHash([]sql.NullString{pns("a"), pns("bc")})
	b := canonicalRowHash([]sql.NullString{pns("ab"), pns("c")})
	if a == b {
		t.Fatal("kolon sınırı kaydırılınca hash değişmeli")
	}
	if canonicalRowHash([]sql.NullString{{}}) == canonicalRowHash([]sql.NullString{pns("")}) {
		t.Fatal("NULL ile boş metin ayırt edilmeli")
	}
}

// The digest is unordered, counts a repeated row twice and the parts can be combined (written + already existing).
func TestRowDigestOrderFreeAndAdditive(t *testing.T) {
	rows := [][]sql.NullString{{pns("1"), pns("x")}, {pns("2"), {}}, {pns("2"), {}}, {pns("3"), pns("ç")}}
	var fwd, rev, partA, partB rowDigest
	for i, r := range rows {
		fwd.addHash(canonicalRowHash(r))
		rev.addHash(canonicalRowHash(rows[len(rows)-1-i]))
		if i < 2 {
			partA.addHash(canonicalRowHash(r))
		} else {
			partB.addHash(canonicalRowHash(r))
		}
	}
	partA.merge(partB)
	if fwd.Hex() != rev.Hex() || fwd.Hex() != partA.Hex() {
		t.Fatal("özet sıraya bağlı olmamalı ve birleştirilebilmeli")
	}
	var dedup rowDigest
	for _, r := range rows[:2] {
		dedup.addHash(canonicalRowHash(r))
	}
	dedup.addHash(canonicalRowHash(rows[3]))
	if dedup.Hex() == fwd.Hex() {
		t.Fatal("eksik (tekilleştirilmiş) satır özeti değiştirmeli")
	}
}

func TestHashingReaderCoversUnreadTail(t *testing.T) {
	data := bytes.Repeat([]byte("guardium-archive"), 10000)
	hr := newHashingReader(bytes.NewReader(data))
	buf := make([]byte, 100)
	if _, err := io.ReadFull(hr, buf); err != nil {
		t.Fatal(err)
	}
	sum, n, err := hr.finish()
	if err != nil {
		t.Fatal(err)
	}
	want := sha256.Sum256(data)
	if sum != hex.EncodeToString(want[:]) || n != uint64(len(data)) {
		t.Fatalf("hash dosyanın tamamını kapsamalı: n=%d", n)
	}
}

func TestBuildFileProofStatus(t *testing.T) {
	ok := mirrorStat{Table: "GDM_SESSION", Read: 2, StoredRows: 2, ArchiveDigest: "a", StoredDigest: "a"}
	bad := mirrorStat{Table: "GDM_CONSTRUCT", Read: 3, StoredRows: 2, ArchiveDigest: "b", StoredDigest: "c", Different: 1}
	old := mirrorStat{Table: "GDM_OBJECT", Read: 5}
	cases := []struct {
		name  string
		stats []mirrorStat
		sum   string
		want  string
	}{
		{"birebir", []mirrorStat{ok}, "f", "match"},
		{"fark", []mirrorStat{ok, bad}, "f", "mismatch"},
		{"eski tablo", []mirrorStat{ok, old}, "f", "partial"},
		{"dosya hash yok", []mirrorStat{ok}, "", "partial"},
		{"kanıt yok", []mirrorStat{old}, "", "none"},
		{"yalnız Guardium oturum güncellemesi", []mirrorStat{ok, {Table: "GDM_SESSION2", Read: 4, VerifiedRows: 4, StoredRows: 4, ArchiveDigest: "d", StoredDigest: "e", SessionUpdates: 2}}, "f", "updated"},
		{"doğrulamada eksik satır", []mirrorStat{ok, {Table: "GDM_SENTENCE", Read: 4, VerifiedRows: 4, StoredRows: 3, ArchiveDigest: "d", StoredDigest: "e", Missing: 1}}, "f", "mismatch"},
	}
	for _, c := range cases {
		if p := buildFileProof(c.stats, c.sum, 0, 0, ""); p.Status != c.want {
			t.Errorf("%s: durum %s, beklenen %s", c.name, p.Status, c.want)
		}
	}
	p := buildFileProof([]mirrorStat{ok}, "f", 0, 0, "")
	if p.ArchiveDigest == "" || p.ArchiveDigest != p.StoredDigest {
		t.Fatal("eşit tablo özetlerinde dosya özetleri de eşit olmalı")
	}
}

// The digest ClickHouse computes must be exactly the same as what Go computes from the same rows (NULL, empty, Turkish characters, binary bytes).
func TestClickHouseRowDigestMatchesGo(t *testing.T) {
	conn := testutil.ClickHouse(t)
	gm := &GuardiumManager{Repo: &db.ClickHouseRepo{Conn: conn}}
	ctx := context.Background()
	if err := conn.Exec(ctx, "CREATE TABLE ga_proof_t (`ID` String, `TXT` Nullable(String), `BIN` Nullable(String), `_archive_file` LowCardinality(String), `_loaded_at` DateTime64(3), `_version` UInt64) ENGINE = ReplacingMergeTree(_version) ORDER BY ID"); err != nil {
		t.Fatal(err)
	}
	rows := [][]sql.NullString{
		{pns("1"), pns("SELECT * FROM müşteri WHERE ad='Çağrı'"), {}},
		{pns("2"), pns(""), pns("\x00\x01\xff:|\t\n")},
		{pns("3"), {}, pns(strings.Repeat("x", 5000))},
	}
	var want rowDigest
	for _, r := range rows {
		want.addHash(canonicalRowHash(r))
		args := []any{r[0].String}
		for _, v := range r[1:] {
			if v.Valid {
				args = append(args, v.String)
			} else {
				args = append(args, nil)
			}
		}
		args = append(args, "f1.tar.gz.enc")
		if err := conn.Exec(ctx, "INSERT INTO ga_proof_t (ID, TXT, BIN, _archive_file, _loaded_at, _version) VALUES (?, ?, ?, ?, now64(3), 7)", args...); err != nil {
			t.Fatal(err)
		}
	}
	// A row of another file must not enter the digest.
	if err := conn.Exec(ctx, "INSERT INTO ga_proof_t (ID, TXT, BIN, _archive_file, _loaded_at, _version) VALUES ('9', 'x', NULL, 'f2', now64(3), 7)"); err != nil {
		t.Fatal(err)
	}
	got, err := gm.chRowDigest(ctx, "ga_proof_t", []string{"ID", "TXT", "BIN"}, "_archive_file = ? AND _version = ?", "f1.tar.gz.enc", uint64(7))
	if err != nil {
		t.Fatal(err)
	}
	if got.N != 3 || got.Hex() != want.Hex() {
		t.Fatalf("ClickHouse özeti Go özetinden farklı: ch=%d %s go=%d %s", got.N, got.Hex(), want.N, want.Hex())
	}
}

func TestOnlySessionUpdateColsDiffer(t *testing.T) {
	cols := []string{"SESSION_ID", "SESSION_END", "CLIENT_IP"}
	a := []sql.NullString{pns("1"), pns("2024-01-01 10:00:00"), pns("10.0.0.1")}
	b := []sql.NullString{pns("1"), pns("2024-01-01 12:00:00"), pns("10.0.0.1")}
	c := []sql.NullString{pns("1"), pns("2024-01-01 12:00:00"), pns("10.0.0.9")}
	if !onlySessionUpdateColsDiffer(cols, a, b) {
		t.Fatal("yalnız SESSION_END farkı Guardium güncellemesi sayılmalı")
	}
	if onlySessionUpdateColsDiffer(cols, a, c) {
		t.Fatal("istemci adresi farkı güncelleme sayılmamalı")
	}
}

// The ClickHouse digest of the copy in the version store must be the same as the Go digest of the archive rows.
func TestRowVersionsDigestMatchesGo(t *testing.T) {
	conn := testutil.ClickHouse(t)
	gm := &GuardiumManager{Repo: &db.ClickHouseRepo{Conn: conn}}
	ctx := context.Background()
	rows := []mirrorRow{
		{key: "1", vals: []sql.NullString{pns("1"), pns("Çağrı"), {}}},
		{key: "2", vals: []sql.NullString{pns("2"), pns(""), pns("\x00\xff")}},
	}
	var want rowDigest
	for _, r := range rows {
		want.addHash(canonicalRowHash(r.vals))
	}
	if err := gm.saveRowVersions(ctx, "CATALOG_ENTRY_LOCATION", "f1", []string{"ID", "A", "B"}, rows, "test"); err != nil {
		t.Fatal(err)
	}
	// When the same key is written a second time it must not be duplicated (FINAL).
	if err := gm.saveRowVersions(ctx, "CATALOG_ENTRY_LOCATION", "f1", []string{"ID", "A", "B"}, rows[:1], "test"); err != nil {
		t.Fatal(err)
	}
	got, err := gm.versionsDigest(ctx, "CATALOG_ENTRY_LOCATION", "f1")
	if err != nil {
		t.Fatal(err)
	}
	if got.N != 2 || got.Hex() != want.Hex() {
		t.Fatalf("sürüm deposu özeti farklı: ch=%d %s go=%d %s", got.N, got.Hex(), want.N, want.Hex())
	}
}
