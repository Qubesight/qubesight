// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"strings"
	"testing"
)

// Overview answers are read by auditors and non-admin roles: they name the locked store by kind, never by its internal endpoint, and
// they do not repeat raw export errors (which carry hosts and ports). The endpoint stays in the admin-only cold-tier settings.
func TestScorecardHidesInternalStoreEndpoint(t *testing.T) {
	const endpoint = "qs-minio:9000"
	rawErr := "dial tcp 10.0.0.5:9000: connect: connection refused"
	a := &Assurance{}
	for _, tc := range []struct {
		mode, wantTR, wantEN string
	}{
		{"local", "bu sunucudaki yerleşik kilitli depoya", "the built-in locked store on this server"},
		{"external", "harici depodaki kilitli audit-lock bucket", "the locked bucket audit-lock on the configured external store"},
	} {
		c := &ColdTierStatus{Enabled: true, Mode: tc.mode, ColdYears: 7, LastError: rawErr,
			Store: ColdStoreInfo{Endpoint: endpoint, Bucket: "audit-lock", LockMode: "COMPLIANCE", Reachable: true}}
		it := scoreItem(a.buildScorecard(scoreInputs{cold: c}, map[string]string{}), "immutability_proof")
		if !strings.Contains(it.Answer.TR, tc.wantTR) || !strings.Contains(it.Answer.EN, tc.wantEN) {
			t.Fatalf("%s: answer does not name the store: %+v", tc.mode, it.Answer)
		}
		texts := []string{it.Answer.TR, it.Answer.EN}
		for _, g := range it.Gaps {
			texts = append(texts, g.TR, g.EN)
		}
		for _, f := range it.Facts {
			texts = append(texts, f.Value, f.ValueEN)
		}
		for _, s := range texts {
			if strings.Contains(s, endpoint) || strings.Contains(s, "10.0.0.5") || strings.Contains(s, ":9000") {
				t.Fatalf("%s: internal endpoint in user-facing text: %q", tc.mode, s)
			}
		}
		if len(it.Gaps) == 0 {
			t.Fatalf("%s: export error must still be reported as a gap", tc.mode)
		}
		assertEnglishClean(t, Scorecard{Items: []ScoreItem{it}})
	}
}
