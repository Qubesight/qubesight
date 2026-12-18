// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"strings"
	"testing"
)

// The rule-mail system channel carries a stable code and an English name; user channels carry neither.
func TestRuleMailChannelCodeAndNames(t *testing.T) {
	it := OutboxItem{ChannelID: RuleMailChannelID, Channel: "Kural e-posta alıcıları (Bildirim → SMTP sunucusu)"}
	it.fillEN()
	if it.ChannelCode != "rule_mail" || !strings.HasPrefix(it.ChannelEN, "Rule e-mail recipients") || strings.Contains(it.Channel, "Bildirim → SMTP") {
		t.Fatalf("rule mail channel: %+v", it)
	}
	user := OutboxItem{ChannelID: "ch-abc", Channel: "Ops mail"}
	user.fillEN()
	if user.ChannelCode != "" || user.ChannelEN != "" || user.Channel != "Ops mail" {
		t.Fatalf("user channel changed: %+v", user)
	}
}

// A last error stored with the pre-2.0.139 menu path still gets its English text.
func TestOldMailServerErrorStillTranslates(t *testing.T) {
	old := "giden e-posta sunucusu yapılandırılmamış: Alarmlar ve Bildirim → Bildirim → Giden e-posta sunucusu (SMTP) kartında SMTP sunucusunu ve gönderen adresini girin"
	if en := textEN(old); !strings.Contains(en, "Settings → Notifications") {
		t.Fatalf("old stored error: %q", en)
	}
	if en := errTextEN(errMailServerNotConfigured); !strings.Contains(en, "Settings → Notifications") {
		t.Fatalf("current error: %q", en)
	}
}
