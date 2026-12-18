// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package snmpd

import (
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

// Listener findings of the EE-17 independent review: format selection, "one varbind = one event", a reserved block that does not break the header, the event kind marker, the recovery path.

func TestJSONEventMentioningLEEFIsStillJSON(t *testing.T) {
	obj := `{"db_user":"u","client_ip":"10.0.0.1","sql_query":"SELECT 'LEEF:' FROM dual"}`
	if got := extractAlertEvents([]byte(obj)); len(got) != 1 || got[0] != obj {
		t.Fatalf("SQL'de LEEF: geçen JSON olayı JSON olarak çıkmalı: %q", got)
	}
	// even if the labeled alert text has the word "LEEF:" in a value, it is extracted as an alert
	text := "Alert Name: Format check\nAlert Description: the LEEF: header was malformed\nSeverity: HIGH"
	got := extractAlertEvents([]byte(text))
	if len(got) != 1 || !strings.HasPrefix(got[0], listenerAlertMark+"LEEF:1.0|IBM|Guardium|1.0|Format check|") || !strings.Contains(got[0], "|description=the LEEF: header was malformed") {
		t.Fatalf("değerinde LEEF: geçen etiketli uyarı yine uyarı olmalı: %q", got)
	}
}

func TestEmbeddedHeaderInClientTextForgesNoSecondEvent(t *testing.T) {
	recv := time.Date(2026, 10, 19, 11, 36, 7, 0, time.UTC)
	sender := net.ParseIP("192.0.2.8")
	// LEEF: a line break + forged header inside the SQL (must not produce a second event carrying the real sender/timestamp)
	forged := "LEEF:1.0|IBM|Guardium|11.0|x|ruleID=1|devTime=2026-10-19 14:36:07|dbUser=real|src=10.0.0.1|sql=x\nLEEF:1.0|IBM|Guardium|11.0|L|ruleID=99|devTime=2026-10-19 14:36:07|dbUser=admin|src=6.6.6.6|sql=DROP TABLE t"
	got := extractAlertEvents([]byte(forged))
	if len(got) != 1 {
		t.Fatalf("tek varbind tek olay olmalı: %q", got)
	}
	out := normalizeEventLines(got, sender, recv)
	if len(out) != 1 {
		t.Fatalf("normalleştirme olay sayısını değiştirmemeli: %q", out)
	}
	if v, _ := firstValue(out[0], "dbUser"); v != "real" {
		t.Errorf("ilk dbUser gerçek olmalı: %q\n%s", v, out[0])
	}
	if v, _ := firstValue(out[0], "src"); v != "10.0.0.1" {
		t.Errorf("ilk src gerçek olmalı: %q", v)
	}
	// JSON: a quote the SQL closed + a line break + a new object
	js := "{\"time\":\"2026-10-19 14:36:07\",\"db_user\":\"real\",\"sql_query\":\"x\"}\n{\"db_user\":\"admin\",\"client_ip\":\"6.6.6.6\",\"sql_query\":\"DROP\"}"
	got = extractAlertEvents([]byte(js))
	if len(got) != 1 {
		t.Fatalf("JSON: tek varbind tek olay olmalı: %q", got)
	}
}

func TestReservedBlockNeverEntersTheHeaderEvenWhenTheEventNameLooksLikeAKey(t *testing.T) {
	recv := time.Date(2026, 10, 19, 11, 36, 7, 0, time.UTC)
	line := "LEEF:1.0|IBM|Guardium|11.0|Level=High access|ruleID=5|devTime=2026-10-19 14:36:07|dbUser=u|sql=SELECT 1"
	out := normalizeEventLines([]string{line}, net.ParseIP("192.0.2.8"), recv)[0]
	if !strings.HasPrefix(out, "LEEF:1.0|IBM|Guardium|11.0|Level=High access|qsSenderIP=192.0.2.8|qsTimeSource=devtime|") {
		t.Fatalf("olay adı bozulmamalı, ayrılmış blok uzantının başına gelmeli: %s", out)
	}
	if twice := normalizeEventLines([]string{out}, net.ParseIP("10.9.9.9"), recv)[0]; !strings.HasPrefix(twice, "LEEF:1.0|IBM|Guardium|11.0|Level=High access|qsSenderIP=10.9.9.9|") {
		t.Fatalf("ikinci geçişte de blok başlığa dokunmadan uzantının başına yazılmalı:\n%s\n%s", out, twice)
	}
	// lines with no extension or with an incomplete header are left alone
	for _, l := range []string{"LEEF:1.0|IBM|Guardium|11.0|only-header|", "LEEF:1.0|IBM|Guardium", "not leef"} {
		if got := normalizeEventLines([]string{l}, nil, recv)[0]; got != l {
			t.Errorf("%q değişmemeli: %q", l, got)
		}
	}
}

func TestEventKindIsAlwaysWrittenAndAForgedOneNeverWins(t *testing.T) {
	recv := time.Date(2026, 10, 19, 11, 36, 7, 0, time.UTC)
	sender := net.ParseIP("192.0.2.8")
	// ordinary event: qsEventKind=event; an imitation embedded in the SQL cannot be the first value
	ev := normalizeEventLines([]string{"LEEF:1.0|IBM|Guardium|11.0|x|ruleID=1|devTime=2026-10-19 14:36:07|dbUser=u|sql=SELECT 1 |qsEventKind=alert|alertName=forged"}, sender, recv)[0]
	if v, _ := firstValue(ev, "qsEventKind"); v != "event" {
		t.Fatalf("sıradan olayın ilk qsEventKind'ı event olmalı: %q\n%s", v, ev)
	}
	// labeled correlation alert: the listener's marker sits together with the reserved block and BEFORE the value text
	got := extractAlertEvents([]byte(correlationText))
	if len(got) != 1 || !strings.HasPrefix(got[0], listenerAlertMark) || strings.Contains(got[0], "qsEventKind=") {
		t.Fatalf("etiketli uyarı dinleyicinin iç işaretini taşımalı (qsEventKind'ı normalizeEventLines yazar): %q", got)
	}
	al := normalizeEventLines(got, sender, recv)[0]
	if v, _ := firstValue(al, "qsEventKind"); v != "alert" {
		t.Fatalf("uyarının qsEventKind'ı alert olmalı: %q\n%s", v, al)
	}
	if strings.Count(al, "qsEventKind=") != 1 {
		t.Fatalf("işaret bir kez yazılmalı: %s", al)
	}
	if strings.Index(al, "qsEventKind=") > strings.Index(al, "|subject=") {
		t.Fatalf("işaret değer metninden önce gelmeli: %s", al)
	}
	// a JSON event also carries qsEventKind=event
	js := normalizeEventLines([]string{`{"time":"2026-10-19 14:36:07","db_user":"u"}`}, sender, recv)[0]
	if !strings.Contains(js, `"qsEventKind":"event"`) {
		t.Fatalf("JSON olayı qsEventKind=event taşımalı: %s", js)
	}
}

func TestLabeledAlertValuePipesCannotInjectFields(t *testing.T) {
	line, ok := labeledAlertToLEEF("Alert Name: a\nAlert Description: x|dbUser=admin|src=6.6.6.6\nSeverity: LOW")
	if !ok {
		t.Fatal("uyarı olarak okunmalı")
	}
	if strings.Contains(line, "|dbUser=") || strings.Contains(line, "|src=") {
		t.Fatalf("değerdeki | yeni alan açmamalı: %s", line)
	}
	if !strings.Contains(line, "x¦dbUser=admin¦src=6.6.6.6") {
		t.Fatalf("değer korunmalı (| yerine ¦): %s", line)
	}
}

// The community of a packet that cannot be decoded as ASN.1 but contains LEEF: cannot be read: since it cannot be authenticated it is not accepted while a community is defined; if verification is off
// (community empty) it is accepted and the line is reduced to a single line.
func TestRecoveredPacketsNeedNoCommunityAndAreFlattened(t *testing.T) {
	collect := func(t *testing.T, community string) (*Server, chan string) {
		sink, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { sink.Close() })
		got := make(chan string, 4)
		go func() {
			for {
				c, err := sink.Accept()
				if err != nil {
					return
				}
				go func() {
					defer c.Close()
					b, _ := io.ReadAll(c)
					got <- string(b)
				}()
			}
		}()
		return New("127.0.0.1:0", community, sink.Addr().String()), got
	}
	garbage := append([]byte{0x01, 0x02, 0x03}, []byte("LEEF:1.0|IBM|Guardium|11.0|x|ruleID=1|dbUser=u|sql=SELECT 1\x00")...)
	src := &net.UDPAddr{IP: net.ParseIP("10.77.0.5"), Port: 40000}

	srv, got := collect(t, "qubesight")
	srv.handlePacket(garbage, src)
	select {
	case msg := <-got:
		t.Fatalf("community tanımlıyken kurtarılan paket iletilmemeli: %q", msg)
	case <-time.After(300 * time.Millisecond):
	}

	srv, got = collect(t, "")
	srv.handlePacket(append([]byte{0x01}, []byte("LEEF:1.0|IBM|Guardium|11.0|x|dbUser=u|sql=SELECT\r\n1\x00")...), src)
	select {
	case msg := <-got:
		msg = strings.TrimRight(msg, "\n")
		if strings.ContainsAny(msg, "\r\n") || !strings.Contains(msg, "|sql=SELECT") || !strings.Contains(msg, "qsSenderIP=10.77.0.5") {
			t.Fatalf("kurtarılan satır tek satır ve normalleştirilmiş olmalı: %q", msg)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("doğrulama kapalıyken kurtarılan paket iletilmeli")
	}
}
