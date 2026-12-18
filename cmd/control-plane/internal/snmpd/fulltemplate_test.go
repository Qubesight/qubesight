// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package snmpd

import (
	"bufio"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/guardiumtpl"
)

// The documented FULL LEEF template (internal/guardiumtpl; docs/GUARDIUM_LIVE.md) passes through the listener unaltered: a single event, the original line preserved exactly, the reserved keys at the start and correct,
// the value of every Guardium variable is the FIRST (and only) value of its own key, the SQL stays at the end. The template is ~1.7 KB: BER long length encoding and a single UDP datagram are also tested.

// assertEveryVariableIntact checks that in the event line the value of every variable stays intact as the first value of its own key and that no key is repeated.
func assertEveryVariableIntact(t *testing.T, got string, ctx guardiumtpl.Ctx, delayed bool) {
	t.Helper()
	seen := map[string]int{}
	for _, m := range leefKeyAt.FindAllStringSubmatch(got, -1) {
		seen[strings.ToLower(strings.ReplaceAll(m[1], "_", ""))]++
	}
	for k, n := range seen {
		if n != 1 {
			t.Errorf("anahtar %q %d kez geçiyor (yinelenen anahtar olayı işaretletir)", k, n)
		}
	}
	for _, v := range guardiumtpl.Vars {
		if v.Delayed && !delayed {
			if _, ok := firstValue(got, v.Key); ok {
				t.Errorf("gecikmesiz şablonda %s olmamalı", v.Key)
			}
			continue
		}
		val, ok := firstValue(got, v.Key)
		if !ok {
			t.Errorf("anahtar %s (%%%%%s) olayda yok", v.Key, v.Name)
			continue
		}
		if want := guardiumtpl.Sample(v.Name, ctx); val != want {
			t.Errorf("%s değeri bozuldu: %q (beklenen %q)", v.Key, val, want)
		}
	}
	if !strings.HasSuffix(got, "|sql="+guardiumtpl.Sample("SQLString", ctx)) {
		t.Errorf("SQL en sonda olmalı: …%s", got[len(got)-100:])
	}
}

func TestTheFullGuardiumTemplateSurvivesTheListenerIntact(t *testing.T) {
	now := time.Date(2026, 10, 19, 22, 10, 5, 0, time.UTC) // the unit's local wall clock (no time zone): UTC+3
	ctx := guardiumtpl.Ctx{Now: now, Marker: "qs_full_template"}
	recv := now.Add(-3 * time.Hour).Add(2 * time.Second)
	for _, delayed := range []bool{false, true} {
		line, err := guardiumtpl.Instantiate(guardiumtpl.Template(delayed), ctx)
		if err != nil {
			t.Fatal(err)
		}
		events := extractAlertEvents([]byte(line))
		if len(events) != 1 {
			t.Fatalf("tek olay bekleniyordu (gecikmeli=%v): %d", delayed, len(events))
		}
		out := normalizeEventLines(events, net.ParseIP("192.0.2.8"), recv)
		if len(out) != 1 {
			t.Fatalf("normalize tek satır döndürmeli: %d", len(out))
		}
		got := out[0]
		if withoutReservedBlock(got) != line {
			t.Fatalf("özgün satır ayrılmış blok çıkarılınca birebir aynı olmalı:\n%s\n%s", withoutReservedBlock(got), line)
		}
		for key, want := range map[string]string{"qsSenderIP": "192.0.2.8", "qsTimeSource": "devtime", "qsTimeUtc": "2026-10-19 19:10:05", "qsTimeOffsetMin": "180", "qsEventKind": "event"} {
			if v, ok := firstValue(got, key); !ok || v != want {
				t.Errorf("%s = %q, beklenen %q", key, v, want)
			}
		}
		assertEveryVariableIntact(t, withoutReservedBlock(got), ctx, delayed)
	}
}

func TestTheFullGuardiumTemplateTravelsOverUDPIntact(t *testing.T) {
	sink, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer sink.Close()
	received := make(chan string, 2)
	go func() {
		c, err := sink.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(5 * time.Second))
		line, _ := bufio.NewReader(c).ReadString('\n')
		received <- strings.TrimRight(line, "\n")
	}()
	srv := New("127.0.0.1:0", "qubesight", sink.Addr().String())
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	defer srv.Stop()
	udpAddr, err := net.ResolveUDPAddr("udp", srv.conn.LocalAddr().String())
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.DialUDP("udp", nil, udpAddr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	ctx := guardiumtpl.Ctx{Now: time.Now().UTC(), Marker: "qs_full_template"} // devTime = now (UTC-labeled): offset 0, source devtime
	line, err := guardiumtpl.Instantiate(guardiumtpl.Template(true), ctx)
	if err != nil {
		t.Fatal(err)
	}
	pkt := EncodeV2CTrap("qubesight", map[string]string{"1.3.6.1.4.1.9999.1.1": line})
	// The packet is large enough to test BER long length encoding (0x82); it also exceeds the 1472-byte UDP payload of an Ethernet path: IP fragments (the documentation states this limit).
	if len(pkt) < 1200 {
		t.Fatalf("paket uzun uzunluk kodlamasını sınamak için yeterince büyük olmalı: %d bayt", len(pkt))
	}
	if _, err := conn.Write(pkt); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-received:
		if withoutReservedBlock(got) != line {
			t.Fatalf("Vector'e giden satır özgün satırdan farklı:\n%s\n%s", withoutReservedBlock(got), line)
		}
		if v, _ := firstValue(got, "qsTimeSource"); v != "devtime" {
			t.Errorf("qsTimeSource = %q", v)
		}
		assertEveryVariableIntact(t, withoutReservedBlock(got), ctx, true)
	case <-time.After(6 * time.Second):
		t.Fatal("tam şablon Vector tarafına iletilmedi")
	}
}
