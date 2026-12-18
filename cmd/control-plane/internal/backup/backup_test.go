// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package backup

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/testutil"
)

func testKey() []byte { return KeyFromSecret([]byte("test-secret")) }

func seed(t *testing.T, db *sql.DB) {
	t.Helper()
	// 600 rows x ~4 KB: exceeds the encryption chunks (1 MiB).
	big := strings.Repeat("Türkçe çğıöşü \"tırnak\" \\ ters eğik\nyeni satır ", 90)
	if _, err := db.Exec(`INSERT INTO system_settings (key, value) SELECT 'seed.' || lpad(i::text, 4, '0'), jsonb_build_object('i', i, 'blob', $1::text) FROM generate_series(0, 599) i`, big); err != nil {
		t.Fatal(err)
	}
	for _, u := range []string{"u1", "u2"} {
		if _, err := db.Exec(`INSERT INTO auth_users (id, username, role, password_hash, assigned_dbs, permissions, display_name, auth_source) VALUES ($1,$1,'analyst','$2a$10$x','["crm","erp"]','[]','İsim Soyisim','local')`, u); err != nil {
			t.Fatal(err)
		}
		// FK child table (comes before the parent in alphabetical order): if the ordering is wrong the restore blows up.
		if _, err := db.Exec(`INSERT INTO auth_password_history (user_id, password_hash, changed_at) VALUES ($1, 'h1', NOW() - interval '2 days'), ($1, 'h2', NOW() - interval '1 day')`, u); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO auth_sessions (token_hash, user_id, username, role, expires_at) VALUES ('th','u1','u1','analyst', NOW() + interval '1 hour')`); err != nil {
		t.Fatal(err)
	}
}

func export(t *testing.T, db *sql.DB, key []byte) ([]byte, *Manifest, int64) {
	t.Helper()
	var buf bytes.Buffer
	man, n, err := Export(context.Background(), db, &buf, key, ExportOptions{Software: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if int64(buf.Len()) != n {
		t.Fatalf("bildirilen boyut %d, gerçek %d", n, buf.Len())
	}
	return buf.Bytes(), man, n
}

func TestExportVerifyDetectsTamperingTruncationAndWrongKey(t *testing.T) {
	db := testutil.Postgres(t)
	seed(t, db)
	key := testKey()
	data, man, _ := export(t, db, key)

	if man.Rows < 604 || man.Format != "qubesight-pg-backup" || man.Database == "" || man.PGVersion == "" {
		t.Fatalf("manifest: rows=%d migrations=%v", man.Rows, man.Migrations)
	}
	idx := map[string]int{}
	for i, tb := range man.Tables {
		idx[tb.Name] = i
		if tb.Name == "auth_sessions" || tb.Name == "auth_revoked_tokens" {
			t.Fatalf("oturum tabloları yedeklenmemeli: %s", tb.Name)
		}
	}
	if idx["auth_users"] > idx["auth_password_history"] {
		t.Fatalf("üst tablo (auth_users) çocuktan önce yazılmalı: %v", idx)
	}
	if idx["assurance_keys"] != 0 {
		t.Fatalf("açık anahtarlar arşivde en başta olmalı: %v", idx["assurance_keys"])
	}
	if len(data) < 2*chunkSize/1000 { // encrypted and compressed; at least header+data
		t.Fatalf("beklenmedik küçük yedek: %d", len(data))
	}
	if bytes.Contains(data, []byte("Türkçe")) || bytes.Contains(data, []byte("seed.0001")) {
		t.Fatal("yedek düz metin içermemeli (şifreli)")
	}

	rep, err := Verify(bytes.NewReader(data), key, nil)
	if err != nil || !rep.OK() || rep.TablesChecked != len(man.Tables) || rep.RowsChecked != man.Rows {
		t.Fatalf("doğrulama: %+v %v", rep, err)
	}
	// The streaming hook sees every row.
	counter := &countHandler{rows: map[string]int{}}
	if _, err := Verify(bytes.NewReader(data), key, counter); err != nil || counter.rows["system_settings"] != 600 || counter.ended["system_settings"] != 1 {
		t.Fatalf("kanca: %v %v", counter.rows["system_settings"], err)
	}

	// Wrong key.
	if _, err := Verify(bytes.NewReader(data), KeyFromSecret([]byte("başka")), nil); !errors.Is(err, ErrWrongKey) {
		t.Fatalf("yanlış anahtar: %v", err)
	}
	// Truncated file (no last chunk).
	if _, err := Verify(bytes.NewReader(data[:len(data)-40]), key, nil); err == nil {
		t.Fatal("kesilmiş yedek doğrulanmamalı")
	}
	if _, err := Verify(bytes.NewReader(data[:len(data)/2]), key, nil); err == nil {
		t.Fatal("yarıda kesilmiş yedek doğrulanmamalı")
	}
	// A single byte changed in the middle.
	tampered := append([]byte(nil), data...)
	tampered[len(tampered)/2] ^= 0x01
	if _, err := Verify(bytes.NewReader(tampered), key, nil); err == nil || !strings.Contains(err.Error(), "bozulmuş") {
		t.Fatalf("kurcalanmış yedek: %v", err)
	}
	// If the order of the chunks is changed (reorder attack) the AAD counter binding catches it: swap the places of two chunks.
	if len(data) > 3*chunkSize/4 {
		swapped := append([]byte(nil), data...)
		hdr := 24
		l1 := int(swapped[hdr])<<24 | int(swapped[hdr+1])<<16 | int(swapped[hdr+2])<<8 | int(swapped[hdr+3])
		first := swapped[hdr : hdr+4+l1]
		rest := swapped[hdr+4+l1:]
		if len(rest) > 8 {
			l2 := int(rest[0])<<24 | int(rest[1])<<16 | int(rest[2])<<8 | int(rest[3])
			if 4+l2 <= len(rest) {
				second := rest[:4+l2]
				tail := rest[4+l2:]
				out := append([]byte(nil), swapped[:hdr]...)
				out = append(out, second...)
				out = append(out, first...)
				out = append(out, tail...)
				if _, err := Verify(bytes.NewReader(out), key, nil); err == nil {
					t.Fatal("parça sırası değiştirilmiş yedek doğrulanmamalı")
				}
			}
		}
	}
}

type countHandler struct {
	rows  map[string]int
	ended map[string]int
}

func (c *countHandler) Row(table string, row json.RawMessage) error {
	c.rows[table]++
	return nil
}
func (c *countHandler) EndTable(table string) error {
	if c.ended == nil {
		c.ended = map[string]int{}
	}
	c.ended[table]++
	return nil
}

// orderHandler collects the rows in the archive in arrival order.
type orderHandler struct{ seen map[string][]string }

func (o *orderHandler) Row(table string, row json.RawMessage) error {
	if o.seen == nil {
		o.seen = map[string][]string{}
	}
	o.seen[table] = append(o.seen[table], string(row))
	return nil
}
func (o *orderHandler) EndTable(string) error { return nil }

// Heap order does not preserve insertion order (the free space map reuses freed pages). Chain verification (audit_events,
// integrity_ledger) expects the rows to arrive by sequence number: in production row 55 was read before 16-54 and the backup was rejected
// as "sequence gap: 55 after 15". The heap order is deliberately disturbed by inserting the rows in reverse order.
func TestExportWritesRowsInPrimaryKeyOrderNotHeapOrder(t *testing.T) {
	db := testutil.Postgres(t)
	for _, q := range []string{
		`CREATE TABLE zz_order_nopk (a INT, b TEXT)`,
		`CREATE TABLE zz_order_composite (a INT NOT NULL, b INT NOT NULL, PRIMARY KEY (b, a))`,
		`INSERT INTO system_settings (key, value) SELECT 'ord.' || lpad(i::text, 4, '0'), '{}'::jsonb FROM generate_series(5, 1, -1) i`,
		`INSERT INTO zz_order_composite (a, b) SELECT a, b FROM generate_series(3, 1, -1) a, generate_series(2, 1, -1) b`,
		`INSERT INTO zz_order_nopk (a, b) SELECT i, 'x' FROM generate_series(3, 1, -1) i`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	// The reverse insertion must really have disturbed the heap order (verifies that the test is meaningful).
	var heapFirst string
	if err := db.QueryRow(`SELECT key FROM system_settings WHERE key LIKE 'ord.%' LIMIT 1`).Scan(&heapFirst); err != nil || heapFirst != "ord.0005" {
		t.Fatalf("ön koşul: yığındaki ilk satır ord.0005 olmalı, %q (%v)", heapFirst, err)
	}
	data, _, _ := export(t, db, testKey())
	oh := &orderHandler{}
	if _, err := Verify(bytes.NewReader(data), testKey(), oh); err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, raw := range oh.seen["system_settings"] {
		var r struct {
			Key string `json:"key"`
		}
		if err := json.Unmarshal([]byte(raw), &r); err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(r.Key, "ord.") {
			keys = append(keys, r.Key)
		}
	}
	if got := strings.Join(keys, ","); got != "ord.0001,ord.0002,ord.0003,ord.0004,ord.0005" {
		t.Fatalf("tek sütunlu birincil anahtar sırası bozuk: %s", got)
	}
	var comp []string
	for _, raw := range oh.seen["zz_order_composite"] {
		var r struct {
			A int `json:"a"`
			B int `json:"b"`
		}
		if err := json.Unmarshal([]byte(raw), &r); err != nil {
			t.Fatal(err)
		}
		comp = append(comp, fmt.Sprintf("%d-%d", r.B, r.A))
	}
	if got := strings.Join(comp, ","); got != "1-1,1-2,1-3,2-1,2-2,2-3" { // PRIMARY KEY (b, a): first b, then a
		t.Fatalf("bileşik birincil anahtar sırası bozuk: %s", got)
	}
	if n := len(oh.seen["zz_order_nopk"]); n != 3 { // a table without a key is also backed up completely
		t.Fatalf("anahtarsız tablo: %d satır", n)
	}
}

func TestRestoreDrillIntoScratchSchemaAndRealRestoreIntoFreshDatabase(t *testing.T) {
	src := testutil.Postgres(t)
	seed(t, src)
	key := testKey()
	data, man, _ := export(t, src, key)
	ctx := context.Background()

	// 1. Restore rehearsal: temporary schema, row counts, measured speed; the schema is dropped at the end.
	rep, err := Restore(ctx, src, bytes.NewReader(data), key, RestoreOptions{Schema: "qs_restore_drill", DropAfter: true, BatchSize: 250})
	if err != nil || !rep.OK() || rep.RestoredRows != man.Rows || rep.RestoredTables != len(man.Tables) || rep.RowsPerSecond <= 0 {
		t.Fatalf("prova: %+v %v", rep, err)
	}
	var n int
	if err := src.QueryRow(`SELECT count(*) FROM information_schema.schemata WHERE schema_name = 'qs_restore_drill'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("geçici şema silinmeli: %d %v", n, err)
	}
	// A tampered backup also stops the restore rehearsal and cleans up the schema.
	bad := append([]byte(nil), data...)
	bad[len(bad)/3] ^= 0xff
	if _, err := Restore(ctx, src, bytes.NewReader(bad), key, RestoreOptions{Schema: "qs_restore_drill", DropAfter: true}); err == nil {
		t.Fatal("kurcalanmış yedek geri yüklenmemeli")
	}
	if err := src.QueryRow(`SELECT count(*) FROM information_schema.schemata WHERE schema_name = 'qs_restore_drill'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("hata sonrası da şema temizlenmeli: %d", n)
	}

	// 2. Real restore: to a fresh database with migrations applied (DR scenario).
	dst := testutil.Postgres(t)
	rep, err = Restore(ctx, dst, bytes.NewReader(data), key, RestoreOptions{})
	if err != nil || !rep.OK() {
		t.Fatalf("gerçek geri yükleme: %+v %v", rep, err)
	}
	same := func(q string) {
		t.Helper()
		var a, b string
		if err := src.QueryRow(q).Scan(&a); err != nil {
			t.Fatal(err)
		}
		if err := dst.QueryRow(q).Scan(&b); err != nil {
			t.Fatal(err)
		}
		if a != b || a == "" {
			t.Fatalf("kaynak ve hedef farklı:\n%q\n%q", a, b)
		}
	}
	same(`SELECT count(*)::text || ':' || md5(string_agg(key || value::text, '|' ORDER BY key)) FROM system_settings WHERE key LIKE 'seed.%'`)
	same(`SELECT count(*)::text || ':' || md5(string_agg(id || username || role || assigned_dbs::text || display_name, '|' ORDER BY id)) FROM auth_users WHERE id IN ('u1','u2')`)
	same(`SELECT count(*)::text FROM auth_password_history WHERE user_id IN ('u1','u2')`)
	var sess int
	if err := dst.QueryRow(`SELECT count(*) FROM auth_sessions`).Scan(&sess); err != nil || sess != 0 {
		t.Fatalf("oturumlar geri yüklenmemeli: %d", sess)
	}
	// Second restore (conflicts are skipped): the row count is not doubled (tables with PK).
	if _, err := Restore(ctx, dst, bytes.NewReader(data), key, RestoreOptions{}); err != nil {
		t.Fatalf("yeniden geri yükleme: %v", err)
	}
	var keys int
	_ = dst.QueryRow(`SELECT count(*) FROM system_settings WHERE key LIKE 'seed.%'`).Scan(&keys)
	if keys != 600 {
		t.Fatalf("PK'li tablolar ikilenmemeli: %d", keys)
	}
}

// json_populate_recordset makes JSON null SQL NULL; in a NOT NULL jsonb column a row carrying the value 'null'::jsonb could not be restored
// (seen in production with alert_rules.regulations: "null value in column regulations ... violates not-null constraint").
func TestRestoreKeepsJSONNullInNotNullJSONBColumns(t *testing.T) {
	db := testutil.Postgres(t)
	ctx := context.Background()
	if _, err := db.Exec(`INSERT INTO alert_rules (id, name, category, kind, regulations, channel_ids) VALUES
		('r-null', 'JSON null içeren', 'data_activity', 'object_op', 'null'::jsonb, 'null'::jsonb),
		('r-ok', 'Normal', 'data_activity', 'object_op', '["PCI DSS 10.2"]'::jsonb, '[]'::jsonb)`); err != nil {
		t.Fatal(err)
	}
	data, _, _ := export(t, db, testKey())
	rep, err := Restore(ctx, db, bytes.NewReader(data), testKey(), RestoreOptions{Schema: "qs_jsonnull_drill", DropAfter: true})
	if err != nil {
		t.Fatalf("geri yükleme: %v", err)
	}
	if !rep.CountsOK || !rep.ChecksumOK || len(rep.Problems) != 0 {
		t.Fatalf("rapor: %+v", rep)
	}
	// Since DropAfter drops the schema, the values are restored to a persistent schema and read.
	if _, err := Restore(ctx, db, bytes.NewReader(data), testKey(), RestoreOptions{Schema: "qs_jsonnull_keep"}); err != nil {
		t.Fatal(err)
	}
	defer db.Exec(`DROP SCHEMA qs_jsonnull_keep CASCADE`)
	var reg, ch, regOK string
	if err := db.QueryRow(`SELECT regulations::text, channel_ids::text FROM qs_jsonnull_keep.alert_rules WHERE id = 'r-null'`).Scan(&reg, &ch); err != nil {
		t.Fatal(err)
	}
	if reg != "null" || ch != "null" {
		t.Fatalf("JSON null değeri aslına döndürülmeli: regulations=%q channel_ids=%q", reg, ch)
	}
	if err := db.QueryRow(`SELECT regulations::text FROM qs_jsonnull_keep.alert_rules WHERE id = 'r-ok'`).Scan(&regOK); err != nil || regOK != `["PCI DSS 10.2"]` {
		t.Fatalf("normal değer: %q %v", regOK, err)
	}
}

// Repair migration (017): replaces the JSON null values in NOT NULL jsonb columns with the column's default; it is idempotent and does not touch normal values.
func TestJSONNullRepairMigrationReplacesWithColumnDefaults(t *testing.T) {
	db := testutil.Postgres(t)
	if _, err := db.Exec(`INSERT INTO alert_rules (id, name, category, kind, regulations, channel_ids, params) VALUES
		('r-null', 'Null', 'data_activity', 'object_op', 'null'::jsonb, 'null'::jsonb, 'null'::jsonb),
		('r-ok', 'Normal', 'data_activity', 'object_op', '["PCI DSS 10.2"]'::jsonb, '["c1"]'::jsonb, '{"a":1}'::jsonb)`); err != nil {
		t.Fatal(err)
	}
	script, err := os.ReadFile("../../migrations/postgres/017_jsonb_null_repair.sql")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ { // the second run makes no change
		if _, err := db.Exec(string(script)); err != nil {
			t.Fatalf("göç %d. çalıştırma: %v", i+1, err)
		}
	}
	var reg, ch, params, regOK, chOK, paramsOK string
	if err := db.QueryRow(`SELECT regulations::text, channel_ids::text, params::text FROM alert_rules WHERE id = 'r-null'`).Scan(&reg, &ch, &params); err != nil {
		t.Fatal(err)
	}
	if reg != "[]" || ch != "[]" || params != "{}" {
		t.Fatalf("JSON null varsayılanla değişmeli: regulations=%s channel_ids=%s params=%s", reg, ch, params)
	}
	if err := db.QueryRow(`SELECT regulations::text, channel_ids::text, params::text FROM alert_rules WHERE id = 'r-ok'`).Scan(&regOK, &chOK, &paramsOK); err != nil {
		t.Fatal(err)
	}
	if regOK != `["PCI DSS 10.2"]` || chOK != `["c1"]` || paramsOK != `{"a": 1}` {
		t.Fatalf("normal değerlere dokunulmamalı: %s %s %s", regOK, chOK, paramsOK)
	}
}
