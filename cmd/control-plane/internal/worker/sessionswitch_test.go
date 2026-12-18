// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestParseIdentitySwitch(t *testing.T) {
	cases := []struct {
		sql  string
		kind switchKind
		role string
	}{
		{"set role qs_ali", switchSet, "qs_ali"},
		{"SET ROLE \"Ali Veli\";", switchSet, "Ali Veli"},
		{"set local role qs_app_svc", switchSet, "qs_app_svc"},
		{"SET SESSION ROLE x", switchSet, "x"},
		{"set session authorization qs_veli", switchSet, "qs_veli"},
		{"SET SESSION AUTHORIZATION DEFAULT", switchReset, ""},
		{"set role none", switchReset, ""},
		{"reset role", switchReset, ""},
		{"RESET SESSION AUTHORIZATION", switchReset, ""},
		{"select set_config('role', 'qs_ali', false)", switchSet, "qs_ali"},
		{"/* app=x */ set role qs_ali", switchSet, "qs_ali"},
		{"EXECUTE AS USER = 'dbo_ali'", switchSet, "dbo_ali"},
		{"exec as login = N'CORP\\ali'", switchSet, "CORP\\ali"},
		{"REVERT", switchReset, ""},
		{"select 'set role x'", switchNone, ""},
		{"select session_user, current_user", switchNone, ""},
		{"set search_path to public", switchNone, ""},
		// Azure/pgbouncer connection reset: multiple commands on a single line.
		{"SET SESSION AUTHORIZATION DEFAULT;RESET ALL;CLOSE ALL;UNLISTEN *;SELECT pg_advisory_unlock_all();DISCARD SEQUENCES;DISCARD TEMP", switchReset, ""},
		{"set role app_rw; select 1", switchSet, "app_rw"},
		{"", switchNone, ""},
	}
	for _, c := range cases {
		k, r := parseIdentitySwitch(c.sql)
		if k != c.kind || r != c.role {
			t.Errorf("parseIdentitySwitch(%q) = (%v, %q), want (%v, %q)", c.sql, k, r, c.kind, c.role)
		}
	}
}

func withPolicy(t *testing.T, rules ...IngestRule) {
	t.Helper()
	prev := ingestPolicyPtr.Load()
	ingestPolicyPtr.Store(&IngestPolicySnapshot{Name: "test", Rules: rules, LoadedAt: time.Now()})
	t.Cleanup(func() { ingestPolicyPtr.Store(prev) })
	prevTrack := sessTrack
	sessTrack = &sessionTracker{m: map[string]*sessionState{}}
	t.Cleanup(func() { sessTrack = prevTrack })
}

func pgEvent(user, sid, sql string) RawLog {
	return RawLog{DbUser: user, SessionId: sid, ServerIp: "10.0.0.5", SqlQuery: sql, RawPayload: "LEEF:1.0|IBM|Guardium|11.0|x|sql=" + sql, IsParsed: true,
		SqlTimestamp: "2026-11-12T10:00:00.000Z"}
}

// runPolicy imitates the policy part of flushBatch: processes sessions, applies rules; gives the indexes of the rows to be written.
func runPolicy(batch []RawLog) []int {
	now := time.Now().UTC()
	var kept []int
	for i := range batch {
		if batch[i].Ignored {
			continue
		}
		observeSession(&batch[i], now)
		if batch[i].policyDone {
			kept = append(kept, i)
			continue
		}
		act, _, _ := evaluateIngest(&batch[i])
		batch[i].policyDone = true
		if act == ActionIgnore {
			batch[i].Ignored = true
			continue
		}
		kept = append(kept, i)
	}
	return kept
}

func sqlsOf(batch []RawLog, idx []int) []string {
	out := []string{}
	for _, i := range idx {
		out = append(out, batch[i].SqlQuery)
	}
	return out
}

func TestSessionGateKeepsOnlyAfterIdentitySwitch(t *testing.T) {
	withPolicy(t, IngestRule{Order: 1, Description: "app hesapları", Action: "SESSION_GATE",
		Criteria: []IngestCriteria{{Field: "db_user", Operator: "eq", Value: "QS_APP_SVC"}}})
	batch := []RawLog{
		pgEvent("QS_APP_SVC", "100", "select 'S1_before'"),       // session 100: no role ever changes
		pgEvent("QS_APP_SVC", "200", "select 'S2_before'"),       // session 200: not written at first
		pgEvent("QS_APP_SVC", "200", "set role qs_ali"),          // the switch is written
		pgEvent("QS_APP_SVC", "200", "insert into t values (1)"), // what follows is written, active user qs_ali
		pgEvent("QS_APP_SVC", "200", "reset role"),
		pgEvent("QS_APP_SVC", "200", "select 'S2_after_reset'"), // session opened: written, no active user
		pgEvent("QS_VELI", "300", "select 'S4'"),                // outside the rule scope: written
		pgEvent("QS_APP_SVC", "", "select 'no_session'"),        // no session identity: the condition cannot be met, not written
	}
	kept := runPolicy(batch)
	got := strings.Join(sqlsOf(batch, kept), " | ")
	want := "set role qs_ali | insert into t values (1) | reset role | select 'S2_after_reset' | select 'S4'"
	if got != want {
		t.Fatalf("yazılan olaylar\n got: %s\nwant: %s", got, want)
	}
	if batch[3].CurrentDbUser != "qs_ali" {
		t.Errorf("etkin kullanıcı = %q, want qs_ali", batch[3].CurrentDbUser)
	}
	if batch[5].CurrentDbUser != "" {
		t.Errorf("reset role sonrası etkin kullanıcı = %q, want boş", batch[5].CurrentDbUser)
	}
	var info map[string]any
	if err := json.Unmarshal([]byte(batch[3].AdditionalInfo), &info); err != nil {
		t.Fatal(err)
	}
	if info["qs_effective_user"] != "qs_ali" || !strings.Contains(info["qs_session_gate"].(string), "app hesapları") {
		t.Errorf("etiketler eksik: %v", info)
	}
	if !strings.Contains(batch[2].AdditionalInfo, `"qs_identity_switch":"qs_ali"`) {
		t.Errorf("değişim olayı işaretlenmedi: %s", batch[2].AdditionalInfo)
	}

	// In the next batch the same session stays open (state persists across operations).
	next := []RawLog{pgEvent("QS_APP_SVC", "200", "delete from t"), pgEvent("QS_APP_SVC", "100", "select 'S1_later'")}
	if got := strings.Join(sqlsOf(next, runPolicy(next)), " | "); got != "delete from t" {
		t.Fatalf("sonraki toplu iş: %s", got)
	}
}

func TestSessionGateCustomTrigger(t *testing.T) {
	r := IngestRule{Order: 1, Action: "SESSION_GATE", Criteria: []IngestCriteria{{Field: "db_user", Operator: "eq", Value: "svc"}},
		Params: IngestRuleParams{Trigger: `^\s*call\s+impersonate\(`}}
	r.trigger = mustRe(t, "(?is)"+r.Params.Trigger)
	withPolicy(t, r)
	batch := []RawLog{pgEvent("svc", "9", "select 1"), pgEvent("svc", "9", "CALL impersonate('ali')"), pgEvent("svc", "9", "select 2")}
	if got := strings.Join(sqlsOf(batch, runPolicy(batch)), " | "); got != "CALL impersonate('ali') | select 2" {
		t.Fatalf("got %s", got)
	}
	// A session opened by the trigger pattern is persistent: the opening is written to the store that processes the event (12 Nov: when the opening stayed only in the event itself
	// "select 2" was ignored), and the session stays open in the next batch too; no other session is opened.
	sessTrack.mu.Lock()
	st := sessTrack.m["10.0.0.5|9"]
	sessTrack.mu.Unlock()
	if st == nil || !st.dirty {
		t.Fatalf("tetikle açılan oturum durumu kaydedilmedi: %+v", st)
	}
	next := []RawLog{pgEvent("svc", "9", "select 3"), pgEvent("svc", "10", "select 4")}
	if got := strings.Join(sqlsOf(next, runPolicy(next)), " | "); got != "select 3" {
		t.Fatalf("sonraki toplu iş: %s", got)
	}
}

func TestMaskedRecording(t *testing.T) {
	withPolicy(t, IngestRule{Order: 1, Description: "maskele", Action: "LOG", Mask: true,
		Criteria: []IngestCriteria{{Field: "db_user", Operator: "eq", Value: "pii"}}})
	a := pgEvent("pii", "1", "insert into cust values (1,'12345678901','Ayşe')")
	a.BindVarVal = "secret"
	a.AdditionalInfo = `{"rawstatement":"insert into cust values (1,'12345678901','Ayşe')","other":"x"}`
	b := pgEvent("pii", "1", "insert into cust values (2,'98765432109','Mehmet')")
	c := pgEvent("plain", "2", "select 'clear'")
	batch := []RawLog{a, b, c}
	kept := runPolicy(batch)
	if len(kept) != 3 {
		t.Fatalf("kept %d", len(kept))
	}
	for _, i := range []int{0, 1} {
		r := batch[i]
		if r.SqlQuery != "insert into cust values (?,'?','?')" {
			t.Errorf("maskelenmemiş SQL: %q", r.SqlQuery)
		}
		for _, leak := range []string{"12345678901", "98765432109", "Ayşe", "Mehmet", "secret"} {
			if strings.Contains(r.RawPayload+r.AdditionalInfo+r.BindVarVal, leak) {
				t.Errorf("satır %d değeri sızdırıyor (%q): payload=%q info=%q bind=%q", i, leak, r.RawPayload, r.AdditionalInfo, r.BindVarVal)
			}
		}
	}
	if batch[2].SqlQuery != "select 'clear'" || batch[2].maskSalt != "" {
		t.Errorf("kapsam dışı olay maskelendi: %q", batch[2].SqlQuery)
	}
	// Two different queries in the same format must not fold into a single event after masking.
	ea, err := RawLogToEnvelope(&batch[0])
	if err != nil {
		t.Fatal(err)
	}
	eb, _ := RawLogToEnvelope(&batch[1])
	if ea.SignatureHash == eb.SignatureHash {
		t.Error("maskeli iki farklı sorgu aynı olay imzasını aldı")
	}
}

func TestMaskSignatureStableAcrossRetry(t *testing.T) {
	withPolicy(t, IngestRule{Order: 1, Action: "LOG", Mask: true})
	ev := pgEvent("u", "1", "select * from t where id = 42")
	ev.SqlTimestamp = "2026-11-12T10:00:00.000Z"
	batch := []RawLog{ev}
	runPolicy(batch)
	first, err := RawLogToEnvelope(&batch[0])
	if err != nil {
		t.Fatal(err)
	}
	runPolicy(batch) // the ClickHouse write fails and the same batch is retried
	second, _ := RawLogToEnvelope(&batch[0])
	if first.SignatureHash != second.SignatureHash || batch[0].SqlQuery != "select * from t where id = ?" {
		t.Fatalf("yeniden denemede olay kimliği değişti ya da maske bozuldu: %s vs %s, sql=%q", first.SignatureHash, second.SignatureHash, batch[0].SqlQuery)
	}
}

func TestEffectiveUserWithoutPolicy(t *testing.T) {
	withPolicy(t) // no rule: the active user is still filled
	batch := []RawLog{pgEvent("svc", "5", "set session authorization qs_veli"), pgEvent("svc", "5", "update t set a=1")}
	observeSessions(batch, time.Now().UTC())
	if batch[1].CurrentDbUser != "qs_veli" {
		t.Fatalf("etkin kullanıcı = %q", batch[1].CurrentDbUser)
	}
	pre := RawLog{DbUser: "svc", SessionId: "6", ServerIp: "10.0.0.5", SqlQuery: "set role r1", CurrentDbUser: "FROM_SOURCE"}
	b2 := []RawLog{pre}
	observeSessions(b2, time.Now().UTC())
	if b2[0].CurrentDbUser != "FROM_SOURCE" {
		t.Fatalf("kaynağın verdiği current_db_user ezildi: %q", b2[0].CurrentDbUser)
	}
}

func mustRe(t *testing.T, s string) *regexp.Regexp {
	t.Helper()
	re, err := regexp.Compile(s)
	if err != nil {
		t.Fatal(err)
	}
	return re
}

// SEC-05 #13: in a masked record MySQL double-quoted values, Mongo JSON values and the error text are also masked.
func TestMaskedRecordingDialectsAndError(t *testing.T) {
	withPolicy(t, IngestRule{Order: 1, Action: "LOG", Mask: true})
	my := pgEvent("u", "1", `select * from cust where email = "ali@x.com"`)
	my.ServerType = "MySQL"
	my.Error = "Duplicate entry 'ali@x.com' for key 'email'"
	// The raw line carries both the error and the SQL (LEEF: error=...|sql=...): when both are masked the original error must not remain in the raw line (2.0.107 lab finding).
	my.RawPayload = "LEEF:1.0|IBM|Guardium|12|x|dbUser=u|error=" + my.Error + "|sql=" + my.SqlQuery
	sqlOnly := pgEvent("u", "4", "select * from cust where tckn = '12345678901'")
	sqlOnly.RawPayload = "LEEF:1.0|IBM|Guardium|12|x|dbUser=u|sql=" + sqlOnly.SqlQuery
	mg := pgEvent("u", "2", `{"find": "cust", "filter": {"tckn": "12345678901"}}`)
	mg.ServerType = "MongoDB"
	onlyErr := pgEvent("u", "3", "select now()")
	onlyErr.Error = `duplicate key value violates unique constraint "u_email" DETAIL: Key (email)=(veli@x.com) already exists.`
	onlyErr.RawPayload = "raw " + onlyErr.Error
	batch := []RawLog{my, mg, onlyErr, sqlOnly}
	runPolicy(batch)
	for i, r := range batch {
		for _, leak := range []string{"ali@x.com", "12345678901", "veli@x.com"} {
			if strings.Contains(r.SqlQuery+r.Error+r.RawPayload+r.AdditionalInfo, leak) {
				t.Errorf("satır %d sızdırıyor %q: sql=%q err=%q payload=%q", i, leak, r.SqlQuery, r.Error, r.RawPayload)
			}
		}
	}
	if batch[0].SqlQuery != `select * from cust where email = "?"` || batch[0].Error != "Duplicate entry '?' for key '?'" {
		t.Errorf("mysql: %q / %q", batch[0].SqlQuery, batch[0].Error)
	}
	if batch[1].SqlQuery != `{"find": "?", "filter": {"tckn": "?"}}` {
		t.Errorf("mongo: %q", batch[1].SqlQuery)
	}
	// Because the SQL and the error appear verbatim in the raw line, it is stored in its masked form (not dropped).
	if want := "LEEF:1.0|IBM|Guardium|12|x|dbUser=u|error=Duplicate entry '?' for key '?'|sql=select * from cust where email = \"?\""; batch[0].RawPayload != want {
		t.Errorf("mysql ham satır: %q", batch[0].RawPayload)
	}
	if want := "LEEF:1.0|IBM|Guardium|12|x|dbUser=u|sql=select * from cust where tckn = '?'"; batch[3].RawPayload != want {
		t.Errorf("yalnız SQL ham satır: %q", batch[3].RawPayload)
	}
}

// SEC-05 #10: in a syslog line from the network the TCP peer takes part in the identity: a line written by another sender with the same fields cannot overwrite
// the real event; resending by the same sender gets the same identity; internal transport and unique paths do not change.
func TestSyslogPeerIsPartOfEventIdentity(t *testing.T) {
	ev := func(via, peer string) RawLog {
		r := pgEvent("dba", "s1", "delete from audit where id = 1")
		r.Via, r.Peer = peerString(via), peerString(peer)
		return r
	}
	id := func(r RawLog) string {
		e, err := RawLogToEnvelope(&r)
		if err != nil {
			t.Fatal(err)
		}
		return e.SignatureHash
	}
	real, forged := id(ev("socket", "10.0.0.7")), id(ev("socket", "10.0.0.66"))
	if real == forged {
		t.Fatal("başka adresten gelen aynı alanlı satır aynı kimliği almamalı")
	}
	if id(ev("socket", "10.0.0.7")) != real || id(ev("tls", "10.0.0.7")) == forged {
		t.Fatal("aynı göndericinin yeniden gönderimi aynı kimliği almalı")
	}
	if id(ev("internal", "172.18.0.5")) != id(ev("internal", "172.18.0.9")) || id(ev("", "")) != id(ev("internal", "x")) {
		t.Fatal("iç iletimde ve eşsiz yolda kimlik eşe bağlı olmamalı")
	}
}
