// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

func goodProfile() InstallProfile {
	return InstallProfile{Address: "192.0.2.10", Hostname: "lab10", PublicHost: "192.0.2.10", BindPublic: "0.0.0.0",
		Ports:    InstallPorts{UI: 3000, API: 8085, Syslog: 5140, Kafka: 9092, SNMP: 162, ClickHouseHTTP: 8123, ClickHouseNative: 9002},
		Timezone: "Europe/Istanbul", Profiles: []string{"updater", "restore", "updater"}, VIP: "192.0.2.200/24", TLS: "on", InstallDir: "/opt/qubesight", Version: "2.0.4"}
}

// The record is written back to .env and to the wizard's fields: only safe forms are accepted; profiles are simplified.
func TestInstallProfileValidate(t *testing.T) {
	p := goodProfile()
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(p.Profiles, []string{"restore", "updater"}) {
		t.Fatalf("profiller sıralı ve tekil olmalı: %v", p.Profiles)
	}
	for name, mut := range map[string]func(*InstallProfile){
		"adres yok":            func(p *InstallProfile) { p.Address, p.Hostname = "", "" },
		"adres IPv4 değil":     func(p *InstallProfile) { p.Address = "lab10" },
		"genel adreste boşluk": func(p *InstallProfile) { p.PublicHost = "a b" },
		"genel adreste $":      func(p *InstallProfile) { p.PublicHost = "x$(id)" },
		"port 0":               func(p *InstallProfile) { p.Ports.Kafka = 0 },
		"port büyük":           func(p *InstallProfile) { p.Ports.UI = 70000 },
		"dinleme adresi":       func(p *InstallProfile) { p.BindPublic = "*" },
		"saat dilimi":          func(p *InstallProfile) { p.Timezone = "Europe/Istanbul;x" },
		"profil":               func(p *InstallProfile) { p.Profiles = []string{"Re store"} },
		"sanal IP önek":        func(p *InstallProfile) { p.VIP = "192.0.2.200/31" },
		"sanal IP":             func(p *InstallProfile) { p.VIP = "300.1.1.1" },
		"tls":                  func(p *InstallProfile) { p.TLS = "yes" },
		"dizin göreli":         func(p *InstallProfile) { p.InstallDir = "opt/qs" },
		"sürüm":                func(p *InstallProfile) { p.Version = "2.0 .4" },
	} {
		q := goodProfile()
		mut(&q)
		if err := q.Validate(); err == nil {
			t.Errorf("%s: reddedilmeliydi", name)
		}
	}
	q := goodProfile()
	q.BindPublic = ""
	if err := q.Validate(); err != nil || q.BindPublic != "0.0.0.0" {
		t.Fatalf("boş dinleme adresi 0.0.0.0 olur: %v %q", err, q.BindPublic)
	}
}

func TestPickInstallProfileChoosesThisServer(t *testing.T) {
	old := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	list := []InstallProfile{{Address: "10.0.0.1", UpdatedAt: old}, {Address: "10.0.0.2", UpdatedAt: old.Add(time.Hour)}, {Address: "10.0.0.3", UpdatedAt: old}}
	if p := PickInstallProfile(list, []string{"10.0.0.3"}, "10.0.0.1"); p.Address != "10.0.0.1" {
		t.Fatalf("kümedeki yerin adresi önce: %+v", p)
	}
	if p := PickInstallProfile(list, []string{"127.0.0.1", "10.0.0.3"}, ""); p.Address != "10.0.0.3" {
		t.Fatalf("sunucunun kendi adresi: %+v", p)
	}
	if p := PickInstallProfile(list, []string{"172.16.0.9"}, ""); p.Address != "10.0.0.2" {
		t.Fatalf("yeni makinede en son yazılan: %+v", p)
	}
	if PickInstallProfile(nil, []string{"10.0.0.1"}, "") != nil {
		t.Fatal("kayıt yoksa nil")
	}
}

func profileEnvOf(lines []string) map[string]string {
	out := map[string]string{}
	for _, l := range lines {
		k, v, _ := strings.Cut(l, "=")
		out[k] = v
	}
	return out
}

// The record in the backup is read even if it contains malformed entries; an invalid entry is skipped.
func TestParseInstallProfilesSkipsInvalid(t *testing.T) {
	good, bad := goodProfile(), goodProfile()
	bad.PublicHost = "a b"
	raw, _ := json.Marshal(installProfileSet{Servers: []InstallProfile{good, bad}})
	if got := parseInstallProfiles(raw); len(got) != 1 || got[0].Address != good.Address {
		t.Fatalf("%+v", got)
	}
	if parseInstallProfiles([]byte(`{"servers":"x"}`)) != nil {
		t.Fatal("bozuk kayıt")
	}
}
