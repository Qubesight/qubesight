// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package snmpd

import (
	"io"
	"net"
	"testing"
	"time"
)

// The community text is free text chosen by the sender: a v1/v2c packet whose community is exactly "v3" must not skip the community check.
// The v3 state is known only from a separate flag that comes from the USM path.
func TestV2CPacketWithCommunityV3IsStillChecked(t *testing.T) {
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
	srv := New("127.0.0.1:0", "qubesight", sink.Addr().String())
	src := &net.UDPAddr{IP: net.ParseIP("10.77.0.9"), Port: 40000}

	if c, isV3, _, err := srv.parseAny(EncodeV2CTrap("v3", map[string]string{"1.3.6.1.4.1.9999.1.1": sampleLEEF})); err != nil || isV3 || c != "v3" {
		t.Fatalf("v2c paketi v3 sayılmamalı: community=%q isV3=%v err=%v", c, isV3, err)
	}

	before := srv.Stats()["bad_packets"].(uint64)
	srv.handlePacket(EncodeV2CTrap("v3", map[string]string{"1.3.6.1.4.1.9999.1.1": sampleLEEF}), src)
	select {
	case msg := <-got:
		t.Fatalf("community 'v3' olan v2c paketi iletilmemeli: %q", msg)
	case <-time.After(300 * time.Millisecond):
	}
	if after := srv.Stats()["bad_packets"].(uint64); after != before+1 {
		t.Fatalf("paket community uyuşmazlığı sayılmalı: bad_packets %d → %d", before, after)
	}
	if pkts := srv.GetRawPackets(1); len(pkts) == 0 || pkts[0].Status != "community_mismatch" {
		t.Fatalf("son paket community_mismatch olmalı: %+v", pkts)
	}

	// The same packet with the correct community is forwarded.
	srv.handlePacket(EncodeV2CTrap("qubesight", map[string]string{"1.3.6.1.4.1.9999.1.1": sampleLEEF}), src)
	select {
	case <-got:
	case <-time.After(3 * time.Second):
		t.Fatal("doğru community'li paket iletilmeliydi")
	}
}

// The community comes from the PostgreSQL SNMP setting (the value entered in the UI and applied to Guardium), not from the
// environment: after SetCommunity the old value is refused and the new one forwarded, without restarting the listener.
func TestCommunityFollowsTheStoredSettingAtRuntime(t *testing.T) {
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
	srv := New("127.0.0.1:0", "qubesight", sink.Addr().String())
	src := &net.UDPAddr{IP: net.ParseIP("10.77.0.9"), Port: 40000}
	srv.SetCommunity("kurum-topluluk")

	srv.handlePacket(EncodeV2CTrap("qubesight", map[string]string{"1.3.6.1.4.1.9999.1.1": sampleLEEF}), src)
	select {
	case msg := <-got:
		t.Fatalf("the previous community must be refused after the setting changed: %q", msg)
	case <-time.After(300 * time.Millisecond):
	}
	if pkts := srv.GetRawPackets(1); len(pkts) == 0 || pkts[0].Status != "community_mismatch" {
		t.Fatalf("expected community_mismatch: %+v", pkts)
	}
	srv.handlePacket(EncodeV2CTrap("kurum-topluluk", map[string]string{"1.3.6.1.4.1.9999.1.1": sampleLEEF}), src)
	select {
	case <-got:
	case <-time.After(3 * time.Second):
		t.Fatal("the stored community must be accepted")
	}
}
