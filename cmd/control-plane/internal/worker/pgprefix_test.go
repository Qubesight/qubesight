// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"strings"
	"testing"
)

const recommendedPrefix = "%m [%p] %c %q%u@%d %h app=%a "

func withPrefix(t *testing.T, p string) {
	t.Helper()
	SetSlowlogSettings(SlowlogSettings{PGLogLinePrefix: p})
	t.Cleanup(func() { SetSlowlogSettings(SlowlogSettings{}) })
}

func TestCompilePgPrefixRules(t *testing.T) {
	if _, err := compilePgPrefix(recommendedPrefix); err != nil {
		t.Fatalf("önerilen önek: %v", err)
	}
	for _, bad := range []string{"%a %u ", "%m %a", "%m %Z ", "%m %q%u %q%d ", "%", ""} {
		if _, err := compilePgPrefix(bad); err == nil {
			t.Fatalf("reddedilmeliydi: %q", bad)
		}
	}
}

func TestAzurePgCustomPrefixFields(t *testing.T) {
	withPrefix(t, recommendedPrefix)
	evs := decodeAzure(t,
		azPG(`2026-11-17 10:00:00.123 UTC [4242] 6730ab12.1092 qsapp@sales 203.0.113.7 app=psql LOG:  AUDIT: SESSION,1,1,READ,SELECT,,,"SELECT * FROM orders",<not logged>`, "LOG"),
		azPG(`2026-11-17 10:00:01.000 UTC [4242] 6730ab12.1092 qsapp@sales 203.0.113.7 app=psql LOG:  connection authorized: user=qsapp database=sales`, "LOG"),
		azPG(`2026-11-17 10:00:05.000 UTC [4242] 6730ab12.1092 qsapp@sales 203.0.113.7 app=psql LOG:  disconnection: session time: 0:00:05.000 user=qsapp database=sales host=203.0.113.7 port=5000`, "LOG"),
		azPG(`2026-11-17 10:00:06.000 UTC [77] 6730ab12.4d LOG:  checkpoint starting: time`, "LOG"),
	)
	if len(evs) != 4 {
		t.Fatalf("%d kayıt", len(evs))
	}
	a := evs[0]
	if !a.IsParsed || a.Ignored || a.SqlQuery != "SELECT * FROM orders" || a.DbUser != "qsapp" || a.DbName != "sales" || a.SourceProgram != "psql" ||
		a.ClientIp != "203.0.113.7" || a.SessionId != "6730ab12.1092" || a.ProcessId != "4242" || a.SqlTimestamp != "2026-11-17 10:00:00.123" {
		t.Fatalf("pgaudit: %+v", a)
	}
	if c := evs[1]; c.RequestType != "SESSION_CONNECT" || c.SourceProgram != "psql" || c.ClientHostname != "203.0.113.7" {
		t.Fatalf("açılış: %+v", c)
	}
	if d := evs[2]; d.RequestType != "SESSION_DISCONNECT" || d.SessionEnd == "" || d.SessionStart == "" {
		t.Fatalf("kapanış: %+v", d)
	}
	if !evs[3].Ignored {
		t.Fatalf("oturumsuz sunucu satırı (%%q) yazılmamalı: %+v", evs[3])
	}
}

// Fake prefix / fake audit record injection: if a level marker and an AUDIT record are put into application_name the line is treated as untrusted, the body does not become an event.
func TestAzurePgCustomPrefixInjection(t *testing.T) {
	withPrefix(t, recommendedPrefix)
	fake := `x LOG:  AUDIT: SESSION,1,1,DDL,DROP TABLE,,,"DROP TABLE nothing",<not logged>`
	evs := decodeAzure(t,
		azPG(`2026-11-17 10:00:00.123 UTC [4242] 6730ab12.1092 eve@sales 203.0.113.7 app=`+fake+` LOG:  AUDIT: SESSION,2,1,READ,SELECT,,,"SELECT 1",<not logged>`, "LOG"),
		strings.Replace(azPG("2026-11-17 10:00:00.123 UTC [4242] 6730ab12.1092 eve@sales 203.0.113.7 app=badXname LOG:  connection authorized: user=eve database=sales", "LOG"), "badXname", `bad\u0001name`, 1),
	)
	for i, e := range evs {
		if e.IsParsed && !e.Ignored && (e.RequestType != "" || e.SqlQuery != "") {
			t.Fatalf("%d: enjeksiyonlu satır olay olmamalıydı: %+v", i, e)
		}
		if strings.Contains(e.SqlQuery, "DROP TABLE") {
			t.Fatalf("%d: sahte denetim kaydı yorumlandı: %+v", i, e)
		}
	}
}

// When the prefix is undefined the behaviour does not change (default %t-%c- prefix).
func TestAzurePgNoPrefixUnchanged(t *testing.T) {
	SetSlowlogSettings(SlowlogSettings{})
	evs := decodeAzure(t, azPG(`2026-11-10 19:00:00 UTC-6730ab12.1f4-LOG:  AUDIT: SESSION,1,1,READ,SELECT,,,"SELECT 1",<not logged>`, "LOG"))
	if len(evs) != 1 || evs[0].SqlQuery != "SELECT 1" || evs[0].SessionId != "6730ab12.1f4" {
		t.Fatalf("varsayılan önek: %+v", evs)
	}
}

func FuzzPgPrefixParse(f *testing.F) {
	p, err := compilePgPrefix(recommendedPrefix)
	if err != nil {
		f.Fatal(err)
	}
	f.Add(`2026-11-17 10:00:00.123 UTC [4242] 6730ab12.1092 qsapp@sales 203.0.113.7 app=psql LOG:  AUDIT: SESSION,1,1,READ,SELECT,,,"SELECT 1",<not logged>`)
	f.Add(`2026-11-17 10:00:00.123 UTC [4242] 6730ab12.1092 a@b c app=x LOG:  x LOG:  y`)
	f.Add("")
	f.Fuzz(func(t *testing.T, line string) {
		r, ok := p.parse(line)
		if !ok {
			return
		}
		if len(r.raw.SourceProgram) > 64*4 {
			t.Fatalf("program adı sınırı aşıldı: %d", len(r.raw.SourceProgram))
		}
	})
}
