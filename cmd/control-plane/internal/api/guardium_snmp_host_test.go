// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
)

func TestDiscoverQubeSightSNMPHostUsesTrapWorkerInsteadOfControlPlaneRoute(t *testing.T) {
	t.Setenv("QUBESIGHT_PUBLIC_HOST", "")
	t.Setenv("WORKER_URL", "http://192.0.2.10:8088")
	host, err := chooseQubeSightSNMPHost("", "192.0.2.34") // no stored value
	if err != nil || host != "192.0.2.10" {
		t.Fatalf("trap worker host = %q, err = %v", host, err)
	}
}

func TestDiscoverQubeSightSNMPHostExplicitOverrideWins(t *testing.T) {
	t.Setenv("QUBESIGHT_PUBLIC_HOST", "192.0.2.55")
	t.Setenv("WORKER_URL", "http://192.0.2.10:8088")
	host, err := chooseQubeSightSNMPHost("", "192.0.2.34") // no stored value
	if err != nil || host != "192.0.2.55" {
		t.Fatalf("explicit trap host = %q, err = %v", host, err)
	}
}

func TestGuardiumV3TrapApplyDoesNotClaimSuccessWithoutDeviceConfiguration(t *testing.T) {
	gm := NewGuardiumManager(nil)
	results, err := gm.applySNMPToGuardium(context.Background(), "192.0.2.10", "unused", GuardiumSMTPSettings{
		PublicHost:  "192.0.2.20",
		SnmpVersion: "v3",
	})
	if err == nil || !strings.Contains(err.Error(), "doğrulanmadı") {
		t.Fatalf("unconfigured v3 trap must fail, got results=%v err=%v", results, err)
	}
	if len(results) != 1 || results[0].Status != "error" {
		t.Fatalf("unconfigured v3 trap must not claim success: %v", results)
	}
}

// ---- receiver address (the host machine address Guardium will send traps to) ----
//
// Field defect (Oct 19 2026): while QubeSight ran in a container, the receiver address was derived from the container's own bridge address (10.89.0.65); Guardium could not
// send traps to this address, and the traps were silently lost. The tests below check that this situation does not occur again.

// withContainer sets the container detection and the local subnets for a test.
func withContainer(t *testing.T, inContainer bool, nets ...string) {
	t.Helper()
	oldIn, oldNets, oldRoute := snmpHostInContainer, snmpHostLocalNets, snmpHostRouteIP
	t.Cleanup(func() { snmpHostInContainer, snmpHostLocalNets, snmpHostRouteIP = oldIn, oldNets, oldRoute })
	snmpHostInContainer = func() bool { return inContainer }
	snmpHostLocalNets = func() []*net.IPNet {
		var out []*net.IPNet
		for _, c := range nets {
			ip, n, err := net.ParseCIDR(c)
			if err != nil {
				t.Fatal(err)
			}
			n.IP = ip // interface address (bridge network), together with the subnet mask
			out = append(out, n)
		}
		return out
	}
	snmpHostRouteIP = func(string) (string, error) { return "10.89.0.91", nil } // the container's bridge address: must NEVER be chosen in a container
}

func TestValidTrapHost(t *testing.T) {
	for in, want := range map[string]string{"192.0.2.10": "192.0.2.10", " 10.0.0.5 ": "10.0.0.5", "2001:db8::1": "2001:db8::1", "Guardium-Rx.Corp.Local": "guardium-rx.corp.local", "qubesight": "qubesight"} {
		if got, err := validTrapHost(in); err != nil || got != want {
			t.Errorf("%q → %q, %v; beklenen %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "  ", "127.0.0.1", "::1", "0.0.0.0", "::", "224.0.0.1", "localhost", "LocalHost", "not a host", "-bad.example", "bad..example", "a_b.example", strings.Repeat("a", 254), "http://192.168.1.1", "192.168.1.1:162"} {
		if got, err := validTrapHost(bad); err == nil {
			t.Errorf("%q reddedilmeli (kabul edildi: %q)", bad, got)
		}
	}
}

func TestSNMPHostWarning(t *testing.T) {
	withContainer(t, true, "10.89.0.91/24")
	for host, want := range map[string]string{
		"10.89.0.65":             "container_address", // the previous copy's address is in the same bridge subnet too
		"10.89.0.91":             "container_address",
		"192.0.2.10":             "", // ana makinenin LAN adresi
		"10.89.1.5":              "", // another subnet
		"127.0.0.1":              "loopback",
		"0.0.0.0":                "unspecified",
		"collector.corp.example": "", // a host name is not judged without resolving it
		"":                       "",
	} {
		if got := snmpHostWarning(host); got != want {
			t.Errorf("%q: %q, beklenen %q", host, got, want)
		}
	}
	withContainer(t, false, "10.89.0.91/24") // if not a container, no bridge subnet check is made (bare server)
	if got := snmpHostWarning("10.89.0.65"); got != "" {
		t.Errorf("konteyner dışında alt ağ uyarısı olmamalı: %q", got)
	}
}

func TestChooseSNMPHostNeverPicksTheContainerAddress(t *testing.T) {
	withContainer(t, true, "10.89.0.91/24")
	t.Setenv("QUBESIGHT_PUBLIC_HOST", "")
	t.Setenv("WORKER_URL", "http://qubesight_worker:8088") // name: not an IP
	// in a container, with no explicit preference or stored value: the container address is NOT chosen, a descriptive error is returned
	host, err := chooseQubeSightSNMPHost("", "192.0.2.7")
	if err == nil || host != "" || !strings.Contains(err.Error(), "QUBESIGHT_PUBLIC_HOST") || !strings.Contains(err.Error(), "Canlı veri (SNMP)") {
		t.Fatalf("konteynerde otomatik IP seçilmemeli: %q, %v", host, err)
	}
	// if the stored value is on the container network (the previous copy's address) it is not kept
	if host, err := chooseQubeSightSNMPHost("10.89.0.65", "192.0.2.7"); err == nil {
		t.Fatalf("konteyner ağındaki kayıtlı değer korunmamalı: %q", host)
	}
}

func TestChooseSNMPHostPrecedence(t *testing.T) {
	withContainer(t, true, "10.89.0.91/24")

	// 0. the log ingest virtual IP comes before everything (so traps do not go to a server's own address)
	t.Setenv("QUBESIGHT_INGEST_VIP", "192.0.2.200")
	t.Setenv("QUBESIGHT_PUBLIC_HOST", "192.0.2.10")
	if host, err := chooseQubeSightSNMPHost("192.0.2.50", "192.0.2.7"); err != nil || host != "192.0.2.200" {
		t.Fatalf("sanal IP: %q %v", host, err)
	}
	t.Setenv("QUBESIGHT_INGEST_VIP", "")

	// 1. an explicit environment variable comes before everything
	t.Setenv("QUBESIGHT_PUBLIC_HOST", "192.0.2.10")
	t.Setenv("WORKER_URL", "http://192.0.2.99:8088")
	if host, err := chooseQubeSightSNMPHost("192.0.2.50", "192.0.2.7"); err != nil || host != "192.0.2.10" {
		t.Fatalf("ortam değişkeni: %q %v", host, err)
	}
	// a host name is valid too (the Kafka advertised address is often a name)
	t.Setenv("QUBESIGHT_PUBLIC_HOST", "Qubesight.Corp.Example")
	if host, err := chooseQubeSightSNMPHost("", "192.0.2.7"); err != nil || host != "qubesight.corp.example" {
		t.Fatalf("ad: %q %v", host, err)
	}
	// the "localhost" placeholder is ignored; move on to the next source
	t.Setenv("QUBESIGHT_PUBLIC_HOST", "localhost")
	if host, err := chooseQubeSightSNMPHost("192.0.2.50", "192.0.2.7"); err != nil || host != "192.0.2.50" {
		t.Fatalf("yer tutucu yok sayılmalı, kayıtlı değer korunmalı: %q %v", host, err)
	}
	// a malformed environment variable is not swallowed silently
	for _, bad := range []string{"127.0.0.1", "0.0.0.0", "not a host!"} {
		t.Setenv("QUBESIGHT_PUBLIC_HOST", bad)
		if _, err := chooseQubeSightSNMPHost("", "192.0.2.7"); err == nil {
			t.Errorf("QUBESIGHT_PUBLIC_HOST=%q hata vermeli", bad)
		}
	}
	t.Setenv("QUBESIGHT_PUBLIC_HOST", "")

	// 2. a valid value entered on screen / stored is not overwritten when the wizard re-runs
	if host, err := chooseQubeSightSNMPHost("192.0.2.10", "192.0.2.7"); err != nil || host != "192.0.2.10" {
		t.Fatalf("kayıtlı değer: %q %v", host, err)
	}
	// 3. if WORKER_URL is an IP (remote worker)
	if host, err := chooseQubeSightSNMPHost("", "192.0.2.7"); err != nil || host != "192.0.2.99" {
		t.Fatalf("worker IP'si: %q %v", host, err)
	}
	// 4. if not a container: the routing address (bare server)
	withContainer(t, false)
	t.Setenv("WORKER_URL", "")
	snmpHostRouteIP = func(g string) (string, error) { return "192.0.2.10", nil }
	if host, err := chooseQubeSightSNMPHost("", "192.0.2.7"); err != nil || host != "192.0.2.10" {
		t.Fatalf("çıplak sunucuda yönlendirme adresi: %q %v", host, err)
	}
	snmpHostRouteIP = func(g string) (string, error) { return "", errors.New("ağ yok") }
	if _, err := chooseQubeSightSNMPHost("", "192.0.2.7"); err == nil {
		t.Fatal("yönlendirme çözülemezse hata verilmeli")
	}
}

func TestSNMPReceiverBlockRefusesUnreachableTargets(t *testing.T) {
	withContainer(t, true, "10.89.0.91/24")
	if d := snmpReceiverBlock("10.89.0.65", false); d == "" || !strings.Contains(d, "10.89.0.65") || !strings.Contains(d, "Yine de uygula") {
		t.Fatalf("konteyner adresi engellenmeli ve zorlama yolu anlatılmalı: %q", d)
	}
	if d := snmpReceiverBlock("10.89.0.65", true); d != "" {
		t.Fatalf("zorlanınca konteyner uyarısı aşılabilmeli (host-network): %q", d)
	}
	for _, host := range []string{"127.0.0.1", "0.0.0.0"} {
		if d := snmpReceiverBlock(host, true); d == "" {
			t.Errorf("%s zorlansa bile engellenmeli", host)
		}
	}
	for _, ok := range []string{"192.0.2.10", "qubesight.corp.example", ""} {
		if d := snmpReceiverBlock(ok, false); d != "" {
			t.Errorf("%q engellenmemeli: %s", ok, d)
		}
	}
}

func TestNormalizeSMTPSettingsInputValidatesTheReceiver(t *testing.T) {
	cur := GuardiumSMTPSettings{ListenHost: "0.0.0.0", ListenPort: 2525, AlertUser: "qubesight", VectorAddr: "10.20.30.40:5140", SnmpVersion: "v2c", SnmpCommunity: "qubesight"}
	in := GuardiumSMTPSettings{PublicHost: " 192.0.2.10 ", SnmpVersion: "v2c", SnmpCommunity: "qubesight"}
	got, err := normalizeSMTPSettingsInput(in, cur)
	if err != nil || got.PublicHost != "192.0.2.10" || got.ListenPort != 2525 || got.AlertUser != "qubesight" || got.VectorAddr != "10.20.30.40:5140" || got.MessageTemplate != "LEEF" || got.Starttls != "NONE" {
		t.Fatalf("normalleştirme: %+v %v", got, err)
	}
	for _, bad := range []string{"127.0.0.1", "localhost", "0.0.0.0", "bozuk adres", "http://x"} {
		in.PublicHost = bad
		if _, err := normalizeSMTPSettingsInput(in, cur); err == nil || !strings.Contains(err.Error(), "trap alıcısı adresi") {
			t.Errorf("%q reddedilmeli: %v", bad, err)
		}
	}
	in.PublicHost = "" // leaving it empty is allowed (not determined yet)
	if got, err := normalizeSMTPSettingsInput(in, cur); err != nil || got.PublicHost != "" {
		t.Fatalf("boş alıcı: %+v %v", got, err)
	}
	in.PublicHost, in.SnmpCommunity = "192.0.2.10", ""
	if _, err := normalizeSMTPSettingsInput(in, cur); err == nil {
		t.Fatal("geçersiz SNMP profili yine reddedilmeli")
	}
}
