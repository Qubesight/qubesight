// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"bytes"
	"encoding/json"
	"math/rand"
	"reflect"
	"testing"
)

// mainPathMessage: the same format as the message Vector writes to raw-db-logs (full RawLog schema, raw syslog line; about 1.9 KB).
func mainPathMessage() []byte {
	raw := RawLog{ReceivedAt: "2026-10-17T11:20:31.123Z", LogSource: "MYSQL", Time: "2026-10-17 11:20:31.123", SqlTimestamp: "2026-10-17 11:20:31.123", ClientIp: "10.2.3.4", ServerIp: "10.9.0.5",
		ServerType: "MYSQL", DbUser: "user042", DbName: "salesdb", SourceProgram: "app-server", SessionId: "1234", RequestType: "DB_SQL",
		SqlQuery: "SELECT o.id, o.total, c.region FROM orders o JOIN customers c ON c.id = o.customer_id WHERE c.region = 'EU' AND o.created_at > '2026-10-01' ORDER BY o.total DESC LIMIT 50",
		Verb:     "SELECT", Succeeded: "TRUE", ViolationId: "lt-1", Vendor: "IBM", Product: "Guardium", Version: "1.0",
		RawPayload: `<14>Oct 17 11:20:31 gdm01 guardium: {"time":"2026-10-17 11:20:31.123","db_user":"user042","db_name":"salesdb","client_ip":"10.2.3.4","server_ip":"10.9.0.5","server_type":"MYSQL","sql_query":"SELECT o.id, o.total, c.region FROM orders o JOIN customers c ON c.id = o.customer_id WHERE c.region = 'EU' AND o.created_at > '2026-10-01' ORDER BY o.total DESC LIMIT 50","verb":"SELECT","session_id":"1234","source_program":"app-server","violation_id":"lt-1","succeeded":"TRUE"}`}
	b, _ := json.Marshal(raw)
	return b
}

// BenchmarkMainPathDecode: per-message decode chain of the raw-db-logs consumer (the order in Start): filebeat attempt, Event Hub/Azure attempt, RawLog decode.
func BenchmarkMainPathDecode(b *testing.B) {
	msg := mainPathMessage()
	b.SetBytes(int64(len(msg)))
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, isBeat := tryDecodeFilebeat(msg); isBeat {
			b.Fatal("filebeat sanıldı")
		}
		if _, ok := decodeEventHubPayload(msg); ok {
			b.Fatal("azure sanıldı")
		}
		var raw RawLog
		if err := json.Unmarshal(msg, &raw); err != nil || !isValidRawLog(&raw) {
			b.Fatal("RawLog çözülemedi")
		}
	}
}

// decodeEventHubPayloadNoPrefilter is the old (exact) decision without the pre-screen; it is the reference to prove that the pre-screen changes no payload's result.
func decodeEventHubPayloadNoPrefilter(value []byte) ([]RawLog, bool) {
	trimmed := trimSpaceBytes(value)
	if len(trimmed) == 0 {
		return nil, false
	}
	v, err := decodeLooseJSON(trimmed)
	if err != nil {
		return nil, false
	}
	switch t := v.(type) {
	case []any:
		return recordsToRawLogs(t)
	case map[string]any:
		if recs, ok := t["records"].([]any); ok && len(recs) > 0 {
			return recordsToRawLogs(recs)
		}
		if looksLikeAzureSQLAudit(t) {
			return recordsToRawLogs([]any{t})
		}
	}
	return nil, false
}

func TestDecodeEventHubPayloadPrefilterNeverChangesTheOutcome(t *testing.T) {
	rec := func(extra map[string]any) []byte {
		b, _ := json.Marshal(azureBatchRecord(55, extra))
		return b
	}
	flattened, _ := json.Marshal(map[string]any{"action_id_s": "BCM", "statement_s": "SELECT 1", "server_principal_name_s": "alice", "database_name_s": "db", "event_time_t": "2026-10-17T07:00:01Z"})
	payloads := map[string][]byte{
		"records zarfı":              envelope(azureBatchRecord(55, nil), azureBatchRecord(56, map[string]any{"statement": "DELETE FROM dbo.salary"})),
		"zarfsız tek kayıt":          rec(nil),
		"kategori küçük harf":        []byte(`{"category":"sqlsecurityauditevents","properties":{"statement":"SELECT 1"}}`),
		"operationName küçük harf":   []byte(`{"operationname_x":1,"operationName":"auditevent","properties":{"statement":"SELECT 1"}}`),
		"düzleştirilmiş sonekli":     flattened,
		"yalnızca iki alan adı":      []byte(`{"properties":{"statement":"SELECT 1","database_name":"db"}}`),
		"tek alan adı (Azure değil)": []byte(`{"statement":"SELECT 1"}`),
		"dizi":                       []byte(`[{"db_user":"a","sql_query":"SELECT 1"},{"db_user":"b","sql_query":"SELECT 2"}]`),
		"QubeSight düz JSON":         []byte(`{"db_user":"a","sql_query":"SELECT 1","verb":"SELECT","db_name":"shop"}`),
		"Vector biçimli RawLog":      mainPathMessage(),
		"boş nesne":                  []byte(`{}`),
		"records boş dizi":           []byte(`{"records":[]}`),
		"geçersiz JSON":              []byte(`{"records":[`),
		"JSON olmayan":               []byte(`plain text line`),
		"baş/son boşluklu":           append(append([]byte("  \n"), rec(nil)...), []byte("\n ")...),
	}
	for name, p := range payloads {
		got, gotOK := decodeEventHubPayload(p)
		want, wantOK := decodeEventHubPayloadNoPrefilter(p)
		if gotOK != wantOK || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: ön eleme sonucu değiştirdi: ok=%v/%v len=%d/%d", name, gotOK, wantOK, len(got), len(want))
		}
	}
	// The pre-screen must not send a Vector-format main path message into the general parse at all.
	if mayBeAzureAudit(mainPathMessage()) {
		t.Error("ana hat (Vector) iletisi Azure ipucu taşımamalı")
	}
	if !mayBeAzureAudit(rec(nil)) || !mayBeAzureAudit(envelope(azureBatchRecord(1, nil))) || !mayBeAzureAudit(flattened) {
		t.Error("Azure biçimleri ipucu taşımalı")
	}
}

// mayBeAzureAuditReference is the old form of the pre-screen (a hand-written case-insensitive loop); it is the reference to prove that the new fast version misses no positive.
func mayBeAzureAuditReference(b []byte) bool {
	containsFold := func(b []byte, sub string) bool {
		n := len(sub)
		for i := 0; i+n <= len(b); i++ {
			j := 0
			for ; j < n; j++ {
				c := b[i+j]
				if c >= 'A' && c <= 'Z' {
					c += 'a' - 'A'
				}
				if c != sub[j] {
					break
				}
			}
			if j == n {
				return true
			}
		}
		return false
	}
	if bytes.Contains(b, recordsKey) || containsFold(b, "auditevent") {
		return true
	}
	hits := 0
	for _, m := range azureAuditMarkers {
		if bytes.Contains(b, m) {
			if hits++; hits >= 2 {
				return true
			}
		}
	}
	return false
}

// The fast pre-screen must miss no positive the old version found, and the decision (decodeEventHubPayload) must stay equal to the decision without the pre-screen on payloads with randomly corrupted case.
func TestMayBeAzureAuditMatchesTheReferenceOnMutatedPayloads(t *testing.T) {
	rec, _ := json.Marshal(azureBatchRecord(55, nil))
	flattened, _ := json.Marshal(map[string]any{"action_id_s": "BCM", "statement_s": "SELECT 1", "server_principal_name_s": "alice", "database_name_s": "db", "event_time_t": "2026-10-17T07:00:01Z"})
	bases := [][]byte{
		rec, flattened, mainPathMessage(),
		envelope(azureBatchRecord(55, nil), azureBatchRecord(56, map[string]any{"statement": "DELETE FROM dbo.salary"})),
		[]byte(`{"category":"sqlsecurityauditevents","properties":{"statement":"SELECT 1"}}`),
		[]byte(`{"operationname_x":1,"operationName":"auditevent","properties":{"statement":"SELECT 1"}}`),
		[]byte(`{"properties":{"statement":"SELECT 1","database_name":"db"}}`),
		[]byte(`{"db_user":"a","sql_query":"SELECT 1","verb":"SELECT","db_name":"shop"}`),
		[]byte(`[{"db_user":"a","sql_query":"SELECT 1"}]`), []byte(`{}`), []byte(`plain text AuditEvent line`), []byte(`{"records":[]}`),
	}
	rng := rand.New(rand.NewSource(42))
	flip := func(in []byte, p float64) []byte {
		out := append([]byte(nil), in...)
		for i, c := range out {
			if rng.Float64() < p {
				switch {
				case c >= 'a' && c <= 'z':
					out[i] = c - 32
				case c >= 'A' && c <= 'Z':
					out[i] = c + 32
				}
			}
		}
		return out
	}
	for bi, base := range bases {
		for k := 0; k < 300; k++ {
			x := base
			if k > 0 {
				x = flip(base, []float64{0.02, 0.1, 0.5, 1}[k%4])
			}
			if mayBeAzureAuditReference(x) && !mayBeAzureAudit(x) {
				t.Fatalf("taban %d, varyant %d: hızlı ön eleme eski sürümün bulduğu ipucunu kaçırdı: %q", bi, k, x)
			}
			got, gotOK := decodeEventHubPayload(x)
			want, wantOK := decodeEventHubPayloadNoPrefilter(x)
			if gotOK != wantOK || !reflect.DeepEqual(got, want) {
				t.Fatalf("taban %d, varyant %d: ön eleme kararı değiştirdi (ok=%v/%v): %q", bi, k, gotOK, wantOK, x)
			}
		}
	}
	if mayBeAzureAudit(mainPathMessage()) {
		t.Error("ana hat (Vector) iletisi Azure ipucu taşımamalı")
	}
}

func BenchmarkMayBeAzureAudit(b *testing.B) {
	msg := mainPathMessage()
	b.SetBytes(int64(len(msg)))
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if mayBeAzureAudit(msg) {
			b.Fatal("azure sanıldı")
		}
	}
}

func TestFilebeatPrefilterKeepsDetection(t *testing.T) {
	env := []byte(`{"@metadata":{"beat":"filebeat","type":"_doc"},"agent":{"type":"filebeat","name":"h1"},"input":{"type":"filestream"},"host":{"name":"db1"},"message":"{\"atype\":\"authCheck\"}"}`)
	if _, ok := tryDecodeFilebeat(env); !ok {
		t.Error("filebeat zarfı tanınmalı")
	}
	if _, ok := tryDecodeFilebeat(mainPathMessage()); ok {
		t.Error("RawLog iletisi filebeat sayılmamalı")
	}
}

func TestIngestEnvDefaults(t *testing.T) {
	t.Setenv("INGEST_FLUSH_INTERVAL", "")
	t.Setenv("INGEST_BATCH_MAX_BYTES", "")
	if got := defaultFlushInterval(); got.Seconds() != 30 {
		t.Errorf("varsayılan flush aralığı 30 sn olmalı: %v", got)
	}
	if got := defaultMaxBatchBytes(); got != 32<<20 {
		t.Errorf("varsayılan bayt sınırı 32 MiB olmalı: %d", got)
	}
	t.Setenv("INGEST_FLUSH_INTERVAL", "5s")
	t.Setenv("INGEST_BATCH_MAX_BYTES", "8388608")
	if got := defaultFlushInterval(); got.Seconds() != 5 {
		t.Errorf("INGEST_FLUSH_INTERVAL=5s: %v", got)
	}
	if got := defaultMaxBatchBytes(); got != 8<<20 {
		t.Errorf("INGEST_BATCH_MAX_BYTES=8388608: %d", got)
	}
	// Invalid or unsafe values fall back to the default.
	t.Setenv("INGEST_FLUSH_INTERVAL", "10ms")
	t.Setenv("INGEST_BATCH_MAX_BYTES", "1000")
	if defaultFlushInterval().Seconds() != 30 || defaultMaxBatchBytes() != 32<<20 {
		t.Error("1 sn altı süre ve 1 MiB altı bayt sınırı kabul edilmemeli")
	}
}
