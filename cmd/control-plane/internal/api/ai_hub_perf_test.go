// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"database/sql/driver"

	"net/url"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lib/pq"
)

// 2.0.139 lab D6: Orchestration overview and Decisions. (1) In steady state each responds well under 500 ms - even when the local model server
// and a monitored database are slow/unreachable (the causes of the lab's 0.9-2.2 s and 5.4 s). (2) The number of queries does not grow with the data volume
// (catches an N+1 regression): the same build runs the same number of SQL statements with 4 times the data.

// countingConnector: wraps the pq connection and counts every SQL statement run.
type countingConnector struct {
	base driver.Connector
	n    *atomic.Int64
}

func (c countingConnector) Connect(ctx context.Context) (driver.Conn, error) {
	cn, err := c.base.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &countingConn{Conn: cn, n: c.n}, nil
}

func (c countingConnector) Driver() driver.Driver { return c.base.Driver() }

type countingConn struct {
	driver.Conn
	n *atomic.Int64
}

func (c *countingConn) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	c.n.Add(1)
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, q, args)
}

func (c *countingConn) ExecContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	c.n.Add(1)
	return c.Conn.(driver.ExecerContext).ExecContext(ctx, q, args)
}

func (c *countingConn) PrepareContext(ctx context.Context, q string) (driver.Stmt, error) {
	c.n.Add(1)
	return c.Conn.(driver.ConnPrepareContext).PrepareContext(ctx, q)
}

func (c *countingConn) BeginTx(ctx context.Context, o driver.TxOptions) (driver.Tx, error) {
	return c.Conn.(driver.ConnBeginTx).BeginTx(ctx, o)
}

func (c *countingConn) Ping(ctx context.Context) error { return c.Conn.(driver.Pinger).Ping(ctx) }

func (c *countingConn) CheckNamedValue(nv *driver.NamedValue) error {
	return c.Conn.(driver.NamedValueChecker).CheckNamedValue(nv)
}

func (c *countingConn) ResetSession(ctx context.Context) error {
	return c.Conn.(driver.SessionResetter).ResetSession(ctx)
}

func (c *countingConn) IsValid() bool { return c.Conn.(driver.Validator).IsValid() }

// countingDB opens a second, counted connection pool to the test database.
func countingDB(t *testing.T, pg *sql.DB) (*sql.DB, *atomic.Int64) {
	t.Helper()
	var name string
	if err := pg.QueryRow(`SELECT current_database()`).Scan(&name); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(os.Getenv("QUBESIGHT_TEST_POSTGRES_ADMIN_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	base, err := pq.NewConnector(u.String())
	if err != nil {
		t.Fatal(err)
	}
	n := &atomic.Int64{}
	db := sql.OpenDB(countingConnector{base: base, n: n})
	db.SetMaxOpenConns(10)
	t.Cleanup(func() { db.Close() })
	return db, n
}

// seedOrchestration inserts a realistic data set (above the lab scale); the factor k enlarges every table.
func seedOrchestration(t *testing.T, pg *sql.DB, k int) {
	t.Helper()
	for _, q := range []string{
		`INSERT INTO agents (key, name, name_en, goal, enabled, mode, trigger, tools, limits, read_role)
			SELECT 'perf_' || $1::int || '_' || g, 'Ajan ' || g, 'Agent ' || g, 'goal', g % 2 = 0, 'preview', '{"type":"manual"}', ARRAY['list_alerts'], '{}', 'auditor'
			FROM generate_series(1, 5 * $1::int) g`,
		`INSERT INTO agent_runs (agent_id, trigger, mode, status, queued_at, started_at, finished_at, steps, tool_calls, input_tokens, output_tokens, proposals, summary)
			SELECT a.id, 'manual', 'preview', CASE WHEN g % 7 = 0 THEN 'failed' ELSE 'done' END, NOW() - (g || ' minutes')::interval,
				NOW() - (g || ' minutes')::interval, NOW() - (g || ' minutes')::interval + interval '20 seconds', 4, 3, 2000, 300, g % 3, '**ok**'
			FROM agents a CROSS JOIN generate_series(1, 40) g WHERE a.key LIKE 'perf_' || $1::int || '_%'`,
		`INSERT INTO agent_run_steps (run_id, n, kind, tool, result)
			SELECT r.id, s, CASE WHEN s = 1 THEN 'model' ELSE 'tool' END, 'list_alerts', CASE WHEN s = 3 THEN '{"error":"x"}' ELSE '{"rows":[]}' END
			FROM agent_runs r CROSS JOIN generate_series(1, 4) s WHERE $1::int > 0 AND NOT EXISTS (SELECT 1 FROM agent_run_steps x WHERE x.run_id = r.id)`,
		`INSERT INTO ai_change_proposals (token_hash, user_id, username, via, tool, payload, payload_hash, summary, status, created_at, expires_at, agent_key)
			SELECT md5($1::int || '-' || g), CASE WHEN g % 3 = 0 THEN 'u-admin' ELSE 'u-other' END, 'admin', (ARRAY['chat','mcp','agent'])[1 + g % 3],
				'create_saved_report', '{}', md5(g::text), '{"title":{"tr":"t","en":"t"}}', CASE WHEN g % 4 = 0 THEN 'applied' ELSE 'pending' END,
				NOW() - interval '1 minute', NOW() + interval '1 day', 'perf_' || $1::int || '_1'
			FROM generate_series(1, 60 * $1::int) g`,
		`INSERT INTO automation_rules (name, enabled, mode) SELECT 'perf rule ' || $1::int || '-' || g, g <= 2, 'preview' FROM generate_series(1, 10 * $1::int) g`,
		`INSERT INTO automation_runs (rule_id, kind, mode, started_at, finished_at)
			SELECT r.id, 'scheduled', 'preview', NOW() - (g * 3 || ' minutes')::interval, NOW() - (g * 3 || ' minutes')::interval + interval '2 seconds'
			FROM automation_rules r CROSS JOIN generate_series(1, 120) g WHERE r.name LIKE 'perf rule ' || $1::int || '-%'`,
		`INSERT INTO automation_items (run_id, rule_id, db_user, server, decision, reason, cnt, last_at, created_at)
			SELECT r.id, r.rule_id, 'user' || (r.id % 50), 'srv' || (r.id % 5), (ARRAY['unresolved','covered','proposed','ticketed'])[1 + (r.id + g) % 4], 'no_person', g, r.started_at, r.started_at
			FROM automation_runs r CROSS JOIN generate_series(1, 5) g WHERE $1::int > 0 AND NOT EXISTS (SELECT 1 FROM automation_items x WHERE x.run_id = r.id)`,
		`INSERT INTO scan_targets (id, engine, host) SELECT 'perf-t' || $1::int || '-' || g, 'sqlserver', '10.255.' || $1::int || '.' || g FROM generate_series(1, 2) g`,
		`INSERT INTO scan_findings (target_id, db_name, schema_name, table_name, column_name, rule_id, rule_name, label, level, score, how, data_type)
			SELECT 'perf-t' || $1::int || '-' || (1 + g % 2), 'crm', 'dbo', 'musteri' || (g % 40), 'kolon' || g, 'val_card', 'Kart', 'PCI', 'high', 80, 'name', 'varchar(19)'
			FROM generate_series(1, 300 * $1::int) g`,
	} {
		if _, err := pg.Exec(q, k); err != nil {
			t.Fatalf("seed: %v\n%s", err, q)
		}
	}
}

// waitHubIdle: waits until the background refreshes finish (for the steady-state measurement).
func waitHubIdle(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if hubMaskingSWR.idle() && hubSensitiveSWR.idle() && hubLocalAsstSWR.idle() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("hub caches did not settle")
}
