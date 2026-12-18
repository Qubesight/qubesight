// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Command cloudsim sends realistic audit traffic to Azure Event Hubs and AWS (CloudWatch Logs -> Kinesis) without needing an account.
// The targets are the emulators in scripts/cloud-emulators (Microsoft's official Event Hubs emulator and moto); it never connects to real Azure/AWS.
//
//	go run ./tools/cloudsim azure -bootstrap 127.0.0.1:9092 -hub qs-azure-sql
//	go run ./tools/cloudsim aws   -endpoint http://127.0.0.1:15000 -stream qs-rds-audit
//
// The default scenario "audit" sends a defined, countable set of events (for policy tests); "stream" produces random but realistic traffic to watch
// the dashboards live. The output (stdout) is a JSON summary of what was sent; details go to stderr.
//
// The payloads follow the producers' documented formats: Azure SQL audit (SQLSecurityAuditEvents, Azure Monitor "records" envelope) and RDS/Aurora
// audit lines (MariaDB Audit Plugin, pgaudit) travel to Kinesis through a CloudWatch Logs subscription filter in a gzip-compressed DATA_MESSAGE envelope.
package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/kinesis"
	ktypes "github.com/aws/aws-sdk-go-v2/service/kinesis/types"
	"github.com/segmentio/kafka-go"
	"github.com/segmentio/kafka-go/sasl/plain"
)

// The emulator's development connection string (not a secret; a fixed value published in Microsoft's documentation).
const emulatorConn = "Endpoint=sb://localhost;SharedAccessKeyName=RootManageSharedAccessKey;SharedAccessKey=SAS_KEY_VALUE;UseDevelopmentEmulator=true;"

func logf(format string, a ...any) { fmt.Fprintf(os.Stderr, format+"\n", a...) }

func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: cloudsim azure|aws [flags]   (details: cloudsim azure -h)")
		os.Exit(2)
	}
	switch os.Args[1] {
	case "azure":
		runAzure(os.Args[2:])
	case "aws":
		runAWS(os.Args[2:])
	default:
		fmt.Fprintln(os.Stderr, "unknown command:", os.Args[1], "(azure ya da aws)")
		os.Exit(2)
	}
}

func emit(summary map[string]any) {
	b, _ := json.Marshal(summary)
	fmt.Println(string(b))
}

// ---- Azure Event Hubs ----

// azureAudit is a SQLSecurityAuditEvents record (Azure Monitor diagnostic format; the properties fields use documented names and types, numeric ones as numbers).
func azureAudit(at time.Time, session int, props map[string]any) map[string]any {
	p := map[string]any{
		"event_time": at.Format("2006-01-02 15:04:05.0000000"), "sequence_number": 1, "action_id": "BCM", "action_name": "BATCH COMPLETED", "succeeded": "true",
		"is_column_permission": false, "session_id": session, "server_principal_id": 270, "database_principal_id": 1, "object_id": 0, "class_type": "DB",
		"database_principal_name": "dbo", "server_instance_name": "qs-sqlsrv", "schema_name": "", "object_name": "", "statement": "",
		"application_name": "Microsoft SQL Server Management Studio - Query", "client_ip": "10.1.2.3", "host_name": "WS-ALICE", "duration_milliseconds": 12,
		"response_rows": 0, "affected_rows": 0, "audit_schema_version": 1, "data_sensitivity_information": "",
	}
	for k, v := range props {
		p[k] = v
	}
	return map[string]any{
		"LogicalServerName": "qs-sqlsrv", "SubscriptionId": "00000000-0000-0000-0000-000000000001", "ResourceGroup": "rg-audit",
		"time":       at.Format("2006-01-02T15:04:05.0000000Z"),
		"resourceId": "/SUBSCRIPTIONS/00000000-0000-0000-0000-000000000001/RESOURCEGROUPS/RG-AUDIT/PROVIDERS/MICROSOFT.SQL/SERVERS/QS-SQLSRV/DATABASES/SALESDB",
		"category":   "SQLSecurityAuditEvents", "operationName": "AuditEvent", "properties": p,
	}
}

func azureStmt(at time.Time, session int, user, db, sql string, extra map[string]any) map[string]any {
	props := map[string]any{"server_principal_name": user, "session_server_principal_name": user, "database_name": db, "statement": sql}
	for k, v := range extra {
		props[k] = v
	}
	return azureAudit(at, session, props)
}

func azureAuth(at time.Time, session int, user, ip string, ok bool) map[string]any {
	id, name, s := "DAGS", "DATABASE AUTHENTICATION SUCCEEDED", "true"
	if !ok {
		id, name, s = "DAGF", "DATABASE AUTHENTICATION FAILED", "false"
	}
	return azureAudit(at, session, map[string]any{"action_id": id, "action_name": name, "succeeded": s, "server_principal_name": user, "session_server_principal_name": user, "client_ip": ip})
}

// azureEnvelope: Azure Monitor carries several records in one Event Hub message inside {"records":[...]}.
func azureEnvelope(recs ...map[string]any) []byte {
	arr := make([]any, len(recs))
	for i, r := range recs {
		arr[i] = r
	}
	b, _ := json.Marshal(map[string]any{"records": arr})
	return b
}

type azureUser struct{ user, db, program, ip, host string }

var azureUsers = []azureUser{
	{"alice", "salesdb", "Microsoft SQL Server Management Studio - Query", "10.1.2.3", "WS-ALICE"},
	{"bob", "shop", "OrdersAPI", "10.1.2.4", "APP01"},
	{"carol", "salesdb", "Azure Data Studio", "10.1.2.5", "WS-CAROL"},
	{"dave", "hrdb", "PowerBI", "10.1.2.6", "BI01"},
	{"svc_monitor", "master", "OpsAgent", "10.1.9.1", "MON01"},
}

var azureStatements = []string{
	"SELECT TOP 10 * FROM dbo.customers WHERE region = 'EU'",
	"SELECT COUNT(*) FROM dbo.orders WHERE status = 'open'",
	"UPDATE dbo.orders SET status = 'shipped' WHERE id = 42",
	"INSERT INTO dbo.orders (a, b) VALUES (1, 'x,y')",
	"DELETE FROM dbo.salary WHERE id < 100",
	"SELECT name, salary FROM dbo.salary WHERE dept = 'IT'",
	"ALTER TABLE dbo.customers ADD notes nvarchar(100)",
	"EXEC sp_who",
}

func runAzure(args []string) {
	fs := flag.NewFlagSet("azure", flag.ExitOnError)
	bootstrap := fs.String("bootstrap", "127.0.0.1:9092", "Event Hubs emülatörünün Kafka ucu")
	hub := fs.String("hub", "qs-azure-sql", "Event Hub (Kafka konusu) adı")
	conn := fs.String("conn", emulatorConn, "bağlantı dizesi (SASL PLAIN parolası olarak gider)")
	scenario := fs.String("scenario", "audit", "audit (sayılabilir küme) | stream (rastgele canlı trafik)")
	count := fs.Int("count", 100, "stream: yollanacak olay sayısı")
	interval := fs.Duration("interval", 100*time.Millisecond, "stream: iletiler arası bekleme")
	seed := fs.Int64("seed", 1, "stream: rastgele tohum")
	must(fs.Parse(args))

	now := time.Now().UTC().Add(-2 * time.Minute)
	at := func(sec int) time.Time { return now.Add(time.Duration(sec) * time.Second) }
	var payloads [][]byte
	events, malformed := 0, 0
	byUser := map[string]int{} // stream: number of events per user (to compute the policy expectation)

	switch *scenario {
	case "audit":
		// Known set for the policy test (default counts: 8 events + 3 malformed messages).
		mk := func(user, db, sql string, extra map[string]any) func(time.Time, int) map[string]any {
			return func(t time.Time, s int) map[string]any { return azureStmt(t, s, user, db, sql, extra) }
		}
		recs := [][]func(time.Time, int) map[string]any{
			{
				mk("alice", "salesdb", "SELECT TOP 5 * FROM dbo.customers WHERE region = 'EU'", nil),
				mk("svc_monitor", "master", "SELECT @@version", map[string]any{"application_name": "OpsAgent", "client_ip": "10.1.9.1", "host_name": "MON01"}),
				mk("mallory", "hrdb", "DELETE FROM dbo.salary WHERE id < 100", map[string]any{"client_ip": "203.0.113.9", "host_name": "KALI", "affected_rows": 98}),
			},
			{
				mk("bob", "shop", "INSERT INTO dbo.orders (a, b) VALUES (1, 'x,y')", map[string]any{"application_name": "OrdersAPI", "affected_rows": 1, "client_ip": "10.1.2.4"}),
				mk("sqlagent_svc", "msdb", "EXEC sp_who", map[string]any{"application_name": "SQLAgent - Generic Refresher"}),
			},
			{
				func(t time.Time, s int) map[string]any { return azureAuth(t, s, "alice", "10.1.2.3", true) },
				func(t time.Time, s int) map[string]any { return azureAuth(t, s, "mallory", "203.0.113.9", false) },
			},
			{
				mk("carol", "salesdb", "ALTER TABLE dbo.customers ADD notes nvarchar(100)", map[string]any{"client_ip": "10.1.2.5", "host_name": "WS-CAROL"}),
			},
		}
		sec, session := 0, 100
		for _, batch := range recs {
			var rs []map[string]any
			for _, f := range batch {
				rs = append(rs, f(at(sec), session))
				sec++
				session++
				events++
			}
			payloads = append(payloads, azureEnvelope(rs...))
		}
		// Malformed payloads must not be dropped silently; they must go to quarantine.
		payloads = append(payloads,
			[]byte("this is not json at all"),
			[]byte(`{"records":[{"foo":"bar"}]}`),
			[]byte("Obj\x01\x04\x16avro.schema\x02{\"type\":\"record\"}\x00binary-avro-container"),
		)
		malformed = 3
	case "stream":
		rng := rand.New(rand.NewSource(*seed))
		for i := 0; i < *count; {
			n := 1 + rng.Intn(4)
			var rs []map[string]any
			for j := 0; j < n && i < *count; j, i = j+1, i+1 {
				u := azureUsers[rng.Intn(len(azureUsers))]
				byUser[u.user]++
				t := time.Now().UTC()
				if rng.Intn(12) == 0 { // occasional authentication (some of them failing)
					rs = append(rs, azureAuth(t, 2000+i, u.user, u.ip, rng.Intn(3) != 0))
				} else {
					rs = append(rs, azureStmt(t, 2000+i, u.user, u.db, azureStatements[rng.Intn(len(azureStatements))],
						map[string]any{"application_name": u.program, "client_ip": u.ip, "host_name": u.host, "affected_rows": rng.Intn(50)}))
				}
				events++
			}
			payloads = append(payloads, azureEnvelope(rs...))
		}
	default:
		must(fmt.Errorf("bilinmeyen senaryo %q", *scenario))
	}

	w := &kafka.Writer{Addr: kafka.TCP(*bootstrap), Topic: *hub, Balancer: &kafka.RoundRobin{}, RequiredAcks: kafka.RequireOne, BatchTimeout: 10 * time.Millisecond,
		Transport: &kafka.Transport{SASL: plain.Mechanism{Username: "$ConnectionString", Password: *conn}}}
	defer w.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	for i, p := range payloads {
		if err := w.WriteMessages(ctx, kafka.Message{Value: p}); err != nil {
			must(fmt.Errorf("Event Hubs emülatörüne yazılamadı: %w", err))
		}
		if *scenario == "stream" && i < len(payloads)-1 {
			time.Sleep(*interval)
		}
	}
	logf("Event Hub %q: %d messages, %d events, %d corrupt messages sent", *hub, len(payloads), events, malformed)
	emit(map[string]any{"target": "azure", "hub": *hub, "scenario": *scenario, "messages": len(payloads), "events": events, "malformed": malformed, "by_user": byUser})
}

// ---- AWS: CloudWatch Logs -> Kinesis ----

// motoLogs calls moto's CloudWatch Logs API (the signature is not verified; a fake authorization header is enough for the region).
func motoLogs(endpoint, target string, body map[string]any, okIfExists bool) error {
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest("POST", endpoint+"/", bytes.NewReader(b))
	req.Header.Set("X-Amz-Target", "Logs_20140328."+target)
	req.Header.Set("Content-Type", "application/x-amz-json-1.1")
	req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential=test/20261017/us-east-1/logs/aws4_request, SignedHeaders=host, Signature=x")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		if okIfExists && bytes.Contains(raw, []byte("ResourceAlreadyExists")) {
			return nil
		}
		return fmt.Errorf("CloudWatch Logs %s -> %d %s", target, resp.StatusCode, raw)
	}
	return nil
}

func putLines(endpoint, group, stream string, base time.Time, lines []string) error {
	events := make([]map[string]any, len(lines))
	for i, l := range lines {
		events[i] = map[string]any{"timestamp": base.Add(time.Duration(i) * time.Second).UnixMilli(), "message": l}
	}
	return motoLogs(endpoint, "PutLogEvents", map[string]any{"logGroupName": group, "logStreamName": stream, "logEvents": events}, false)
}

func gz(b []byte) []byte {
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	_, _ = w.Write(b)
	_ = w.Close()
	return buf.Bytes()
}

// mariaEsc: the MariaDB audit plugin escapes \ and ' in the query text with a backslash and writes line breaks as \n.
func mariaEsc(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `'`, `\'`)
	return strings.ReplaceAll(s, "\n", `\n`)
}

// pgField: a pgaudit CSV field; quoted if it contains a comma or a double quote.
func pgField(s string) string {
	if strings.ContainsAny(s, ",\"\n") {
		return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
	}
	return s
}

func maria(at time.Time, host, user, client string, conn, qid int, op, db, object string, ret int) string {
	obj := ""
	if object != "" || op == "QUERY" {
		obj = "'" + mariaEsc(object) + "'"
	}
	return fmt.Sprintf("%s,%s,%s,%s,%d,%d,%s,%s,%s,%d", at.Format("20060102 15:04:05"), host, user, client, conn, qid, op, db, obj, ret)
}

// pgaudit: an AUDIT line with RDS PostgreSQL's default log_line_prefix (%t:%r:%u@%d:[%p]:).
func pgaudit(at time.Time, client string, port int, user, db string, pid int, kind string, stmtID int, class, command, objType, objName, statement, param string) string {
	return fmt.Sprintf("%s UTC:%s(%d):%s@%s:[%d]:LOG:  AUDIT: %s,%d,1,%s,%s,%s,%s,%s,%s",
		at.Format("2006-01-02 15:04:05"), client, port, user, db, pid, kind, stmtID, class, command, objType, objName, pgField(statement), param)
}

type awsTarget struct {
	group, stream string
}

func runAWS(args []string) {
	fs := flag.NewFlagSet("aws", flag.ExitOnError)
	endpoint := fs.String("endpoint", "http://127.0.0.1:15000", "moto uç adresi")
	region := fs.String("region", "us-east-1", "AWS bölgesi")
	stream := fs.String("stream", "qs-rds-audit", "Kinesis akışı (yoksa oluşturulur)")
	shards := fs.Int("shards", 2, "akış parça sayısı")
	scenario := fs.String("scenario", "audit", "audit (sayılabilir küme) | stream (rastgele canlı trafik)")
	count := fs.Int("count", 100, "stream: yollanacak olay sayısı")
	interval := fs.Duration("interval", 100*time.Millisecond, "stream: gruplar arası bekleme")
	seed := fs.Int64("seed", 1, "stream: rastgele tohum")
	must(fs.Parse(args))

	// Fake credentials for the local emulator (does not work against real AWS).
	os.Setenv("AWS_ACCESS_KEY_ID", "test")
	os.Setenv("AWS_SECRET_ACCESS_KEY", "test")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	cfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(*region))
	must(err)
	client := kinesis.NewFromConfig(cfg, func(o *kinesis.Options) { o.BaseEndpoint = aws.String(*endpoint) })

	if _, err := client.CreateStream(ctx, &kinesis.CreateStreamInput{StreamName: stream, ShardCount: aws.Int32(int32(*shards))}); err != nil {
		var inUse *ktypes.ResourceInUseException
		if !errors.As(err, &inUse) {
			must(fmt.Errorf("akış oluşturulamadı: %w", err))
		}
	}
	desc, err := client.DescribeStreamSummary(ctx, &kinesis.DescribeStreamSummaryInput{StreamName: stream})
	must(err)
	arn := aws.ToString(desc.StreamDescriptionSummary.StreamARN)

	// As in a real installation: the RDS log groups forward a gzip-compressed envelope to Kinesis through a subscription filter.
	mysql := awsTarget{"/aws/rds/instance/orders-db/audit", "orders-db"}
	pg := awsTarget{"/aws/rds/instance/orders-pg/postgresql", "orders-pg"}
	for _, g := range []awsTarget{mysql, pg} {
		must(motoLogs(*endpoint, "CreateLogGroup", map[string]any{"logGroupName": g.group}, true))
		must(motoLogs(*endpoint, "CreateLogStream", map[string]any{"logGroupName": g.group, "logStreamName": g.stream}, true))
		must(motoLogs(*endpoint, "PutSubscriptionFilter", map[string]any{"logGroupName": g.group, "filterName": "qs-to-kinesis", "filterPattern": "", "destinationArn": arn,
			"roleArn": "arn:aws:iam::123456789012:role/cwl-to-kinesis"}, false))
	}

	base := time.Now().UTC().Add(-2 * time.Minute).Truncate(time.Second)
	at := func(sec int) time.Time { return base.Add(time.Duration(sec) * time.Second) }
	host := "ip-10-0-1-100"
	var mysqlLines, pgLines []string
	direct := 0
	byUser := map[string]int{} // stream: number of events per user

	switch *scenario {
	case "audit":
		// Known set for the policy test: MySQL 6 events (+1 unrecognized raw line), pgaudit 3 events (+1 raw line), 1 plain JSON message.
		mysqlLines = []string{
			maria(at(0), host, "rdsadmin", "localhost", 1, 0, "CONNECT", "", "", 0),
			maria(at(1), host, "app", "10.0.1.55", 23, 2561, "QUERY", "sales", "SELECT * FROM customers WHERE id=1", 0),
			maria(at(2), host, "mallory", "203.0.113.9", 30, 0, "FAILED_CONNECT", "", "", 1045),
			maria(at(3), host, "mallory", "10.0.1.99", 31, 300, "QUERY", "hr", "DELETE FROM salary WHERE id < 100", 0),
			maria(at(4), host, "app", "10.0.1.56:54312", 32, 301, "QUERY", "shop", "INSERT INTO orders (a, b) VALUES ('x,y', 2)", 0),
			maria(at(5), host, "app", "10.0.1.56", 32, 302, "QUERY", "shop", "CREATE INDEX idx_a ON orders (a)", 0),
			"Aurora MySQL: unrecognised raw error line without audit format",
		}
		pgLines = []string{
			pgaudit(at(10), "192.0.2.7", 39330, "reporting", "salesdb", 21638, "SESSION", 2, "READ", "SELECT", "", "", "select * from test_table;", "<not logged>"),
			pgaudit(at(11), "192.0.2.8", 40000, "etl", "salesdb", 21700, "OBJECT", 1, "WRITE", "UPDATE", "TABLE", "public.account", "update account set a = 1, b = 2", "<none>"),
			pgaudit(at(12), "192.0.2.9", 40001, "dba", "salesdb", 21800, "SESSION", 5, "DDL", "CREATE TABLE", "TABLE", "public.t1", "CREATE TABLE t1 (id int);", "<not logged>"),
			at(13).Format("2006-01-02 15:04:05") + " UTC:192.0.2.7(39330):reporting@salesdb:[21638]:LOG:  connection authorized: user=reporting database=salesdb",
		}
		direct = 2
	case "stream":
		rng := rand.New(rand.NewSource(*seed))
		users := []struct{ name, ip string }{{"app", "10.0.1.55"}, {"app", "10.0.1.56"}, {"reporting", "10.0.1.70"}, {"etl", "10.0.1.80"}, {"mallory", "203.0.113.9"}}
		sqls := []string{"SELECT * FROM customers WHERE id=1", "UPDATE orders SET status='x' WHERE id=7", "INSERT INTO orders (a, b) VALUES ('x,y', 2)", "DELETE FROM salary WHERE id < 100", "SELECT name, salary FROM salary"}
		for i := 0; i < *count; i++ {
			u := users[rng.Intn(len(users))]
			byUser[u.name]++
			t := time.Now().UTC()
			if i%2 == 0 {
				mysqlLines = append(mysqlLines, maria(t, host, u.name, u.ip, 100+i, 5000+i, "QUERY", "shop", sqls[rng.Intn(len(sqls))], 0))
			} else {
				pgLines = append(pgLines, pgaudit(t, u.ip, 40000+i, u.name, "salesdb", 22000+i, "SESSION", i, "READ", "SELECT", "", "", sqls[rng.Intn(len(sqls))], "<not logged>"))
			}
		}
	default:
		must(fmt.Errorf("bilinmeyen senaryo %q", *scenario))
	}

	chunk := func(lines []string, n int) [][]string {
		var out [][]string
		for len(lines) > 0 {
			k := n
			if k > len(lines) {
				k = len(lines)
			}
			out = append(out, lines[:k])
			lines = lines[k:]
		}
		return out
	}
	step := len(mysqlLines) + len(pgLines) // audit: hepsi tek seferde
	if *scenario == "stream" {
		step = 10
	}
	for i, c := range chunk(mysqlLines, step) {
		must(putLines(*endpoint, mysql.group, mysql.stream, at(i), c))
		if *scenario == "stream" {
			time.Sleep(*interval)
		}
	}
	for i, c := range chunk(pgLines, step) {
		must(putLines(*endpoint, pg.group, pg.stream, at(10+i), c))
		if *scenario == "stream" {
			time.Sleep(*interval)
		}
	}
	if direct > 0 {
		// Target health check (CONTROL_MESSAGE) and a plain JSON message: written directly to Kinesis (gzip-compressed).
		ctrl := `{"messageType":"CONTROL_MESSAGE","owner":"CloudwatchLogs","logGroup":"","logStream":"","subscriptionFilters":[],"logEvents":[{"id":"","timestamp":` +
			fmt.Sprint(base.UnixMilli()) + `,"message":"CWL CONTROL MESSAGE: Checking health of destination Kinesis stream."}]}`
		jsonMsg := `{"db_user":"forwarder","verb":"SELECT","db_name":"shop","client_ip":"10.0.0.9","server_type":"MYSQL","sql_query":"SELECT 1"}`
		env, _ := json.Marshal(map[string]any{"messageType": "DATA_MESSAGE", "owner": "123456789012", "logGroup": mysql.group, "logStream": mysql.stream, "subscriptionFilters": []string{"x"},
			"logEvents": []map[string]any{{"id": "1", "timestamp": base.UnixMilli(), "message": jsonMsg}}})
		for _, p := range [][]byte{gz([]byte(ctrl)), gz(env)} {
			_, err := client.PutRecord(ctx, &kinesis.PutRecordInput{StreamName: stream, PartitionKey: aws.String("direct"), Data: p})
			must(err)
		}
	}
	logf("Kinesis %q: %d MySQL rows, %d pgaudit rows, %d direct records sent", *stream, len(mysqlLines), len(pgLines), direct)
	emit(map[string]any{"target": "aws", "stream": *stream, "scenario": *scenario, "mysql_lines": len(mysqlLines), "pg_lines": len(pgLines), "direct_records": direct, "by_user": byUser})
}
