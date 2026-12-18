// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package snmpd

import (
	"fmt"
	"net"
	"strings"
	"testing"
	"time"
)

const sampleLEEF = "LEEF:1.0|IBM|Guardium|11.5|policy-violation|devTime=2026-09-10 10:00:00|src=10.0.0.9|dbUser=ERP|sql=SELECT * FROM cards"

func TestParseV2CTrap(t *testing.T) {
	pkt := EncodeV2CTrap("qubesight", map[string]string{
		"1.3.6.1.4.1.9999.1.1": sampleLEEF,
		"1.3.6.1.4.1.9999.1.2": "some other string",
	})
	community, leef, err := ParseTrap(pkt)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if community != "qubesight" {
		t.Errorf("community=%q", community)
	}
	if len(leef) != 1 || leef[0] != sampleLEEF {
		t.Errorf("leef=%v", leef)
	}
}

func TestParseTrapRejectsV3AndGarbage(t *testing.T) {
	if _, _, err := ParseTrap([]byte("not-snmp-at-all")); err == nil {
		t.Error("çöp paket kabul edildi")
	}
	// a v3 (version=2) message must be rejected
	v3 := encodeTLV(tagSequence, concat(
		encodeTLV(tagInteger, encodeIntContent(3)),
		encodeTLV(tagOctetString, []byte("x")),
		encodeTLV(tagSNMPv2Trap, encodeTLV(tagSequence, nil)),
	))
	if _, _, err := ParseTrap(v3); err == nil {
		t.Error("v3 kabul edildi")
	}
}

func TestServerEndToEndUDP(t *testing.T) {
	sink, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	received := make(chan string, 4)
	go func() {
		c, err := sink.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		buf := make([]byte, 8192)
		_ = c.SetDeadline(time.Now().Add(3 * time.Second))
		n, _ := c.Read(buf)
		received <- string(buf[:n])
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
	pkt := EncodeV2CTrap("qubesight", map[string]string{
		"1.3.6.1.4.1.9999.1.1": sampleLEEF,
	})
	if _, err := conn.Write(pkt); err != nil {
		t.Fatal(err)
	}

	select {
	case got := <-received:
		if !strings.Contains(withoutReservedBlock(got), sampleLEEF) {
			t.Fatalf("vector'e giden: %q", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("vector tarafına LEEF iletilmedi")
	}

	// check the total statistics (it may have been processed asynchronously)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if srv.Stats()["leef_forwarded"].(uint64) >= 1 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("stats güncellenmedi: %v", srv.Stats())
}

func TestLongTLVLength(t *testing.T) {
	// a 300-byte OCTET STRING -> the length must be encoded with 0x82
	long := strings.Repeat("A", 300)
	pkt := EncodeV2CTrap("c", map[string]string{"1.3.6.1.4.1.9999.1.1": long})
	_, leef, err := ParseTrap(pkt)
	if err != nil {
		t.Fatalf("uzun TLV parse: %v", err)
	}
	if len(leef) != 0 {
		t.Errorf("LEEF beklenmiyordu: %v", leef)
	}
	_ = fmt.Sprint(long)
}

func TestRawPacketRingBuffer(t *testing.T) {
	srv := New("127.0.0.1:0", "qubesight", "127.0.0.1:9999")
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	defer srv.Stop()

	// 1. Send a deliberately corrupt packet
	garbage := []byte("not-snmp-garbage-payload-test")
	conn, err := net.Dial("udp", srv.conn.LocalAddr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.Write(garbage)

	// 2. Send a valid LEEF packet
	pkt := EncodeV2CTrap("qubesight", map[string]string{"1.3.6.1.4.1.9999.1.1": sampleLEEF})
	conn.Write(pkt)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		raws := srv.GetRawPackets(10)
		if len(raws) >= 2 {
			// UDP processes two datagrams in separate goroutines: the arrival/processing order can change under load (it was rarely seen
			// in reverse order at the 2.0.135 gate). The order is not guaranteed; both packets must be in the buffer and their states must be correct.
			var good, bad *RawPacketEntry
			for i := range raws {
				switch raws[i].Status {
				case "bad_packet":
					bad = &raws[i]
				case "forward_error", "leef_forwarded":
					good = &raws[i]
				}
			}
			if good == nil || bad == nil {
				t.Errorf("iki paket de beklenen durumda olmalı (LEEF + bad_packet): %v", raws)
				return
			}
			if !strings.Contains(bad.RawASCII, "not-snmp-garbage") {
				t.Errorf("raw ASCII içeriği eksik: %s", bad.RawASCII)
			}
			if len(bad.HexDump) == 0 {
				t.Errorf("hex dump boş")
			}
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("raw paketler arabelleğe alınamadı: %v", srv.GetRawPackets(10))
}

// Packets coming from the network (other than 127.0.0.1) are counted separately: the self-test trap is not proof that "Guardium reaches QubeSight".
func TestExternalPacketsAreCountedSeparatelyFromTheSelfTest(t *testing.T) {
	srv := New("127.0.0.1:0", "qubesight", "127.0.0.1:9") // forwarding target closed: only the counters are tested
	pkt := EncodeV2CTrap("qubesight", map[string]string{"1.3.6.1.4.1.9999.1.1": sampleLEEF})

	srv.handlePacket(pkt, &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 40000}) // test trap: local
	st := srv.Stats()
	if st["traps_total"].(uint64) != 1 || st["external_packets_total"].(uint64) != 0 || st["last_external_at"].(string) != "" || st["last_external_source"].(string) != "" {
		t.Fatalf("yerel paket dış sayılmamalı: %v", st)
	}

	srv.handlePacket(pkt, &net.UDPAddr{IP: net.ParseIP("192.0.2.7"), Port: 40001}) // Guardium CM
	srv.handlePacket([]byte("junk-from-the-network"), &net.UDPAddr{IP: net.ParseIP("192.0.2.8"), Port: 40002})
	srv.handlePacket(nil, &net.UDPAddr{IP: net.ParseIP("10.89.0.91"), Port: 40003}) // a 0-byte connection probe is not counted
	st = srv.Stats()
	if st["external_packets_total"].(uint64) != 2 || st["last_external_source"].(string) != "192.0.2.8" || st["last_external_at"].(string) == "" {
		t.Fatalf("dış paketler (geçerli ve bozuk) sayılmalı, prob sayılmamalı: %v", st)
	}
	if st["traps_total"].(uint64) != 2 || st["bad_packets"].(uint64) != 1 {
		t.Fatalf("diğer sayaçlar: %v", st)
	}
}

func TestIsExternalSource(t *testing.T) {
	for addr, want := range map[string]bool{"127.0.0.1": false, "::1": false, "0.0.0.0": false, "192.0.2.7": true, "10.89.0.5": true, "2001:db8::1": true} {
		if got := isExternalSource(&net.UDPAddr{IP: net.ParseIP(addr)}); got != want {
			t.Errorf("%s: %v, beklenen %v", addr, got, want)
		}
	}
	if isExternalSource(nil) || isExternalSource(&net.UDPAddr{}) {
		t.Error("kaynaksız paket dış sayılmamalı")
	}
}
