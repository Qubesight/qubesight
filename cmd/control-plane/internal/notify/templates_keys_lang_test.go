// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package notify

import (
	"strings"
	"testing"
)

// 2.0.107: {{.JSON}}, {{.KV}} and the built-in RFC 5424 SD keys follow the notification language (no Turkish keys remain in English).
func TestTemplateKeysFollowLanguage(t *testing.T) {
	n := SampleNotification()
	ts := TemplateSet{Syslog: "{{.JSON}} | {{.KV}}"}
	cfg := SyslogConfig{Format: "rfc5424", Hostname: "qs1", AppName: "qubesight"}
	n.Lang = LangEN
	m, err := ts.RenderSyslog(n, cfg)
	if err != nil {
		t.Fatal(err)
	}
	line := FormatSyslog(cfg, m)
	for _, want := range []string{`"Client IP":`, `"Regulation":`, `"Users":`, `ClientIP="`, `Operation="`, ` Client_IP="`, ` Regulation="`} {
		if !strings.Contains(line, want) {
			t.Fatalf("EN satırda %q yok: %s", want, line)
		}
	}
	for _, bad := range []string{"Düzenleme", "Duzenleme", "Kullanıcılar", "Kullanicilar", "İstemci", "Istemci", "Islem", "Varlik", "Hassasiyet", "Kapsam", "Nesne", "Yurutme"} {
		if strings.Contains(line, bad) {
			t.Fatalf("EN satırda Türkçe anahtar %q: %s", bad, line)
		}
	}
	n.Lang = LangTR
	m, err = ts.RenderSyslog(n, cfg)
	if err != nil {
		t.Fatal(err)
	}
	line = FormatSyslog(cfg, m)
	for _, want := range []string{`"İstemci IP":`, `IstemciIP="`, ` Istemci_IP="`, ` Duzenleme="`} {
		if !strings.Contains(line, want) {
			t.Fatalf("TR satırda %q yok: %s", want, line)
		}
	}
}
