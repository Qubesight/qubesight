// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package notify

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestBuildEmailOptionalHeaders(t *testing.T) {
	cfg := SMTPConfig{From: "qs@example.com"}
	now := time.Unix(0, 0)
	plain := string(BuildEmail(cfg, EmailMessage{Subject: "s", Text: "t"}, []string{"a@example.com"}, "id1", now))
	if strings.Contains(plain, "Reply-To") || strings.Contains(plain, "In-Reply-To") {
		t.Fatalf("başlıksız ileti ek başlık taşımamalı:\n%s", plain)
	}
	raw := string(BuildEmail(cfg, EmailMessage{
		Subject: "s", Text: "t", ReplyTo: "Security <sec@example.com>",
		Headers: map[string]string{"X-QubeSight-Ticket": "T-1", "In-Reply-To": "<p@qubesight>", "References": "<p@qubesight> <q@qubesight>"},
	}, []string{"a@example.com"}, "id1", now))
	for _, want := range []string{"Reply-To: Security <sec@example.com>\r\n", "X-QubeSight-Ticket: T-1\r\n", "In-Reply-To: <p@qubesight>\r\n", "References: <p@qubesight> <q@qubesight>\r\n", "Message-ID: <id1>\r\n"} {
		if !strings.Contains(raw, want) {
			t.Errorf("eksik başlık %q:\n%s", want, raw)
		}
	}
	if strings.Index(raw, "X-QubeSight-Ticket") > strings.Index(raw, "MIME-Version") {
		t.Error("ek başlık MIME-Version'dan önce olmalı")
	}
}

func TestValidateHeadersRejectsInjection(t *testing.T) {
	bad := []EmailMessage{
		{ReplyTo: "a@example.com\r\nBcc: x@example.com"},
		{ReplyTo: "not an address"},
		{MessageID: "x\r\nBcc: y"},
		{MessageID: "<x>"},
		{Headers: map[string]string{"X-A": "v\nBcc: x@example.com"}},
		{Headers: map[string]string{"X-A\r\nBcc": "v"}},
		{Headers: map[string]string{"X A": "v"}},
		{Headers: map[string]string{"": "v"}},
		{Headers: map[string]string{"Subject": "ezme"}},
		{Headers: map[string]string{"bcc": "x@example.com"}},
		{Headers: map[string]string{"Content-Type": "text/html"}},
	}
	for i, m := range bad {
		if err := m.ValidateHeaders(); err == nil {
			t.Errorf("#%d reddedilmeli: %+v", i, m)
		}
	}
	if err := (EmailMessage{ReplyTo: "a@example.com", MessageID: "a.b@qubesight", Headers: map[string]string{"X-QubeSight-Ticket": "T-1"}}).ValidateHeaders(); err != nil {
		t.Errorf("geçerli ileti reddedildi: %v", err)
	}
}

func TestBuildEmailDropsUnsafeHeaders(t *testing.T) {
	raw := string(BuildEmail(SMTPConfig{From: "qs@example.com"}, EmailMessage{Subject: "s", Text: "t",
		ReplyTo: "a@example.com\r\nBcc: x@example.com"}, []string{"a@example.com"}, "id1", time.Unix(0, 0)))
	if strings.Contains(raw, "Bcc:") || strings.Contains(raw, "Reply-To") {
		t.Fatalf("güvensiz başlık yazılmamalı:\n%s", raw)
	}
}

func TestSendEmailRejectsUnsafeHeadersBeforeDial(t *testing.T) {
	cfg := SMTPConfig{Host: "127.0.0.1", Port: 1, From: "qs@example.com", To: []string{"a@example.com"}}
	err := SendEmail(context.Background(), cfg, EmailMessage{Subject: "s", Text: "t", Headers: map[string]string{"X-A": "v\r\nBcc: x"}})
	if err == nil || !strings.Contains(err.Error(), "satır sonu") {
		t.Fatalf("başlık hatası bekleniyordu, alındı: %v", err)
	}
}
