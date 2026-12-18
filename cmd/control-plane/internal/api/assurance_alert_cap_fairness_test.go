// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"fmt"
	"testing"
)

// 50 matches, limit 20, 23 already open: new alarms go to the ones that are not open, those with a heartbeat first, at most in 2 rounds all get an alarm.
func TestSelectCappedMatchesFairness(t *testing.T) {
	var all []Match
	open := map[string]bool{}
	for i := 0; i < 50; i++ {
		m := Match{Fingerprint: fmt.Sprintf("silence|asset%02d", i), Count: 1, Evidence: map[string]any{"silent_minutes": 100 + i}}
		if i == 48 || i == 49 { // the last ones: with a heartbeat, last in the order
			m.Evidence["heartbeat"] = true
		}
		if i < 23 {
			open[m.Fingerprint] = true
		}
		all = append(all, m)
	}
	alerted := map[string]int{}
	for fp := range open {
		alerted[fp] = 1
	}
	var firstCycleNew []string
	for cycle := 1; cycle <= 2; cycle++ {
		sel, trunc := selectCappedMatches(all, open, 20)
		newCount := 0
		for _, m := range sel {
			if !open[m.Fingerprint] {
				newCount++
				if cycle == 1 {
					firstCycleNew = append(firstCycleNew, m.Fingerprint)
				}
			}
			// raise: updated if open (no duplicate record), opened if not
			alerted[m.Fingerprint]++
		}
		if cycle == 1 {
			if newCount != 20 || trunc != 7 {
				t.Fatalf("cycle1 new=%d trunc=%d, want 20/7", newCount, trunc)
			}
			if len(sel) != 23+20 {
				t.Fatalf("açık alarmlar da tazelenmeli: %d", len(sel))
			}
		}
		for _, m := range sel {
			open[m.Fingerprint] = true
		}
	}
	if firstCycleNew[0] != "silence|asset48" && firstCycleNew[0] != "silence|asset49" {
		t.Fatalf("kalp atışlı önce olmalı: %v", firstCycleNew[:3])
	}
	if firstCycleNew[1] != "silence|asset48" && firstCycleNew[1] != "silence|asset49" {
		t.Fatalf("iki kalp atışlı ilk iki sırada olmalı: %v", firstCycleNew[:3])
	}
	for _, m := range all {
		if !open[m.Fingerprint] {
			t.Fatalf("2 turdan sonra alarmsız kaldı: %s", m.Fingerprint)
		}
	}
	// in the third round the limit is not exceeded: the summary alarm closes (truncated == 0)
	if _, trunc := selectCappedMatches(all, open, 20); trunc != 0 {
		t.Fatalf("cycle3 trunc=%d", trunc)
	}
}

func TestSelectCappedMatchesSeverityAndNoCap(t *testing.T) {
	all := []Match{{Fingerprint: "a", Severity: "low", Count: 9}, {Fingerprint: "b", Severity: "high", Count: 1}, {Fingerprint: "c", Severity: "high", Count: 5}}
	sel, trunc := selectCappedMatches(all, nil, 2)
	if trunc != 1 || len(sel) != 2 || sel[0].Fingerprint != "c" || sel[1].Fingerprint != "b" {
		t.Fatalf("sel=%v trunc=%d", sel, trunc)
	}
	if sel, trunc := selectCappedMatches(all, nil, 0); len(sel) != 3 || trunc != 0 {
		t.Fatal("cap 0 = sınırsız")
	}
	// if all are open there is no new alarm, the limit is not consumed
	sel, trunc = selectCappedMatches(all, map[string]bool{"a": true, "b": true, "c": true}, 1)
	if len(sel) != 3 || trunc != 0 {
		t.Fatalf("sel=%d trunc=%d", len(sel), trunc)
	}
}
