// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import "testing"

// 2.0.127 (AWS test, 1 Dec 2026): a refused connection must never vanish. Real line samples: RDS/Aurora prefix "%t:%r:%u@%d:[%p]:" through
// CloudWatch Logs, and the self-managed default prefixes through syslog/Filebeat.
func pgRefusalEvents(t *testing.T, group string, msgs ...string) ([]RawLog, []string) {
	t.Helper()
	evs := make([]any, 0, len(msgs))
	for i, m := range msgs {
		evs = append(evs, map[string]any{"id": string(rune('a' + i)), "timestamp": float64(1796112000000), "message": m})
	}
	return decodeCloudWatchEvents(evs, group, "")
}

func TestPgRefusalRDSPrefixIsFailedConnect(t *testing.T) {
	_ = takeDrops()
	t.Cleanup(func() { _ = takeDrops() })
	type want struct{ line, user, db, ip, errPart string }
	cases := []want{
		{`2026-12-01 07:25:57 UTC:203.0.113.9(23007):qs_app@appdb:[1725]:FATAL:  no pg_hba.conf entry for host "203.0.113.9", user "qs_app", database "appdb", no encryption`, "qs_app", "appdb", "203.0.113.9", "no encryption"},
		{`2026-12-01 07:25:58 UTC:203.0.113.9(23008):qs_app@appdb:[1726]:FATAL:  no pg_hba.conf entry for host "203.0.113.9", user "qs_app", database "appdb", SSL encryption`, "qs_app", "appdb", "203.0.113.9", "SSL encryption"},
		{`2026-12-01 07:25:58 UTC:203.0.113.9(23009):qs_app@appdb:[1727]:FATAL:  no pg_hba.conf entry for host "203.0.113.9", user "qs_app", database "appdb", SSL off`, "qs_app", "appdb", "203.0.113.9", "SSL off"},
		{`2026-12-01 07:25:58 UTC:203.0.113.9(23010):qs_app@appdb:[1728]:FATAL:  no pg_hba.conf entry for host "203.0.113.9", user "qs_app", database "appdb", SSL on`, "qs_app", "appdb", "203.0.113.9", "SSL on"},
		{`2026-12-01 07:26:00 UTC:203.0.113.9(23011):replicator@replication:[1729]:FATAL:  no pg_hba.conf entry for replication connection from host "203.0.113.9", user "replicator", SSL off`, "replicator", "replication", "203.0.113.9", "replication connection"},
		{`2026-12-01 07:26:01 UTC:203.0.113.9(23012):qs_x@appdb:[1730]:FATAL:  pg_hba.conf rejects connection for host "203.0.113.9", user "qs_x", database "appdb", SSL encryption`, "qs_x", "appdb", "203.0.113.9", "rejects"},
		{`2026-12-01 07:26:02 UTC:203.0.113.9(23013):qs_nobody@appdb:[1731]:FATAL:  role "qs_nobody" does not exist`, "qs_nobody", "appdb", "203.0.113.9", "does not exist"},
		{`2026-12-01 07:26:03 UTC:203.0.113.9(23014):qs_app@nodb:[1732]:FATAL:  database "nodb" does not exist`, "qs_app", "nodb", "203.0.113.9", "does not exist"},
		{`2026-12-01 07:26:04 UTC:203.0.113.9(23015):qs_app@appdb:[1733]:FATAL:  too many connections for role "qs_app"`, "qs_app", "appdb", "203.0.113.9", "too many connections"},
		{`2026-12-01 07:26:05 UTC:203.0.113.9(23016):qs_app@appdb:[1734]:FATAL:  sorry, too many clients already`, "qs_app", "appdb", "203.0.113.9", "too many clients"},
		{`2026-12-01 07:26:06 UTC:203.0.113.9(23017):qs_app@appdb:[1735]:FATAL:  remaining connection slots are reserved for non-replication superuser connections`, "qs_app", "appdb", "203.0.113.9", "reserved"},
		{`2026-12-01 07:26:07 UTC:203.0.113.9(23018):qs_app@secret:[1736]:FATAL:  permission denied for database "secret"`, "qs_app", "secret", "203.0.113.9", "permission denied"},
	}
	for _, group := range []string{"/aws/rds/instance/qs-guide-pg/postgresql", "/aws/rds/cluster/qs-guide-aurora/postgresql", "/qubesight-guide/ec2-postgresql"} {
		lines := make([]string, len(cases))
		for i, c := range cases {
			lines[i] = c.line
		}
		raws, unparsed := pgRefusalEvents(t, group, lines...)
		if len(raws) != len(cases) || len(unparsed) != 0 {
			t.Fatalf("%s: events %d (want %d), queue %d", group, len(raws), len(cases), len(unparsed))
		}
		for i, c := range cases {
			r := raws[i]
			if r.Ignored || r.Verb != "FAILED_CONNECT" || r.RequestType != "SESSION_CONNECT" || r.Succeeded != "FALSE" || r.QueryCategory != "AUTH" ||
				r.DbUser != c.user || r.DbName != c.db || r.ClientIp != c.ip || !containsFold(r.Error, c.errPart) {
				t.Errorf("%s case %d: %+v", group, i, r)
			}
		}
	}
	if n := dropsFor(DropKindBuiltin, "aws_postgres_server_log"); n != 0 {
		t.Errorf("a refusal was counted as a dropped server line: %d", n)
	}
}

func containsFold(s, sub string) bool {
	return len(sub) == 0 || (len(s) >= len(sub) && indexFold(s, sub) >= 0)
}

func indexFold(s, sub string) int {
	ls, lsub := []byte(s), []byte(sub)
	for i := 0; i+len(lsub) <= len(ls); i++ {
		ok := true
		for j := range lsub {
			a, b := ls[i+j], lsub[j]
			if a >= 'A' && a <= 'Z' {
				a += 32
			}
			if b >= 'A' && b <= 'Z' {
				b += 32
			}
			if a != b {
				ok = false
				break
			}
		}
		if ok {
			return i
		}
	}
	return -1
}

// A FATAL that is not a refusal (administrator command, lost connection) is still an event, never dropped silently.
func TestPgFatalNonRefusalIsEventOnCloudWatch(t *testing.T) {
	raws, unparsed := pgRefusalEvents(t, "/aws/rds/instance/qs-guide-pg/postgresql",
		`2026-12-01 07:30:00 UTC:203.0.113.9(23019):qs_app@appdb:[1740]:FATAL:  terminating connection due to administrator command`)
	if len(raws) != 1 || len(unparsed) != 0 || raws[0].Verb != "FATAL" || raws[0].Succeeded != "FALSE" || raws[0].DbUser != "qs_app" {
		t.Fatalf("%+v / %v", raws, unparsed)
	}
}

// Self-managed default prefixes (syslog / Filebeat path): pg_hba refusal is a failed connection with user, database and client taken from the message.
func TestPgRefusalSelfManagedDefaultPrefixes(t *testing.T) {
	r, k := parseSelfManagedPostgresLine(`2026-12-01 08:00:00.123 UTC [5001] FATAL:  no pg_hba.conf entry for host "203.0.113.9", user "qs_app", database "appdb", no encryption`)
	if k != pgServerEvent || r.Verb != "FAILED_CONNECT" || r.DbUser != "qs_app" || r.DbName != "appdb" || r.ClientIp != "203.0.113.9" || r.Succeeded != "FALSE" || r.Vendor != "PostgreSQL" {
		t.Errorf("default prefix: %v %+v", k, r)
	}
	r, k = parseSelfManagedPostgresLine(`2026-12-01 08:00:01.123 UTC [5002] qs_app@appdb FATAL:  no pg_hba.conf entry for host "203.0.113.9", user "qs_app", database "appdb", SSL encryption`)
	if k != pgServerEvent || r.Verb != "FAILED_CONNECT" || r.DbUser != "qs_app" || r.ClientIp != "203.0.113.9" {
		t.Errorf("debian prefix: %v %+v", k, r)
	}
	r, k = parseSelfManagedPostgresLine(`2026-12-01 08:00:02.123 UTC [5003] [unknown]@[unknown] FATAL:  role "ghost" does not exist`)
	if k != pgServerEvent || r.Verb != "FAILED_CONNECT" || r.DbUser != "ghost" {
		t.Errorf("unknown role: %v %+v", k, r)
	}
	r, k = parseSelfManagedPostgresLine(`2026-12-01 08:00:03 UTC:203.0.113.9(23007):qs_app@appdb:[5004]:FATAL:  no pg_hba.conf entry for host "203.0.113.9", user "qs_app", database "appdb", no encryption`)
	if k != pgServerEvent || r.Verb != "FAILED_CONNECT" || r.DbUser != "qs_app" || r.Vendor != "PostgreSQL" || r.Product != "PostgreSQL" {
		t.Errorf("rds-style prefix self-managed: %v %+v", k, r)
	}
}

// Product label by origin of the CloudWatch log group.
func TestPgProductLabelByLogGroup(t *testing.T) {
	audit := `2026-12-01 08:00:00 UTC:203.0.113.9(23007):qs_app@appdb:[5004]:LOG:  AUDIT: SESSION,1,1,DDL,CREATE TABLE,TABLE,public.t,CREATE TABLE t(a int),<not logged>`
	conn := `2026-12-01 08:00:03 UTC:203.0.113.9(23007):qs_app@appdb:[5004]:LOG:  connection authorized: user=qs_app database=appdb`
	cases := []struct {
		group, vendor, product, auditProduct string
		rdsNative                            bool
	}{
		{"/aws/rds/instance/qs-pg/postgresql", "Amazon Web Services", "Amazon RDS for PostgreSQL", "Amazon RDS for PostgreSQL (pgaudit)", true},
		{"/aws/rds/cluster/qs-aur/postgresql", "Amazon Web Services", "Amazon Aurora PostgreSQL", "Amazon Aurora PostgreSQL (pgaudit)", true},
		{"/qubesight-guide/ec2-postgresql", "PostgreSQL", "PostgreSQL", "PostgreSQL (pgaudit)", false},
	}
	for _, c := range cases {
		raws, un := pgRefusalEvents(t, c.group, audit, conn)
		if len(raws) != 2 || len(un) != 0 {
			t.Fatalf("%s: %d / %v", c.group, len(raws), un)
		}
		if a := raws[0]; a.Vendor != c.vendor || a.Product != c.auditProduct || a.awsRDSNative != c.rdsNative {
			t.Errorf("%s audit: %q %q %v", c.group, a.Vendor, a.Product, a.awsRDSNative)
		}
		if a := raws[1]; a.Vendor != c.vendor || a.Product != c.product || a.awsRDSNative != c.rdsNative {
			t.Errorf("%s conn: %q %q %v", c.group, a.Vendor, a.Product, a.awsRDSNative)
		}
	}
}

// SET events on RDS/Aurora (AWS test 1 Dec 2026): they are the server's own "parameter ... changed to" lines written at start-up / reload by the
// postmaster (empty user, empty client), not rdsadmin sessions or driver SET statements. 4 on the RDS instance, 11 on Aurora; "cannot be changed
// without restarting" lines are not events. Real samples.
func TestPgParameterChangedLinesAreServerSetEvents(t *testing.T) {
	_ = takeDrops()
	t.Cleanup(func() { _ = takeDrops() })
	raws, un := pgRefusalEvents(t, "/aws/rds/cluster/qs-guide-dec1-aurora/postgresql",
		`2026-12-01 07:19:09 UTC::@:[711]:LOG:  parameter "pgaudit.log" changed to "ddl,role,write,read"`,
		`2026-12-01 07:20:30 UTC::@:[711]:LOG:  parameter "rds.resource_manager_critical_memory_pressure" changed to "0.95,2.0,2.0,"`,
		`2026-12-01 07:19:09 UTC::@:[711]:LOG:  parameter "listen_addresses" cannot be changed without restarting the server`)
	if len(raws) != 3 || len(un) != 0 {
		t.Fatalf("%d / %v", len(raws), un)
	}
	for i := 0; i < 2; i++ {
		r := raws[i]
		if r.Ignored || r.Verb != "SET" || r.ObjectType != "PARAMETER" || r.DbUser != "" || r.ClientIp != "" || r.Product != "Amazon Aurora PostgreSQL" {
			t.Errorf("%d: %+v", i, r)
		}
	}
	if !raws[2].Ignored {
		t.Errorf("a 'cannot be changed' line is not an event: %+v", raws[2])
	}
}
