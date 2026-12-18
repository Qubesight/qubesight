// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"fmt"
	"math/rand"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// BenchGenerator produces synthetic events for load tests and the in-product benchmark. tools/loadgen (the external load generator) and Settings -> Benchmark use the same generator, so that
// measurements can be related to each other (docs/PERFORMANCE.md). The events are in the same format as the message Vector writes to Kafka (the full RawLog schema + the raw syslog line).
type BenchGenerator struct {
	rng      *rand.Rand
	tag      string
	seq      *atomic.Int64
	pad      string
	heavy    bool
	sqlLines []string
}

var (
	benchDBs      = []string{"salesdb", "hrdb", "shop", "billing", "crm", "logistics"}
	benchPrograms = []string{"app-server", "reporting", "etl-job", "mysql-cli", "jdbc-pool", "bi-tool"}
	// A realistic distribution: mostly simple SELECTs, some DML/joins, a few DDL and administration.
	benchStmts = []struct {
		verb string
		sql  string
		w    int
	}{
		{"SELECT", "SELECT id, name, email FROM customers WHERE id = %d", 40},
		{"SELECT", "SELECT o.id, o.total, c.region FROM orders o JOIN customers c ON c.id = o.customer_id WHERE c.region = 'EU' AND o.created_at > '2026-10-01' ORDER BY o.total DESC LIMIT 50", 12},
		{"SELECT", "SELECT COUNT(*), day FROM events WHERE type = 'click' AND user_id = %d GROUP BY day", 8},
		{"UPDATE", "UPDATE orders SET status = 'shipped', updated_at = NOW() WHERE id = %d", 12},
		{"INSERT", "INSERT INTO audit_log (user_id, action, ts) VALUES (%d, 'login', NOW())", 14},
		{"DELETE", "DELETE FROM sessions WHERE expires_at < NOW() - INTERVAL 7 DAY AND user_id = %d", 5},
		{"ALTER", "ALTER TABLE customers ADD COLUMN notes TEXT", 1},
		{"SELECT", "SELECT name, salary FROM salary WHERE dept = 'IT' AND id > %d", 8},
	}
	benchStmtTotal = func() int {
		t := 0
		for _, s := range benchStmts {
			t += s.w
		}
		return t
	}()
)

// NewBenchGenerator: heavy selects the heavy SQL mix (15% long ORM SELECT, 10% bulk INSERT, 10% large IN list, 10% T-SQL; the ratios are an ASSUMPTION, not customer data;
// the short statements of the default mix are the cheapest case for the parser). If sqlLines is set the SQL of every event is chosen from them (your own SQL samples: capacity depends on the length
// and dialect of the SQL). pad is the comment bytes added to the SQL (imitates a large statement load). seq is the unique event counter shared between generators.
func NewBenchGenerator(seed int64, tag string, seq *atomic.Int64, heavy bool, sqlLines []string, pad string) *BenchGenerator {
	if seq == nil {
		seq = new(atomic.Int64)
	}
	return &BenchGenerator{rng: rand.New(rand.NewSource(seed)), tag: tag, seq: seq, pad: pad, heavy: heavy, sqlLines: sqlLines}
}

func (g *BenchGenerator) pick() (verb, sql string) {
	if len(g.sqlLines) > 0 {
		sql = g.sqlLines[g.rng.Intn(len(g.sqlLines))]
		verb = "SELECT"
		if f := strings.Fields(sql); len(f) > 0 {
			verb = strings.ToUpper(f[0])
		}
		return verb, sql
	}
	if g.heavy {
		switch n := g.rng.Intn(100); {
		case n < 15:
			return "SELECT", g.ormSelect()
		case n < 25:
			return "INSERT", g.bulkInsert(100)
		case n < 35:
			return "SELECT", g.inList(500)
		case n < 45:
			return "SELECT", fmt.Sprintf("SELECT TOP 10 [o].[Id], [o].[Total] FROM [dbo].[Orders] AS [o] WITH (NOLOCK) JOIN [dbo].[Customers] [c] ON [c].[Id] = [o].[CustomerId] WHERE [c].[Region] = N'EU' AND [o].[Id] > %d ORDER BY [o].[Total] DESC", g.rng.Intn(1_000_000))
		}
	}
	n := g.rng.Intn(benchStmtTotal)
	for _, s := range benchStmts {
		if n < s.w {
			return s.verb, fmt.Sprintf(s.sql, g.rng.Intn(1_000_000))
		}
		n -= s.w
	}
	return "SELECT", "SELECT 1"
}

// ormSelect: ~1 KB, 30 columns, three joins (of the kind ORMs produce).
func (g *BenchGenerator) ormSelect() string {
	cols := make([]string, 30)
	for i := range cols {
		cols[i] = fmt.Sprintf("o.col_%d", i+1)
	}
	return fmt.Sprintf("SELECT %s FROM orders o JOIN customers c ON c.id = o.customer_id JOIN regions r ON r.id = c.region_id LEFT JOIN payments p ON p.order_id = o.id "+
		"WHERE c.region = 'EU' AND o.created_at > '2026-10-01' AND o.status IN ('new','paid','shipped') AND p.amount > %d AND r.code <> 'XX' ORDER BY o.total DESC LIMIT 50",
		strings.Join(cols, ", "), g.rng.Intn(1000))
}

func (g *BenchGenerator) bulkInsert(n int) string {
	tuples := make([]string, n)
	for i := range tuples {
		tuples[i] = fmt.Sprintf("(%d, 'user%d', 'login', '2026-10-17 10:00:%02d')", g.rng.Intn(1_000_000), i, i%60)
	}
	return "INSERT INTO audit_log (user_id, name, action, ts) VALUES " + strings.Join(tuples, ", ")
}

func (g *BenchGenerator) inList(n int) string {
	ids := make([]string, n)
	for i := range ids {
		ids[i] = strconv.Itoa(g.rng.Intn(1_000_000))
	}
	return "SELECT id, name FROM customers WHERE id IN (" + strings.Join(ids, ",") + ") AND active = 1"
}

// Event returns the full RawLog like the Kafka message Vector produces and the raw syslog line of the same event.
func (g *BenchGenerator) Event(now time.Time) (raw RawLog, syslogLine string) {
	verb, sql := g.pick()
	if g.pad != "" {
		sql += " /* " + g.pad + " */"
	}
	user := "user" + strconv.Itoa(g.rng.Intn(200))
	db := benchDBs[g.rng.Intn(len(benchDBs))]
	cip := fmt.Sprintf("10.%d.%d.%d", 1+g.rng.Intn(8), g.rng.Intn(255), 1+g.rng.Intn(250))
	sip := fmt.Sprintf("10.9.0.%d", 1+g.rng.Intn(20))
	ts := now.UTC().Format("2006-01-02 15:04:05.000")
	seq := g.seq.Add(1)
	id := g.tag + "-" + strconv.FormatInt(seq, 10)
	prog := benchPrograms[g.rng.Intn(len(benchPrograms))]
	session := strconv.Itoa(1000 + g.rng.Intn(5000))
	// sql_query is the LAST member: Vector's JSON reader (the Guardium template rule, docs/GUARDIUM_LIVE.md) counts everything after the SQL as SQL text;
	// previously verb/session_id/source_program/violation_id/succeeded fell into the SQL and their columns were written empty.
	line := fmt.Sprintf(`<14>%s gdm01 guardium: {"time":"%s","db_user":"%s","db_name":"%s","client_ip":"%s","server_ip":"%s","server_type":"MYSQL","verb":"%s","session_id":"%s","source_program":"%s","violation_id":"%s","succeeded":"TRUE","sql_query":%q}`,
		now.Format("Jan _2 15:04:05"), ts, user, db, cip, sip, verb, session, prog, id, sql)
	raw = RawLog{
		ReceivedAt: now.UTC().Format("2006-01-02T15:04:05.000Z"), LogSource: "MYSQL", Time: ts, SqlTimestamp: ts, ClientIp: cip, ServerIp: sip, ServerType: "MYSQL",
		DbUser: user, DbName: db, SourceProgram: prog, SessionId: session, RequestType: "DB_SQL", SqlQuery: sql, Verb: verb, Succeeded: "TRUE", ViolationId: id,
		Vendor: "IBM", Product: "Guardium", Version: "1.0", RawPayload: line, IsParsed: true,
	}
	return raw, line
}
