// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package notify

import (
	"bufio"
	"context"

	"encoding/base64"
	"encoding/json"
	"io"

	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func ctx5() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 5*time.Second)
}

func TestFormatSyslogRFC5424(t *testing.T) {
	cfg := SyslogConfig{Facility: "authpriv", AppName: "qubesight", Hostname: "qs-host"}
	ts := time.Date(2026, 10, 14, 12, 0, 0, 0, time.UTC)
	got := FormatSyslog(cfg, SyslogMessage{Severity: SevWarning, Timestamp: ts, MsgID: "AUTH_LOGIN_FAILED",
		SD: map[string]map[string]string{"qs@32473": {"actor": `bad"user]`, "ip": "10.0.0.1"}}, Text: "line1\nline2"})
	// authpriv(10)*8 + warning(4) = 84
	if !strings.HasPrefix(got, "<84>1 2026-10-14T12:00:00.000Z qs-host qubesight ") {
		t.Fatalf("başlık hatalı: %q", got)
	}
	if !strings.Contains(got, ` AUTH_LOGIN_FAILED [qs@32473 actor="bad\"user\]" ip="10.0.0.1"] line1 line2`) {
		t.Fatalf("SD/MSG hatalı: %q", got)
	}
}

func TestFormatSyslogCEF(t *testing.T) {
	cfg := SyslogConfig{Facility: "local0", Format: "cef", Hostname: "h"}
	got := FormatSyslog(cfg, SyslogMessage{Severity: SevInfo, Timestamp: time.Unix(0, 0), MsgID: "X", CEFSignature: "ALERT|1", CEFName: "Sensitive DELETE",
		CEFSeverity: 8, CEFExt: map[string]string{"suser": "a=b", "act": "DELETE"}})
	if !strings.Contains(got, `CEF:0|QubeSight|Assurance|1.0|ALERT\|1|Sensitive DELETE|8|act=DELETE suser=a\=b`) {
		t.Fatalf("CEF hatalı: %q", got)
	}
}

func TestSyslogValidate(t *testing.T) {
	for _, c := range []SyslogConfig{{Network: "icmp", Address: "h:1"}, {Address: ""}, {Address: "nohostport"}, {Address: "h:1", Facility: "zzz"}, {Address: "h:1", Format: "xml"}} {
		c := c
		if c.Validate() == nil {
			t.Errorf("geçersiz ayar kabul edildi: %+v", c)
		}
	}
	ok := SyslogConfig{Address: "h:514"}
	if err := ok.Validate(); err != nil || ok.Network != "udp" || ok.Facility != "local0" || ok.Format != "rfc5424" {
		t.Fatalf("varsayılanlar: %v %+v", err, ok)
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

func TestSMTPPlain(t *testing.T) {
	s := startMiniSMTP(t, nil, false, "", "")
	host, port := s.Addr()
	c, cancel := ctx5()
	defer cancel()
	cfg := SMTPConfig{Host: host, Port: port, From: "QubeSight <qs@example.com>", To: []string{"a@example.com", "b@example.com"}, SubjectPrefix: "[QS]"}
	if err := SendEmail(c, cfg, EmailMessage{Subject: "Çok önemli alarm", Text: "metin ğüşiöç", HTML: "<b>html</b>"}); err != nil {
		t.Fatal(err)
	}
	if s.Count() != 1 {
		t.Fatalf("posta sayısı %d", s.Count())
	}
	m := s.Mails[0]
	if m.From != "qs@example.com" || len(m.To) != 2 || m.TLS || m.Auth {
		t.Fatalf("zarf: %+v", m)
	}
	if !strings.Contains(m.Data, "Subject: =?utf-8?q?[QS]_") && !strings.Contains(m.Data, "Subject: =?utf-8?") {
		t.Fatalf("konu kodlanmadı: %q", m.Data)
	}
	if !strings.Contains(m.Data, "multipart/alternative") {
		t.Fatal("çok parçalı değil")
	}
}

func TestSMTPSTARTTLSAndAuth(t *testing.T) {
	cert, ca := selfSigned(t)
	s := startMiniSMTP(t, &cert, false, "user", "pass")
	host, port := s.Addr()
	c, cancel := ctx5()
	defer cancel()
	cfg := SMTPConfig{Host: "localhost", Port: port, Security: "starttls", Username: "user", Password: "pass", From: "qs@example.com", To: []string{"a@example.com"}, CAFile: ca}
	_ = host
	if err := SendEmail(c, cfg, EmailMessage{Subject: "s", Text: "t"}); err != nil {
		t.Fatal(err)
	}
	if s.Count() != 1 || !s.Mails[0].TLS || !s.Mails[0].Auth {
		t.Fatalf("STARTTLS+AUTH beklenirdi: %+v", s.Mails)
	}
	// A wrong password must be rejected.
	cfg.Password = "nope"
	if err := SendEmail(c, cfg, EmailMessage{Subject: "s", Text: "t"}); err == nil || !strings.Contains(err.Error(), "kimlik doğrulama") {
		t.Fatalf("hatalı parola kabul edildi: %v", err)
	}
	// If no CA is given the certificate verification must fail.
	cfg.Password = "pass"
	cfg.CAFile = ""
	if err := SendEmail(c, cfg, EmailMessage{Subject: "s", Text: "t"}); err == nil {
		t.Fatal("güvenilmeyen sertifika kabul edildi")
	}
}

func TestSMTPImplicitTLS(t *testing.T) {
	cert, ca := selfSigned(t)
	s := startMiniSMTP(t, &cert, true, "", "")
	_, port := s.Addr()
	c, cancel := ctx5()
	defer cancel()
	cfg := SMTPConfig{Host: "localhost", Port: port, Security: "tls", From: "qs@example.com", To: []string{"a@example.com"}, CAFile: ca}
	if err := SendEmail(c, cfg, EmailMessage{Subject: "s", Text: "t"}); err != nil {
		t.Fatal(err)
	}
	if s.Count() != 1 || !s.Mails[0].TLS {
		t.Fatalf("örtük TLS beklenirdi: %+v", s.Mails)
	}
}

func TestSMTPRecipientRejectedAndValidation(t *testing.T) {
	s := startMiniSMTP(t, nil, false, "", "")
	s.Rejects["bad@example.com"] = true
	host, port := s.Addr()
	c, cancel := ctx5()
	defer cancel()
	cfg := SMTPConfig{Host: host, Port: port, From: "qs@example.com", To: []string{"bad@example.com"}}
	if err := SendEmail(c, cfg, EmailMessage{Subject: "s", Text: "t"}); err == nil || !strings.Contains(err.Error(), "RCPT") {
		t.Fatalf("reddedilen alıcı hata vermeli: %v", err)
	}
	if err := SendEmail(c, SMTPConfig{Host: host, Port: port, From: "bozuk"}, EmailMessage{}); err == nil {
		t.Fatal("geçersiz gönderen kabul edildi")
	}
	if err := SendEmail(c, SMTPConfig{Host: host, Port: port, From: "a@b.co"}, EmailMessage{Subject: "s"}); err == nil {
		t.Fatal("alıcısız gönderim kabul edildi")
	}
	if err := SendEmail(c, SMTPConfig{Host: "127.0.0.1", Port: 1, From: "a@b.co", To: []string{"x@y.zz"}}, EmailMessage{Subject: "s"}); err == nil {
		t.Fatal("ulaşılamayan sunucuda hata beklenirdi")
	}
}

func TestBuildEmailBase64Body(t *testing.T) {
	cfg := SMTPConfig{From: "qs@example.com"}
	raw := BuildEmail(cfg, EmailMessage{Subject: "Sub", Text: "gövde ğ"}, []string{"a@example.com"}, "id1", time.Unix(0, 0))
	parts := strings.SplitN(string(raw), "\r\n\r\n", 2)
	dec, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(parts[1], "\r\n", ""))
	if err != nil || string(dec) != "gövde ğ" {
		t.Fatalf("gövde çözülemedi: %v %q", err, dec)
	}
}

func TestWebhookSignedAndErrors(t *testing.T) {
	var gotSig, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotSig, gotBody = r.Header.Get("X-QubeSight-Signature"), string(b)
		if r.URL.Path == "/fail" {
			http.Error(w, "nope", 500)
			return
		}
		w.WriteHeader(204)
	}))
	defer srv.Close()
	c, cancel := ctx5()
	defer cancel()
	if err := SendWebhook(c, WebhookConfig{URL: srv.URL + "/ok", Secret: "s3cr3t"}, []byte(`{"a":1}`)); err != nil {
		t.Fatal(err)
	}
	if gotBody != `{"a":1}` || !strings.HasPrefix(gotSig, "t=") {
		t.Fatalf("webhook: %q %q", gotBody, gotSig)
	}
	// The signature must be verifiable.
	parts := strings.Split(gotSig, ",")
	ts := strings.TrimPrefix(parts[0], "t=")
	var unix int64
	for _, ch := range ts {
		unix = unix*10 + int64(ch-'0')
	}
	if want := SignWebhook("s3cr3t", time.Unix(unix, 0), []byte(`{"a":1}`)); want != gotSig {
		t.Fatalf("imza doğrulanamadı: %s != %s", want, gotSig)
	}
	if err := SendWebhook(c, WebhookConfig{URL: srv.URL + "/fail"}, []byte(`{}`)); err == nil || !strings.Contains(err.Error(), "500") {
		t.Fatalf("5xx hata vermeli: %v", err)
	}
	if err := SendWebhook(c, WebhookConfig{URL: "ftp://x"}, nil); err == nil {
		t.Fatal("geçersiz URL kabul edildi")
	}
	_ = bufio.NewReader
}

func TestNotificationRendering(t *testing.T) {
	n := Notification{Kind: "alert", Severity: SeverityCritical, Title: "Hassas tabloda DELETE <script>", Summary: "özet & detay",
		Fields: []Field{{Name: "Kullanıcı", Value: "ali"}, {Name: "Nesne", Value: "cards"}}, Time: time.Unix(0, 0), RuleID: "sensitive-delete", AlertID: 7, Link: "https://qs/alerts/7"}
	txt := n.PlainText()
	if !strings.Contains(txt, "CRITICAL — Hassas tabloda DELETE") || !strings.Contains(txt, "Kullanıcı: ali") {
		t.Fatalf("düz metin: %q", txt)
	}
	h := n.HTML()
	if strings.Contains(h, "<script>") || !strings.Contains(h, "&lt;script&gt;") {
		t.Fatalf("HTML kaçışlanmadı: %s", h)
	}
	if n.Subject() != "[CRITICAL] Hassas tabloda DELETE <script>" {
		t.Fatalf("konu: %q", n.Subject())
	}
	n.Test = true
	n.Resolved = true
	if !strings.HasPrefix(n.Subject(), "[TEST] [ÇÖZÜLDÜ] ") {
		t.Fatalf("test/çözüldü öneki: %q", n.Subject())
	}
	m := n.ToSyslog("")
	if m.Severity != SevCritical || m.SD["qubesight@32473"]["rule"] != "sensitive-delete" || m.SD["qubesight@32473"]["alert_id"] != "7" || m.MsgID != "SENSITIVE_DELETE" {
		t.Fatalf("syslog eşleme: %+v", m)
	}
	if SeverityRank("high") <= SeverityRank("medium") || SeverityRank("bilinmeyen") != 0 {
		t.Fatal("önem sıralaması")
	}
}

func TestWebhookTLSRejectsUntrustedCert(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	defer srv.Close()
	c, cancel := ctx5()
	defer cancel()
	// An untrusted (self-signed) certificate must be rejected; it is treated as a network error and is retryable.
	err := SendWebhook(c, WebhookConfig{URL: srv.URL}, []byte("{}"))
	if err == nil || !strings.Contains(err.Error(), "certificate") && !strings.Contains(err.Error(), "x509") {
		t.Fatalf("güvenilmeyen sertifika kabul edildi: %v", err)
	}
	// An invalid CA file is a permanent error.
	err = SendWebhook(c, WebhookConfig{URL: srv.URL, CAFile: "/yok/ca.pem"}, []byte("{}"))
	if err == nil || IsRetryable(err) {
		t.Fatalf("eksik CA dosyası kalıcı hata olmalı: %v", err)
	}
}

func jsonUnmarshal(b []byte, v any) error { return json.Unmarshal(b, v) }

func TestSDNameFoldsTurkishLettersToASCII(t *testing.T) {
	for in, want := range map[string]string{"Tür": "Tur", "Kullanıcı": "Kullanici", "İlk/Son": "Ilk/Son", "Şiddet": "Siddet", "a b=c]d\"e": "a_b_c_d_e", "": "x"} {
		if got := sdName(in); got != want {
			t.Errorf("sdName(%q) = %q, beklenen %q", in, got, want)
		}
	}
}

func TestTestPrefixIsNotDuplicatedForSimulatedAlerts(t *testing.T) {
	plain := Notification{Test: true, Severity: "critical", Title: "Hassas nesnede DELETE"}
	sim := Notification{Test: true, Severity: "critical", Title: "[TEST] Hassas nesnede DELETE"}
	live := Notification{Severity: "critical", Title: "Hassas nesnede DELETE"}
	if got := plain.Subject(); got != "[TEST] [CRITICAL] Hassas nesnede DELETE" {
		t.Errorf("deneme konusu: %q", got)
	}
	if got := sim.Subject(); got != "[CRITICAL] [TEST] Hassas nesnede DELETE" {
		t.Errorf("simüle alarm konusu [TEST] öneki tekrarlamamalı: %q", got)
	}
	if got := live.Subject(); got != "[CRITICAL] Hassas nesnede DELETE" {
		t.Errorf("gerçek alarm konusu: %q", got)
	}
	if strings.Contains(sim.PlainText(), "[TEST] [TEST]") {
		t.Errorf("düz metin [TEST] önekini tekrarlıyor: %q", sim.PlainText())
	}
}

func TestBuildEmailWithAttachments(t *testing.T) {
	cfg := SMTPConfig{From: "qs@example.com"}
	raw := string(BuildEmail(cfg, EmailMessage{Subject: "Rapor", Text: "metin", HTML: "<p>html</p>", Attachments: []Attachment{
		{Name: "haftalık\r\nBcc: x@evil.com.csv", ContentType: "text/csv; charset=utf-8", Data: []byte("a,b\n1,2\n")},
		{Name: "rapor.pdf", ContentType: "application/pdf", Data: []byte("%PDF-1.4")},
	}}, []string{"a@example.com"}, "id2", time.Unix(0, 0)))
	if !strings.Contains(raw, "multipart/mixed") || !strings.Contains(raw, "multipart/alternative") {
		t.Fatalf("yapı eksik:\n%s", raw)
	}
	if strings.Count(raw, "Content-Disposition: attachment") != 2 {
		t.Fatalf("iki ek bekleniyordu:\n%s", raw)
	}
	if strings.Contains(raw, "\r\nBcc:") {
		t.Fatalf("ek adı başlık enjekte etti:\n%s", raw)
	}
	if !strings.Contains(raw, base64.StdEncoding.EncodeToString([]byte("a,b\n1,2\n"))) {
		t.Fatal("ek içeriği yok")
	}
}
