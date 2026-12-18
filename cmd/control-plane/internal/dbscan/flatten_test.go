// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package dbscan

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestFlattenNestedDocumentsAndArrays(t *testing.T) {
	d1 := newFlatDoc()
	d1.add("", orderedDoc{
		{"name", "Ali Yılmaz"}, {"age", int32(31)}, {"card", float64(4111111111111111)}, {"active", true},
		{"contact", orderedDoc{{"email", "ali@example.com"}, {"phones", []any{"+905321234567", "+905551112233"}}}},
		{"orders", []any{orderedDoc{{"sku", "A1"}, {"qty", int64(2)}}, orderedDoc{{"sku", "B2"}}}},
		{"created", time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)}, {"nothing", nil}, {"blob", []byte{1, 2}},
	}, 0)
	d2 := newFlatDoc()
	d2.add("", map[string]any{"name": "Ayşe", "extra": "x", "contact": map[string]any{"email": "ayse@example.com"}}, 0)

	s := inferSample([]*flatDoc{d1, d2})
	cols := map[string]Column{}
	idx := map[string]int{}
	for i, c := range s.Columns {
		cols[c.Name] = c
		idx[c.Name] = i
	}
	for _, want := range []string{"name", "age", "card", "active", "contact.email", "contact.phones", "orders.sku", "orders.qty", "created", "extra"} {
		if _, ok := cols[want]; !ok {
			t.Fatalf("%s kolonu çıkarılmadı: %v", want, s.Columns)
		}
	}
	if cols["age"].Type != "int" || cols["name"].Type != "string" || cols["card"].Type != "double" || cols["active"].Type != "boolean" || cols["created"].Type != "timestamp" || cols["contact.phones"].Type != "array" {
		t.Fatalf("tür çıkarımı: %+v", cols)
	}
	if len(s.Rows) != 2 || len(s.Rows[0]) != len(s.Columns) {
		t.Fatalf("satırlar kolonlarla hizalı olmalı: %d", len(s.Rows))
	}
	if s.Rows[0][idx["card"]] != "4111111111111111" || s.Rows[0][idx["contact.phones"]] != "+905321234567,+905551112233" || s.Rows[0][idx["orders.sku"]] != "A1" {
		t.Fatalf("değerler: %v", s.Rows[0])
	}
	if s.Rows[1][idx["extra"]] != "x" || s.Rows[1][idx["contact.email"]] != "ayse@example.com" || s.Rows[1][idx["age"]] != "" {
		t.Fatalf("ikinci belge: %v", s.Rows[1])
	}
	if _, ok := cols["blob"]; ok && s.Rows[0][idx["blob"]] != "" {
		t.Fatal("ikili değer örneğe girmemeli")
	}
}

func TestFlattenDepthAndColumnCaps(t *testing.T) {
	deep := orderedDoc{{"a", orderedDoc{{"b", orderedDoc{{"c", orderedDoc{{"d", orderedDoc{{"e", "too-deep"}}}}}}}}}}
	f := newFlatDoc()
	f.add("", deep, 0)
	for _, k := range f.order {
		if strings.Count(k, ".") >= maxFlattenDepth {
			t.Fatalf("derinlik sınırı aşıldı: %s", k)
		}
	}
	wide := make(orderedDoc, 0, 500)
	for i := 0; i < 500; i++ {
		wide = append(wide, kv{Key: "f" + string(rune('a'+i%26)) + string(rune('a'+(i/26)%26)) + string(rune('a'+i/676)), Val: "v"})
	}
	f2 := newFlatDoc()
	f2.add("", wide, 0)
	if got := len(inferSample([]*flatDoc{f2}).Columns); got != maxDocColumns {
		t.Fatalf("kolon sınırı %d olmalı: %d", maxDocColumns, got)
	}
}

func TestJSONValueNumbers(t *testing.T) {
	var v any
	dec := json.NewDecoder(strings.NewReader(`{"card": 4111111111111111, "price": 12.5, "name": "x", "tags": ["a","b"], "big": 12345678901234567890}`))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		t.Fatal(err)
	}
	f := newFlatDoc()
	f.add("", jsonValue(v), 0)
	if f.vals["card"] != "4111111111111111" || f.vals["price"] != "12.5" || f.vals["tags"] != "a,b" || f.vals["big"] != "12345678901234567890" {
		t.Fatalf("json değerleri: %v", f.vals)
	}
}

func TestOracleAndMSSQLSQLGeneration(t *testing.T) {
	if got := oracleCell(Column{Name: "NOTES", Type: "CLOB"}); got != `DBMS_LOB.SUBSTR("NOTES", 256, 1)` {
		t.Fatalf("CLOB: %s", got)
	}
	if got := oracleCell(Column{Name: `A"B`, Type: "VARCHAR2"}); got != `SUBSTR(TO_CHAR("A""B"), 1, 256)` {
		t.Fatalf("VARCHAR2: %s", got)
	}
	u := oracleURL(Params{Host: "10.0.0.1", Port: 1521, Service: "ORCL", Username: "scan", Password: "p@ss/word", TLS: TLSRequire, Timeout: 10 * time.Second})
	if !strings.HasPrefix(u, "oracle://scan:p@ss%2Fword@10.0.0.1:1521/ORCL?") && !strings.HasPrefix(u, "oracle://scan:p%40ss%2Fword@10.0.0.1:1521/ORCL?") {
		t.Fatalf("Oracle bağlantı adresi: %s", u)
	}
	if !strings.Contains(u, "SSL=true") || !strings.Contains(u, "CONNECT TIMEOUT=10") {
		t.Fatalf("Oracle seçenekleri: %s", u)
	}
	if _, err := (oracleConnector{}).Open(nil, Params{Host: "h", Port: 1}); KindOf(err) != KindConfig { //nolint:staticcheck // bağlam kullanılmadan hata döner
		t.Fatalf("servis adı yoksa yapılandırma hatası: %v", err)
	}
}

func TestFlattenCapsVeryLongFieldPaths(t *testing.T) {
	long1 := strings.Repeat("a", 150) + "_x"
	long2 := strings.Repeat("a", 150) + "_y" // the same prefix after truncation: they must stay separate thanks to the digest
	ünlü := strings.Repeat("ü", 200)
	f := newFlatDoc()
	f.add("", orderedDoc{{long1, "1"}, {long2, "2"}, {ünlü, "3"}, {"short", "4"}}, 0)
	if len(f.order) != 4 {
		t.Fatalf("dört ayrı alan beklenir: %v", f.order)
	}
	for _, k := range f.order {
		if n := len([]rune(k)); n > maxFieldPath {
			t.Fatalf("alan yolu %d karakter (en çok %d): %q", n, maxFieldPath, k)
		}
		if !utf8.ValidString(k) {
			t.Fatalf("geçersiz UTF-8: %q", k)
		}
	}
	if f.order[0] == f.order[1] || f.vals[f.order[0]] != "1" || f.vals[f.order[1]] != "2" || f.order[3] != "short" {
		t.Fatalf("kısaltılan yollar ayrı kalmalı: %v %v", f.order, f.vals)
	}
	// the same path produces the same short name in every document (column alignment across documents is not broken)
	g := newFlatDoc()
	g.add("", orderedDoc{{long1, "9"}}, 0)
	if g.order[0] != f.order[0] {
		t.Fatalf("kısaltma kararlı olmalı: %q != %q", g.order[0], f.order[0])
	}
}
