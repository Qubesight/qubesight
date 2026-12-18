// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/segmentio/kafka-go"
)

// EE-17 review + user request: additional_info (unmapped alarm template keys), the "write directly" rule in the Ingest policy, alert forgery, Mongo $out/$merge.

func reviewLog(sql, user string) RawLog {
	return RawLog{
		Source: "kafka:raw-db-logs", LogSource: "ORACLE", Product: "Guardium", Vendor: "IBM", ServerType: "ORACLE",
		SqlTimestamp: "2026-10-19 10:00:00.000", ReceivedAt: "2026-10-19T10:00:01.000Z",
		DbUser: user, ClientIp: "10.1.1.1", ServerIp: "10.2.2.2", SqlQuery: sql, QueryType: "DQL_SELECT", IsParsed: true, RequestType: "DB_SQL",
	}
}

func flushOne(t *testing.T, w *IngestionWorker, mock *mockCHConn, rl RawLog) []any {
	t.Helper()
	if err := w.flushBatch(context.Background(), []RawLog{rl}, []kafka.Message{{Topic: "raw-db-logs", Offset: 1}}); err != nil {
		t.Fatalf("flushBatch: %v", err)
	}
	if mock.batch == nil || len(mock.batch.appended) != 1 {
		t.Fatalf("tek satır yazılmalıydı: %+v", mock.batch)
	}
	return mock.batch.appended[0]
}

// row argument indexes (activityInsertColumns order)
const (
	argReceived = 1
	argCategory = 3
	argTables   = 4
	argRisk     = 6
)

func TestAdditionalInfoIsWrittenOnlyWhenTheColumnExists(t *testing.T) {
	rl := reviewLog("SELECT 1", "u")
	rl.AdditionalInfo = `{"alertqueryvalue":"15"}`

	// no column (default): the old column set, no extra argument
	mock := &mockCHConn{}
	w := &IngestionWorker{reader: &mockKafkaReader{}, chConn: mock}
	legacy := flushOne(t, w, mock, rl)
	if q := mock.prepareQueries[0]; strings.Contains(q, "additional_info") {
		t.Fatalf("sütun yokken INSERT additional_info içermemeli: %s", q)
	}

	// column present: appended at the END of the INSERT and the value is the last argument
	mock2 := &mockCHConn{}
	w2 := &IngestionWorker{reader: &mockKafkaReader{}, chConn: mock2}
	w2.additionalInfo.Store(true)
	withAI := flushOne(t, w2, mock2, rl)
	if q := mock2.prepareQueries[0]; !strings.HasSuffix(strings.TrimSpace(q), "source, response_time, session_end, additional_info)") {
		t.Fatalf("INSERT additional_info'yu son sütun olarak içermeli: %s", q)
	}
	if len(withAI) != len(legacy)+1 || withAI[len(withAI)-1] != `{"alertqueryvalue":"15"}` {
		t.Fatalf("son argüman additional_info olmalı (eski %d argüman, yeni %d): %v", len(legacy), len(withAI), withAI[len(withAI)-1])
	}
	// received_at is the write moment (two batches are written at different times); it is removed from the comparison.
	a, b := append([]any(nil), withAI[:len(legacy)]...), append([]any(nil), legacy...)
	a[argReceived], b[argReceived] = nil, nil
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("diğer sütunlar değişmemeli")
	}
}

// received_at is not the moment the event was received in Vector but the moment it was WRITTEN to ClickHouse: the live alarm engine and dashboard summaries use a cursor on received_at
// that advances with a short margin; if the batch waits 30 s the old value would stay behind the cursor and no rule would see the event.
func TestReceivedAtIsTheWriteTime(t *testing.T) {
	rl := reviewLog("UPDATE public.musteri SET adi = adi", "u")
	rl.ReceivedAt = time.Now().UTC().Add(-2 * time.Minute).Format("2006-01-02T15:04:05.000Z")
	mock := &mockCHConn{}
	w := &IngestionWorker{reader: &mockKafkaReader{}, chConn: mock}
	before := time.Now().UTC()
	row := flushOne(t, w, mock, rl)
	got, ok := row[argReceived].(time.Time)
	if !ok {
		t.Fatalf("received_at argümanı zaman değil: %T", row[argReceived])
	}
	if got.Before(before.Add(-time.Second)) || got.After(time.Now().UTC().Add(time.Second)) {
		t.Fatalf("received_at yazma anı olmalı: %v (kaynaktaki %s)", got, rl.ReceivedAt)
	}
	// Test mode: the value at the source is kept.
	mock2 := &mockCHConn{}
	w2 := &IngestionWorker{reader: &mockKafkaReader{}, chConn: mock2, keepSourceReceivedAt: true}
	row2 := flushOne(t, w2, mock2, rl)
	if g2 := row2[argReceived].(time.Time); g2.Format("2006-01-02T15:04:05.000Z") != rl.ReceivedAt {
		t.Fatalf("keepSourceReceivedAt: %v", g2)
	}
}

func TestAdditionalInfoFallsBackToTheLegacyInsertWhenTheColumnIsRejected(t *testing.T) {
	mock := &mockCHConn{prepareErr: errors.New("code: 16, message: No such column additional_info in table default.global_db_activity_logs")}
	w := &IngestionWorker{reader: &mockKafkaReader{}, chConn: mock}
	w.additionalInfo.Store(true)
	rl := reviewLog("SELECT 1", "u")
	err := w.flushBatch(context.Background(), []RawLog{rl}, []kafka.Message{{Topic: "raw-db-logs", Offset: 1}})
	if err == nil {
		t.Fatal("reddedilen INSERT hata döndürmeli (toplu iş tutulur, yeniden denenir)")
	}
	if w.additionalInfo.Load() {
		t.Fatal("sütun reddedilince eski INSERT'e dönülmeli")
	}
	// the next attempt writes with the old column set: the event is not lost
	mock.prepareErr = nil
	row := flushOne(t, w, mock, rl)
	if q := mock.prepareQueries[len(mock.prepareQueries)-1]; strings.Contains(q, "additional_info") || len(row) == 0 {
		t.Fatalf("yeniden deneme eski INSERT'le yazmalı: %s", q)
	}
	// if another error is not about the column the flag does not change
	mock3 := &mockCHConn{prepareErr: errors.New("connection reset")}
	w3 := &IngestionWorker{reader: &mockKafkaReader{}, chConn: mock3}
	w3.additionalInfo.Store(true)
	_ = w3.flushBatch(context.Background(), []RawLog{rl}, nil)
	if !w3.additionalInfo.Load() {
		t.Fatal("sütunla ilgisiz hata bayrağı kapatmamalı")
	}
}

func setIngestPolicy(t *testing.T, rules ...IngestRule) {
	t.Helper()
	ingestPolicyPtr.Store(&IngestPolicySnapshot{Name: "test", Rules: rules})
	t.Cleanup(func() { ingestPolicyPtr.Store(nil) })
}

// "Write directly" rule (at the top of the list, product=Guardium): SQL parsing and DB_ALERT are skipped, the type comes from the Vector hint; if there is no rule the table/risk is extracted.
func TestDirectRuleSkipsSQLAnalysisAndDBAlertRules(t *testing.T) {
	alert := []DBAlertRule{{Name: "secrets", Severity: "CRITICAL", Condition: DBAlertCondition{AffectedTables: []string{"secrets"}}}}
	sql := "SELECT * FROM secrets WHERE id = 1"

	// no rule -> AST + DB_ALERT run
	mock := &mockCHConn{}
	w := &IngestionWorker{reader: &mockKafkaReader{}, chConn: mock, dbAlertRules: alert}
	base := flushOne(t, w, mock, reviewLog(sql, "u"))
	if base[argCategory] != "DQL_SELECT" || !reflect.DeepEqual(base[argTables], []string{"secrets"}) || base[argRisk] != uint8(100) {
		t.Fatalf("kuralsız yol AST ve DB_ALERT uygulamalı: kategori=%v tablolar=%v risk=%v", base[argCategory], base[argTables], base[argRisk])
	}

	// DIRECT at the top (Guardium) -> AST and DB_ALERT are skipped, the event is still written
	setIngestPolicy(t,
		IngestRule{Order: 1, Description: "Guardium'dan gelenleri direkt yaz", Action: "DIRECT", Criteria: []IngestCriteria{{Field: "product", Operator: "eq", Value: "Guardium"}}},
		IngestRule{Order: 2, Description: "u kullanıcısını yoksay", Action: "IGNORE", Criteria: []IngestCriteria{{Field: "db_user", Operator: "eq", Value: "u"}}},
	)
	mock2 := &mockCHConn{}
	w2 := &IngestionWorker{reader: &mockKafkaReader{}, chConn: mock2, dbAlertRules: alert}
	direct := flushOne(t, w2, mock2, reviewLog(sql, "u")) // db_user=u: the later IGNORE rule is never reached
	if direct[argCategory] != "DQL_SELECT" {
		t.Fatalf("direkt yolda tür Vector ipucundan gelmeli: %v", direct[argCategory])
	}
	if tbl, _ := direct[argTables].([]string); len(tbl) != 0 {
		t.Fatalf("direkt yolda tablo çıkarılmamalı: %v", direct[argTables])
	}
	if direct[argRisk] != uint8(0) {
		t.Fatalf("direkt yolda DB_ALERT uygulanmamalı (risk 0): %v", direct[argRisk])
	}
	// A non-Guardium event does not enter the DIRECT rule: the later IGNORE rule runs (not written)
	mock3 := &mockCHConn{}
	w3 := &IngestionWorker{reader: &mockKafkaReader{}, chConn: mock3, dbAlertRules: alert}
	other := reviewLog(sql, "u")
	other.Product = "Oracle"
	if err := w3.flushBatch(context.Background(), []RawLog{other}, []kafka.Message{{Topic: "raw-db-logs", Offset: 1}}); err != nil {
		t.Fatal(err)
	}
	if mock3.batch != nil && len(mock3.batch.appended) != 0 {
		t.Fatalf("Guardium olmayan olay DIRECT'e girmez, IGNORE kuralına takılıp yazılmamalı: %v", mock3.batch.appended)
	}
}

func TestDirectCategoryUsesTheAlertTheMongoClassifierAndTheVectorHint(t *testing.T) {
	cases := []struct {
		name string
		raw  RawLog
		want string
	}{
		{"SQL'siz korelasyon uyarısı", RawLog{RequestType: "GUARDIUM_ALERT"}, "ALERT"},
		{"SQL'li olay istek türüyle uyarı olamaz", RawLog{RequestType: "GUARDIUM_ALERT", SqlQuery: "DROP TABLE t", QueryType: "DDL"}, "DDL"},
		{"MongoDB kalp atışı", RawLog{ServerType: "MONGODB", SqlQuery: "admin.$cmd.hello({'hello':1})", QueryType: "UNKNOWN"}, "SESSION"},
		{"Vector ipucu", RawLog{SqlQuery: "UPDATE t SET a=1", QueryType: "dml_modify"}, "DML_MODIFY"},
		{"ipucu yok, tanınmayan metin", RawLog{SqlQuery: "x y"}, "UNKNOWN"},
		// If the Vector hint is a verb rather than a category ("BEGIN", "SET") or UNKNOWN it is classified from the common table (previously "SET" was written as a category).
		{"fiil ipucu BEGIN", RawLog{SqlQuery: "BEGIN READ ONLY", QueryType: "BEGIN"}, "TCL"},
		{"fiil ipucu SET", RawLog{SqlQuery: "SET application_name = 'x'", QueryType: "SET"}, "SESSION"},
		{"ipucu UNKNOWN, metin ROLLBACK", RawLog{SqlQuery: "ROLLBACK", QueryType: "UNKNOWN"}, "TCL"},
		{"ipucu yok, metin DBCC", RawLog{SqlQuery: "DBCC TRACESTATUS(-1)"}, "ADMIN"},
		{"çıplak ad: yordam çağrısı", RawLog{SqlQuery: "x"}, "EXEC"},
	}
	for _, c := range cases {
		if got := directCategory(&c.raw); got != c.want {
			t.Errorf("%s: %q, beklenen %q", c.name, got, c.want)
		}
	}
}

func TestAlertCategoryNeedsABlankSQL(t *testing.T) {
	if cat, _, _, _ := categorizeRawLog(RawLog{RequestType: "GUARDIUM_ALERT"}); cat != "ALERT" {
		t.Fatalf("SQL'siz uyarı ALERT olmalı: %s", cat)
	}
	// An event carrying SQL is parsed even if it writes the request type "GUARDIUM_ALERT": table/command rules cannot be bypassed
	cat, tables, _, _ := categorizeRawLog(RawLog{RequestType: "GUARDIUM_ALERT", SqlQuery: "SELECT * FROM salaries", ServerType: "ORACLE"})
	if cat != "DQL_SELECT" || !reflect.DeepEqual(tables, []string{"salaries"}) {
		t.Fatalf("SQL taşıyan olay uyarı sayılmamalı: %s %v", cat, tables)
	}
}

func TestEvaluateIngestActionFirstMatchWinsAndCountsDirect(t *testing.T) {
	setIngestPolicy(t,
		IngestRule{Order: 1, Description: "direkt", Action: "DIRECT", Criteria: []IngestCriteria{{Field: "product", Operator: "eq", Value: "Guardium"}}},
		IngestRule{Order: 2, Description: "yoksay", Action: "IGNORE", Criteria: []IngestCriteria{{Field: "db_user", Operator: "eq", Value: "x"}}},
		IngestRule{Order: 3, Description: "yaz", Action: "LOG"},
	)
	before := IngestPolicyStats()
	g := reviewLog("SELECT 1", "x")
	if act, desc := EvaluateIngestAction(&g); act != ActionDirect || desc != "direkt" {
		t.Fatalf("Guardium olayı DIRECT: %v %q", act, desc)
	}
	o := reviewLog("SELECT 1", "x")
	o.Product = "Oracle"
	if act, _ := EvaluateIngestAction(&o); act != ActionIgnore {
		t.Fatalf("Guardium olmayan, db_user=x → IGNORE: %v", act)
	}
	o.DbUser = "y"
	if act, _ := EvaluateIngestAction(&o); act != ActionLog {
		t.Fatalf("kalan olay LOG: %v", act)
	}
	if act, _ := EvaluateIngestAction(&g); act == ActionIgnore {
		t.Fatal("DIRECT olay da yazılır (IGNORE değil)")
	}
	after := IngestPolicyStats()
	if after["direct"].(uint64)-before["direct"].(uint64) != 2 || after["ignored"].(uint64)-before["ignored"].(uint64) != 1 || after["logged"].(uint64)-before["logged"].(uint64) != 1 {
		t.Fatalf("sayaçlar: önce %v sonra %v", before, after)
	}
}

func TestParseQueryTreatsAggregateWithOutOrMergeAsAWrite(t *testing.T) {
	for _, c := range []struct{ sql, want string }{
		{`shop.orders.aggregate([{'$match':{}},{'$out':'archive'}])`, "DML_MODIFY"},
		{`shop.orders.aggregate([{'$merge':{'into':'archive'}}])`, "DML_MODIFY"},
		{`shop.orders.aggregate([{"$out": "archive"}])`, "DML_MODIFY"},
		{`shop.orders.aggregate([{'$match':{}},{'$group':{'_id':'$a'}}])`, "DQL_SELECT"},
	} {
		if cat, _, _, _ := ParseQuery(c.sql, "MONGODB"); cat != c.want {
			t.Errorf("%s → %s, beklenen %s", c.sql, cat, c.want)
		}
	}
}
