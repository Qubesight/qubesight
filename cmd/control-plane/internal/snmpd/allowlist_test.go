// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package snmpd

import (
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/ingestallow"
)

// tcpSink is a TCP listener that stands in for Vector and writes the content of every connection to a channel.
func tcpSink(t *testing.T) (string, chan string) {
	t.Helper()
	sink, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sink.Close() })
	got := make(chan string, 8)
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
	return sink.Addr().String(), got
}

// When the allow list is "enforce" a trap from a source not in the list is not forwarded (even if the community is correct); it is counted as source_not_allowed, shown in the raw packet
// view and in the source counters. A source in the list and the local loop are accepted; lines going to Vector are prefixed with the internal forwarding token.
func TestSNMPRejectsSourcesOutsideTheAllowlist(t *testing.T) {
	addr, got := tcpSink(t)
	srv := New("127.0.0.1:0", "qubesight", addr)
	rec := ingestallow.NewSeenRecorder("test")
	srv.SetSeenRecorder(rec)
	tok := strings.Repeat("ab", 32)
	srv.SetForwardToken(tok)
	srv.SetSourceAllowlist(ingestallow.Setting{Mode: ingestallow.ModeEnforce, Entries: []ingestallow.Entry{{CIDR: "192.0.2.0/24"}}})
	pkt := EncodeV2CTrap("qubesight", map[string]string{"1.3.6.1.4.1.9999.1.1": sampleLEEF})

	outsider := &net.UDPAddr{IP: net.ParseIP("10.77.0.9"), Port: 40000}
	srv.handlePacket(pkt, outsider)
	srv.handlePacket(nil, outsider) // an empty connection probe is rejected too
	select {
	case msg := <-got:
		t.Fatalf("listede olmayan kaynağın trap'i iletilmemeli: %q", msg)
	case <-time.After(300 * time.Millisecond):
	}
	st := srv.Stats()
	if st["source_rejected"].(uint64) != 2 || st["last_rejected_source"] != "10.77.0.9" || st["allowlist_mode"] != "enforce" || st["allowlist_entries"] != 1 {
		t.Fatalf("red sayaçları: %+v", st)
	}
	if st["traps_total"].(uint64) != 0 || st["bad_packets"].(uint64) != 0 {
		t.Fatalf("reddedilen paket ayrıştırılmamalı: %+v", st)
	}
	pk := srv.GetRawPackets(1)
	if len(pk) == 0 || pk[0].Status != "source_not_allowed" || !strings.Contains(pk[0].Error, "10.77.0.9") || pk[0].HexDump != "" {
		t.Fatalf("ham paket görünümü: %+v", pk)
	}
	if rec.Pending() != 1 {
		t.Fatalf("red kaynak sayacına yazılmalı: %d", rec.Pending())
	}

	// A source in the list is accepted; the line goes to Vector with the token prefix.
	member := &net.UDPAddr{IP: net.ParseIP("192.0.2.8"), Port: 40000}
	srv.handlePacket(pkt, member)
	select {
	case msg := <-got:
		if !strings.HasPrefix(msg, "QSINT:"+tok+" ") || !strings.Contains(msg, "LEEF:") {
			t.Fatalf("iletilen satır belirteç önekli olmalı: %q", msg)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("listedeki kaynağın trap'i iletilmeliydi")
	}
	if rec.Pending() != 2 {
		t.Fatalf("kabul edilen kaynak da sayılmalı: %d", rec.Pending())
	}

	// The local loop (self-test) is accepted even if it is not in the list.
	srv.handlePacket(pkt, &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 40000})
	select {
	case <-got:
	case <-time.After(3 * time.Second):
		t.Fatal("yerel döngüden gelen sınama trap'i iletilmeliydi")
	}

	// When the list is turned off every source is accepted; if there is no token no prefix is added.
	srv.SetSourceAllowlist(ingestallow.Setting{Mode: ingestallow.ModeOff})
	srv.SetForwardToken("")
	srv.handlePacket(pkt, outsider)
	select {
	case msg := <-got:
		if strings.HasPrefix(msg, "QSINT:") {
			t.Fatalf("belirteç yokken önek eklenmemeli: %q", msg)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("liste kapalıyken her kaynak kabul edilmeli")
	}
	if srv.Stats()["allowlist_mode"] != "off" {
		t.Fatal("mod kapalı görünmeli")
	}
}

// If no list is given (the old behavior) the listener accepts every source and the counters appear as zero.
func TestSNMPWithoutAnAllowlistAcceptsEverySource(t *testing.T) {
	addr, got := tcpSink(t)
	srv := New("127.0.0.1:0", "qubesight", addr)
	srv.handlePacket(EncodeV2CTrap("qubesight", map[string]string{"1.3.6.1.4.1.9999.1.1": sampleLEEF}), &net.UDPAddr{IP: net.ParseIP("10.77.0.9"), Port: 1})
	select {
	case <-got:
	case <-time.After(3 * time.Second):
		t.Fatal("liste yokken trap iletilmeli")
	}
	if st := srv.Stats(); st["source_rejected"].(uint64) != 0 || st["allowlist_mode"] != "off" {
		t.Fatalf("sayaçlar: %+v", st)
	}
}
