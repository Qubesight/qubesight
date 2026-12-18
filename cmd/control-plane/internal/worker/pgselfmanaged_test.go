// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"encoding/json"
	"github.com/segmentio/kafka-go"
	"strings"
	"testing"
)

const (
	smAudit  = `2026-11-26 15:25:10 UTC:127.0.0.1(51234):qs_app@wldb:[4242]:LOG:  AUDIT: SESSION,7,1,WRITE,INSERT,TABLE,public.wl_events,"INSERT INTO wl_events(a,b) VALUES ('Şişli ""x""', 1)",<not logged>`
	smAuthz  = `2026-11-26 15:25:09 UTC:127.0.0.1(51234):qs_app@wldb:[4242]:LOG:  connection authorized: user=qs_app database=wldb SSL enabled (protocol=TLSv1.3)`
	smDisc   = `2026-11-26 15:26:09 UTC:127.0.0.1(51234):qs_app@wldb:[4242]:LOG:  disconnection: session time: 0:00:04.252 user=qs_app database=wldb host=127.0.0.1 port=51234`
	smFail   = `2026-11-26 15:25:11 UTC:10.0.0.9(4000):mallory@wldb:[4243]:FATAL:  password authentication failed for user "mallory"`
	smErr    = `2026-11-26 15:25:12 UTC:[local]:qs_app@wldb:[4244]:ERROR:  relation "nope" does not exist at character 15`
	smNoise  = `2026-11-26 15:29:54 UTC::@:[1362]:LOG:  checkpoint complete: wrote 127 buffers`
	defAudit = `2026-11-26 15:25:10.123 UTC [4242] LOG:  AUDIT: SESSION,1,1,READ,SELECT,,,select 1;,<not logged>`
	debAudit = `2026-11-26 15:25:10.123 UTC [4242] qs_app@wldb LOG:  AUDIT: SESSION,1,1,READ,SELECT,,,select 1;,<not logged>`
	debAuthz = `2026-11-26 15:25:10.123 UTC [4242] qs_app@wldb LOG:  connection authorized: user=qs_app database=wldb`
	defAuthz = `2026-11-26 15:25:10.123 UTC [4242] LOG:  connection authorized: user=qs_app database=wldb`
	defFail  = `2026-11-26 15:25:10.123 UTC [4242] FATAL:  password authentication failed for user "bob"`
	defDisc  = `2026-11-26 15:25:10.123 UTC [4242] LOG:  disconnection: session time: 0:00:01.000 user=qs_app database=wldb host=10.1.1.1 port=22`
	defNoise = `2026-11-26 15:25:10.123 UTC [100] LOG:  database system is ready to accept connections`
)

func TestSelfManagedPostgresKinds(t *testing.T) {
	cases := []struct {
		name, line, verb, user, db, client string
		kind                               pgServerKind
		query                              string
	}{
		{"audit guide prefix", smAudit, "INSERT", "qs_app", "wldb", "127.0.0.1", pgServerEvent, `INSERT INTO wl_events(a,b) VALUES ('Şişli "x"', 1)`},
		{"authorized", smAuthz, "CONNECT", "qs_app", "wldb", "127.0.0.1", pgServerEvent, ""},
		{"disconnect", smDisc, "DISCONNECT", "qs_app", "wldb", "127.0.0.1", pgServerEvent, ""},
		{"failed login", smFail, "FAILED_CONNECT", "mallory", "wldb", "10.0.0.9", pgServerEvent, ""},
		{"error local socket", smErr, "ERROR", "qs_app", "wldb", "", pgServerEvent, ""},
		{"noise", smNoise, "", "", "", "", pgServerSkip, ""},
		{"audit default prefix", defAudit, "SELECT", "", "", "", pgServerEvent, "select 1;"},
		{"audit debian prefix", debAudit, "SELECT", "qs_app", "wldb", "", pgServerEvent, "select 1;"},
		{"authorized debian", debAuthz, "CONNECT", "qs_app", "wldb", "", pgServerEvent, ""},
		{"authorized default", defAuthz, "CONNECT", "qs_app", "wldb", "", pgServerEvent, ""},
		{"failed default", defFail, "FAILED_CONNECT", "bob", "", "", pgServerEvent, ""},
		{"disconnect default", defDisc, "DISCONNECT", "qs_app", "wldb", "10.1.1.1", pgServerEvent, ""},
		{"noise default", defNoise, "", "", "", "", pgServerSkip, ""},
	}
	for _, c := range cases {
		raw, kind := parseSelfManagedPostgresLine(c.line)
		if kind != c.kind {
			t.Fatalf("%s: kind %v", c.name, kind)
		}
		if kind != pgServerEvent {
			continue
		}
		if raw.Verb != c.verb || raw.DbUser != c.user || raw.DbName != c.db || raw.ClientIp != c.client || !raw.IsParsed || raw.SqlTimestamp != "2026-11-26 15:25:10.000" && !strings.HasPrefix(raw.SqlTimestamp, "2026-11-26 15:2") {
			t.Errorf("%s: %+v", c.name, raw)
		}
		if raw.Vendor != "PostgreSQL" || raw.awsRDSNative {
			t.Errorf("%s: vendor %q aws=%v", c.name, raw.Vendor, raw.awsRDSNative)
		}
		if c.query != "" && raw.SqlQuery != c.query {
			t.Errorf("%s: query %q", c.name, raw.SqlQuery)
		}
	}
	if raw, _ := parseSelfManagedPostgresLine(smFail); raw.Succeeded != "FALSE" || raw.QueryCategory != "AUTH" {
		t.Errorf("failed login classification %+v", raw)
	}
}

func TestSelfManagedPostgresStrict(t *testing.T) {
	for _, l := range []string{
		`{ "atype" : "authCheck", "ts" : { "$date" : "2026-09-09T22:37:40.623+03:00" } }`,
		`{"description":"x","real_userid":{"user":"a"},"timestamp":"2026-09-09T22:38:47.634+03:00"}`,
		`LEEF:1.0|IBM|Guardium|11|x|dbUser=a`,
		`<134>1 2026-11-26T15:25:10Z h app - - - random text`,
		`2026-11-26T15:25:10.123Z INFO something else`,
		`2026-11-26 15:25:10 something not postgres`,
		`2026-11-26 15:25:10.123 IST [1] LOG:  AUDIT: SESSION,1,1,READ,SELECT,,,select 1;,<not logged>`, // unmapped (ambiguous) zone: no invented time
		`2026-11-26 15:25:10.123 UTC:127.0.0.1(1):u@d:[1]:LOG:  AUDIT: SESSION,1`,                       // too few fields
		"",
	} {
		if _, kind := parseSelfManagedPostgresLine(l); kind != pgServerUnknown {
			t.Errorf("must stay unrecognised: %q kind %v", l, kind)
		}
	}
}

func TestSelfManagedPostgresWarningIsNoise(t *testing.T) {
	// WARNING lines (client mistakes such as "there is already a transaction in progress") are counted noise, not Unrecognized.
	for _, l := range []string{
		`2026-11-26 15:25:10.123 UTC [4242] WARNING:  there is already a transaction in progress`,
		`2026-11-26 15:25:10 UTC:127.0.0.1(1):u@d:[7]:WARNING:  there is no transaction in progress`,
	} {
		if _, kind := parseSelfManagedPostgresLine(l); kind != pgServerSkip {
			t.Errorf("WARNING must be counted noise: %q kind %v", l, kind)
		}
	}
	// A WARNING-looking line without the PostgreSQL prefix is still unknown.
	if _, kind := parseSelfManagedPostgresLine(`WARNING:  something`); kind != pgServerUnknown {
		t.Errorf("headerless WARNING must stay unrecognised: %v", kind)
	}
}

func TestSelfManagedPostgresSyslog(t *testing.T) {
	hdr := `<134>1 2026-11-26T15:44:12.000000+00:00 pghost postgres 123 - - `
	raw, kind := parsePostgresSyslog(hdr+smAudit, "172.31.14.5")
	if kind != pgServerEvent || raw.ServerHostname != "pghost" || raw.SqlTimestamp != "2026-11-26 15:25:10.000" || raw.LogSource != "syslog:172.31.14.5" {
		t.Fatalf("5424: %v %+v", kind, raw)
	}
	raw, kind = parsePostgresSyslog(`<134>Nov 26 15:44:12 pghost postgres[12]: `+smFail, "1.2.3.4")
	if kind != pgServerEvent || raw.ServerHostname != "pghost" || raw.Verb != "FAILED_CONNECT" {
		t.Fatalf("3164: %v %+v", kind, raw)
	}
	raw, kind = parsePostgresSyslog(smAuthz, "9.9.9.9")
	if kind != pgServerEvent || raw.ServerHostname != "9.9.9.9" {
		t.Fatalf("no header: %v %+v", kind, raw)
	}
	raw, kind = parsePostgresSyslog(`<134>1 2026-11-26T15:44:12Z - postgres - - - `+smAuthz, "9.9.9.9")
	if kind != pgServerEvent || raw.ServerHostname != "9.9.9.9" {
		t.Fatalf("nil host: %+v", raw)
	}
	// Multi-line statement as rsyslog imfile delivers it (#012) and with real newlines (Filebeat multiline).
	ml := `2026-11-26 15:25:10 UTC:127.0.0.1(1):u@d:[7]:LOG:  AUDIT: SESSION,1,1,WRITE,INSERT,TABLE,public.t,"insert into t
values (1,
 'a')",<not logged>`
	for _, m := range []string{strings.ReplaceAll(ml, "\n", "#012"), ml} {
		raw, kind = parsePostgresSyslog(hdr+m, "p")
		if kind != pgServerEvent || raw.SqlQuery != "insert into t\nvalues (1,\n 'a')" {
			t.Fatalf("multiline: %v %q", kind, raw.SqlQuery)
		}
	}
	// Other syslog sources.
	for _, l := range []string{hdr + `{"atype":"x"}`, hdr + `hello world`, `garbage`, `<13>Nov 26 15:44:12 h su: session opened`} {
		if _, kind := parsePostgresSyslog(l, "p"); kind != pgServerUnknown {
			t.Errorf("must not match: %q", l)
		}
	}
	if _, kind := parsePostgresSyslog(hdr+smNoise, "p"); kind != pgServerSkip {
		t.Errorf("noise kind %v", kind)
	}
}

func TestSelfManagedPostgresLargeAndTruncated(t *testing.T) {
	big := strings.Repeat("x", 200000)
	line := `2026-11-26 15:25:10 UTC:127.0.0.1(1):u@d:[7]:LOG:  AUDIT: SESSION,1,1,WRITE,INSERT,TABLE,public.t,"insert into t values ('` + big + `')",<not logged>`
	raw, kind := parseSelfManagedPostgresLine(line)
	if kind != pgServerEvent || len(raw.SqlQuery) != len("insert into t values ('")+200000+2 || raw.AdditionalInfo != "" {
		t.Fatalf("200 KB: %v %d", kind, len(raw.SqlQuery))
	}
	cut := line[:8192]
	raw, kind = parseSelfManagedPostgresLine(cut)
	if kind != pgServerEvent || raw.AdditionalInfo == "" || !strings.HasPrefix(raw.SqlQuery, "insert into t values ('xx") {
		t.Fatalf("truncated: %v %+v", kind, raw.AdditionalInfo)
	}
	// cut inside the prefix/before the statement -> stays visible
	if _, kind = parseSelfManagedPostgresLine(line[:90]); kind != pgServerUnknown {
		t.Fatalf("early cut kind %v", kind)
	}
}

func TestSelfManagedPostgresFilebeat(t *testing.T) {
	env := wrapEnvelope(smAudit)
	raw, ok := tryDecodeFilebeat(env)
	if !ok || !raw.IsParsed || raw.Verb != "INSERT" || raw.ServerHostname != "dbowner.corp.example" || raw.Source != "filebeat:dbowner.corp.example" || raw.SqlTimestamp != "2026-11-26 15:25:10.000" {
		t.Fatalf("filebeat pg: %+v", raw)
	}
	// plain non-PostgreSQL text stays unparsed
	raw, ok = tryDecodeFilebeat(wrapEnvelope("just a text line"))
	if !ok || raw.IsParsed || raw.Ignored {
		t.Fatalf("plain text: %+v", raw)
	}
	_ = takeDrops()
	raw, _ = tryDecodeFilebeat(wrapEnvelope(smNoise))
	if !raw.Ignored || dropsFor(DropKindBuiltin, "postgres_server_log") != 1 {
		t.Fatalf("noise: %+v", raw)
	}
	_ = takeDrops()
	// MongoDB / Couchbase unchanged
	if raw, _ := tryDecodeFilebeat(wrapEnvelope(mongoInsertAudit)); raw.ServerType != "MONGODB" || !raw.IsParsed {
		t.Fatalf("mongo changed: %+v", raw)
	}
	if raw, _ := tryDecodeFilebeat(wrapEnvelope(couchbaseSelectAudit)); !raw.IsParsed || raw.Vendor == "PostgreSQL" {
		t.Fatalf("couchbase changed: %+v", raw)
	}
}

// Vector sends a PostgreSQL syslog line that no rule recognised with is_parsed=false; the worker parses it live (no reprocessing needed).
func TestAppendDecodedParsesSelfManagedPostgresSyslog(t *testing.T) {
	w := &IngestionWorker{filebeatEnabled: true, isolated: true}
	mk := func(payload string) kafka.Message {
		b, _ := json.Marshal(map[string]any{"host": "172.31.14.5", "is_parsed": false, "db_user": "unknown", "raw_payload": payload})
		return kafka.Message{Topic: "raw-db-logs", Value: b, Offset: 5}
	}
	m := mk(`<134>1 2026-11-26T15:44:12Z pghost postgres 1 - - ` + smAudit)
	batch := w.appendDecoded(nil, m)
	if len(batch) != 1 || !batch[0].IsParsed || batch[0].Verb != "INSERT" || batch[0].ServerHostname != "pghost" || batch[0].SqlTimestamp != "2026-11-26 15:25:10.000" || batch[0].DbUser != "qs_app" {
		t.Fatalf("%+v", batch)
	}
	batch = w.appendDecoded(nil, mk(`<134>1 2026-11-26T15:44:12Z h qs-tls-check - - - hello`))
	if len(batch) != 1 || batch[0].IsParsed {
		t.Fatalf("other syslog must stay quarantined: %+v", batch)
	}
	batch = w.appendDecoded(nil, mk(`<134>1 2026-11-26T15:44:12Z pghost postgres 1 - - `+smNoise))
	if len(batch) != 1 || !batch[0].Ignored {
		t.Fatalf("noise: %+v", batch)
	}
}

// V3: Debian/Ubuntu "[unknown]@[unknown]" connection-received lines are recognised (noise, counted like the other LOG housekeeping lines).
// V4: with the default prefix an SQL ERROR / non-login FATAL is an event (no user/database/client in that prefix).
func TestSelfManagedPostgresV3V4(t *testing.T) {
	_, k := parseSelfManagedPostgresLine(`2026-11-26 15:25:10.123 UTC [4242] [unknown]@[unknown] LOG:  connection received: host=10.1.1.1 port=5432`)
	if k != pgServerSkip {
		t.Errorf("connection received [unknown]@[unknown]: kind %v", k)
	}
	r, k := parseSelfManagedPostgresLine(`2026-11-26 15:25:10.123 UTC [4242] ERROR:  relation "x" does not exist`)
	if k != pgServerEvent || r.Succeeded != "FALSE" || r.Verb != "ERROR" || r.DbUser != "" || !strings.Contains(r.Error, `relation "x" does not exist`) {
		t.Errorf("default-prefix ERROR: %v %+v", k, r)
	}
	r, k = parseSelfManagedPostgresLine(`2026-11-26 15:25:10.123 UTC [4242] FATAL:  database "nope" does not exist`)
	// 2.0.127: a refused connection (missing database) is a failed connection; the database comes from the message
	if k != pgServerEvent || r.Succeeded != "FALSE" || r.Verb != "FAILED_CONNECT" || r.DbName != "nope" {
		t.Errorf("default-prefix FATAL: %v %+v", k, r)
	}
	r, k = parseSelfManagedPostgresLine(`2026-11-26 15:25:11.123 UTC [4243] FATAL:  terminating connection due to administrator command`)
	if k != pgServerEvent || r.Succeeded != "FALSE" || r.Verb != "FATAL" {
		t.Errorf("default-prefix non-refusal FATAL: %v %+v", k, r)
	}
	// a login failure keeps its own, more specific classification
	if r, k = parseSelfManagedPostgresLine(defFail); k != pgServerEvent || r.Verb != "FAILED_CONNECT" {
		t.Errorf("failed login: %v %+v", k, r)
	}
}

// V5: an UNMAPPED letter zone abbreviation (IST is ambiguous on purpose) takes its offset from the transport (RFC 5424 header, Filebeat event.timezone); without one the line stays unrecognised.
func TestSelfManagedPostgresLetterZone(t *testing.T) {
	line := `2026-11-26 15:25:10.123 IST [4242] qs_app@wldb LOG:  AUDIT: SESSION,1,1,READ,SELECT,,,select 1;,<not logged>`
	guide := `2026-11-26 15:25:10 IST:127.0.0.1(51234):qs_app@wldb:[4242]:LOG:  AUDIT: SESSION,1,1,READ,SELECT,,,select 1;,<not logged>`
	for _, l := range []string{line, guide} {
		if _, k := parseSelfManagedPostgresLine(l); k != pgServerUnknown {
			t.Errorf("no transport zone: must stay unrecognised: %q", l)
		}
	}
	// syslog RFC 5424 header +01:00
	r, k := parsePostgresSyslog(`<134>1 2026-11-26T15:25:10+01:00 pghost postgres 1 - - `+line, "")
	if k != pgServerEvent || !strings.HasPrefix(r.SqlTimestamp, "2026-11-26 14:25:10") {
		t.Errorf("5424 +01:00: %v %q", k, r.SqlTimestamp)
	}
	// Z header (offset 0) cannot explain IST: stays unrecognised
	if _, k = parsePostgresSyslog(`<134>1 2026-11-26T14:25:10Z pghost postgres 1 - - `+line, ""); k != pgServerUnknown {
		t.Errorf("Z header: kind %v", k)
	}
	// RFC 3164 has no zone
	if _, k = parsePostgresSyslog(`<134>Nov 26 15:25:10 pghost postgres[1]: `+line, ""); k != pgServerUnknown {
		t.Errorf("3164: kind %v", k)
	}
	// Filebeat event.timezone (-05:00 for IST, guide prefix with the zone followed by ':')
	env := filebeatEnvelope{}
	_ = json.Unmarshal(dxEnvelope(t, guide), &env)
	env.Event.Timezone = "-05:00"
	got := mapFilebeatEvent(env)
	if !got.IsParsed || !strings.HasPrefix(got.SqlTimestamp, "2026-11-26 20:25:10") {
		t.Errorf("filebeat -05:00: %+v", got.SqlTimestamp)
	}
	// UTC / GMT / numeric offsets work as before without a transport zone
	for _, l := range []string{strings.Replace(line, "IST", "GMT", 1), strings.Replace(line, "IST", "+03", 1)} {
		if _, k := parseSelfManagedPostgresLine(l); k != pgServerEvent {
			t.Errorf("must parse: %q", l)
		}
	}
}

// E9 (lab E2E): the unambiguous common abbreviations map to their own offset, not to the shipper's: a CET PostgreSQL on an Istanbul host (transport +03:00 or
// Filebeat +03:00) used to be stored 1 h... 2 h wrong. Unknown abbreviations keep the transport behaviour and are tagged qs_time_zone_assumed.
func TestSelfManagedPostgresZoneAbbreviationTable(t *testing.T) {
	mk := func(zone string) string {
		return `2026-11-26 15:25:10.123 ` + zone + ` [4242] qs_app@wldb LOG:  AUDIT: SESSION,1,1,READ,SELECT,,,select 1;,<not logged>`
	}
	want := map[string]string{
		"UTC": "15:25:10", "GMT": "15:25:10", "CET": "14:25:10", "CEST": "13:25:10", "EET": "13:25:10", "EEST": "12:25:10", "TRT": "12:25:10", "MSK": "12:25:10",
		"EST": "20:25:10", "EDT": "19:25:10", "CST": "21:25:10", "CDT": "20:25:10", "MST": "22:25:10", "MDT": "21:25:10", "PST": "23:25:10", "PDT": "22:25:10",
		"+03": "12:25:10",
	}
	for z, w := range want {
		// without any transport zone
		r, k := parseSelfManagedPostgresLine(mk(z))
		if k != pgServerEvent || !strings.HasPrefix(r.SqlTimestamp, "2026-11-26 "+w) || strings.Contains(r.AdditionalInfo, "qs_time_zone_assumed") {
			t.Errorf("%s: %v %q %q", z, k, r.SqlTimestamp, r.AdditionalInfo)
		}
		// and with a shipper in another zone (Istanbul +03:00 RFC 5424 header): the log zone wins
		r, k = parsePostgresSyslog(`<134>1 2026-11-26T18:25:11+03:00 pghost postgres 1 - - `+mk(z), "")
		if k != pgServerEvent || !strings.HasPrefix(r.SqlTimestamp, "2026-11-26 "+w) {
			t.Errorf("%s via +03:00 header: %v %q", z, k, r.SqlTimestamp)
		}
	}
	// unmapped/ambiguous: transport offset, tagged
	r, k := parsePostgresSyslog(`<134>1 2026-11-26T18:25:11+03:00 pghost postgres 1 - - `+mk("IST"), "")
	if k != pgServerEvent || !strings.HasPrefix(r.SqlTimestamp, "2026-11-26 12:25:10") || !strings.Contains(r.AdditionalInfo, `"qs_time_zone_assumed":"true"`) {
		t.Errorf("IST: %v %q %q", k, r.SqlTimestamp, r.AdditionalInfo)
	}
}
