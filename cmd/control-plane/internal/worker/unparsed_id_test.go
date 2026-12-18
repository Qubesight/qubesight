// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import "testing"

// TestUnparsedLogIDStableOnRedelivery: when the same Kafka message is redelivered (rebalance during a patch/blue-green switch, B6)
// the line that cannot be parsed must get the same identity; a different message must get a different identity. If there is no position and receive time the old behaviour (the given identity).
func TestUnparsedLogIDStableOnRedelivery(t *testing.T) {
	a := &RawLog{LogSource: "syslog", ReceivedAt: "2026-11-17T17:05:13.123Z", kOK: true, kPart: 3, kOff: 1042, kIdx: 0}
	b := *a // redelivery: the same message
	id1 := unparsedLogID(a, "<14>x free text", "rand-1")
	id2 := unparsedLogID(&b, "<14>x free text", "rand-2")
	if id1 != id2 || id1 == "rand-1" {
		t.Fatalf("redelivery must keep the id: %s vs %s", id1, id2)
	}
	c := *a
	c.kOff = 1043
	if unparsedLogID(&c, "<14>x free text", "r") == id1 {
		t.Fatal("different offset must change the id")
	}
	d := *a
	if unparsedLogID(&d, "<14>y other text", "r") == id1 {
		t.Fatal("different payload must change the id")
	}
	if got := unparsedLogID(&RawLog{LogSource: "syslog"}, "p", "fallback"); got != "fallback" {
		t.Fatalf("no coordinates: want fallback, got %s", got)
	}
}
