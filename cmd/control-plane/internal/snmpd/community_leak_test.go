// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package snmpd

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"log"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/ingestallow"
)

// SEC-02 R2 (read-leaks): the v1/v2c community is a secret (the value applied to Guardium, with which the units are queried over SNMP). It is not visible in clear in anything the listener exposes
// (status: snmp-stats, raw packets: the community field + hex/ASCII dump, the snmp-trap log); the raw packet screen still works (status, version, payload).

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (w *syncBuf) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Write(p)
}

func (w *syncBuf) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.String()
}

func TestCommunityNeverLeavesTheListener(t *testing.T) {
	const secret, wrong = "qsTrap2026", "wrongComm1"
	logs := &syncBuf{}
	log.SetOutput(logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	addr, got := tcpSink(t)
	srv := New("127.0.0.1:0", secret, addr)
	if err := srv.Start(); err != nil { // the startup log must not write the community either
		t.Fatal(err)
	}
	t.Cleanup(srv.Stop)
	src := &net.UDPAddr{IP: net.ParseIP("10.77.0.9"), Port: 40000}

	good := EncodeV2CTrap(secret, map[string]string{"1.3.6.1.4.1.9999.1.1": sampleLEEF})
	srv.handlePacket(good, src)
	select {
	case <-got:
	case <-time.After(3 * time.Second):
		t.Fatal("doğru community'li trap iletilmeli")
	}
	srv.handlePacket(EncodeV2CTrap(wrong, map[string]string{"1.3.6.1.4.1.9999.1.1": sampleLEEF}), src) // mismatch
	srv.handlePacket(good[:40], src)                                                                   // truncated packet (no payload): cannot be parsed but the community is at the start
	// a packet from a source not in the allow list is not parsed but its dump is shown
	srv.SetSourceAllowlist(ingestallow.Setting{Mode: ingestallow.ModeEnforce, Entries: []ingestallow.Entry{{CIDR: "192.0.2.0/24"}}})
	srv.handlePacket(good, src)

	pkts := srv.GetRawPackets(10)
	if len(pkts) != 4 {
		t.Fatalf("4 ham paket bekleniyordu: %+v", pkts)
	}
	statuses := []string{}
	for _, p := range pkts {
		statuses = append(statuses, p.Status)
	}
	if strings.Join(statuses, ",") != "source_not_allowed,bad_packet,community_mismatch,leef_forwarded" {
		t.Fatalf("paket durumları: %v", statuses)
	}
	// the dump is the dump of the packet with the community bytes turned into "*" (the BER structure and payload as is)
	masked := bytes.ReplaceAll(good, []byte(secret), bytes.Repeat([]byte("*"), len(secret)))
	if pkts[3].HexDump != hex.Dump(masked) || pkts[3].RawASCII != toPrintableASCII(masked) {
		t.Errorf("kabul edilen paketin dökümünde community maskelenmeli:\n%s", pkts[3].HexDump)
	}
	if !strings.Contains(pkts[3].RawASCII, "LEEF:1.0|IBM|Guardium") || len(pkts[3].LeefLines) != 1 || pkts[3].SNMPVer != "v1 / v2c" {
		t.Errorf("ham paket ekranı yükü ve sürümü göstermeye devam etmeli: %+v", pkts[3])
	}
	if !strings.HasPrefix(pkts[1].HexDump, hex.Dump(masked[:16])[:58]) {
		t.Errorf("kesik paketin dökümünde community maskelenmeli:\n%s", pkts[1].HexDump)
	}

	st := srv.Stats()
	if st["community_set"] != true || st["last_agent"] != "v1/v2c@10.77.0.9" {
		t.Errorf("durum: community_set=%v last_agent=%v", st["community_set"], st["last_agent"])
	}
	statsJSON, _ := json.Marshal(st)
	pktJSON, _ := json.Marshal(pkts)
	hexOf := func(s string) string { return hex.EncodeToString([]byte(s)) }
	spaced := func(s string) string { return strings.TrimSpace(hex.Dump([]byte(s))[10:39]) } // "71 73 54 ..." (ilk 8 bayt)
	for name, out := range map[string]string{"snmp-stats": string(statsJSON), "ham paketler": string(pktJSON), "günlük": logs.String()} {
		for _, c := range []string{secret, wrong} {
			if strings.Contains(out, c) || strings.Contains(out, hexOf(c)) || strings.Contains(out, spaced(c)) {
				t.Errorf("%s community %q'yu (açık ya da hex) içermemeli:\n%s", name, c, out)
			}
		}
	}
}
