// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// 2.0.100: when the collector's certificate is not trusted (Guardium TLS "ca" mode, the unit presented a new certificate) the agents under it are carried as "state could
// not be read (certificate)", not "cannot reach the parent device"; the morning summary writes this as a separate item with a trust step, and does not count the agents as "down".
func TestGuardiumTLSUntrustedCarriesAgentsAndBriefs(t *testing.T) {
	if !isGuardiumTLSTrustError(errors.New(`Post "https://192.0.2.8:8443/restAPI/online_report": guardium certificate is not signed by the trusted CA: x509: certificate signed by unknown authority`)) {
		t.Fatal("x509 güven hatası tanınmalı")
	}
	if isGuardiumTLSTrustError(errors.New("dial tcp 10.0.0.1:8443: i/o timeout")) {
		t.Fatal("zaman aşımı sertifika hatası değildir")
	}
	t0 := time.Date(2026, 11, 16, 10, 0, 0, 0, time.UTC)
	agent := upEntity(healthKindStap, "a")
	ok := map[string]bool{agent.scope(): true}
	rows, _ := applyHealthTransitions(t0, map[string]healthPrev{}, []healthEntity{agent}, ok)
	// In the next round the collector's S-TAP report could not be read because of the certificate.
	rows2, _ := applyHealthTransitionsWith(t0.Add(5*time.Minute), prevOf(rows), nil, map[string]bool{}, map[string]string{agent.scope(): reasonParentTLSUntrusted})
	if len(rows2) != 1 || rows2[0].State != healthStateUnknown || rows2[0].Reason != reasonParentTLSUntrusted {
		t.Fatalf("ajan sertifika nedeniyle taşınmalı: %+v", rows2)
	}
	rows3, _ := applyHealthTransitions(t0.Add(10*time.Minute), prevOf(rows), nil, map[string]bool{})
	if rows3[0].Reason != reasonParentUnreachable {
		t.Fatalf("neden bilinmiyorsa eski davranış: %+v", rows3[0])
	}

	g := guardiumBrief{Verdict: "attention"}
	g.Summary.Agents.Total, g.Summary.Agents.Unknown = 1, 1
	g.Issues = append(g.Issues, []byte(`{"kind":"unit","name":"collector5","reason":"tls_untrusted","detail":"SHA-256 AABBCCDDEEFF00112233445566778899"}`))
	g.Agents = append(g.Agents, struct {
		Name   string `json:"name"`
		State  string `json:"state"`
		Reason string `json:"reason"`
	}{Name: "pg-128", State: "unknown", Reason: reasonParentTLSUntrusted})
	f := briefingFacts{Guardium: guardiumFacts(g), Sensitive: &briefSensitive{GroupsPending: 16, GroupsAdded: 3, GroupsPendingNames: []string{"KVKK (10)"}}}
	items := buildBriefingItems(f)
	var tls, agents, groups bool
	for _, it := range items {
		switch {
		case it.ID == "guardium_tls":
			tls = it.Link == "/stream-sources?tab=guardium" && strings.Contains(it.Text.TR, "1 cihazın") && strings.Contains(it.Text.TR, "collector5") && strings.Contains(it.Text.EN, "1 appliance")
		case it.ID == "guardium_agents", it.ID == "guardium_verdict":
			agents = true
		case it.ID == "groups_review":
			groups = it.Link == "/assurance/groups" && strings.Contains(it.Text.TR, "16 yeni üye") && strings.Contains(it.Text.TR, "KVKK")
		}
	}
	if !tls || agents || !groups {
		t.Fatalf("özet maddeleri: tls=%v ajan(olmamalı)=%v gruplar=%v %+v", tls, agents, groups, items)
	}
}
