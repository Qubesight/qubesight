// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package main

import (
	"strings"
	"testing"
)

// -set-install-profile: the JSON sent by install.sh is read and checked; an unknown field (e.g. a password by mistake) does not enter the record.
func TestDecodeInstallProfile(t *testing.T) {
	const good = `{"address":"192.0.2.10","hostname":"lab10","public_host":"192.0.2.10","bind_public":"0.0.0.0",
		"ports":{"ui":3000,"api":8085,"syslog":5140,"kafka":9092,"snmp":162,"clickhouse_http":8123,"clickhouse_native":9002},
		"timezone":"Europe/Istanbul","profiles":["updater","restore"],"vip":"192.0.2.200/24","tls":"on","install_dir":"/opt/qubesight","version":"2.0.4"}`
	p, err := decodeInstallProfile(strings.NewReader(good))
	if err != nil || p.Ports.Kafka != 9092 || p.Profiles[0] != "restore" || p.Version != "2.0.4" || p.UpdatedAt.IsZero() {
		t.Fatalf("%+v %v", p, err)
	}
	for name, in := range map[string]string{
		"bilinmeyen alan": strings.Replace(good, `"tls":"on"`, `"tls":"on","admin_password":"x"`, 1),
		"geçersiz port":   strings.Replace(good, `"ui":3000`, `"ui":0`, 1),
		"geçersiz adres":  strings.Replace(good, `"public_host":"192.0.2.10"`, `"public_host":"a b"`, 1),
		"JSON değil":      "public_host=x",
		"adres de ad yok": strings.Replace(strings.Replace(good, `"address":"192.0.2.10",`, ``, 1), `"hostname":"lab10",`, ``, 1),
	} {
		if _, err := decodeInstallProfile(strings.NewReader(in)); err == nil {
			t.Errorf("%s: reddedilmeliydi", name)
		}
	}
}
