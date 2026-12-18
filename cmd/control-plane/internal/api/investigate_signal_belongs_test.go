// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import "testing"

// Only the account's own signals enter the evidence: the full name (case-insensitive) and, if the server is known, it must have been seen on that server.
func TestInvSignalBelongs(t *testing.T) {
	sig := func(entity string, assets ...string) ThreatSignal {
		return ThreatSignal{Entity: entity, Assets: assets}
	}
	cases := []struct {
		name           string
		sg             ThreatSignal
		entity, server string
		want           bool
	}{
		{"exact", sig("QS_X", "hana-01"), "QS_X", "hana-01", true},
		{"case differs, same server", sig("qs_x", "hana-01"), "QS_X", "hana-01", true},
		{"substring is another account", sig("SYSTEM", "ora-01"), "SYS", "ora-01", false},
		{"same name, other server (lab: PG qs_X vs HANA QS_X)", sig("qs_QSMIX1", "pg-01"), "QS_QSMIX1", "hana-01", false},
		{"server unknown keeps it", sig("qs_x", "pg-01"), "QS_X", "", true},
		{"signal without assets keeps it", sig("QS_X"), "QS_X", "hana-01", true},
		{"server case-insensitive", sig("QS_X", "HANA-01"), "QS_X", "hana-01", true},
	}
	for _, c := range cases {
		if got := invSignalBelongs(c.sg, c.entity, c.server); got != c.want {
			t.Errorf("%s: %v, beklenen %v", c.name, got, c.want)
		}
	}
}
