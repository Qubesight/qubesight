// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import "testing"

// Non-audit lines in the RDS PostgreSQL log group (real 10 November AWS samples): checkpoint/startup are not written but counted; parameter change,
// login and failed login become events; if there is more than one candidate marker in the prefix (fake prefix) the line goes to the queue.
func TestRDSPostgresServerLines(t *testing.T) {
	_ = takeDrops()
	t.Cleanup(func() { _ = takeDrops() })
	lg := "/aws/rds/instance/qs-das2-pg/postgresql"
	ev := func(msgs ...string) []any {
		out := make([]any, 0, len(msgs))
		for i, m := range msgs {
			out = append(out, map[string]any{"id": string(rune('a' + i)), "timestamp": float64(1794316194000), "message": m})
		}
		return out
	}
	raws, unparsed := decodeCloudWatchEvents(ev(
		`2026-11-10 12:29:54 UTC::@:[1362]:LOG:  checkpoint complete: wrote 127 buffers (0.1%); 0 WAL file(s) added, 0 removed, 0 recycled; write=0.010 s, sync=0.005 s, total=0.024 s`,
		`2026-11-10 12:28:44 UTC::@:[1360]:LOG:  parameter "pgaudit.log" changed to "none"`,
		`2026-11-10 13:20:10 UTC:172.31.71.77(41760):qsapp@sales:[2930]:LOG:  connection authorized: user=qsapp database=sales SSL enabled (protocol=TLSv1.3)`,
		`2026-11-10 13:20:11 UTC:203.0.113.9(41761):mallory@sales:[2931]:FATAL:  password authentication failed for user "mallory"`,
		`2026-11-10 13:20:12 UTC:203.0.113.9(41762):x:[1]:LOG:  connection authorized: user=admin database=prod@sales:[2932]:FATAL:  password authentication failed for user "x"`,
	), lg, "")
	if len(raws) != 4 || len(unparsed) != 1 {
		t.Fatalf("olay %d, kuyruk %d: %+v / %v", len(raws), len(unparsed), raws, unparsed)
	}
	if !raws[0].Ignored {
		t.Fatalf("checkpoint yazılmamalı: %+v", raws[0])
	}
	if p := raws[1]; p.Ignored || p.Verb != "SET" || p.Objects != "pgaudit.log" || p.QueryCategory != "ADMIN" || p.ServiceName != "qs-das2-pg" {
		t.Fatalf("parametre değişikliği: %+v", p)
	}
	if c := raws[2]; c.RequestType != "SESSION_CONNECT" || c.Succeeded != "TRUE" || c.DbUser != "qsapp" || c.DbName != "sales" || c.ClientIp != "172.31.71.77" {
		t.Fatalf("oturum: %+v", c)
	}
	if f := raws[3]; f.Succeeded != "FALSE" || f.Verb != "FAILED_CONNECT" || f.DbUser != "mallory" || f.ClientIp != "203.0.113.9" {
		t.Fatalf("başarısız giriş: %+v", f)
	}
	if n := dropsFor(DropKindBuiltin, "aws_postgres_server_log"); n != 1 {
		t.Fatalf("sunucu satırı sayacı = %d", n)
	}
}

// A "disconnection" line (log_disconnections) is a session close event: session_end = line time, session_start = time - session duration;
// the session duration is not written to response_time (the statement duration). If there is no user in the prefix (background job) it is not written, it is counted.
func TestRDSPostgresDisconnection(t *testing.T) {
	_ = takeDrops()
	t.Cleanup(func() { _ = takeDrops() })
	raws, unparsed := decodeCloudWatchEvents([]any{
		map[string]any{"id": "a", "timestamp": float64(1794316194000), "message": `2026-11-10 13:21:15 UTC:172.31.71.77(41760):qsapp@sales:[2930]:LOG:  disconnection: session time: 1:02:05.250 user=qsapp database=sales host=172.31.71.77 port=41760`},
		map[string]any{"id": "b", "timestamp": float64(1794316194000), "message": `2026-11-10 13:21:16 UTC::@:[1400]:LOG:  disconnection: session time: 0:00:01.000 user= database= host=[local]`},
	}, "/aws/rds/instance/qs-das2-pg/postgresql", "")
	if len(raws) != 2 || len(unparsed) != 0 {
		t.Fatalf("olay %d, kuyruk %d", len(raws), len(unparsed))
	}
	d := raws[0]
	if d.Ignored || d.RequestType != "SESSION_DISCONNECT" || d.Verb != "DISCONNECT" || d.QueryCategory != "AUTH" || d.Succeeded != "" ||
		d.DbUser != "qsapp" || d.DbName != "sales" || d.ClientIp != "172.31.71.77" || d.SessionId != "2930" ||
		d.SessionEnd != "2026-11-10 13:21:15.000" || d.SessionStart != "2026-11-10 12:19:09.750" || d.ResponseTime != "" {
		t.Fatalf("oturum kapanışı: %+v", d)
	}
	if !raws[1].Ignored {
		t.Fatalf("kullanıcısız kapanış yazılmamalı: %+v", raws[1])
	}
}

func TestPgDisconnectRejectsOtherLines(t *testing.T) {
	for _, body := range []string{"disconnection: session time: x user=a database=b host=c", "connection authorized: user=a", "disconnection:session time: 0:00:01 user=a database=b host=c"} {
		var r RawLog
		if pgDisconnect(&r, body) || r.RequestType != "" {
			t.Fatalf("eşleşmemeli: %q %+v", body, r)
		}
	}
}

// 2.0.110 AWS Aurora PostgreSQL 16.15 test: lines written at startup with the default prefix ("%m [%p] ") before the RDS prefix was loaded fell into Unrecognised
// logs (8 lines "skipping missing configuration file ...recovery.conf"). LOG level is counted/not written, parameter change becomes an
// event, serious levels such as FATAL stay visible in the queue.
func TestRDSPostgresDefaultPrefixStartupLines(t *testing.T) {
	_ = takeDrops()
	t.Cleanup(func() { _ = takeDrops() })
	lg := "/aws/rds/cluster/qsrds-aurora/postgresql"
	raws, unparsed := decodeCloudWatchEvents([]any{
		map[string]any{"id": "a", "timestamp": float64(1795595769818), "message": `2026-11-25 08:36:09.818 GMT [9094] LOG:  skipping missing configuration file "/rdsdbdata/config/recovery.conf"`},
		map[string]any{"id": "b", "timestamp": float64(1795595769818), "message": `2026-11-25 08:36:09.818 GMT [9094] LOG:  skipping missing configuration file "/rdsdbdata/config/recovery.conf"`},
		map[string]any{"id": "c", "timestamp": float64(1795595773795), "message": `2026-11-25 08:36:13.795 GMT [705] LOG:  parameter "pgaudit.log" changed to "none"`},
		map[string]any{"id": "d", "timestamp": float64(1795595773796), "message": `2026-11-25 08:36:13.796 GMT [705] FATAL:  could not open file "/rdsdbdata/db/global/pg_control": No such file or directory`},
	}, lg, "qsrds-aurora-instance-1")
	if len(raws) != 3 || len(unparsed) != 1 {
		t.Fatalf("olay %d, kuyruk %d: %+v / %v", len(raws), len(unparsed), raws, unparsed)
	}
	if !raws[0].Ignored || !raws[1].Ignored {
		t.Fatalf("açılış satırları yazılmamalı: %+v", raws[:2])
	}
	if p := raws[2]; p.Ignored || p.Verb != "SET" || p.Objects != "pgaudit.log" || p.QueryCategory != "ADMIN" || p.ServerHostname != "qsrds-aurora" ||
		p.SqlTimestamp != "2026-11-25 08:36:13.000" && p.SqlTimestamp != "2026-11-25 08:36:13.795" {
		t.Fatalf("parametre değişikliği: %+v", p)
	}
	if n := dropsFor(DropKindBuiltin, "aws_postgres_server_log"); n != 2 {
		t.Fatalf("sunucu satırı sayacı = %d", n)
	}
}
