// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"testing"

	"github.com/qubesight/control-plane/internal/cmdclass"
)

// 9 November ("no command may be left outside"): texts whose query_category stayed UNKNOWN in the lab (BEGIN/ROLLBACK 2407 each, COPY, SET, GRANT,
// CREATE/DROP DATABASE, ANALYZE, SHOW, COMMENT, DO block, Mongo atlasVersion) and the OTHER verbs of the Guardium path are now classified from the
// same table as at read time. UNKNOWN is only for empty or unrecognised (garbage) text. A Couchbase REST call "__CB ..." (two underscores) is ADMIN.
func TestParseQueryClassifiesEveryObservedCommand(t *testing.T) {
	cases := []struct{ sql, server, want string }{
		// TCL (eskiden UNKNOWN)
		{"BEGIN READ ONLY", "POSTGRESQL", "TCL"}, {"ROLLBACK", "POSTGRESQL", "TCL"}, {"COMMIT", "MYSQL", "TCL"}, {"BEGIN TRAN", "MS SQL SERVER", "TCL"},
		{"START TRANSACTION", "MYSQL", "TCL"}, {"SAVEPOINT a", "POSTGRESQL", "TCL"}, {"SET TRANSACTION ISOLATION LEVEL SERIALIZABLE", "MYSQL", "TCL"},
		{"/* x */ commit", "POSTGRESQL", "TCL"},
		// SESSION
		{"SET application_name = 'PostgreSQL JDBC Driver'", "POSTGRESQL", "SESSION"}, {"SET NAMES utf8mb4", "MYSQL", "SESSION"}, {"use pagila", "MYSQL", "SESSION"},
		{"alter session set nls_date_format = 'YYYY'", "ORACLE", "SESSION"}, {"SESSION_STARTED", "MS SQL SERVER", "SESSION"}, {"revert;", "MS SQL SERVER", "SESSION"},
		{"select bucket", "COUCHBASE", "SESSION"},
		// PROC
		{"DO $$ BEGIN IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname=x) THEN CREATE ROLE x LOGIN; END IF; END $$", "POSTGRESQL", "PROC"},
		{"declare l_schema varchar2(10); begin null; end;", "ORACLE", "PROC"}, {"if serverproperty('x') = 1 begin exec sp_executesql N'select 1' end", "MS SQL SERVER", "PROC"},
		{"WHILE @i < 10 SET @i = @i + 1", "MS SQL SERVER", "PROC"}, {"BEGIN TRY SELECT 1 END TRY BEGIN CATCH END CATCH", "MS SQL SERVER", "PROC"},
		// ADMIN
		{"ANALYZE", "POSTGRESQL", "ADMIN"}, {"VACUUM FULL t", "POSTGRESQL", "ADMIN"}, {"DBCC TRACESTATUS(-1)", "MS SQL SERVER", "ADMIN"},
		{"BACKUP DATABASE x TO DISK = 'y'", "MS SQL SERVER", "ADMIN"}, {"FLUSH PRIVILEGES", "MYSQL", "ADMIN"}, {"STARTUP", "ORACLE", "ADMIN"},
		{"INSTALL PLUGIN x SONAME 'y'", "MYSQL", "ADMIN"}, {"OPTIMIZE TABLE t", "MYSQL", "ADMIN"},
		{"__CB GET /_prometheusMetricsHigh?timeout=10000", "COUCHBASE", "ADMIN"}, {"__CB POST /pools/default", "COUCHBASE", "ADMIN"},
		{"List Function", "COUCHBASE", "ADMIN"},
		// DCL / DDL / DML / SELECT / EXEC (statements the parser does not know)
		{"GRANT CONNECT ON DATABASE pagila TO qs_scan_bench", "POSTGRESQL", "DCL"}, {"SET PASSWORD FOR x = 'y'", "MYSQL", "DCL"},
		{"CREATE DATABASE pagila", "POSTGRESQL", "DDL"}, {"DROP DATABASE pagila", "POSTGRESQL", "DDL"}, {"CREATE SCHEMA hosp", "POSTGRESQL", "DDL"},
		{"COMMENT ON TABLE hosp.diagnoses_icd IS NULL", "POSTGRESQL", "DDL"},
		{"COPY public.actor (actor_id, first_name) FROM stdin", "POSTGRESQL", "DML_MODIFY"}, {"INSERT INTO t VALUES (1) RETURNING id", "POSTGRESQL", "DML_MODIFY"},
		{"show listen_addresses", "POSTGRESQL", "DQL_SELECT"}, {"SELECT * FROM `b` USE KEYS 'k'", "COUCHBASE", "DQL_SELECT"},
		{"[Alexdb].[sys].sp_schemata_rowset  '',''", "MS SQL SERVER", "EXEC"}, {"q", "MS SQL SERVER", "EXEC"}, {"EXEC sp_who", "MS SQL SERVER", "EXEC"},
		// Garbage / empty: stays UNKNOWN
		{"invalid packet N.A.", "COUCHBASE", "UNKNOWN"}, {"", "POSTGRESQL", "UNKNOWN"}, {"(x)", "MYSQL", "UNKNOWN"},
	}
	for _, c := range cases {
		got, _, _, _ := ParseQuery(c.sql, c.server)
		if got != c.want {
			t.Errorf("%s %q → %s, beklenen %s", c.server, c.sql, got, c.want)
		}
	}
	// The bucket name of a Couchbase REST call is written to the table (previously "_CB GET" was searched for and the real "__CB GET" never matched).
	if cat, tables, _, err := ParseQuery("__CB GET /pools/default/buckets/beer-sample?basic_stats=true", "COUCHBASE"); cat != "ADMIN" || len(tables) != 1 || tables[0] != "beer-sample" || err != nil {
		t.Errorf("Couchbase REST: %s %v %v", cat, tables, err)
	}
	// Couchbase's unrecognised text does not produce a parse error note (old behaviour).
	if _, _, _, err := ParseQuery("invalid packet N.A.", "COUCHBASE"); err != nil {
		t.Errorf("Couchbase çöp metni hata notu üretmemeli: %v", err)
	}
	// Even if the parser errors, a classified text gets no error note (ingest: the note is written only for UNKNOWN).
	if cat, _, _, _ := ParseQuery("BEGIN READ ONLY", "POSTGRESQL"); cat == "UNKNOWN" {
		t.Errorf("BEGIN READ ONLY UNKNOWN kaldı")
	}
}

// Every query_category value of the worker corresponds to the command class at read time (AUTH -> SESSION).
func TestWorkerCategoriesMapToCommandClasses(t *testing.T) {
	for _, r := range cmdclass.Rules {
		cat := cmdclass.WorkerCategory(r.Class)
		found := false
		for _, c := range cmdclass.WorkerCategories {
			found = found || c == cat
		}
		if !found {
			t.Errorf("%s sınıfının işçi kategorisi %q listede yok", r.Class, cat)
		}
	}
}
