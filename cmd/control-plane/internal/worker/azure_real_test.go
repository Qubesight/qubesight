// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"encoding/json"
	"github.com/qubesight/control-plane/internal/capabilities"
	"os"

	"strings"
	"testing"
)

// Real Azure records (12 November 2026, spaincentral; diagnostic setting -> Event Hub, db-ingest-test.sh dump). IP, subscription and resource names
// were anonymized (203.0.113.7, zero subscription, qstest-*). Each group is the "records" envelope of a single Event Hub message.
func loadAzureReal(t *testing.T, group string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/azure_real_20261112.json")
	if err != nil {
		t.Fatal(err)
	}
	var all map[string]json.RawMessage
	if err := json.Unmarshal(b, &all); err != nil {
		t.Fatal(err)
	}
	if all[group] == nil {
		t.Fatalf("grup yok: %s", group)
	}
	return all[group]
}

func storedAzure(t *testing.T, group string) []RawLog {
	t.Helper()
	logs, ok := decodeEventHubPayload(loadAzureReal(t, group))
	if !ok {
		t.Fatalf("%s: çözülemedi", group)
	}
	var out []RawLog
	for _, l := range logs {
		if !l.IsParsed {
			t.Fatalf("%s: ayrıştırılamayan kayıt: %s | %s", group, l.Error, l.RawPayload)
		}
		if !l.Ignored {
			out = append(out, l)
		}
	}
	return out
}

func withTag(logs []RawLog, tag string) []RawLog {
	var out []RawLog
	for _, l := range logs {
		if strings.Contains(l.SqlQuery, "qs-run="+tag+" ") {
			out = append(out, l)
		}
	}
	return out
}

// MySQL flexible server (CONNECTION,GENERAL,TABLE_ACCESS): every statement is ONE event; a failing statement is failed and carries the error code; the table name is added to the DML event;
// secondary records (table_access_log, general_log/ERROR) are not written as separate events.
func TestAzureRealMySQLOneEventPerStatement(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	logs := withTag(storedAzure(t, "mysql"), "my-t1")
	want := []struct{ verb, ok, obj, sqlPrefix string }{
		{"CREATE", "TRUE", "", "CREATE TABLE"},
		{"INSERT", "TRUE", "sales.invoices", "INSERT INTO invoices"},
		{"SELECT", "TRUE", "sales.invoices", "SELECT * FROM invoices"},
		{"UPDATE", "TRUE", "sales.invoices", "UPDATE invoices"},
		{"DELETE", "TRUE", "sales.invoices", "DELETE FROM invoices"},
		{"SELECT", "FALSE", "", "SELECT * FROM missing_table"},
	}
	if len(logs) != len(want) {
		for _, l := range logs {
			t.Logf("%s %s %s", l.Verb, l.Succeeded, l.SqlQuery)
		}
		t.Fatalf("ifade başına bir olay beklenirdi: %d olay, %d ifade", len(logs), len(want))
	}
	for i, w := range want {
		l := logs[i]
		sql := strings.TrimPrefix(l.SqlQuery, "/* qs-run=my-t1 */ ")
		if l.Verb != w.verb || l.Succeeded != w.ok || l.Objects != w.obj || !strings.HasPrefix(sql, w.sqlPrefix) {
			t.Fatalf("#%d: verb=%s ok=%s obj=%q sql=%q; beklenen %+v", i, l.Verb, l.Succeeded, l.Objects, sql, w)
		}
		if l.DbUser != "qsapp" || l.DbName != "sales" || l.ClientIp != "203.0.113.7" || l.ServerHostname != "qstest-my" || l.Product != "Azure Database for MySQL" {
			t.Fatalf("#%d kimlik: %+v", i, l)
		}
	}
	if logs[5].Error != "error_code 1146" {
		t.Fatalf("hata kodu: %q", logs[5].Error)
	}
}

// Azure SQL Database (server audit -> master diagnostic setting): statement, failed statement and failed login.
func TestAzureRealSQLDatabase(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	logs := storedAzure(t, "sqldb")
	var stmts, failedLogin int
	for _, l := range logs {
		if l.Product != "Azure SQL Database" || l.ServerHostname != "qstest-sql" {
			t.Fatalf("ürün/sunucu: %+v", l)
		}
		if strings.Contains(l.SqlQuery, "qs-run=sql-t1") {
			stmts++
			if strings.Contains(l.SqlQuery, "missing_table") != (l.Succeeded == "FALSE") {
				t.Fatalf("başarı bayrağı: %s %s", l.Succeeded, l.SqlQuery)
			}
			if l.DbUser != "qsadmin" || l.DbName != "sales" || l.ClientIp != "203.0.113.7" {
				t.Fatalf("kimlik: %+v", l)
			}
		}
		if l.DbUser == "mallory" && l.Succeeded == "FALSE" && l.RequestType == "SESSION_CONNECT" {
			failedLogin++
		}
	}
	if stmts != 6 || failedLogin != 1 {
		t.Fatalf("ifade %d (6), başarısız giriş %d (1)", stmts, failedLogin)
	}
}

// PostgreSQL flexible server, recommended prefix (%t:%r:%u@%d:[%p]:): pgaudit statements, login, client error (pgaudit does not write the failing statement) and
// failed login and "disconnection" (session close: session_end + session_start = time - session duration) become events;
// "connection received/authenticated" is not written.
func TestAzureRealPostgresRecommendedPrefix(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	logs := storedAzure(t, "postgres_rds_prefix")
	var connects, failedLogin, stmtErr, disconnects int
	for _, l := range logs {
		if l.Product != "Azure Database for PostgreSQL" || l.Vendor != "Microsoft" || l.ServerHostname != "qstest-pg" || l.ClientIp != "203.0.113.7" {
			t.Fatalf("ürün/istemci: %+v", l)
		}
		switch {
		case l.RequestType == "SESSION_CONNECT" && l.Succeeded == "TRUE":
			connects++
		case l.RequestType == "SESSION_CONNECT" && l.Succeeded == "FALSE" && l.DbUser == "mallory":
			failedLogin++
		case l.RequestType == "SESSION_DISCONNECT":
			disconnects++
			if l.Verb != "DISCONNECT" || l.Succeeded != "" || l.SessionEnd != l.SqlTimestamp || l.SessionStart == "" || l.ResponseTime != "" {
				t.Fatalf("oturum kapanışı: %+v", l)
			}
			if l.SessionId == "2257" && (l.DbUser != "qsapp" || l.DbName != "sales" || l.SessionStart != "2026-11-12 07:33:38.748" || l.SessionEnd != "2026-11-12 07:33:43.000") {
				t.Fatalf("2257 oturum süresi 4.252 sn: %+v", l)
			}
		case l.Verb == "ERROR" && l.Succeeded == "FALSE":
			stmtErr++
			if !strings.Contains(l.Error, `relation "missing_table" does not exist`) || l.DbUser != "qsapp" {
				t.Fatalf("istemci hatası: %+v", l)
			}
		}
	}
	tagged := withTag(logs, "pg-t2")
	if connects != 3 || failedLogin != 1 || stmtErr != 1 || len(tagged) != 5 || disconnects != 3 {
		t.Fatalf("oturum %d (3), başarısız giriş %d (1), hata %d (1), işaretli ifade %d (5), kapanış %d (3)", connects, failedLogin, stmtErr, len(tagged), disconnects)
	}
	for _, l := range tagged {
		if l.DbUser != "qsapp" || l.DbName != "sales" || l.SessionId != "2257" {
			t.Fatalf("pgaudit kimliği: %+v", l)
		}
	}
}

// Default prefix (%t-%c-): a quoted multi-line statement containing a line break (\r\n) is also parsed; a non-audit server line is not written.
func TestAzureRealPostgresDefaultPrefixMultiline(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	logs, ok := decodeEventHubPayload(loadAzureReal(t, "postgres_default_multiline"))
	if !ok || len(logs) != 2 {
		t.Fatalf("iki kayıt beklenirdi: %v %d", ok, len(logs))
	}
	if l := logs[0]; !l.IsParsed || l.Ignored || !strings.Contains(l.SqlQuery, "pg_current_wal_flush_lsn") || l.SessionId != "6af5693e.50a" {
		t.Fatalf("çok satırlı pgaudit: %+v", l)
	}
	if l := logs[1]; !l.Ignored {
		t.Fatalf("checkpoint satırı yazılmamalı: %+v", l)
	}
}

// Built-in azure_postgres_azuresu rule: it matches the real azuresu monitoring lines (recommended prefix, 127.0.0.1); the same line does not match if it comes from a remote address or
// with another user, nor an event that comes from another source under the name "azuresu".
func TestAzureRealAzuresuBuiltinRule(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	logs := storedAzure(t, "postgres_azuresu")
	if len(logs) != 5 {
		t.Fatalf("5 azuresu olayı beklenirdi: %d", len(logs))
	}
	for _, l := range logs {
		l := l
		if l.DbUser != "azuresu" || !isAzurePostgresAzuresuActivity(&l) || isAWSRDSAdminActivity(&l) {
			t.Fatalf("azuresu kuralı uymalı: %+v", l)
		}
		remote := l
		remote.ClientIp = "203.0.113.9"
		other := l
		other.DbUser = "azuresu2"
		failed := l
		failed.Succeeded = "FALSE"
		foreign := l
		foreign.azureNative = false
		for name, r := range map[string]RawLog{"uzak": remote, "başka kullanıcı": other, "başarısız": failed, "başka kaynak": foreign} {
			r := r
			if isAzurePostgresAzuresuActivity(&r) {
				t.Fatalf("%s olay yoksayılmamalı", name)
			}
		}
	}
	for _, l := range storedAzure(t, "postgres_rds_prefix") {
		l := l
		if isAzurePostgresAzuresuActivity(&l) {
			t.Fatalf("müşteri oturumu yoksayılmamalı: %+v", l)
		}
	}
}

// Cosmos DB for MongoDB (RU) MongoRequests: the command is converted to Guardium Mongo format (<db>.<collection>.<command>), the category and collection come from the existing Mongo
// classification; the identity is the account key type (there is no user name), the session is lsid.
func TestAzureRealCosmosMongo(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	logs := storedAzure(t, "cosmos_mongo")
	want := []struct{ verb, cat, obj string }{
		{"ping", "SESSION", ""}, {"insert", "DML_MODIFY", "sales.invoices"}, {"find", "DQL_SELECT", "sales.invoices"},
		{"update", "DML_MODIFY", "sales.invoices"}, {"delete", "DML_MODIFY", "sales.invoices"}, {"find", "DQL_SELECT", "sales.invoices"},
		{"endSessions", "SESSION", ""},
	}
	if len(logs) != len(want) {
		t.Fatalf("%d olay, beklenen %d", len(logs), len(want))
	}
	for i, w := range want {
		l := logs[i]
		cat, tables, ok := classifyMongoCommand(l.SqlQuery, l.ServerType)
		if l.Verb != w.verb || !ok || cat != w.cat || l.Objects != w.obj || (w.obj != "" && (len(tables) != 1 || tables[0] != w.obj)) {
			t.Fatalf("#%d: verb=%s cat=%s(%v) tables=%v obj=%q sql=%.80s", i, l.Verb, cat, ok, tables, l.Objects, l.SqlQuery)
		}
		if l.Product != "Azure Cosmos DB for MongoDB" || l.ServerHostname != "qstest-mongo" || l.ClientIp != "203.0.113.7" ||
			l.DbUser != "PrimaryMasterKey" || l.SourceProgram != "qs-azdbtest" || l.Succeeded != "TRUE" {
			t.Fatalf("#%d kimlik: %+v", i, l)
		}
	}
	if logs[1].SessionId != "79076b6f-b54a-4cc2-8cdb-2b617381f810" || !strings.Contains(logs[1].SqlQuery, `"customer" : "Ayşe Yılmaz"`) {
		t.Fatalf("oturum/tam metin: %q %.200s", logs[1].SessionId, logs[1].SqlQuery)
	}
}

// The PostgreSQL server's own background job (Query Store): a pgaudit line with an empty identity goes to the event, not to the queue; the program is the type of the background job.
func TestAzureRealPostgresBackgroundWorker(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	logs := storedAzure(t, "postgres_bgworker") // 2 records: the pgaudit line + the non-audit "pgms_wait_sampling" server line (not written)
	if len(logs) != 1 {
		t.Fatalf("%d olay", len(logs))
	}
	for _, l := range logs {
		if l.SqlQuery != "SELECT query_store.staging_ws_data_reset()" || l.SourceProgram != "pg_qs_background_worker" || l.DbUser != "" {
			t.Fatalf("arka plan işi: %+v", l)
		}
	}
}

// SQL Managed Instance (CREATE SERVER AUDIT ... TO EXTERNAL_MONITOR + diagnostic setting): customer statements and failed login arrive; MI's own network
// probes match only the azure_sqlmi_connectivity_probe rule (a "Network error" with a public address and customer logins never).
func TestAzureRealSQLManagedInstance(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	logs := storedAzure(t, "sqlmi")
	var stmts, mallory, probes int
	for _, l := range logs {
		l := l
		if l.Product != "Azure SQL Managed Instance" || l.ServerHostname != "qstest-mi" {
			t.Fatalf("ürün/sunucu: %+v", l)
		}
		probe := isAzureSQLMIConnectivityProbe(&l)
		switch {
		case strings.Contains(l.SqlQuery, "qs-run=mi-t1"):
			stmts++
		case l.DbUser == "mallory":
			mallory++
			if l.Succeeded != "FALSE" {
				t.Fatalf("mallory: %+v", l)
			}
		}
		if probe {
			probes++
			if l.DbUser != "AzureSQLConnectivityChecker" && !(l.DbUser == "" && l.ClientIp == "Unknown") {
				t.Fatalf("yanlış eşleşme: %+v", l)
			}
			public := l
			public.SqlQuery = strings.ReplaceAll(public.SqlQuery, "10.42.0.10", "198.51.100.20")
			public.ClientIp = map[bool]string{true: "198.51.100.20", false: "Unknown"}[l.DbUser != ""]
			if isAzureSQLMIConnectivityProbe(&public) {
				t.Fatalf("genel adresli yoklama yoksayılmamalı: %+v", public)
			}
		} else if l.DbUser == "AzureSQLConnectivityChecker" || l.ClientIp == "Unknown" {
			t.Fatalf("yoklama kurala uymalıydı: %+v", l)
		}
	}
	if stmts != 6 || mallory != 1 || probes != 4 {
		t.Fatalf("ifade %d (6), mallory %d (1), yoklama %d (4)", stmts, mallory, probes)
	}
}

// Cosmos DB for NoSQL: the query text (QueryRuntimeStatistics) and the request with a client (DataPlaneRequests) arrive in SEPARATE Event Hub messages in the real flow;
// they are merged at batch level. CRUD operations, a 404 failed request and a wrong key (401) become a failed login; the duration is written.
func TestAzureRealCosmosNoSQL(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	var msgs []json.RawMessage
	if err := json.Unmarshal(loadAzureReal(t, "cosmos_nosql_msgs"), &msgs); err != nil || len(msgs) != 2 {
		t.Fatalf("iki ileti beklenirdi: %v", err)
	}
	var batch []RawLog
	for _, m := range msgs {
		logs, ok := decodeEventHubPayload(m)
		if !ok {
			t.Fatal("çözülemedi")
		}
		batch = append(batch, logs...)
	}
	mergeAzureCosmosBatch(batch)
	var kept []RawLog
	for _, l := range batch {
		if !l.IsParsed {
			t.Fatalf("ayrıştırılamadı: %s", l.RawPayload)
		}
		if !l.Ignored {
			kept = append(kept, l)
		}
	}
	want := []struct{ verb, cat, ok, sql string }{
		{"CREATE", "DML_MODIFY", "TRUE", "CREATE /dbs/sales/colls/invoices/docs"},
		{"CREATE", "DML_MODIFY", "TRUE", "CREATE /dbs/sales/colls/invoices/docs"},
		{"READ", "DQL_SELECT", "TRUE", "READ /dbs/sales/colls/invoices/docs/nosql-t2-1"},
		{"QUERY", "DQL_SELECT", "TRUE", "SELECT * FROM c WHERE c.qs_run = @r AND c.total > 5"},
		{"UPDATE", "DML_MODIFY", "TRUE", "UPDATE /dbs/sales/colls/invoices/docs/nosql-t2-1"},
		{"DELETE", "DML_MODIFY", "TRUE", "DELETE /dbs/sales/colls/invoices/docs/nosql-t2-2"},
		{"READ", "DQL_SELECT", "FALSE", "READ /dbs/sales/colls/invoices/docs/nosql-t2-missing"},
		{"FAILED_CONNECT", "AUTH", "FALSE", "READ /dbs/sales/colls/invoices/docs/nosql-t2-1"},
	}
	if len(kept) != len(want) {
		for _, l := range kept {
			t.Logf("%s %s %s", l.Verb, l.Succeeded, l.SqlQuery)
		}
		t.Fatalf("%d olay, beklenen %d (sorgu istatistiği istekle birleşmeli)", len(kept), len(want))
	}
	for i, w := range want {
		l := kept[i]
		if l.Verb != w.verb || l.QueryCategory != w.cat || l.Succeeded != w.ok || l.SqlQuery != w.sql || l.ClientIp != "203.0.113.7" ||
			l.Objects != "sales.invoices" || l.Product != "Azure Cosmos DB for NoSQL" || l.ResponseTime == "" {
			t.Fatalf("#%d: %+v", i, l)
		}
	}
	if q := kept[3]; q.BindVarVal == "" || !strings.Contains(q.BindVarVal, "nosql-t2") || q.ReturnedDataCount != "2" || q.DbUser != "PrimaryMasterKey" {
		t.Fatalf("birleşen sorgu: %+v", q)
	}
	if f := kept[7]; f.RequestType != "SESSION_CONNECT" || f.DbUser != "Invalid" {
		t.Fatalf("yanlış anahtar: %+v", f)
	}
	for _, l := range kept {
		if l.SessionId == "" || l.SessionId != l.azureActivityID {
			t.Fatalf("oturum = activityId olmalı: %+v", l)
		}
	}
	// If they arrive in separate batches (a different worker) they are not merged; the two rows are matched by the same activityId.
	var q, stats RawLog
	for _, m := range msgs {
		logs, _ := decodeEventHubPayload(m)
		for _, l := range logs {
			if l.RuleDescription == "cosmos nosql query statistics" {
				stats = l
			} else if l.Verb == "QUERY" {
				q = l
			}
		}
	}
	if stats.SessionId == "" || stats.SessionId != q.SessionId || !strings.HasPrefix(stats.SqlQuery, "SELECT") {
		t.Fatalf("ayrı partide eşleme: %q %q", stats.SessionId, q.SessionId)
	}
}

// Cosmos DB for MongoDB vCore: it arrives after the user logs in; the earlier requests of the same connection (activityId prefix) and the failed login
// take the user from the connection; a failed SaslContinue (errorCode 18) becomes a failed login; the session is decoded from the Binary(0x4) lsid.
func TestAzureRealCosmosMongoVCore(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	logs, ok := decodeEventHubPayload(loadAzureReal(t, "cosmos_vcore"))
	if !ok {
		t.Fatal("çözülemedi")
	}
	mergeAzureCosmosBatch(logs)
	var failed, ops int
	for _, l := range logs {
		if !l.IsParsed || l.Ignored {
			t.Fatalf("kayıt: %+v", l)
		}
		// The driver's monitoring connection does not authenticate (only isMaster): it really has no user.
		monitor := l.Verb == "isMaster" && l.DbUser == ""
		if l.Product != "Azure Cosmos DB for MongoDB vCore" || l.ServerHostname != "qstest-vc-northeurope" || (l.DbUser != "qsadmin" && !monitor) || l.SessionId == "" {
			t.Fatalf("kimlik/oturum: user=%q sess=%q %s %.60s", l.DbUser, l.SessionId, l.Verb, l.SqlQuery)
		}
		if l.Verb == "FAILED_CONNECT" {
			failed++
			if l.RequestType != "SESSION_CONNECT" || l.Succeeded != "FALSE" || !strings.Contains(l.Error, "AuthenticationFailed") {
				t.Fatalf("başarısız giriş: %+v", l)
			}
		}
		if strings.HasPrefix(l.SqlQuery, "sales.invoices.") {
			ops++
			if l.SessionId != "2c3dd027-d748-45c1-ae35-003bca09cdc1" {
				t.Fatalf("lsid: %q", l.SessionId)
			}
		}
	}
	if failed != 1 || ops != 5 {
		t.Fatalf("başarısız giriş %d (1), koleksiyon işlemi %d (5)", failed, ops)
	}
}
