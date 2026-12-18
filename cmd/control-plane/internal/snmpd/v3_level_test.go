// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package snmpd

import (
	"net"
	"strings"
	"testing"
	"time"
)

// SEC-02 #17: the packet cannot choose the security level. While auth/priv is configured on the listener, a packet whose msgFlags was without auth (noAuthNoPriv) or without encryption
// (authNoPriv) was accepted without HMAC/decryption ever running; anyone who knew the user name could write forged events.
func authPrivV3Config() V3Config {
	return V3Config{
		Enabled: true, User: "qubesight",
		AuthProto: "SHA", AuthPassword: "AuthSifre123",
		PrivProto: "AES", PrivPassword: "PrivSifre456",
	}
}

const forgedLEEF = "LEEF:1.0|IBM|Guardium|11.5|forged|devTime=2026-10-28 10:00:00|src=10.9.9.9|dbUser=FORGED|sql=DROP TABLE x"

func TestV3SecurityLevelIsEnforcedByConfigNotByPacket(t *testing.T) {
	cfg := authPrivV3Config()

	// Forged noAuthNoPriv: correct user name, no HMAC, plain ScopedPDU.
	if leef, err := cfg.ParseV3Trap(EncodeV3Trap("qubesight", "", "", forgedLEEF)); err == nil {
		t.Fatalf("auth/priv yapılandırılmışken noAuthNoPriv paket kabul edilmemeli: %v", leef)
	} else if !strings.Contains(err.Error(), "güvenlik düzeyi") {
		t.Fatalf("hata güvenlik düzeyini söylemeli: %v", err)
	}
	// authNoPriv: the HMAC is correct but while priv is configured an unencrypted packet is rejected too.
	if leef, err := cfg.ParseV3Trap(EncodeV3Trap("qubesight", "AuthSifre123", "", forgedLEEF)); err == nil {
		t.Fatalf("priv yapılandırılmışken şifresiz paket kabul edilmemeli: %v", leef)
	}
	// The priv flag without auth is invalid in USM.
	if _, err := cfg.ParseV3Trap(EncodeV3Trap("qubesight", "", "PrivSifre456", forgedLEEF)); err == nil {
		t.Fatal("auth olmadan priv bayrağı kabul edilmemeli")
	}
	// When only auth is configured a packet without auth is rejected.
	authOnly := V3Config{Enabled: true, User: "qubesight", AuthProto: "SHA", AuthPassword: "AuthSifre123"}
	if _, err := authOnly.ParseV3Trap(EncodeV3Trap("qubesight", "", "", forgedLEEF)); err == nil {
		t.Fatal("auth yapılandırılmışken auth'suz paket kabul edilmemeli")
	}
	// If the auth protocol is selected but the password could not be read (e.g. a record that cannot be decrypted) a packet without auth is still rejected: a missing password does not lower the level.
	noSecret := V3Config{Enabled: true, User: "qubesight", AuthProto: "SHA", PrivProto: "AES"}
	if _, err := noSecret.ParseV3Trap(EncodeV3Trap("qubesight", "", "", forgedLEEF)); err == nil {
		t.Fatal("şifresi olmayan auth yapılandırmasında auth'suz paket kabul edilmemeli")
	}

	// A correct authPriv packet is accepted.
	leef, err := cfg.ParseV3Trap(EncodeV3Trap("qubesight", "AuthSifre123", "PrivSifre456", v3LEEF))
	if err != nil {
		t.Fatalf("authPriv paket kabul edilmeli: %v", err)
	}
	if len(leef) != 1 || leef[0] != v3LEEF {
		t.Fatalf("leef=%v", leef)
	}
}

// End to end: a forged noAuthNoPriv v3 and a v2c packet with the default community do not go to Vector; a correct authPriv packet does. While v3 is on, v1/v2c is accepted only
// with AcceptV1V2C (the community the operator explicitly set) and only if the community matches.
func TestV3ListenerRejectsForgedV3AndV2CWhenV3Configured(t *testing.T) {
	addr, got := tcpSink(t)
	srv := New("127.0.0.1:0", DefaultCommunity, addr)
	srv.SetV3Config(authPrivV3Config())
	src := &net.UDPAddr{IP: net.ParseIP("10.77.0.9"), Port: 40000}

	expectNothing := func(what string) {
		t.Helper()
		select {
		case msg := <-got:
			t.Fatalf("%s iletilmemeliydi: %q", what, msg)
		case <-time.After(300 * time.Millisecond):
		}
	}
	expectForwarded := func(what, want string) {
		t.Helper()
		select {
		case msg := <-got:
			if !strings.Contains(withoutReservedBlock(msg), want) {
				t.Fatalf("%s: Vector'e giden %q", what, msg)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("%s iletilmeliydi", what)
		}
	}
	lastStatus := func() RawPacketEntry {
		t.Helper()
		pkts := srv.GetRawPackets(1)
		if len(pkts) == 0 {
			t.Fatal("ham paket kaydı yok")
		}
		return pkts[0]
	}

	srv.handlePacket(EncodeV3Trap("qubesight", "", "", forgedLEEF), src)
	expectNothing("sahte noAuthNoPriv v3 paketi")
	// Since it contains plain-text LEEF it falls to the raw recovery path; there too it is rejected because the community cannot be verified.
	if p := lastStatus(); p.Status != "community_mismatch" || !strings.Contains(p.Error, "güvenlik düzeyi") {
		t.Fatalf("sahte v3 paketi güvenlik düzeyi nedeniyle reddedilmeli: %+v", p)
	}

	v2c := EncodeV2CTrap(DefaultCommunity, map[string]string{"1.3.6.1.4.1.9999.1.1": forgedLEEF})
	srv.handlePacket(v2c, src)
	expectNothing("v3 açıkken varsayılan community'li v2c paketi")
	if p := lastStatus(); p.Status != "community_mismatch" || !strings.Contains(p.Error, "SNMPv3 etkin") {
		t.Fatalf("v2c paketi v3 nedeniyle reddedilmeli: %+v", p)
	}

	srv.handlePacket(EncodeV3Trap("qubesight", "AuthSifre123", "PrivSifre456", v3LEEF), src)
	expectForwarded("doğru authPriv v3 paketi", v3LEEF)

	// If the operator explicitly turned v1/v2c on only the registered community is accepted.
	cfg := authPrivV3Config()
	cfg.AcceptV1V2C = true
	srv.SetV3Config(cfg)
	srv.SetCommunity("ozel-community")
	srv.handlePacket(v2c, src)
	expectNothing("yanlış community'li v2c paketi")
	srv.handlePacket(EncodeV2CTrap("ozel-community", map[string]string{"1.3.6.1.4.1.9999.1.1": sampleLEEF}), src)
	expectForwarded("açıkça izin verilen community'li v2c paketi", sampleLEEF)

	// Behavior does not change while v3 is off: the default community is accepted (backward compatibility).
	off := New("127.0.0.1:0", DefaultCommunity, addr)
	off.handlePacket(EncodeV2CTrap(DefaultCommunity, map[string]string{"1.3.6.1.4.1.9999.1.1": sampleLEEF}), src)
	expectForwarded("v3 kapalıyken varsayılan community'li v2c paketi", sampleLEEF)
}
