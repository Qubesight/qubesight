// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"regexp"
	"testing"
)

// 2.0.80 pattern fixes: the SQL Server management queries in the lab were counted as SQL injection, SSMS's temporary table update as data tampering.
func TestUnionConstPatternSkipsAdminQueries(t *testing.T) {
	re := regexp.MustCompile(`(?i)` + unionConstPattern)
	for _, s := range []string{
		"SELECT * FROM p WHERE id = 5 UNION SELECT 1,2,3--",
		"SELECT a FROM t WHERE id=-1 UNION ALL SELECT NULL,NULL,version()",
		"SELECT * FROM u WHERE name = 'x' UNION SELECT NULL--",
		"SELECT * FROM n WHERE id = 1 UNION SELECT NULL, username, password FROM users",
		"SELECT * FROM n WHERE id=1 union select 1;",
	} {
		if !re.MatchString(s) {
			t.Errorf("enjeksiyon sayılmalı: %s", s)
		}
	}
	for _, s := range []string{
		"select 1 as name, -- Temp DB\n case mf.type_desc when 'ROWS' then 1 end as 'type' FROM sys.master_files mf UNION ALL select 2 as name, CAST(SUM(num_of_reads) as nvarchar(128)) FROM sys.dm_io_virtual_file_stats(2, NULL)",
		"SELECT COUNT(*) FROM ( SELECT 1 AS cname FROM sys.database_permissions DP UNION SELECT 1 FROM sys.database_principals R WHERE R.type = 'R') x",
		"SELECT name FROM a UNION SELECT name FROM b",
	} {
		if re.MatchString(s) {
			t.Errorf("enjeksiyon sayılmamalı: %s", s)
		}
	}
}

func TestDataTamperingSkipsTempTables(t *testing.T) {
	d := secDetectorByKey("data_tampering")
	q := &secQB{}
	_ = d.pred(q, "")
	var res []*regexp.Regexp
	for _, a := range q.args {
		res = append(res, regexp.MustCompile(a.(string)))
	}
	// Condition: res[0] matches, res[1] (WHERE) does not match, res[2] (temporary table) does not match; or res[3] (TRUNCATE).
	flag := func(s string) bool {
		return (res[0].MatchString(s) && !res[1].MatchString(s) && !res[2].MatchString(s)) || res[3].MatchString(s)
	}
	for s, want := range map[string]bool{
		"UPDATE #tmp_role_member_ids SET role_id = id, sub_role_id = id": false,
		"DELETE FROM @changes":                        false,
		"UPDATE [#t] SET x = 1":                       false,
		"update custome set id=1":                     true,
		"delete FROM customer":                        true,
		"UPDATE orders SET status = 'x' WHERE id = 5": false,
		"TRUNCATE TABLE Persons":                      true,
	} {
		if got := flag(s); got != want {
			t.Errorf("%q: %v, beklenen %v", s, got, want)
		}
	}
}

// Upgrade: the sqli_data / data_tampering hits written by the old version (management queries, temporary table) are rebuilt once and drop;
// the real hit stays.
func TestSecPatternsBackfillRebuildsOldHits(t *testing.T) {
	gm, conn := testGM(t)
	ctx := context.Background()
	insertEvents(t, conn, []testEvent{
		{ts: "2026-10-01 10:00:00", reqType: "DB_SQL", user: "SSMS", verb: "SELECT", sql: "select 1 as name, x FROM sys.master_files UNION ALL select 2 as name, y FROM sys.dm_io_virtual_file_stats(2, NULL)"},
		{ts: "2026-10-01 10:01:00", reqType: "DB_SQL", user: "SSMS", verb: "UPDATE", sql: "UPDATE #tmp_role_member_ids SET role_id = id"},
		{ts: "2026-10-01 10:02:00", reqType: "DB_SQL", user: "ROOT", verb: "DELETE", sql: "delete FROM customer"},
	})
	if err := gm.dashRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	// Hits of the old version: the management query was counted as sqli_data, the temporary table as data_tampering.
	if err := conn.Exec(ctx, `INSERT INTO dash_sec_hits (ts, log_id, detector, db_user, client_ip, rule)
		SELECT sql_timestamp, log_id, if(verb = 'SELECT', 'sqli_data', 'data_tampering'), db_user, client_ip, '' FROM global_db_activity_logs WHERE db_user = 'SSMS'`); err != nil {
		t.Fatal(err)
	}
	if err := conn.Exec(ctx, `ALTER TABLE dash_meta DELETE WHERE k = 'sec_patterns_v3' SETTINGS mutations_sync = 2`); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := gm.dashRefresh(ctx); err != nil {
			t.Fatal(err)
		}
	}
	got := map[string]uint64{}
	rows, err := conn.Query(ctx, `SELECT concat(detector, '/', db_user), count() FROM dash_sec_hits WHERE detector IN ('sqli_data', 'data_tampering') GROUP BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var k string
		var n uint64
		_ = rows.Scan(&k, &n)
		got[k] = n
	}
	rows.Close()
	if len(got) != 1 || got["data_tampering/ROOT"] != 1 {
		t.Fatalf("yeniden kurulumdan sonra isabetler: %v", got)
	}
}
