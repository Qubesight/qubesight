// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"github.com/qubesight/control-plane/internal/capabilities"
	"strings"
	"testing"
)

const azPGRid = "/SUBSCRIPTIONS/00000000-0000-0000-0000-000000000000/RESOURCEGROUPS/QS-TEST/PROVIDERS/MICROSOFT.DBFORPOSTGRESQL/FLEXIBLESERVERS/QS-PG"
const azMyRid = "/SUBSCRIPTIONS/00000000-0000-0000-0000-000000000000/RESOURCEGROUPS/QS-TEST/PROVIDERS/MICROSOFT.DBFORMYSQL/FLEXIBLESERVERS/QS-MY"

func azPG(msg, level string) string {
	m := strings.ReplaceAll(strings.ReplaceAll(msg, `\`, `\\`), `"`, `\"`)
	return `{"time":"2026-11-10T19:00:00.123Z","resourceId":"` + azPGRid + `","category":"PostgreSQLLogs","operationName":"LogEvent",` +
		`"properties":{"timestamp":"2026-11-10 19:00:00.123","processId":8909,"errorLevel":"` + level + `","sqlerrcode":"00000","message":"` + m + `"}}`
}

func decodeAzure(t *testing.T, records ...string) []RawLog {
	t.Helper()
	_ = takeDrops()
	t.Cleanup(func() { _ = takeDrops() })
	evs, ok := decodeEventHubPayload([]byte(`{"records":[` + strings.Join(records, ",") + `]}`))
	if !ok {
		t.Fatal("zarf çözülmedi")
	}
	return evs
}

// Azure PostgreSQL flexible server: with the default prefix (%t-%c-) the pgaudit record, login, failed login; the server log is not written but is counted.
func TestAzurePostgresDefaultPrefix(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	evs := decodeAzure(t,
		azPG(`2026-11-10 19:00:00 UTC-6730ab12.1f4-LOG:  AUDIT: SESSION,1,1,READ,SELECT,,,"SELECT * FROM t WHERE a = 1, b = 2",<not logged>`, "LOG"),
		azPG(`2026-11-10 19:00:02 UTC-6730ab12.1f4-LOG:  connection authorized: user=app database=sales application_name=psql`, "LOG"),
		azPG(`2026-11-10 19:00:03 UTC-6730ab13.1f5-FATAL:  password authentication failed for user "mallory"`, "FATAL"),
		azPG(`2026-11-10 19:00:04 UTC-6730ab00.10-LOG:  checkpoint starting: time`, "LOG"),
	)
	if len(evs) != 4 {
		t.Fatalf("%d olay", len(evs))
	}
	a := evs[0]
	if !a.IsParsed || a.SqlQuery != "SELECT * FROM t WHERE a = 1, b = 2" || a.Verb != "SELECT" || a.SessionId != "6730ab12.1f4" ||
		a.ServerType != "POSTGRESQL" || a.Product != "Azure Database for PostgreSQL" || a.ServerHostname != "qs-pg" || a.SqlTimestamp != "2026-11-10 19:00:00.000" {
		t.Fatalf("pgaudit: %+v", a)
	}
	if c := evs[1]; c.RequestType != "SESSION_CONNECT" || c.Succeeded != "TRUE" || c.DbUser != "app" || c.DbName != "sales" || c.QueryCategory != "AUTH" {
		t.Fatalf("oturum: %+v", c)
	}
	if f := evs[2]; f.RequestType != "SESSION_CONNECT" || f.Succeeded != "FALSE" || f.DbUser != "mallory" || f.Verb != "FAILED_CONNECT" {
		t.Fatalf("başarısız giriş: %+v", f)
	}
	if s := evs[3]; !s.Ignored {
		t.Fatalf("checkpoint satırı yazılmamalı: %+v", s)
	}
	if n := dropsFor(DropKindBuiltin, "azure_postgres_server_log"); n != 1 {
		t.Fatalf("sunucu günlüğü sayacı = %d", n)
	}
}

// The recommended prefix (RDS format %t:%r:%u@%d:[%p]:) gives the user, database and client IP; an ambiguous line with a fake prefix goes to the queue.
func TestAzurePostgresRDSStylePrefixAndForgery(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	evs := decodeAzure(t,
		azPG(`2026-11-10 19:00:01 UTC:10.1.2.3(50432):app@sales:[8909]:LOG:  AUDIT: SESSION,2,1,WRITE,INSERT,,,"INSERT INTO t VALUES (1)",<not logged>`, "LOG"),
		azPG(`garbage :[1]:LOG:  AUDIT: SESSION,1,1,DDL,DROP TABLE,,,"DROP TABLE x",<not logged>`, "LOG"),
	)
	if a := evs[0]; !a.IsParsed || a.DbUser != "app" || a.DbName != "sales" || a.ClientIp != "10.1.2.3" || a.Verb != "INSERT" || a.Product != "Azure Database for PostgreSQL" {
		t.Fatalf("RDS önekli: %+v", a)
	}
	if b := evs[1]; b.IsParsed || b.Ignored {
		t.Fatalf("belirsiz önekli denetim satırı kuyruğa gitmeli: %+v", b)
	}
}

// Azure MySQL flexible server: three field spellings (Event Hub plain, Log Analytics _s/_d, resource-specific table CamelCase).
func TestAzureMySQLAuditFieldVariants(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	evs := decodeAzure(t,
		`{"time":"2026-11-10T19:01:00Z","resourceId":"`+azMyRid+`","category":"MySqlAuditLogs","properties":{"event_class":"general_log","event_subclass":"LOG","event_time":"2026-11-10T19:01:00Z","error_code":0,"thread_id":12,"ip":"10.1.2.4","user":"app","db":"sales","sql_text":"UPDATE t SET a = 2"}}`,
		`{"time":"2026-11-10T19:01:01Z","resourceId":"`+azMyRid+`","category":"MySqlAuditLogs","properties":{"event_class_s":"connection_log","event_subclass_s":"CONNECT","connection_id_d":13,"ip_s":"203.0.113.9","user_s":"mallory","db_s":"","status_d":1045}}`,
		`{"time":"2026-11-10T19:01:02Z","resourceId":"`+azMyRid+`","category":"MySqlAuditLogs","properties":{"EventClass":"table_access_log","EventSubclass":"INSERT","ConnectionId":14,"Db":"sales","TableName":"orders","SqlText":"INSERT INTO orders VALUES (1)","User":"app","Ip":"10.1.2.4"}}`,
	)
	if len(evs) != 3 {
		t.Fatalf("%d olay", len(evs))
	}
	if g := evs[0]; !g.IsParsed || g.DbUser != "app" || g.ClientIp != "10.1.2.4" || g.SqlQuery != "UPDATE t SET a = 2" || g.Verb != "UPDATE" || g.Succeeded != "TRUE" ||
		g.ServerType != "MYSQL" || g.Product != "Azure Database for MySQL" || g.ServerHostname != "qs-my" || g.SessionId != "12" {
		t.Fatalf("general_log: %+v", g)
	}
	if c := evs[1]; c.RequestType != "SESSION_CONNECT" || c.Succeeded != "FALSE" || c.Verb != "FAILED_CONNECT" || c.DbUser != "mallory" || c.Error != "error_code 1045" {
		t.Fatalf("connection_log: %+v", c)
	}
	if ta := evs[2]; ta.Verb != "INSERT" || ta.Objects != "sales.orders" || ta.SqlQuery != "INSERT INTO orders VALUES (1)" || ta.SessionId != "14" {
		t.Fatalf("table_access_log: %+v", ta)
	}
}

// SQL Managed Instance and Synapse come with the same SQLSecurityAuditEvents schema; the product name is from the resource type.
func TestAzureSQLAuditProductFromResource(t *testing.T) {
	capabilities.EnterpriseForTest(t)
	rec := func(rid string) string {
		return `{"time":"2026-11-10T19:02:00Z","resourceId":"` + rid + `","category":"SQLSecurityAuditEvents","operationName":"AuditEvent","properties":{"event_time":"2026-11-10T19:02:00Z","action_id":"BCM","action_name":"BATCH COMPLETED","succeeded":"true","server_principal_name":"app","database_name":"sales","statement":"SELECT 1","client_ip":"10.1.2.5"}}`
	}
	evs := decodeAzure(t,
		rec("/SUBSCRIPTIONS/X/RESOURCEGROUPS/RG/PROVIDERS/MICROSOFT.SQL/MANAGEDINSTANCES/QS-MI"),
		rec("/SUBSCRIPTIONS/X/RESOURCEGROUPS/RG/PROVIDERS/MICROSOFT.SQL/SERVERS/QS-SQL/DATABASES/SALES"),
		rec("/SUBSCRIPTIONS/X/RESOURCEGROUPS/RG/PROVIDERS/MICROSOFT.SYNAPSE/WORKSPACES/QS-SYN/SQLPOOLS/P1"),
	)
	want := []struct{ product, host string }{{"Azure SQL Managed Instance", "qs-mi"}, {"Azure SQL Database", "qs-sql"}, {"Azure Synapse Analytics", "qs-syn"}}
	for i, w := range want {
		if evs[i].Product != w.product || evs[i].ServerHostname != w.host || evs[i].DbUser != "app" {
			t.Fatalf("%d: %+v", i, evs[i])
		}
	}
}
