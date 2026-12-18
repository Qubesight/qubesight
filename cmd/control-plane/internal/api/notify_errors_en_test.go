// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

// 2.0.107: alarm rule / mail server status and channel test errors are in English in the EN UI (the server's response as is).
func TestMailErrorsEnglish(t *testing.T) {
	_, err := (generalMailSettings{}).smtpConfig()
	if !errors.Is(err, errMailServerNotConfigured) {
		t.Fatalf("beklenen errMailServerNotConfigured, gelen %v", err)
	}
	if !strings.Contains(err.Error(), "giden e-posta sunucusu yapılandırılmamış") {
		t.Fatalf("Türkçe metin değişmemeli: %q", err.Error())
	}
	if en := errTextEN(err); !strings.HasPrefix(en, "the outgoing mail server is not configured") || strings.ContainsAny(en, "ğışçöüİ") {
		t.Fatalf("EN metin: %q", en)
	}
	// A wrapped SMTP error from the notify package: the prefix is translated, the server's response stays.
	send := fmt.Errorf("MAIL FROM reddedildi: %w", errors.New("530 5.7.0 Must issue a STARTTLS command first"))
	if got, want := errTextEN(send), "MAIL FROM rejected: 530 5.7.0 Must issue a STARTTLS command first"; got != want {
		t.Fatalf("got %q want %q", got, want)
	}
	if got := textEN("SMTP portu geçersiz: 70000"); got == "" {
		t.Fatal("boş")
	}
	if _, err := (generalMailSettings{Host: "mail.example.com", Port: 70000}).smtpConfig(); err == nil || errTextEN(err) != "invalid SMTP port: 70000" {
		t.Fatalf("port hatası EN: %v / %q", err, errTextEN(err))
	}
}
