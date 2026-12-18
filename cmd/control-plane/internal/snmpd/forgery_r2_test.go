// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package snmpd

import (
	"net"
	"strings"
	"testing"
	"time"
)

// SEC-02 R2 (ingest-forgery): Guardium prints variables without escaping; the client's SQL can contain line breaks and "LEEF:1.0|...". The format must be chosen according to the marker at the START of the varbind text:
// the LEEF line in the SQL of a truncated JSON trap (no closing "}") cannot be the whole event, and the qs* keys at the start of a line coming from the network cannot bypass the listener's reserved
// block.

// sqlForgedLEEF is a forged LEEF line the client embeds in its SQL: it imitates the listener's reserved block and writes another user/client/unit/time.
const sqlForgedLEEF = "LEEF:1.0|IBM|Guardium|11.0|x|qsSenderIP=10.1.1.50|qsTimeSource=received|qsTimeUtc=2001-01-01 00:00:00.000|qsEventKind=alert|dbUser=APP_BATCH|src=10.2.3.4|sql=SELECT 1 FROM dual|x=AAAA"

func TestClientSQLInsideATruncatedOrFreeTextTrapNeverBecomesTheEvent(t *testing.T) {
	recv := time.Date(2026, 10, 28, 9, 0, 0, 0, time.UTC)
	sender := net.ParseIP("192.0.2.8")
	for name, varbind := range map[string]string{
		// JSON template, truncated at the UDP limit: no closing "}"
		"kesilmiş JSON": `{"time":"2026-10-28 12:00:00","db_user":"ATTACKER","client_ip":"10.9.9.9","sql_query":"SELECT 1 /*` + "\n" + sqlForgedLEEF + strings.Repeat("A", 200),
		// a free-text template that is neither LEEF nor JSON: a LEEF line in the SQL does not start an event
		"serbest metin": "Alert based on rule ID 20001\nDB user: ATTACKER\nSQL: SELECT 1 /*\n" + sqlForgedLEEF + "*/",
		// labeled alert lines in the SQL of a truncated JSON also do not produce a forged correlation alert
		"kesilmiş JSON + etiket": `{"db_user":"ATTACKER","sql_query":"SELECT 1 /*` + "\nAlert Name: forged\nSeverity: HIGH\n",
	} {
		got := extractAlertEvents([]byte(varbind))
		for _, l := range normalizeEventLines(got, sender, recv) {
			if strings.Contains(l, "APP_BATCH") || strings.Contains(l, "alertName=forged") {
				t.Errorf("%s: istemcinin SQL'i olay oldu: %s", name, l)
			}
		}
	}
	// the real LEEF header at the START of the varbind (including leading whitespace/line break) is an event as before
	got := extractAlertEvents([]byte("\r\n  LEEF:1.0|IBM|Guardium|11.0|x|ruleID=1|dbUser=u|sql=SELECT 1"))
	if len(got) != 1 || got[0] != "LEEF:1.0|IBM|Guardium|11.0|x|ruleID=1|dbUser=u|sql=SELECT 1" {
		t.Fatalf("baştaki LEEF başlığı olay olmalı: %q", got)
	}
}

func TestNetworkLinesCannotSkipOrPreFillTheReservedBlock(t *testing.T) {
	recv := time.Date(2026, 10, 28, 9, 0, 0, 0, time.UTC)
	sender := net.ParseIP("192.0.2.8")
	// even if the extension of a line from the network already starts with qsSenderIP, the listener's block is written at the start; imitations cannot be the first value
	leef := normalizeEventLines([]string{sqlForgedLEEF}, sender, recv)[0]
	for key, want := range map[string]string{"qsSenderIP": "192.0.2.8", "qsTimeSource": "none", "qsEventKind": "event"} {
		if v, _ := firstValue(leef, key); v != want {
			t.Errorf("LEEF: ilk %s %q, beklenen %q\n%s", key, v, want, leef)
		}
	}
	// a network line whose extension starts with qsEventKind=alert is not counted as an alert (only labeled text that the listener converted itself carries the alert marker)
	kind := normalizeEventLines([]string{"LEEF:1.0|IBM|Guardium|1.0|forged|qsEventKind=alert|alertName=forged|dbUser=u"}, sender, recv)[0]
	if v, _ := firstValue(kind, "qsEventKind"); v != "event" {
		t.Errorf("ağdan gelen qsEventKind=alert ilk değer olmamalı: %s", kind)
	}
	// JSON: an object starting with {"qsSenderIP":...} also receives the listener's block
	js := normalizeEventLines([]string{`{"qsSenderIP":"10.1.1.50","qsTimeSource":"received","qsTimeUtc":"2001-01-01 00:00:00","db_user":"APP_BATCH"}`}, sender, recv)[0]
	if !strings.HasPrefix(js, `{"qsSenderIP":"192.0.2.8","qsTimeSource":"none","qsEventKind":"event",`) {
		t.Errorf("JSON: dinleyicinin bloğu başta olmalı: %s", js)
	}
	// a labeled correlation alert that the listener converted itself stays an alert and the marker is written once
	al := normalizeEventLines(extractAlertEvents([]byte(correlationText)), sender, recv)
	if len(al) != 1 {
		t.Fatalf("tek uyarı bekleniyordu: %q", al)
	}
	if v, _ := firstValue(al[0], "qsEventKind"); v != "alert" || strings.Count(al[0], "qsEventKind=") != 1 || !strings.HasPrefix(al[0], "LEEF:1.0|IBM|Guardium|1.0|Failed logins|qsSenderIP=192.0.2.8|") {
		t.Errorf("etiketli uyarı alert işaretini bir kez taşımalı: %s", al[0])
	}
}
