// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package main

import (
	"context"
	"errors"
	"testing"

	"github.com/qubesight/control-plane/internal/api"
	"github.com/qubesight/control-plane/internal/snmpd"
)

// SEC-02 #17: while SNMPv3 is enabled v1/v2c is open only with a community the operator explicitly set. The product's default community ("qubesight")
// alone is not enough; if QubeSight applied it to the Guardium alerter (applied_at) the traps of the existing install are preserved.
func TestSNMPV1V2CWithV3NeedsExplicitCommunity(t *testing.T) {
	cases := []struct {
		name string
		s    api.GuardiumSMTPSettings
		want bool
	}{
		{"v3 parolaları kayıtlı: varsayılan community, uygulanmamış", api.GuardiumSMTPSettings{SnmpVersion: "v3", SnmpCommunity: "qubesight", SnmpV3CredentialsStored: true}, false},
		{"boş community", api.GuardiumSMTPSettings{SnmpVersion: "v3", SnmpCommunity: "  "}, false},
		{"varsayılan community Guardium'a uygulanmış", api.GuardiumSMTPSettings{SnmpVersion: "v3", SnmpCommunity: "qubesight", AppliedAt: "2026-10-20T10:00:00Z", SnmpV3CredentialsStored: true}, true},
		// SEC-02 review: an upgraded install; the profile is only the product's default (v3, no password), the alerter was set up manually with v2c per the documentation.
		{"v3 hiç yapılandırılmamış: varsayılan community, uygulanmamış", api.GuardiumSMTPSettings{SnmpVersion: "v3", SnmpCommunity: "qubesight"}, true},
		{"operatörün girdiği community", api.GuardiumSMTPSettings{SnmpVersion: "v3", SnmpCommunity: "ozel-c0mmunity"}, true},
	}
	for _, c := range cases {
		if got := snmpV1V2CWithV3(c.s); got != c.want {
			t.Errorf("%s: snmpV1V2CWithV3 = %v, beklenen %v", c.name, got, c.want)
		}
	}
}

// SEC-02 review: when the SNMP setting cannot be read (PG outage, failover in the cluster) the listener's policy does not change: the last good configuration is returned and
// the community is not overwritten. If at startup there is no good setting the pre-fix behaviour continues (v3 off, default community).
func TestSNMPConfigLoaderKeepsLastGoodConfigOnReadError(t *testing.T) {
	good := api.GuardiumSMTPSettings{SnmpVersion: "v3", SnmpCommunity: "ozel-c0mmunity", SnmpV3User: "qsv3", SnmpV3AuthProto: "SHA",
		SnmpV3AuthPass: "authpass1", SnmpV3PrivProto: "AES", SnmpV3PrivPass: "privpass1", SnmpV3CredentialsStored: true}
	var readErr error
	var communities []string
	l := &snmpConfigLoader{
		read: func(context.Context) (api.GuardiumSMTPSettings, error) {
			if readErr != nil {
				// fetchSMTPSettings returns the defaults together with the error: they must never be applied.
				return api.GuardiumSMTPSettings{SnmpVersion: "v3", SnmpCommunity: snmpd.DefaultCommunity}, readErr
			}
			return good, nil
		},
		setCommunity: func(c string) { communities = append(communities, c) },
	}

	readErr = errors.New("connection reset by peer")
	if cfg := l.load(); cfg.Enabled || cfg.AcceptV1V2C {
		t.Fatalf("açılışta iyi ayar yokken düzeltme öncesi davranış (v3 kapalı) sürmeli: %+v", cfg)
	}
	if len(communities) != 0 || l.loaded() {
		t.Fatalf("okuma hatasında community değişmemeli, ayar yüklenmiş sayılmamalı: %v", communities)
	}

	readErr = nil
	want := l.load()
	if !want.Enabled || want.User != "qsv3" || want.AuthPassword != "authpass1" || !want.AcceptV1V2C {
		t.Fatalf("iyi ayar yüklenmeli: %+v", want)
	}

	readErr = errors.New("canceling statement due to statement timeout")
	if got := l.load(); got != want {
		t.Fatalf("okuma hatasında son iyi yapılandırma korunmalı: %+v, beklenen %+v", got, want)
	}
	if len(communities) != 1 || communities[0] != "ozel-c0mmunity" {
		t.Fatalf("okuma hatası community'yi varsayılanla ezmemeli: %v", communities)
	}
}
