// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package snmpd

import (
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

// Guardium's template belongs to the user: the trap text can be LEEF, JSON or the default labeled text of a correlation alert.

const correlationText = `Subject: Guardium Alert. Severity: (HIGH), Alert Name: Failed logins
Alert Name: Failed logins
Alert Description: More than N failed logins
within the period
Current value: 15
Base query value: 3
Threshold: 10
Query period: 2026-10-19 10:00:00 - 2026-10-19 11:00:00
Alert Classification: Authentication
Category: Security
Severity: HIGH
Recommended Action: Review the source IPs`

func TestExtractAlertEventsLEEF(t *testing.T) {
	one := "LEEF:1.0|IBM|Guardium|11.0|x|ruleID=1|sql=SELECT 1|error="
	got := extractAlertEvents([]byte(one))
	if len(got) != 1 || got[0] != one {
		t.Fatalf("tek LEEF satırı: %q", got)
	}
	// SQL containing a line break is joined on a single line (previously the SQL was cut at the first line break)
	multi := "LEEF:1.0|IBM|Guardium|11.0|x|ruleID=1|error=|sql=SELECT a,\n   b\n  FROM t"
	got = extractAlertEvents([]byte(multi))
	if len(got) != 1 {
		t.Fatalf("1 olay bekleniyordu: %q", got)
	}
	if want := "LEEF:1.0|IBM|Guardium|11.0|x|ruleID=1|error=|sql=SELECT a, b FROM t"; got[0] != want {
		t.Fatalf("satır sonlu SQL tek satırda birleşmeli:\n  gelen   %q\n  beklenen %q", got[0], want)
	}
	if strings.ContainsAny(got[0], "\r\n") {
		t.Fatal("olay satırı satır sonu içermemeli (Vector TCP girişi satır sonunda olayı böler)")
	}
	// ONE VARBIND = ONE EVENT: a later "LEEF:" header is not a second event but the text of the first event
	two := "LEEF:1.0|IBM|Guardium|11.0|x|ruleID=1|sql=SELECT 1\nLEEF:1.0|IBM|Guardium|11.0|y|ruleID=2|sql=SELECT 2"
	if got = extractAlertEvents([]byte(two)); len(got) != 1 || !strings.Contains(got[0], "sql=SELECT 1 LEEF:1.0|IBM|Guardium|11.0|y|ruleID=2|sql=SELECT 2") {
		t.Fatalf("tek varbind tek olay olmalı: %q", got)
	}
	// texts that are not events are not counted as events
	for _, v := range []string{"", "sysName", "Guardium collector 12.2", "severity: high"} {
		if ev := extractAlertEvents([]byte(v)); len(ev) != 0 {
			t.Errorf("%q olay sayılmamalı: %q", v, ev)
		}
	}
}

func TestExtractAlertEventsJSON(t *testing.T) {
	obj := `{"time":"2026-10-19 14:48:08","client_ip":"10.0.0.1","sql_query":"SELECT 1","error":""}`
	got := extractAlertEvents([]byte(obj))
	if len(got) != 1 || got[0] != obj {
		t.Fatalf("tek JSON nesnesi: %q", got)
	}
	// a line break in the SQL must not fragment the object
	got = extractAlertEvents([]byte("{\"sql_query\":\"SELECT a,\n  b\n FROM t\",\"error\":\"\"}"))
	if len(got) != 1 || strings.ContainsAny(got[0], "\r\n") || !strings.Contains(got[0], "SELECT a,   b  FROM t") && !strings.Contains(got[0], "SELECT a, ") {
		t.Fatalf("satır sonlu JSON tek olay olmalı: %q", got)
	}
	// ONE VARBIND = ONE EVENT: two objects split into lines (NDJSON) do not produce a second event; the `"}` + line break + `{"db_user":"admin"...` pattern in SQL cannot produce a forged event
	got = extractAlertEvents([]byte(`{"a":"1"}` + "\n" + `{"a":"2"}` + "\r\n"))
	if len(got) != 1 || got[0] != `{"a":"1"} {"a":"2"}` {
		t.Fatalf("tek varbind tek olay olmalı: %q", got)
	}
	// A {...} text that does not look like JSON (an opening but no closing) is not an event
	if ev := extractAlertEvents([]byte(`{"a":"1"`)); len(ev) != 0 {
		t.Fatalf("kapanmamış nesne olay sayılmamalı: %q", ev)
	}
}

func TestLabeledAlertTextBecomesLEEF(t *testing.T) {
	got := extractAlertEvents([]byte(correlationText))
	if len(got) != 1 {
		t.Fatalf("1 olay bekleniyordu: %q", got)
	}
	line := got[0]
	for _, want := range []string{
		"LEEF:1.0|IBM|Guardium|1.0|Failed logins|",
		"|alertName=Failed logins", "|description=More than N failed logins within the period",
		"|alertQueryValue=15", "|alertBaseQueryValue=3", "|alertThreshold=10",
		"|alertQueryFromDate=2026-10-19 10:00:00", "|alertQueryToDate=2026-10-19 11:00:00",
		"|classification=Authentication", "|category=Security", "|severity=HIGH", "|recommendation=Review the source IPs",
	} {
		if !strings.Contains(line, want) {
			t.Errorf("LEEF satırında %q yok:\n%s", want, line)
		}
	}
	if strings.ContainsAny(line, "\r\n") {
		t.Error("satır sonu kalmamalı")
	}
	// A nested "Alert Name:" in the Subject line does not count as a label; the alarm name comes only from the real "Alert Name:" line
	if strings.Contains(line, "alertName=Guardium Alert") {
		t.Errorf("Subject satırı etiket olarak okunmamalı: %s", line)
	}
	// Without "Alert Name" or with a single label it is not counted as an alert
	for _, v := range []string{"Severity: HIGH\nCategory: x", "Alert Name: only"} {
		if ev := extractAlertEvents([]byte(v)); len(ev) != 0 {
			t.Errorf("%q uyarı sayılmamalı: %q", v, ev)
		}
	}
	// A | in the value must not break the header
	piped, ok := labeledAlertToLEEF("Alert Name: a|b\nSeverity: LOW")
	if !ok || !strings.HasPrefix(piped, "LEEF:1.0|IBM|Guardium|1.0|a/b|") {
		t.Fatalf("alarm adındaki | başlıkta / olmalı: %q", piped)
	}
}

// Listener end to end: the JSON template, the labeled correlation text and SQL with line breaks -- all go to Vector as a SINGLE line, normalized.
func TestListenerForwardsJSONAndLabeledTextAsSingleLines(t *testing.T) {
	sink, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer sink.Close()
	lines := make(chan string, 16)
	go func() {
		for {
			c, err := sink.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				b, _ := io.ReadAll(c)
				for _, l := range strings.Split(strings.TrimRight(string(b), "\n"), "\n") {
					lines <- l
				}
			}()
		}
	}()
	srv := New("127.0.0.1:0", "qubesight", sink.Addr().String())
	now := time.Now()
	local := now.In(time.FixedZone("UTC+3", 3*3600)).Format("2006-01-02 15:04:05")
	src := &net.UDPAddr{IP: net.ParseIP("192.0.2.8"), Port: 40000}
	json := fmt.Sprintf(`{"time":"%s","sql_query":"SELECT a,`+"\n"+`  b FROM t","db_user":"U"}`, local)
	srv.handlePacket(EncodeV2CTrap("qubesight", map[string]string{"1.3.6.1.4.1.9999.1.1": json}), src)
	srv.handlePacket(EncodeV2CTrap("qubesight", map[string]string{"1.3.6.1.4.1.9999.1.2": correlationText}), src)

	var got []string
	deadline := time.After(3 * time.Second)
	for len(got) < 2 {
		select {
		case l := <-lines:
			got = append(got, l)
		case <-deadline:
			t.Fatalf("2 olay bekleniyordu, gelen: %q", got)
		}
	}
	var gotJSON, gotAlert string
	for _, l := range got {
		if strings.HasPrefix(l, "{") {
			gotJSON = l
		} else if strings.HasPrefix(l, "LEEF:") {
			gotAlert = l
		}
	}
	if !strings.HasPrefix(gotJSON, `{"qsSenderIP":"192.0.2.8","qsTimeSource":"devtime","qsTimeUtc":"`+now.UTC().Format("2006-01-02 15:04:05")[:15]) || !strings.Contains(gotJSON, `"qsTimeOffsetMin":"180"`) {
		t.Errorf("JSON olayı normalleştirilmemiş: %q", gotJSON)
	}
	if !strings.Contains(gotJSON, "SELECT a,") || strings.ContainsAny(gotJSON, "\r") {
		t.Errorf("satır sonlu SQL tek satırda kalmalı: %q", gotJSON)
	}
	if !strings.Contains(gotAlert, "|alertName=Failed logins") || !strings.Contains(gotAlert, "|qsSenderIP=192.0.2.8|") {
		t.Errorf("etiketli uyarı LEEF'e çevrilip gönderilmeli: %q", gotAlert)
	}
	st := srv.Stats()
	if st["leef_forwarded"].(uint64) != 2 || st["json_forwarded"].(uint64) != 1 {
		t.Errorf("istatistikler: %v", st)
	}
}
