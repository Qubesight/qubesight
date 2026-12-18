// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Command azdbtest opens a scripted, countable session against managed databases on REAL Azure (PostgreSQL / MySQL flexible server, Azure SQL Database, SQL Managed Instance,
// Cosmos DB for MongoDB RU and vCore) and dumps the Event Hub that receives the audit records from start to end.
// It is called by deploy/azure/scripts/db-ingest-test.sh; connection details come from environment variables (passwords are never printed).
//
//	azdbtest traffic -kind pg|mysql|mssql|mongo -tag RUN   # HOST, PORT, DB, ADMIN_USER, ADMIN_PW, APP_PW (mongo: MONGO_URI)
//	azdbtest dump -out FILE                                  # EVENTHUB_NAMESPACE, EVENTHUB_NAME, EVENTHUB_CONNECTION_STRING
//	azdbtest load -run L1 -n 1000000 [-rate 0] [-per-msg 100] # same variables (connection string with Send rights): realistic audit records
//
// Every statement carries the marker "qs-run=<tag>": counting by the same marker in QubeSight verifies that each statement was written exactly once. The output (stdout)
// is a JSON summary of the statements sent.
package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	_ "github.com/go-sql-driver/mysql"
	_ "github.com/lib/pq"
	_ "github.com/microsoft/go-mssqldb"
	"github.com/segmentio/kafka-go"
	"github.com/segmentio/kafka-go/sasl/plain"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

type step struct {
	Who  string `json:"who"`
	SQL  string `json:"sql"`
	OK   bool   `json:"ok"`
	Note string `json:"note,omitempty"`
}

var steps []step

func env(k string) string { return os.Getenv(k) }

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: azdbtest traffic|dump ...")
		os.Exit(2)
	}
	switch os.Args[1] {
	case "traffic":
		fs := flag.NewFlagSet("traffic", flag.ExitOnError)
		kind := fs.String("kind", "", "pg|mysql|mssql|mongo")
		tag := fs.String("tag", time.Now().UTC().Format("0102150405"), "çalışma işareti")
		dur := fs.Duration("dur", 3*time.Minute, "pgseq: süre (saniyede bir sıra numaralı sorgu)")
		_ = fs.Parse(os.Args[2:])
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		var err error
		switch *kind {
		case "pg":
			err = trafficPG(ctx, *tag)
		case "mysql":
			err = trafficMySQL(ctx, *tag)
		case "mssql":
			err = trafficMSSQL(ctx, *tag)
		case "mongo":
			err = trafficMongo(ctx, *tag)
		case "nosql":
			err = trafficNoSQL(ctx, *tag)
		case "pgseq":
			ctx2, cancel2 := context.WithTimeout(context.Background(), *dur+time.Minute)
			defer cancel2()
			err = trafficPGSeq(ctx2, *tag, *dur)
		default:
			err = errors.New("bilinmeyen -kind")
		}
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"kind": *kind, "tag": *tag, "steps": steps})
		if err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
	case "load":
		fs := flag.NewFlagSet("load", flag.ExitOnError)
		run := fs.String("run", "L1", "yük çalışması işareti (qs-load=<run>)")
		n := fs.Int("n", 100000, "kayıt sayısı")
		start := fs.Int("start", 0, "ilk sıra numarası")
		perMsg := fs.Int("per-msg", 100, "Event Hub iletisi başına kayıt (Azure tanılama zarfı)")
		rate := fs.Int("rate", 0, "saniyede en çok kayıt (0: sınırsız)")
		workers := fs.Int("workers", 8, "eşzamanlı üretici")
		_ = fs.Parse(os.Args[2:])
		if err := load(*run, *start, *n, *perMsg, *rate, *workers); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
	case "dump":
		fs := flag.NewFlagSet("dump", flag.ExitOnError)
		out := fs.String("out", "eventhub.jsonl", "çıktı dosyası")
		idle := fs.Duration("idle", 20*time.Second, "bölümde bu kadar yeni kayıt yoksa bitir")
		_ = fs.Parse(os.Args[2:])
		if err := dump(*out, *idle); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
	default:
		os.Exit(2)
	}
}

// run executes the statement and summarizes the result; expected errors (missing table, wrong password) count the step as failed but do not stop the session.
func run(ctx context.Context, db *sql.DB, who, q string) {
	rows, err := db.QueryContext(ctx, q)
	s := step{Who: who, SQL: q, OK: err == nil}
	if err != nil {
		s.Note = trim(err.Error())
	} else {
		for rows.Next() {
		}
		if err := rows.Err(); err != nil {
			s.OK, s.Note = false, trim(err.Error())
		}
		rows.Close()
	}
	steps = append(steps, s)
}

func trim(s string) string {
	if len(s) > 160 {
		return s[:160]
	}
	return s
}

func open(ctx context.Context, driver, dsn string) (*sql.DB, error) {
	db, err := sql.Open(driver, dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // single session: the audit records should carry one session id
	return db, db.PingContext(ctx)
}

func failedLogin(ctx context.Context, driver, dsn string) {
	db, err := open(ctx, driver, dsn)
	note := "beklenen hata gelmedi"
	if err != nil {
		note = trim(err.Error())
	}
	if db != nil {
		db.Close()
	}
	steps = append(steps, step{Who: "mallory", SQL: "(başarısız giriş)", OK: err == nil, Note: note})
}

func pgDSN(user, pw, db string) string {
	return fmt.Sprintf("host=%s port=5432 dbname=%s user=%s password='%s' sslmode=require connect_timeout=15",
		env("HOST"), db, user, strings.ReplaceAll(pw, "'", `\'`))
}

func trafficPG(ctx context.Context, tag string) error {
	c := "/* qs-run=" + tag + " */ "
	adm, err := open(ctx, "postgres", pgDSN(env("ADMIN_USER"), env("ADMIN_PW"), "postgres"))
	if err != nil {
		return fmt.Errorf("yönetici bağlantısı: %w", err)
	}
	run(ctx, adm, env("ADMIN_USER"), "CREATE EXTENSION IF NOT EXISTS pgaudit")
	var n int
	_ = adm.QueryRowContext(ctx, "SELECT count(*) FROM pg_database WHERE datname='sales'").Scan(&n)
	if n == 0 {
		run(ctx, adm, env("ADMIN_USER"), "CREATE DATABASE sales")
	}
	run(ctx, adm, env("ADMIN_USER"), fmt.Sprintf(`DO $$BEGIN IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname='qsapp') THEN CREATE ROLE qsapp LOGIN PASSWORD '%s'; END IF; END$$`, env("APP_PW")))
	run(ctx, adm, env("ADMIN_USER"), "GRANT ALL ON DATABASE sales TO qsapp")
	adm.Close()
	adm, err = open(ctx, "postgres", pgDSN(env("ADMIN_USER"), env("ADMIN_PW"), "sales"))
	if err != nil {
		return err
	}
	run(ctx, adm, env("ADMIN_USER"), "CREATE EXTENSION IF NOT EXISTS pgaudit")
	run(ctx, adm, env("ADMIN_USER"), "GRANT ALL ON SCHEMA public TO qsapp")
	adm.Close()
	app, err := open(ctx, "postgres", pgDSN("qsapp", env("APP_PW"), "sales"))
	if err != nil {
		return fmt.Errorf("uygulama bağlantısı: %w", err)
	}
	defer app.Close()
	for _, q := range []string{
		"CREATE TABLE IF NOT EXISTS invoices(id int, customer text, total numeric)",
		"INSERT INTO invoices VALUES (1,'Ayşe Yılmaz',10),(2,'Mehmet Kaya',20)",
		"SELECT * FROM invoices WHERE id=1",
		"UPDATE invoices SET total=11 WHERE id=1",
		"DELETE FROM invoices WHERE id=2",
		"SELECT * FROM missing_table",
	} {
		run(ctx, app, "qsapp", c+q)
	}
	failedLogin(ctx, "postgres", pgDSN("mallory", "wrong-password", "sales"))
	return nil
}

// trafficPGSeq runs a query marked "qs-seq=<tag> n=<i>" once per second (reconnects if the connection drops) to count gaps
// in the Azure diagnostic stream. The moment each query is sent is written to stdout.
func trafficPGSeq(ctx context.Context, tag string, dur time.Duration) error {
	end := time.Now().Add(dur)
	var db *sql.DB
	for i := 0; time.Now().Before(end); i++ {
		if db == nil {
			d, err := open(ctx, "postgres", pgDSN("qsapp", env("APP_PW"), "sales"))
			if err != nil {
				steps = append(steps, step{Who: "qsapp", SQL: fmt.Sprintf("n=%d connect", i), Note: trim(err.Error())})
				time.Sleep(time.Second)
				continue
			}
			db = d
		}
		q := fmt.Sprintf("SELECT /* qs-seq=%s n=%d */ %d AS n, now()", tag, i, i)
		before := len(steps)
		run(ctx, db, "qsapp", q)
		steps[before].Note = time.Now().UTC().Format("15:04:05.000") + " " + steps[before].Note
		if !steps[before].OK {
			db.Close()
			db = nil
		}
		time.Sleep(time.Second)
	}
	if db != nil {
		db.Close()
	}
	return nil
}

// trafficNoSQL performs marked document operations on a Cosmos DB NoSQL account through the REST API (master key signature; no SDK): create, read, query,
// replace, delete, read a non-existent document (404) and a request with a wrong key (401). NOSQL_ENDPOINT, NOSQL_KEY; database sales, container invoices (/customerId).
func trafficNoSQL(ctx context.Context, tag string) error {
	ep, key := strings.TrimRight(env("NOSQL_ENDPOINT"), "/"), env("NOSQL_KEY")
	if ep == "" || key == "" {
		return errors.New("NOSQL_ENDPOINT / NOSQL_KEY gerekli")
	}
	kb, err := base64.StdEncoding.DecodeString(key)
	if err != nil {
		return err
	}
	coll := "dbs/sales/colls/invoices"
	pk := `["c-` + tag + `"]`
	do := func(name, method, resType, resLink, path string, body []byte, hdr map[string]string, k []byte) {
		date := strings.ToLower(time.Now().UTC().Format(http.TimeFormat))
		mac := hmac.New(sha256.New, k)
		mac.Write([]byte(strings.ToLower(method) + "\n" + resType + "\n" + resLink + "\n" + date + "\n\n"))
		auth := url.QueryEscape("type=master&ver=1.0&sig=" + base64.StdEncoding.EncodeToString(mac.Sum(nil)))
		req, _ := http.NewRequestWithContext(ctx, method, ep+"/"+path, bytes.NewReader(body))
		req.Header.Set("Authorization", auth)
		req.Header.Set("x-ms-date", date)
		req.Header.Set("x-ms-version", "2018-12-31")
		req.Header.Set("User-Agent", "qs-azdbtest")
		req.Header.Set("Content-Type", "application/json")
		for h, v := range hdr {
			req.Header.Set(h, v)
		}
		st := step{Who: "key", SQL: name + " qs-run=" + tag}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			st.Note = trim(err.Error())
		} else {
			resp.Body.Close()
			st.OK = resp.StatusCode < 300
			st.Note = resp.Status
		}
		steps = append(steps, st)
	}
	pkh := map[string]string{"x-ms-documentdb-partitionkey": pk}
	for i := 1; i <= 2; i++ {
		doc, _ := json.Marshal(map[string]any{"id": fmt.Sprintf("%s-%d", tag, i), "customerId": "c-" + tag, "customer": []string{"Ayşe Yılmaz", "Mehmet Kaya"}[i-1], "total": i * 10, "qs_run": tag})
		do("create", "POST", "docs", coll, coll+"/docs", doc, pkh, kb)
	}
	id1 := tag + "-1"
	do("read", "GET", "docs", coll+"/docs/"+id1, coll+"/docs/"+id1, nil, pkh, kb)
	q, _ := json.Marshal(map[string]any{"query": "SELECT * FROM c WHERE c.qs_run = @r AND c.total > 5", "parameters": []any{map[string]any{"name": "@r", "value": tag}}})
	do("query", "POST", "docs", coll, coll+"/docs", q, map[string]string{"x-ms-documentdb-partitionkey": pk, "x-ms-documentdb-isquery": "true", "Content-Type": "application/query+json"}, kb)
	rep, _ := json.Marshal(map[string]any{"id": id1, "customerId": "c-" + tag, "customer": "Ayşe Yılmaz", "total": 11, "qs_run": tag})
	do("replace", "PUT", "docs", coll+"/docs/"+id1, coll+"/docs/"+id1, rep, pkh, kb)
	id2 := tag + "-2"
	do("delete", "DELETE", "docs", coll+"/docs/"+id2, coll+"/docs/"+id2, nil, pkh, kb)
	do("read-missing", "GET", "docs", coll+"/docs/"+tag+"-missing", coll+"/docs/"+tag+"-missing", nil, pkh, kb)
	do("bad-key", "GET", "docs", coll+"/docs/"+id1, coll+"/docs/"+id1, nil, pkh, []byte("wrong-key-wrong-key-wrong-key-00"))
	return nil
}

func myDSN(user, pw, db string) string {
	return fmt.Sprintf("%s:%s@tcp(%s:3306)/%s?tls=true&timeout=15s&multiStatements=false", user, pw, env("HOST"), db)
}

func trafficMySQL(ctx context.Context, tag string) error {
	c := "/* qs-run=" + tag + " */ "
	adm, err := open(ctx, "mysql", myDSN(env("ADMIN_USER"), env("ADMIN_PW"), ""))
	if err != nil {
		return fmt.Errorf("yönetici bağlantısı: %w", err)
	}
	run(ctx, adm, env("ADMIN_USER"), "CREATE DATABASE IF NOT EXISTS sales")
	run(ctx, adm, env("ADMIN_USER"), fmt.Sprintf("CREATE USER IF NOT EXISTS 'qsapp'@'%%' IDENTIFIED BY '%s'", env("APP_PW")))
	run(ctx, adm, env("ADMIN_USER"), "GRANT ALL ON sales.* TO 'qsapp'@'%'")
	adm.Close()
	app, err := open(ctx, "mysql", myDSN("qsapp", env("APP_PW"), "sales"))
	if err != nil {
		return fmt.Errorf("uygulama bağlantısı: %w", err)
	}
	defer app.Close()
	for _, q := range []string{
		"CREATE TABLE IF NOT EXISTS invoices(id int, customer varchar(64), total decimal(10,2))",
		"INSERT INTO invoices VALUES (1,'Ayşe Yılmaz',10),(2,'Mehmet Kaya',20)",
		"SELECT * FROM invoices WHERE id=1",
		"UPDATE invoices SET total=11 WHERE id=1",
		"DELETE FROM invoices WHERE id=2",
		"SELECT * FROM missing_table",
	} {
		run(ctx, app, "qsapp", c+q)
	}
	failedLogin(ctx, "mysql", myDSN("mallory", "wrong-password", "sales"))
	return nil
}

func msDSN(user, pw, db string) string {
	port := env("PORT")
	if port == "" {
		port = "1433"
	}
	u := url.URL{Scheme: "sqlserver", User: url.UserPassword(user, pw), Host: env("HOST") + ":" + port}
	q := u.Query()
	q.Set("database", db)
	q.Set("encrypt", "true")
	q.Set("connection timeout", "30")
	q.Set("app name", "qs-azdbtest")
	u.RawQuery = q.Encode()
	return u.String()
}

func trafficMSSQL(ctx context.Context, tag string) error {
	c := "/* qs-run=" + tag + " */ "
	db := env("DB")
	if db == "" {
		db = "sales"
	}
	if env("MSSQL_SETUP_MI") == "1" {
		// SQL Managed Instance: auditing is enabled with server-level T-SQL (EXTERNAL_MONITOR = diagnostic setting -> Event Hub); the database is created if it does not exist.
		m, err := open(ctx, "sqlserver", msDSN(env("ADMIN_USER"), env("ADMIN_PW"), "master"))
		if err != nil {
			return fmt.Errorf("MI master bağlantısı: %w", err)
		}
		for _, q := range []string{
			"IF NOT EXISTS (SELECT 1 FROM sys.server_audits WHERE name='qs') CREATE SERVER AUDIT qs TO EXTERNAL_MONITOR",
			"IF NOT EXISTS (SELECT 1 FROM sys.server_audit_specifications WHERE name='qs_spec') CREATE SERVER AUDIT SPECIFICATION qs_spec FOR SERVER AUDIT qs ADD (BATCH_COMPLETED_GROUP), ADD (FAILED_LOGIN_GROUP), ADD (SUCCESSFUL_LOGIN_GROUP) WITH (STATE=ON)",
			"ALTER SERVER AUDIT qs WITH (STATE=ON)",
			"IF DB_ID('sales') IS NULL CREATE DATABASE sales",
		} {
			run(ctx, m, env("ADMIN_USER"), q)
		}
		m.Close()
		db = "sales"
	}
	adm, err := open(ctx, "sqlserver", msDSN(env("ADMIN_USER"), env("ADMIN_PW"), db))
	if err != nil {
		return fmt.Errorf("yönetici bağlantısı: %w", err)
	}
	defer adm.Close()
	for _, q := range []string{
		"IF OBJECT_ID('dbo.invoices') IS NULL CREATE TABLE dbo.invoices(id int, customer nvarchar(64), total decimal(10,2))",
		"INSERT INTO dbo.invoices VALUES (1,N'Ayşe Yılmaz',10),(2,N'Mehmet Kaya',20)",
		"SELECT * FROM dbo.invoices WHERE id=1",
		"UPDATE dbo.invoices SET total=11 WHERE id=1",
		"DELETE FROM dbo.invoices WHERE id=2",
		"SELECT * FROM dbo.missing_table",
	} {
		run(ctx, adm, env("ADMIN_USER"), c+q)
	}
	failedLogin(ctx, "sqlserver", msDSN("mallory", "wrong-password", db))
	return nil
}

func trafficMongo(ctx context.Context, tag string) error {
	uri := env("MONGO_URI")
	if uri == "" {
		return errors.New("MONGO_URI yok")
	}
	cl, err := mongo.Connect(options.Client().ApplyURI(uri).SetAppName("qs-azdbtest").SetTimeout(30 * time.Second))
	if err != nil {
		return err
	}
	defer cl.Disconnect(context.Background())
	if err := cl.Ping(ctx, nil); err != nil {
		return fmt.Errorf("bağlantı: %w", err)
	}
	coll := cl.Database("sales").Collection("invoices")
	rec := func(op string, err error) {
		s := step{Who: "admin", SQL: op + " qs-run=" + tag, OK: err == nil}
		if err != nil {
			s.Note = trim(err.Error())
		}
		steps = append(steps, s)
	}
	_, err = coll.InsertMany(ctx, []any{
		bson.D{{Key: "_id", Value: tag + "-1"}, {Key: "customer", Value: "Ayşe Yılmaz"}, {Key: "total", Value: 10}, {Key: "qs_run", Value: tag}},
		bson.D{{Key: "_id", Value: tag + "-2"}, {Key: "customer", Value: "Mehmet Kaya"}, {Key: "total", Value: 20}, {Key: "qs_run", Value: tag}},
	})
	rec("insertMany", err)
	err = coll.FindOne(ctx, bson.D{{Key: "_id", Value: tag + "-1"}}).Err()
	rec("findOne", err)
	_, err = coll.UpdateOne(ctx, bson.D{{Key: "_id", Value: tag + "-1"}}, bson.D{{Key: "$set", Value: bson.D{{Key: "total", Value: 11}}}})
	rec("updateOne", err)
	_, err = coll.DeleteOne(ctx, bson.D{{Key: "_id", Value: tag + "-2"}})
	rec("deleteOne", err)
	cur, err := coll.Find(ctx, bson.D{{Key: "qs_run", Value: tag}})
	if err == nil {
		_ = cur.All(ctx, &[]bson.M{})
	}
	rec("find", err)
	// Failed login: same URI, wrong password.
	if u, perr := url.Parse(uri); perr == nil && u.User != nil {
		u.User = url.UserPassword(u.User.Username(), "wrong-password")
		bad, berr := mongo.Connect(options.Client().ApplyURI(u.String()).SetTimeout(15 * time.Second))
		if berr == nil {
			berr = bad.Ping(ctx, nil)
			_ = bad.Disconnect(context.Background())
		}
		s := step{Who: u.User.Username(), SQL: "(başarısız giriş)", OK: berr == nil}
		if berr != nil {
			s.Note = trim(berr.Error())
		}
		steps = append(steps, s)
	}
	return nil
}

// dump reads all partitions of the Event Hub from the start (no consumer group, no position handling) and writes each record as one line.
func dump(out string, idle time.Duration) error {
	ns, hub, cs := env("EVENTHUB_NAMESPACE"), env("EVENTHUB_NAME"), env("EVENTHUB_CONNECTION_STRING")
	if ns == "" || hub == "" || cs == "" {
		return errors.New("EVENTHUB_NAMESPACE / EVENTHUB_NAME / EVENTHUB_CONNECTION_STRING gerekli")
	}
	dialer := &kafka.Dialer{Timeout: 20 * time.Second, TLS: &tls.Config{MinVersion: tls.VersionTLS12},
		SASLMechanism: plain.Mechanism{Username: "$ConnectionString", Password: cs}}
	conn, err := dialer.Dial("tcp", ns)
	if err != nil {
		return fmt.Errorf("bağlantı: %w", err)
	}
	parts, err := conn.ReadPartitions(hub)
	conn.Close()
	if err != nil {
		return fmt.Errorf("bölümler: %w", err)
	}
	f, err := os.Create(out)
	if err != nil {
		return err
	}
	defer f.Close()
	total := 0
	for _, p := range parts {
		r := kafka.NewReader(kafka.ReaderConfig{Brokers: []string{ns}, Topic: hub, Partition: p.ID, Dialer: dialer, MinBytes: 1, MaxBytes: 10e6, MaxWait: time.Second})
		_ = r.SetOffset(kafka.FirstOffset)
		n := 0
		for {
			ctx, cancel := context.WithTimeout(context.Background(), idle)
			m, err := r.ReadMessage(ctx)
			cancel()
			if err != nil {
				break
			}
			line, _ := json.Marshal(map[string]any{"partition": p.ID, "offset": m.Offset, "time": m.Time.UTC(), "value": json.RawMessage(validJSON(m.Value))})
			f.Write(append(line, '\n'))
			n++
		}
		r.Close()
		fmt.Fprintf(os.Stderr, "partition %d: %d records\n", p.ID, n)
		total += n
	}
	fmt.Printf("{\"records\":%d,\"out\":%q}\n", total, out)
	return nil
}

// loadRecord produces a realistic Azure diagnostic record with sequence number seq: 50% MySQL (general_log), 30% PostgreSQL (pgaudit, recommended
// prefix), 20% Azure SQL (SQLSecurityAuditEvents). The SQL text of every record carries "qs-load=<run> seq=<n>" (counted exactly in QubeSight).
func loadRecord(run string, seq int, now time.Time) map[string]any {
	mark := fmt.Sprintf("/* qs-load=%s seq=%d */ ", run, seq)
	sub := "/SUBSCRIPTIONS/00000000-0000-0000-0000-000000000000/RESOURCEGROUPS/QS-LOAD/PROVIDERS/"
	ip := fmt.Sprintf("10.20.%d.%d", (seq/250)%250, seq%250+1)
	ts := now.UTC()
	switch seq % 10 {
	case 0, 1, 2, 3, 4:
		return map[string]any{"category": "MySqlAuditLogs", "resourceId": sub + "MICROSOFT.DBFORMYSQL/FLEXIBLESERVERS/LOAD-MY", "time": ts.Format(time.RFC3339),
			"operationName": "MySQL audit log", "location": "global", "ServerType": "MySQL",
			"properties": map[string]any{"category": "MySqlAuditLogs", "event_class": "general_log", "event_subclass": "LOG", "event_time": ts.Format(time.RFC3339),
				"error_code": 0, "thread_id": 1000 + seq%64, "host": "", "ip": ip, "user": "app_user", "db": "sales", "is_aad_auth": "false",
				"sql_text": mark + fmt.Sprintf("SELECT id, customer, total FROM invoices WHERE id=%d AND status='open'", seq)}}
	case 5, 6, 7:
		msg := fmt.Sprintf("%s UTC:%s(5%04d):app_user@sales:[%d]:LOG:  AUDIT: SESSION,%d,1,WRITE,UPDATE,,,%sUPDATE invoices SET total=total+1 WHERE id=%d,<not logged>",
			ts.Format("2006-01-02 15:04:05"), ip, seq%10000, 2000+seq%64, seq, mark, seq)
		return map[string]any{"category": "PostgreSQLLogs", "resourceId": sub + "MICROSOFT.DBFORPOSTGRESQL/FLEXIBLESERVERS/LOAD-PG", "time": ts.Format(time.RFC3339Nano),
			"operationName": "LogEvent", "location": "spaincentral", "LogicalServerName": "load-pg", "ServerType": "PostgreSQL",
			"properties": map[string]any{"timestamp": ts.Format("2006-01-02 15:04:05.000") + " UTC", "processId": 2000 + seq%64, "errorLevel": "LOG",
				"sqlerrcode": "00000", "backend_type": "client backend", "message": msg}}
	default:
		return map[string]any{"category": "SQLSecurityAuditEvents", "resourceId": sub + "MICROSOFT.SQL/SERVERS/LOAD-SQL/DATABASES/SALES", "time": ts.Format(time.RFC3339Nano),
			"operationName": "AuditEvent", "properties": map[string]any{"audit_schema_version": 1, "event_time": ts.Format(time.RFC3339Nano), "sequence_number": 1,
				"action_id": "BCM", "action_name": "BATCH COMPLETED", "succeeded": "true", "session_id": 100 + seq%64, "client_ip": ip,
				"server_principal_name": "app_user", "session_server_principal_name": "app_user", "database_principal_name": "dbo",
				"server_instance_name": "load-sql", "database_name": "sales", "schema_name": "", "object_name": "", "application_name": "qs-load",
				"duration_milliseconds": 1, "response_rows": 1, "affected_rows": 0, "class_type": "BA", "class_type_description": "BATCH",
				"statement": mark + fmt.Sprintf("DELETE FROM dbo.audit_queue WHERE id=%d", seq), "additional_information": "", "transaction_id": seq}}
	}
}

// load writes n records to the Event Hub in envelopes of per-msg records ({"records":[...]}) and prints the production rate.
func load(run string, start, n, perMsg, rate, workers int) error {
	ns, hub, cs := env("EVENTHUB_NAMESPACE"), env("EVENTHUB_NAME"), env("EVENTHUB_CONNECTION_STRING")
	if ns == "" || hub == "" || cs == "" {
		return errors.New("EVENTHUB_NAMESPACE / EVENTHUB_NAME / EVENTHUB_CONNECTION_STRING gerekli")
	}
	w := &kafka.Writer{Addr: kafka.TCP(ns), Topic: hub, Balancer: &kafka.RoundRobin{}, BatchSize: 20, BatchBytes: 900_000,
		BatchTimeout: 50 * time.Millisecond, RequiredAcks: kafka.RequireAll,
		Transport: &kafka.Transport{TLS: &tls.Config{MinVersion: tls.VersionTLS12}, SASL: plain.Mechanism{Username: "$ConnectionString", Password: cs}}}
	defer w.Close()
	jobs := make(chan int)
	errc := make(chan error, workers)
	t0 := time.Now()
	var sent, bytes int64
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for first := range jobs {
				var msgs []kafka.Message
				var nb int
				for m := first; m < first+perMsg*10 && m < start+n; m += perMsg {
					recs := make([]any, 0, perMsg)
					for s := m; s < m+perMsg && s < start+n; s++ {
						recs = append(recs, loadRecord(run, s, time.Now()))
					}
					b, _ := json.Marshal(map[string]any{"records": recs})
					nb += len(b)
					msgs = append(msgs, kafka.Message{Value: b})
				}
				if err := w.WriteMessages(context.Background(), msgs...); err != nil {
					errc <- err
					return
				}
				mu.Lock()
				sent += int64(min(perMsg*10, start+n-first))
				bytes += int64(nb)
				mu.Unlock()
			}
		}()
	}
	tick := time.NewTicker(10 * time.Second)
	defer tick.Stop()
	go func() {
		for range tick.C {
			mu.Lock()
			el := time.Since(t0).Seconds()
			fmt.Fprintf(os.Stderr, "  %.0f s: %d records (%.0f/s, %.1f MB/s)\n", el, sent, float64(sent)/el, float64(bytes)/el/1e6)
			mu.Unlock()
		}
	}()
	for first := start; first < start+n; first += perMsg * 10 {
		if rate > 0 {
			for {
				mu.Lock()
				ahead := float64(sent) > float64(rate)*time.Since(t0).Seconds()
				mu.Unlock()
				if !ahead {
					break
				}
				time.Sleep(20 * time.Millisecond)
			}
		}
		select {
		case err := <-errc:
			close(jobs)
			return err
		case jobs <- first:
		}
	}
	close(jobs)
	wg.Wait()
	select {
	case err := <-errc:
		return err
	default:
	}
	el := time.Since(t0).Seconds()
	fmt.Printf("{\"run\":%q,\"records\":%d,\"seconds\":%.1f,\"records_per_sec\":%.0f,\"mb\":%.1f,\"start\":%q}\n", run, sent, el, float64(sent)/el, float64(bytes)/1e6, t0.UTC().Format(time.RFC3339))
	return nil
}

func validJSON(b []byte) []byte {
	if json.Valid(b) {
		return b
	}
	q, _ := json.Marshal(string(b))
	return q
}
