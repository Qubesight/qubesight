// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package snmpd

import (
	"net"
	"strings"
	"testing"
	"time"
)

// Real trap (lab 2026-10-22, collector 192.0.2.8, full template): the event was 09:41:05.325 UTC, the trap arrived at 09:47:38 (6.5 min delay). The estimate exceeded the 6-minute tolerance
// so the event time fell to the receipt time; receiptTimeMills gives the event moment exactly.
const realDelayedTrap = "LEEF:1.0|IBM|Guardium|12.2|Log full details|ruleID=20147|ruleDesc=Log full details|severity=INFO|classification=|category=|violationID=0" +
	"|devTime=2026-10-22 12:41:05|receiptTimeMills=1792662065325|sqlTimestamp=2026-10-22 12:41:05|start=1792659221514|sessionStart=2026-10-22 11:53:41" +
	"|serverType=MONGODB|dst=192.0.2.128|dstPort=27017|src=192.0.2.10|srcPort=54312|type=SQL_LANG|SessionID=678216000000003845" +
	"|dbUser=NO_AUTH|OSUser=|usrName=|sourceProgram=MONGODB COMPASS|sqlNoValue=admin.$cmd.hello({'hello':?})|sql=admin.$cmd.hello({'hello':1})"

func TestDelayedTrapGetsItsExactTimeFromReceiptTimeMills(t *testing.T) {
	recv := time.Date(2026, 10, 22, 9, 47, 38, 0, time.UTC)
	out := normalizeEventLines([]string{realDelayedTrap}, net.ParseIP("192.0.2.8"), recv)[0]
	for k, want := range map[string]string{"qsTimeSource": "devtime", "qsTimeUtc": "2026-10-22 09:41:05.325", "qsTimeOffsetMin": "180"} {
		if v, _ := firstValue(out, k); v != want {
			t.Errorf("%s = %q, want %q\n%s", k, v, want, out)
		}
	}
}

func TestSessionStartPairGivesTheOffsetWhenReceiptMillsIsAbsent(t *testing.T) {
	line := strings.Replace(realDelayedTrap, "|receiptTimeMills=1792662065325", "", 1)
	out := normalizeEventLines([]string{line}, net.ParseIP("192.0.2.8"), time.Date(2026, 10, 22, 9, 47, 38, 0, time.UTC))[0]
	if v, _ := firstValue(out, "qsTimeUtc"); v != "2026-10-22 09:41:05" {
		t.Fatalf("qsTimeUtc = %q\n%s", v, out)
	}
	if v, _ := firstValue(out, "qsTimeOffsetMin"); v != "180" {
		t.Fatalf("qsTimeOffsetMin = %q", v)
	}
}

func TestTimeAnchorsCannotBeForgedFromClientText(t *testing.T) {
	recv := time.Date(2026, 10, 22, 9, 47, 38, 0, time.UTC)
	// no anchor in the template; an anchor written inside the SQL (after dbUser): it is not taken into account, the old estimate path works (here 6.5 min delay -> receipt time)
	line := "LEEF:1.0|IBM|Guardium|12.2|x|devTime=2026-10-22 12:41:05|dbUser=u|sql=SELECT 1 |receiptTimeMills=1792640465325|start=1792630000000|sessionStart=2026-10-22 06:00:00"
	out := normalizeEventLines([]string{line}, nil, recv)[0]
	if v, _ := firstValue(out, "qsTimeSource"); v != "received" {
		t.Fatalf("SQL içindeki çapa kullanıldı: %s", out)
	}
	// the anchor is inconsistent with devTime (not a multiple of 15 min) or in the future: it is not used
	for _, ms := range []string{"1792662000000", "1792672065325"} {
		l := strings.Replace(realDelayedTrap, "1792662065325", ms, 1)
		l = strings.Replace(l, "|start=1792659221514", "", 1)
		out := normalizeEventLines([]string{l}, nil, recv)[0]
		if v, _ := firstValue(out, "qsTimeUtc"); strings.HasPrefix(v, time.UnixMilli(1792672065325).UTC().Format("2006-01-02 15")) || v == "2026-10-22 09:40:00" {
			t.Fatalf("%s: tutarsız çapa kullanıldı: %s", ms, out)
		}
	}
}

func TestExactOffsetHandlesQuarterHourAndWestZones(t *testing.T) {
	base := time.Date(2026, 10, 22, 9, 41, 5, 0, time.UTC)
	for _, z := range []time.Duration{0, 3 * time.Hour, 5*time.Hour + 45*time.Minute, -5 * time.Hour, -3*time.Hour - 30*time.Minute, 14 * time.Hour} {
		off, ok := exactOffset(base.Add(z).Format("2006-01-02 15:04:05"), base.UnixMilli()+400)
		if !ok || off != z {
			t.Errorf("dilim %v: %v %v", z, off, ok)
		}
	}
	if _, ok := exactOffset(base.Add(3*time.Hour+7*time.Minute).Format("2006-01-02 15:04:05"), base.UnixMilli()); ok {
		t.Error("15 dakikanın katı olmayan fark kabul edildi")
	}
}
