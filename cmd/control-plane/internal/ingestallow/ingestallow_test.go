// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package ingestallow

import (
	"context"
	"database/sql"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/testutil"
)

func TestNormalizeCIDRAcceptsAddressesAndNetworksAndRejectsAmbiguousOnes(t *testing.T) {
	ok := map[string]string{
		"10.1.2.3":            "10.1.2.3",
		" 192.0.2.0/24 ":      "192.0.2.0/24",
		"10.1.2.3/32":         "10.1.2.3",
		"::ffff:10.1.2.3":     "10.1.2.3",
		"2001:db8::1":         "2001:db8::1",
		"2001:db8::/32":       "2001:db8::/32",
		"2001:db8::1/128":     "2001:db8::1",
		"172.16.0.0/12":       "172.16.0.0/12",
		"::ffff:10.0.0.0/104": "10.0.0.0/8",
	}
	for in, want := range ok {
		got, err := NormalizeCIDR(in)
		if err != nil || got != want {
			t.Errorf("NormalizeCIDR(%q) = %q, %v; beklenen %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "  ", "abc", "10.1.2", "10.1.2.300", "192.0.2.5/24", "0.0.0.0/0", "::/0", "10.0.0.0/33", `1.2.3.4") ?? true`, "1.2.3.4/32\nabort"} {
		if got, err := NormalizeCIDR(bad); err == nil {
			t.Errorf("NormalizeCIDR(%q) kabul edildi (%q); reddedilmeli", bad, got)
		}
	}
	// For a CIDR that is not a network address the message tells both options.
	if _, err := NormalizeCIDR("192.0.2.5/24"); err == nil || !strings.Contains(err.Error(), "192.0.2.5") || !strings.Contains(err.Error(), "192.0.2.0/24") {
		t.Errorf("ağ adresi olmayan CIDR iletisi yönlendirici olmalı: %v", err)
	}
}

func TestSettingNormalizeRejectsDuplicatesBadModesAndLongNotes(t *testing.T) {
	s := Setting{Mode: "enforce", Entries: []Entry{{CIDR: "10.1.2.3"}, {CIDR: "10.1.2.3/32"}}}
	if err := s.Normalize(); err == nil {
		t.Fatal("aynı adresin iki yazımı yinelenen sayılmalı")
	}
	s = Setting{Mode: "on"}
	if err := s.Normalize(); err == nil {
		t.Fatal("geçersiz mod reddedilmeli")
	}
	s = Setting{Entries: []Entry{{CIDR: "10.1.2.3", Note: strings.Repeat("ş", MaxNote+1)}}}
	if err := s.Normalize(); err == nil {
		t.Fatal("uzun not reddedilmeli")
	}
	s = Setting{Entries: []Entry{{CIDR: " 192.0.2.0/24 ", Note: "  Guardium  "}}}
	if err := s.Normalize(); err != nil || s.Mode != ModeOff || s.Entries[0].CIDR != "192.0.2.0/24" || s.Entries[0].Note != "Guardium" {
		t.Fatalf("normalleştirme: %+v %v", s, err)
	}
	many := Setting{}
	for i := 0; i <= MaxEntries; i++ {
		many.Entries = append(many.Entries, Entry{CIDR: net.IPv4(10, byte(i>>16), byte(i>>8), byte(i)).String()})
	}
	if err := many.Normalize(); err == nil {
		t.Fatal("kayıt sınırı aşılınca reddedilmeli")
	}
}

func TestMatcherMatchesHostsNetworksAndMappedAddresses(t *testing.T) {
	m := NewMatcher([]Entry{{CIDR: "192.0.2.0/24"}, {CIDR: "10.1.2.3"}, {CIDR: "2001:db8::/32"}, {CIDR: "geçersiz"}})
	for _, ip := range []string{"192.0.2.7", "192.0.2.255", "10.1.2.3", "::ffff:192.0.2.8", "2001:db8::5"} {
		if !m.ContainsString(ip) {
			t.Errorf("%s eşleşmeli", ip)
		}
	}
	for _, ip := range []string{"192.168.12.1", "10.1.2.4", "2001:db9::1", "", "x", "192.0.2.7:5140"} {
		if m.ContainsString(ip) {
			t.Errorf("%s eşleşmemeli", ip)
		}
	}
	var nilM *Matcher
	if nilM.ContainsString("10.1.2.3") || NewMatcher(nil).ContainsString("10.1.2.3") {
		t.Fatal("boş liste hiçbir şeyi eşlememeli")
	}
	if got := CoveredBy([]Entry{{CIDR: "10.0.0.0/8"}, {CIDR: "10.1.2.3"}}, "10.1.2.3"); got != "10.0.0.0/8" {
		t.Fatalf("kapsayan ilk kayıt: %q", got)
	}
}

func TestVectorCIDRsAreCanonicalSortedAndNeverCarryRawInput(t *testing.T) {
	got := VectorCIDRs([]Entry{{CIDR: "192.0.2.0/24"}, {CIDR: "10.1.2.3"}, {CIDR: "2001:db8::1"}, {CIDR: `1.2.3.4/32") ?? true }`}, {CIDR: "10.1.2.3/32"}})
	want := []string{"10.1.2.3/32", "192.0.2.0/24", "2001:db8::1/128"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("VectorCIDRs = %v; beklenen %v", got, want)
	}
	for _, c := range got {
		if strings.ContainsAny(c, `"'\ ;{}()`) {
			t.Fatalf("Vector yapılandırmasına gömülen CIDR yalnız adres karakterleri içermeli: %q", c)
		}
	}
}

func TestFingerprintChangesWithModeListAndToken(t *testing.T) {
	tok := strings.Repeat("ab", 32)
	off := Setting{Mode: ModeOff, Entries: []Entry{{CIDR: "10.1.2.3"}}}
	if Fingerprint(off, "") != ModeOff {
		t.Fatal("belirteçsiz kapalı ayar depodaki varsayılanla aynı işareti vermeli")
	}
	a := Fingerprint(off, tok)
	if !strings.HasPrefix(a, "off-") {
		t.Fatalf("belirteçli kapalı ayar: %q", a)
	}
	// While off a change in the list does not change the configuration.
	off2 := off
	off2.Entries = []Entry{{CIDR: "10.9.9.9"}}
	if Fingerprint(off2, tok) != a {
		t.Fatal("kapalıyken liste işareti değiştirmemeli")
	}
	on := Setting{Mode: ModeEnforce, Entries: []Entry{{CIDR: "10.1.2.3"}, {CIDR: "192.0.2.0/24"}}}
	b := Fingerprint(on, tok)
	if !strings.HasPrefix(b, "enforce-") || b == a {
		t.Fatalf("uygulanan ayar: %q", b)
	}
	// The order does not change the mark; the content and the token do.
	rev := Setting{Mode: ModeEnforce, Entries: []Entry{{CIDR: "192.0.2.0/24"}, {CIDR: "10.1.2.3/32"}}}
	if Fingerprint(rev, tok) != b {
		t.Fatal("kayıt sırası işareti değiştirmemeli")
	}
	more := Setting{Mode: ModeEnforce, Entries: append([]Entry{{CIDR: "10.1.2.4"}}, on.Entries...)}
	if Fingerprint(more, tok) == b || Fingerprint(on, strings.Repeat("cd", 32)) == b {
		t.Fatal("liste ya da belirteç değişince işaret değişmeli")
	}
}

func TestPrefixLineOnlyWithAValidToken(t *testing.T) {
	tok := strings.Repeat("0f", 32)
	if got := PrefixLine(tok, "LEEF:1.0|x"); got != "QSINT:"+tok+" LEEF:1.0|x" {
		t.Fatalf("önek: %q", got)
	}
	for _, bad := range []string{"", "abc", strings.Repeat("G", 64), strings.Repeat("AB", 32)} {
		if got := PrefixLine(bad, "LEEF:1.0|x"); got != "LEEF:1.0|x" {
			t.Fatalf("geçersiz belirteçle önek eklenmemeli (%q): %q", bad, got)
		}
	}
}

func TestSeenRecorderAggregatesPerSourceAndDayAndCapsDistinctSources(t *testing.T) {
	r := NewSeenRecorder("node-1")
	now := time.Date(2026, 10, 23, 10, 0, 0, 0, time.UTC)
	r.Accept(TransportSyslog, "192.0.2.8", 3, now)
	r.Accept(TransportSyslog, "192.0.2.8", 2, now.Add(time.Minute))
	r.Reject(TransportSNMP, "10.9.9.9", 5, now, now.Add(2*time.Minute))
	r.Accept(TransportSyslog, "192.0.2.8", 1, now.Add(24*time.Hour)) // the next day a separate row
	if r.Pending() != 3 {
		t.Fatalf("bekleyen kayıt: %d", r.Pending())
	}
	a := r.m[seenKey{TransportSyslog, "192.0.2.8", "2026-10-23"}]
	if a == nil || a.accepted != 5 || !a.first.Equal(now) || !a.last.Equal(now.Add(time.Minute)) {
		t.Fatalf("toplam: %+v", a)
	}
	rj := r.m[seenKey{TransportSNMP, "10.9.9.9", "2026-10-23"}]
	if rj == nil || rj.rejected != 5 || !rj.lastRejected.Equal(now.Add(2*time.Minute)) {
		t.Fatalf("red: %+v", rj)
	}
	// A flood with fake source addresses does not grow memory: after the limit it is collected in a single bucket.
	big := NewSeenRecorder("")
	for i := 0; i < maxSeenKeys+100; i++ {
		big.Reject(TransportSNMP, net.IPv4(10, byte(i>>16), byte(i>>8), byte(i)).String(), 1, now, now)
	}
	if big.Pending() > maxSeenKeys+1 {
		t.Fatalf("ayrı kaynak sınırı aşıldı: %d", big.Pending())
	}
	if o := big.m[seenKey{TransportSNMP, overflowIP, "2026-10-23"}]; o == nil || o.rejected < 100 {
		t.Fatalf("taşma kovası: %+v", o)
	}
}

// 2.0.108 (2.0.107 cloud test): the "Rejected sources" card was filled only when the next allowed traffic or the 30 s write interval came.
// When a rejected record arrives the counter is written to PostgreSQL without waiting for the interval (after RejectFlushDelay); only accepted traffic waits for the interval.
func TestSeenRecorderWritesRejectedSourcesWithoutWaitingForTheInterval(t *testing.T) {
	pg := testutil.Postgres(t)
	old := RejectFlushDelay
	RejectFlushDelay = 100 * time.Millisecond
	t.Cleanup(func() { RejectFlushDelay = old })
	r := NewSeenRecorder("node-1")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go r.Run(ctx, func() *sql.DB { return pg }, time.Hour)
	r.Accept(TransportSyslog, "203.0.113.8", 4, time.Now())
	time.Sleep(500 * time.Millisecond)
	var n int
	_ = pg.QueryRow(`SELECT COUNT(*) FROM ingest_source_seen WHERE source_ip = '203.0.113.8'`).Scan(&n)
	if n != 0 {
		t.Fatalf("kabul edilen trafik aralığı beklemeli (yazılan %d)", n)
	}
	r.Reject(TransportSyslog, "203.0.113.9", 50, time.Now(), time.Now())
	deadline := time.Now().Add(3 * time.Second)
	var rej int64
	for time.Now().Before(deadline) {
		if err := pg.QueryRow(`SELECT COALESCE(SUM(rejected),0) FROM ingest_source_seen WHERE source_ip = '203.0.113.9'`).Scan(&rej); err == nil && rej == 50 {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("reddedilen kaynak 3 sn içinde yazılmadı (rejected=%d)", rej)
}
