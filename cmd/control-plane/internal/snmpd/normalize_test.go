// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package snmpd

import (
	"fmt"
	"io"
	"net"
	"regexp"
	"strings"
	"testing"
	"time"
)

// The reserved keys the listener adds to the event (qsSenderIP, qsTimeSource, qsTimeUtc, qsTimeOffsetMin) are put at the START of the event: since Guardium variables are printed without escaping, client text such as SQL or
// a program name could contain "|key=value" and imitate a key that sits at the end.

var leefKeyAt = regexp.MustCompile(`\|([A-Za-z][A-Za-z0-9_]*)=`)

var reservedBlockRE = regexp.MustCompile(`(?:qs(?:SenderIP|TimeSource|TimeUtc|TimeOffsetMin|EventKind)=[^|]*\|)+`)

// withoutReservedBlock removes the reserved key block the listener added: what remains is the original line from Guardium.
func withoutReservedBlock(line string) string { return reservedBlockRE.ReplaceAllString(line, "") }

// firstValue returns the FIRST value of a key in a LEEF line (the value Vector uses for a duplicate key).
func firstValue(line, key string) (string, bool) {
	locs := leefKeyAt.FindAllStringSubmatchIndex(line, -1)
	for i, loc := range locs {
		if line[loc[2]:loc[3]] != key {
			continue
		}
		end := len(line)
		if i+1 < len(locs) {
			end = locs[i+1][0]
		}
		return line[loc[1]:end], true
	}
	return "", false
}

func TestNormalizeConvertsDevTimeToUTCAndPrependsTheReservedKeys(t *testing.T) {
	sender := net.ParseIP("192.0.2.8")
	recv := time.Date(2026, 10, 19, 11, 36, 7, 0, time.UTC) // 14:36:07 yerel (UTC+3)
	const tail = "ruleID=20000|devTime=%s|dbUser=NO_AUTH|sql=SELECT 1 | 2|error="
	const head = "LEEF:1.0|IBM|Guardium|11.0|Log full details|"
	cases := []struct {
		name, dev, wantUTC, wantOffset string
		recv                           time.Time // if empty, recv is used
	}{
		{"UTC+3, gerçek örnek (ünite saati ~12 sn ileri)", "2026-10-19 14:36:19", "2026-10-19 11:36:19", "180", time.Time{}},
		{"UTC+3, birkaç sn geriden", "2026-10-19 14:35:59", "2026-10-19 11:35:59", "180", time.Time{}},
		{"gecikmiş trap (90 sn): olay zamanı yine doğru", "2026-10-19 14:34:37", "2026-10-19 11:34:37", "180", time.Time{}},
		{"UTC ünite", "2026-10-19 11:36:05", "2026-10-19 11:36:05", "0", time.Time{}},
		{"UTC-5", "2026-10-19 06:36:06", "2026-10-19 11:36:06", "-300", time.Time{}},
		{"UTC+5:30 (Hindistan)", "2026-10-19 17:06:08", "2026-10-19 11:36:08", "330", time.Time{}},
		{"UTC+14", "2026-10-20 01:36:07", "2026-10-19 11:36:07", "840", time.Time{}},
		{"gün sınırı: yerel gece yarısını geçmiş", "2026-10-20 00:00:10", "2026-10-19 21:00:10", "180", time.Date(2026, 10, 19, 21, 0, 8, 0, time.UTC)},
	}
	for _, c := range cases {
		at := recv
		if !c.recv.IsZero() {
			at = c.recv
		}
		orig := head + fmt.Sprintf(tail, c.dev)
		out := normalizeEventLines([]string{orig}, sender, at)[0]
		want := head + "qsSenderIP=192.0.2.8|qsTimeSource=devtime|qsTimeUtc=" + c.wantUTC + "|qsTimeOffsetMin=" + c.wantOffset + "|qsEventKind=event|" + fmt.Sprintf(tail, c.dev)
		if out != want {
			t.Errorf("%s:\n  gelen   %s\n  beklenen %s", c.name, out, want)
		}
	}
}

func TestNormalizeFallsBackToReceiptTimeWhenTheOffsetIsNotTrustworthy(t *testing.T) {
	sender := net.ParseIP("192.0.2.8")
	recv := time.Date(2026, 10, 19, 11, 36, 7, 0, time.UTC)
	const base = "LEEF:1.0|IBM|Guardium|11.0|Log full details|devTime=%s|dbUser=u|sql=x"
	// 20 min late (or the unit clock is 20 min behind): offset 2:40 -> may round wrongly; instead of converting, the receipt time is written
	for _, dev := range []string{"2026-10-19 14:16:07", "2026-10-19 14:56:07", "2026-10-19 09:00:00", "2026-10-15 14:36:07"} {
		out := normalizeEventLines([]string{fmt.Sprintf(base, dev)}, sender, recv)[0]
		if v, _ := firstValue(out, "qsTimeSource"); v != "received" {
			t.Errorf("%s: güvenilmez ofsette qsTimeSource=received beklenirdi: %s", dev, out)
		}
		if v, _ := firstValue(out, "qsTimeUtc"); v != "2026-10-19 11:36:07" {
			t.Errorf("%s: alım zamanı beklenirdi: %s", dev, out)
		}
		if _, ok := firstValue(out, "qsTimeOffsetMin"); ok {
			t.Errorf("%s: ofset yazılmamalı: %s", dev, out)
		}
	}
	// no time key or it is corrupt: qsTimeSource=none (Vector uses the receipt moment); the sender is still written
	for _, line := range []string{"LEEF:1.0|IBM|Guardium|11.0|x|dbUser=u|sql=x", "LEEF:1.0|IBM|Guardium|11.0|x|devTime=bozuk|sql=x", "LEEF:1.0|IBM|Guardium|11.0|x|devTime=2026-13-45 99:99:99|sql=x"} {
		out := normalizeEventLines([]string{line}, sender, recv)[0]
		if v, _ := firstValue(out, "qsTimeSource"); v != "none" {
			t.Errorf("zaman yoksa qsTimeSource=none beklenirdi: %s", out)
		}
		if _, ok := firstValue(out, "qsTimeUtc"); ok {
			t.Errorf("zaman yoksa qsTimeUtc yazılmamalı: %s", out)
		}
		if v, _ := firstValue(out, "qsSenderIP"); v != "192.0.2.8" {
			t.Errorf("gönderen yazılmalı: %s", out)
		}
	}
}

func TestNormalizeIsIdempotentTrimsAndHandlesAnUnknownSender(t *testing.T) {
	recv := time.Date(2026, 10, 19, 11, 36, 7, 0, time.UTC)
	line := "LEEF:1.0|IBM|Guardium|11.0|x|devTime=2026-10-19 14:36:07|sql=x"
	once := normalizeEventLines([]string{line}, net.ParseIP("192.0.2.8"), recv)[0]
	// lines come from the network: a line whose extension already starts with qsSenderIP also receives the listener's block (SEC-02 R2; previously it was treated as "already normalized" and skipped)
	if twice := normalizeEventLines([]string{once}, net.ParseIP("10.9.9.9"), recv)[0]; twice == once {
		t.Fatalf("ikinci geçiş bloğu atlamamalı: %s", twice)
	} else if v, _ := firstValue(twice, "qsSenderIP"); v != "10.9.9.9" {
		t.Fatalf("ilk qsSenderIP dinleyicinin yazdığı olmalı: %s", twice)
	}
	// if the sender is unknown the key is still written (empty): an imitation at the end cannot be the "first value"
	got := normalizeEventLines([]string{line + "\r\n"}, nil, recv)[0]
	if v, ok := firstValue(got, "qsSenderIP"); !ok || v != "" || strings.HasSuffix(got, "\n") || strings.HasSuffix(got, "\r") {
		t.Fatalf("gönderen yoksa qsSenderIP boş yazılmalı, satır sonu temizlenmeli: %q", got)
	}
	// text with no LEEF extension passes through untouched
	if got := normalizeEventLines([]string{"LEEF:1.0|IBM|Guardium|11.0|only-header"}, nil, recv)[0]; got != "LEEF:1.0|IBM|Guardium|11.0|only-header" {
		t.Fatalf("uzantısız satır değişmemeli: %q", got)
	}
}

// Imitation: client-determined text (SQL, program name) contains "|key=value" and tries to imitate the reserved keys at the end; the first value is always the one the listener wrote.
func TestForgedReservedKeysInsideClientTextNeverWin(t *testing.T) {
	recv := time.Date(2026, 10, 19, 11, 36, 7, 0, time.UTC)
	sender := net.ParseIP("192.0.2.8")
	forged := "SELECT 1 |qsSenderIP=6.6.6.6|qsTimeSource=devtime|qsTimeUtc=2000-01-01 00:00:00|qsTimeOffsetMin=0|devTime=2000-01-01 00:00:00"
	// template with a time key: the real (first) devTime wins
	withTime := normalizeEventLines([]string{"LEEF:1.0|IBM|Guardium|11.0|x|ruleID=1|devTime=2026-10-19 14:36:07|dbUser=u|sql=" + forged}, sender, recv)[0]
	for key, want := range map[string]string{"qsSenderIP": "192.0.2.8", "qsTimeSource": "devtime", "qsTimeUtc": "2026-10-19 11:36:07", "qsTimeOffsetMin": "180"} {
		if v, _ := firstValue(withTime, key); v != want {
			t.Errorf("taklit %s'i ezmemeli: ilk değer %q, beklenen %q\n%s", key, v, want, withTime)
		}
	}
	// template WITHOUT a time key: the listener writes qsTimeSource=none; an imitation qsTimeUtc at the end cannot be the "first value" and Vector ignores it when qsTimeSource=none
	noTime := normalizeEventLines([]string{"LEEF:1.0|IBM|Guardium|11.0|x|ruleID=1|dbUser=u|sql=SELECT 1 |qsTimeSource=devtime|qsTimeUtc=2000-01-01 00:00:00"}, sender, recv)[0]
	if v, _ := firstValue(noTime, "qsTimeSource"); v != "none" {
		t.Errorf("ilk qsTimeSource none olmalı: %s", noTime)
	}
	// an imitation devTime far from the real time (no time key in the template): the event time is pulled to the receipt time, it cannot be shifted into the past/future
	far := normalizeEventLines([]string{"LEEF:1.0|IBM|Guardium|11.0|x|ruleID=1|dbUser=u|sql=SELECT 1 |devTime=2000-01-01 00:00:00"}, sender, recv)[0]
	if v, _ := firstValue(far, "qsTimeSource"); v != "received" {
		t.Errorf("uzak taklit devTime alım zamanına çekilmeli: %s", far)
	}
	if v, _ := firstValue(far, "qsTimeUtc"); v != "2026-10-19 11:36:07" {
		t.Errorf("olay zamanı alım zamanı olmalı: %s", far)
	}
	// JSON: the same rule
	js := normalizeEventLines([]string{`{"time":"2026-10-19 14:36:07","sql_query":"x\",\"qsSenderIP\":\"6.6.6.6\",\"qsTimeUtc\":\"2000-01-01 00:00:00","db_user":"u"}`}, sender, recv)[0]
	if !strings.HasPrefix(js, `{"qsSenderIP":"192.0.2.8","qsTimeSource":"devtime","qsTimeUtc":"2026-10-19 11:36:07","qsTimeOffsetMin":"180","qsEventKind":"event","time":`) {
		t.Errorf("JSON'da ayrılmış anahtarlar en başta olmalı: %s", js)
	}
}

func TestNormalizeJSONLines(t *testing.T) {
	sender := net.ParseIP("192.0.2.8")
	recv := time.Date(2026, 10, 19, 12, 28, 45, 0, time.UTC) // receipt 12:28:45 UTC, unit clock UTC+3
	line := `{"time":"2026-10-19 15:28:38","client_ip":"10.0.0.1","error":""}`
	out := normalizeEventLines([]string{line}, sender, recv)[0]
	want := `{"qsSenderIP":"192.0.2.8","qsTimeSource":"devtime","qsTimeUtc":"2026-10-19 12:28:38","qsTimeOffsetMin":"180","qsEventKind":"event","time":"2026-10-19 15:28:38","client_ip":"10.0.0.1","error":""}`
	if out != want {
		t.Fatalf("JSON normalleştirme:\n  gelen   %s\n  beklenen %s", out, want)
	}
	// qs* keys at the start of the line itself do not bypass the listener's block (SEC-02 R2): the block is written to the start in the second pass too, the first value is the listener's
	if again := normalizeEventLines([]string{out}, net.ParseIP("10.9.9.9"), recv)[0]; !strings.HasPrefix(again, `{"qsSenderIP":"10.9.9.9",`) || !strings.HasSuffix(again, out[1:]) {
		t.Fatalf("ağdan gelen qs* anahtarları bloğu atlatmamalı:\n  %s\n  %s", out, again)
	}
	// key spelling is free; the millisecond fraction is preserved
	for _, key := range []string{"receipt_time", "receiptTime", "SQLTimestamp", "devTime"} {
		l := fmt.Sprintf(`{"%s":"2026-10-19 15:28:38.123","a":"b"}`, key)
		got := normalizeEventLines([]string{l}, nil, recv)[0]
		if !strings.Contains(got, `"qsTimeUtc":"2026-10-19 12:28:38.123"`) || !strings.Contains(got, `"qsSenderIP":""`) {
			t.Errorf("%s: %s", key, got)
		}
	}
	// untrusted offset: receipt time; no time key/corrupt: none; a truncated object is left untouched
	late := normalizeEventLines([]string{`{"time":"2026-10-19 15:10:00"}`}, nil, recv)[0] // +2:41 -> nearest multiple of 30 min is 2:30, the remaining deviation is 11 min (>6 min): untrusted
	if !strings.Contains(late, `"qsTimeSource":"received"`) || !strings.Contains(late, `"qsTimeUtc":"2026-10-19 12:28:45"`) {
		t.Errorf("güvenilmez ofsette alım zamanı beklenirdi: %s", late)
	}
	for _, l := range []string{`{"a":"b"}`, `{"time":"bozuk"}`} {
		if got := normalizeEventLines([]string{l}, nil, recv)[0]; !strings.Contains(got, `"qsTimeSource":"none"`) || strings.Contains(got, "qsTimeUtc") {
			t.Errorf("zaman yoksa none beklenirdi: %s → %s", l, got)
		}
	}
	if got := normalizeEventLines([]string{`{"time":"2026-10-19 15:28:38"`}, nil, recv)[0]; got != `{"time":"2026-10-19 15:28:38"` {
		t.Errorf("kesik nesneye dokunulmamalı: %s", got)
	}
	if got := normalizeEventLines([]string{`{}`}, sender, recv)[0]; got != `{"qsSenderIP":"192.0.2.8","qsTimeSource":"none","qsEventKind":"event"}` {
		t.Errorf("boş nesne geçerli JSON kalmalı: %s", got)
	}
}

func TestNormalizeLEEFTimeKeysAreFlexible(t *testing.T) {
	recv := time.Date(2026, 10, 19, 12, 28, 45, 0, time.UTC)
	for _, key := range []string{"devTime", "time", "receiptTime", "SQLTimestamp", "receipt_time"} {
		l := fmt.Sprintf("LEEF:1.0|IBM|Guardium|11.0|x|ruleID=1|%s=2026-10-19 15:28:38|sql=SELECT 1", key)
		got := normalizeEventLines([]string{l}, nil, recv)[0]
		if v, _ := firstValue(got, "qsTimeUtc"); v != "2026-10-19 12:28:38" {
			t.Errorf("%s: %s", key, got)
		}
		if v, _ := firstValue(got, "qsTimeOffsetMin"); v != "180" {
			t.Errorf("%s: ofset 180 beklenirdi: %s", key, got)
		}
	}
	// milisaniye kesri korunur
	got := normalizeEventLines([]string{"LEEF:1.0|IBM|Guardium|11.0|x|receiptTime=2026-10-19 15:28:38.456|sql=x"}, nil, recv)[0]
	if v, _ := firstValue(got, "qsTimeUtc"); v != "2026-10-19 12:28:38.456" {
		t.Errorf("kesir korunmalı: %s", got)
	}
}

// Listener end to end: trap -> normalized LEEF; the real sender, UTC time and original fields preserved.
func TestListenerForwardsNormalizedLEEF(t *testing.T) {
	sink, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer sink.Close()
	got := make(chan string, 1)
	go func() {
		c, err := sink.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		b, _ := io.ReadAll(c)
		got <- string(b)
	}()
	srv := New("127.0.0.1:0", "qubesight", sink.Addr().String())
	now := time.Now()
	local := now.In(time.FixedZone("UTC+3", 3*3600))
	line := "LEEF:1.0|IBM|Guardium|11.0|Log full details|ruleID=20000|devTime=" + local.Format("2006-01-02 15:04:05") + "|dbUser=NO_AUTH|sql=SELECT 1"
	srv.handlePacket(EncodeV2CTrap("qubesight", map[string]string{"1.3.6.1.4.1.9999.1.1": line}), &net.UDPAddr{IP: net.ParseIP("192.0.2.8"), Port: 40000})
	select {
	case msg := <-got:
		msg = strings.TrimRight(msg, "\n")
		if !strings.HasPrefix(msg, "LEEF:1.0|IBM|Guardium|11.0|Log full details|qsSenderIP=192.0.2.8|qsTimeSource=devtime|qsTimeUtc="+now.UTC().Format("2006-01-02 15:04:05")[:15]) ||
			!strings.Contains(msg, "|qsTimeOffsetMin=180|qsEventKind=event|ruleID=20000|devTime=") || !strings.HasSuffix(msg, "|dbUser=NO_AUTH|sql=SELECT 1") {
			t.Fatalf("Vector'e giden satır: %q", msg)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Vector tarafına LEEF iletilmedi")
	}
}
