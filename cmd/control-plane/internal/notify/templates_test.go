// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package notify

import (
	"strings"
	"testing"
)

func TestExampleTemplatesValidate(t *testing.T) {
	if errs := ExampleTemplates().Validate(); len(errs) > 0 {
		t.Fatalf("örnek şablonlar doğrulamadan geçmeli: %+v", errs)
	}
}

func TestEmptyTemplatesKeepBuiltin(t *testing.T) {
	n := SampleNotification()
	n.Lang = LangTR
	mp := TemplateSet{}.RenderMail(n)
	if mp.Subject != n.Subject() || mp.HTML != n.HTML() || mp.Text != n.PlainText() || len(mp.Errors) > 0 {
		t.Fatalf("boş şablon yerleşik e-postayı değiştirmemeli")
	}
	cfg := SyslogConfig{Format: "rfc5424", Hostname: "h"}
	m, err := TemplateSet{}.RenderSyslog(n, cfg)
	if err != nil || m.Body != "" || m.NoSD {
		t.Fatalf("boş şablon syslog'u değiştirmemeli: %+v %v", m, err)
	}
}

func TestMailTemplateRendersAndEscapes(t *testing.T) {
	n := SampleNotification()
	n.Lang = LangTR
	n.Fields = append(n.Fields, Field{Name: "Kullanıcı", Value: `<script>alert(1)</script>`})
	ts := TemplateSet{
		MailSubject: "[ACME] {{.DefaultSubject}}",
		MailHTML:    `<p>{{.Field "Nesne"}}</p><p>{{.Field "kullanıcı"}}</p>{{.SQLHTML}}`,
		MailText:    `{{.Field "Object"}} {{.Status}}`,
	}
	mp := ts.RenderMail(n)
	if len(mp.Errors) > 0 {
		t.Fatalf("hata beklenmiyordu: %v", mp.Errors)
	}
	if mp.Subject != "[ACME] "+n.Subject() {
		t.Fatalf("konu: %q", mp.Subject)
	}
	if !strings.Contains(mp.HTML, "<p>PAGILA.public.customer</p>") || strings.Contains(mp.HTML, "<script>") || !strings.Contains(mp.HTML, "&lt;script&gt;") {
		t.Fatalf("HTML kaçışlanmalı: %s", mp.HTML)
	}
	if !strings.Contains(mp.HTML, "lower(c.email)") {
		t.Fatalf("SQLHTML eksik: %s", mp.HTML)
	}
	// In an English send the field is found by the Turkish key (and by the English name) too.
	n.Lang = LangEN
	mp = ts.RenderMail(n)
	if !strings.HasPrefix(mp.Text, "PAGILA.public.customer ALERT") {
		t.Fatalf("İngilizce metin: %q", mp.Text)
	}
}

func TestBrokenTemplateFallsBack(t *testing.T) {
	n := SampleNotification()
	n.Lang = LangTR
	ts := TemplateSet{MailSubject: "{{.Nope}}", MailHTML: "{{if}}", MailText: "   "}.Normalize()
	mp := ts.RenderMail(n)
	if mp.Subject != n.Subject() || mp.HTML != n.HTML() || mp.Text != n.PlainText() {
		t.Fatalf("hatalı şablon yerleşik biçime düşmeli")
	}
	if len(mp.Errors) != 1 { // {{if}} parse error; {{.Nope}} execution error -> 2; an empty-text template is ignored
		if len(mp.Errors) != 2 {
			t.Fatalf("hata sayısı: %v", mp.Errors)
		}
	}
	errs := ts.Validate()
	parts := map[string]bool{}
	for _, e := range errs {
		parts[e.Part] = true
	}
	if !parts[TplMailSubject] || !parts[TplMailHTML] || parts[TplMailText] {
		t.Fatalf("doğrulama hataları: %+v", errs)
	}
}

func TestSyslogTemplate(t *testing.T) {
	n := SampleNotification()
	n.Lang = LangEN
	cfg := SyslogConfig{Format: "cef", Hostname: "qs1", AppName: "qubesight"}
	ts := TemplateSet{Syslog: "LEEF:2.0|QubeSight|Assurance|1.0|{{.MsgID}}|^|sev={{.CEFSeverity}}^obj={{leef (.Field \"Nesne\")}}\nnext {{.KV}}", SyslogNoSD: true}
	m, err := ts.RenderSyslog(n, cfg)
	if err != nil {
		t.Fatal(err)
	}
	line := FormatSyslog(cfg, m)
	if strings.ContainsAny(line, "\r\n") {
		t.Fatalf("satır tek satır olmalı: %q", line)
	}
	// In an English notification the KV keys come from the English name (2.0.107); .Field "Nesne" is found by the Turkish key too.
	if !strings.Contains(line, " OBJECT_OP - LEEF:2.0|QubeSight|Assurance|1.0|OBJECT_OP|^|sev=8^obj=PAGILA.public.customer next Object=\"PAGILA.public.customer\" Operation=\"UPDATE\"") || !strings.Contains(line, "Executions=\"1\" ClientIP=") {
		t.Fatalf("satır: %s", line)
	}
	// In a Turkish notification the keys are the same as before 2.0.107 (existing SIEM parsers).
	n.Lang = LangTR
	mtr, err := ts.RenderSyslog(n, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if ltr := FormatSyslog(cfg, mtr); !strings.Contains(ltr, "next Nesne=\"PAGILA.public.customer\" Islem=\"UPDATE\"") || !strings.Contains(ltr, "Yurutme=\"1\" IstemciIP=") {
		t.Fatalf("Türkçe satır: %s", ltr)
	}
	n.Lang = LangEN
	// DefaultSyslog is the built-in CEF body.
	m2, err := TemplateSet{Syslog: "X {{.DefaultSyslog}}"}.RenderSyslog(n, cfg)
	if err != nil || !strings.HasPrefix(m2.Body, "X CEF:0|QubeSight|Assurance|1.0|OBJECT_OP|") {
		t.Fatalf("DefaultSyslog: %q %v", m2.Body, err)
	}
	if !strings.Contains(FormatSyslog(cfg, m2), "[qubesight@32473 ") {
		t.Fatalf("SD varsayılan olarak kalmalı")
	}
	// Faulty template: built-in MSG and SD.
	m3, err := TemplateSet{Syslog: "{{.Nope}}", SyslogNoSD: true}.RenderSyslog(n, cfg)
	if err == nil || m3.Body != "" || m3.NoSD {
		t.Fatalf("hatalı syslog şablonu yerleşik biçime düşmeli: %+v %v", m3, err)
	}
}

func TestTemplateLimits(t *testing.T) {
	big := strings.Repeat("x", TemplateMaxSource+1)
	if errs := (TemplateSet{MailText: big}).Validate(); len(errs) != 1 || errs[0].Part != TplMailText {
		t.Fatalf("boyut sınırı: %+v", errs)
	}
	// Output limit: a huge output with a nested loop over the fields.
	loop := `{{range .Fields}}{{range $.Fields}}{{range $.Fields}}{{range $.Fields}}{{$.DefaultText}}{{end}}{{end}}{{end}}{{end}}`
	if errs := (TemplateSet{Syslog: loop}).Validate(); len(errs) == 0 {
		t.Fatalf("çıktı sınırı aşılmalı")
	}
	// Infinite recursion hits the Go template depth limit.
	rec := `{{define "a"}}{{template "a" .}}{{end}}{{template "a" .}}`
	if errs := (TemplateSet{MailSubject: rec}).Validate(); len(errs) == 0 {
		t.Fatalf("özyineleme hata vermeli")
	}
}

func TestTemplateUpperIsTurkishAware(t *testing.T) {
	n := SampleNotification()
	n.Severity = SeverityInfo
	n.Lang = LangTR
	ts := TemplateSet{MailSubject: "{{upper .SeverityLabel}} {{lower \"IŞIK\"}}"}
	if got := ts.RenderMail(n).Subject; got != "BİLGİ ışık" {
		t.Fatalf("Türkçe büyük/küçük harf: %q", got)
	}
	n.Lang = LangEN
	if got := ts.RenderMail(n).Subject; !strings.HasPrefix(got, "INFO ") {
		t.Fatalf("İngilizce büyük harf: %q", got)
	}
}

func TestTemplateStripsSimulatedTestPrefix(t *testing.T) {
	n := SampleNotification()
	n.Lang = LangTR
	n.Title = "[TEST] Hassas nesnede DELETE: X"
	ts := TemplateSet{MailSubject: "[{{.Status}}] {{.Title}}"}
	if got := ts.RenderMail(n).Subject; got != "[TEST] Hassas nesnede DELETE: X" {
		t.Fatalf("simüle alarm konusu tek [TEST] taşımalı: %q", got)
	}
}
