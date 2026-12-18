// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/notify"
	"github.com/qubesight/control-plane/internal/notify/notifytest"
	"github.com/qubesight/control-plane/internal/testutil"
)

// ---- pure tests (no database needed) ----

// The choice in Settings > General maps correctly to the sender mode: in the UI TLS = STARTTLS, SSL = TLS from the start (SMTPS). If the port is empty, the mode's usual port.
func TestGeneralMailSettingsMapToSender(t *testing.T) {
	cases := []struct {
		starttls string
		port     int
		wantSec  string
		wantPort int
	}{
		{"NONE", 0, "none", 25},
		{"TLS", 0, "starttls", 587},
		{"SSL", 0, "tls", 465},
		{"", 0, "starttls", 587}, // the UI shows TLS when empty; sending does the same
		{"tls", 2525, "starttls", 2525},
		{"ssl", 1465, "tls", 1465},
	}
	for _, c := range cases {
		cfg, err := generalMailSettings{Host: " smtp.example.com ", Port: c.port, Starttls: c.starttls, From: "qs@example.com"}.smtpConfig()
		if err != nil || cfg.Security != c.wantSec || cfg.Port != c.wantPort || cfg.Host != "smtp.example.com" || cfg.From != "qs@example.com" || cfg.SubjectPrefix == "" {
			t.Errorf("%q/%d: %+v %v", c.starttls, c.port, cfg, err)
		}
	}
	if _, err := (generalMailSettings{Host: "h", Starttls: "SSLv3", From: "a@b.co"}).smtpConfig(); err == nil {
		t.Error("bilinmeyen güvenlik kipi kabul edildi")
	}
	// If there is no server, a clear error: it tells the user where to fill in.
	if _, err := (generalMailSettings{}).smtpConfig(); !errors.Is(err, errMailServerNotConfigured) || !strings.Contains(err.Error(), "Ayarlar → Bildirimler → Giden e-posta sunucusu") {
		t.Errorf("yapılandırılmamış sunucu hatası: %v", err)
	}
	// If the sender is empty, a user name in e-mail form becomes the sender; if there is none, a clear error.
	if cfg, err := (generalMailSettings{Host: "h", Username: "alerts@example.com", Password: "pw", Starttls: "TLS"}).smtpConfig(); err != nil || cfg.From != "alerts@example.com" {
		t.Errorf("gönderen kullanıcı adından alınmalı: %+v %v", cfg, err)
	}
	if _, err := (generalMailSettings{Host: "h", Username: "svc", Password: "pw"}).smtpConfig(); err == nil || !strings.Contains(err.Error(), "gönderen adresi") {
		t.Errorf("gönderen yokken hata: %v", err)
	}
	if _, err := (generalMailSettings{Host: "h", Username: "svc", From: "a@b.co"}).smtpConfig(); err == nil || !strings.Contains(err.Error(), "parola") {
		t.Errorf("kullanıcı var parola yok: %v", err)
	}
	if _, err := (generalMailSettings{Host: "h", From: "a@b.co\r\nBcc: x@evil.example"}).smtpConfig(); err == nil {
		t.Error("satır sonlu gönderen kabul edildi")
	}
}

// The mapped mode works end to end with a real server: NONE with a plain connection, TLS with STARTTLS, SSL with a TLS-from-the-start connection delivers the mail.
func TestGeneralMailSecurityModesDeliverToFakeServer(t *testing.T) {
	cert, ca := notifytest.SelfSigned(t)
	plain := notifytest.StartSMTP(t, nil, false, "", "")
	starttls := notifytest.StartSMTP(t, &cert, false, "bot", "pw123")
	implicit := notifytest.StartSMTP(t, &cert, true, "bot", "pw123")
	for _, c := range []struct {
		name, mode string
		srv        *notifytest.SMTPServer
		tls, auth  bool
	}{
		{"NONE", "NONE", plain, false, false},
		{"TLS=STARTTLS", "TLS", starttls, true, true},
		{"SSL=SMTPS", "SSL", implicit, true, true},
	} {
		host, port := c.srv.Addr()
		g := generalMailSettings{Host: host, Port: port, Starttls: c.mode, From: "QubeSight <qs@example.com>"}
		if c.auth {
			g.Host, g.Username, g.Password = "localhost", "bot", "pw123"
		}
		cfg, err := g.smtpConfig()
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		cfg.CAFile = ca // the test certificate is self-signed
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		err = notify.SendEmail(ctx, cfg, notify.EmailMessage{Subject: "s", Text: "t", To: []string{"ops@example.com"}})
		cancel()
		if err != nil {
			t.Fatalf("%s: gönderim: %v", c.name, err)
		}
		mails := c.srv.Mails()
		if len(mails) != 1 || mails[0].TLS != c.tls || mails[0].Auth != c.auth || strings.Join(mails[0].To, ",") != "ops@example.com" {
			t.Fatalf("%s: %+v", c.name, mails)
		}
	}
	// If the mode is chosen wrongly (SSL to a plain server) the connection error is returned clearly.
	host, port := plain.Addr()
	cfg, _ := generalMailSettings{Host: host, Port: port, Starttls: "SSL", From: "qs@example.com"}.smtpConfig()
	cfg.TimeoutSeconds = 2
	if err := notify.SendEmail(context.Background(), cfg, notify.EmailMessage{Subject: "s", Text: "t", To: []string{"ops@example.com"}}); err == nil {
		t.Fatal("düz sunucuya baştan TLS ile gönderim başarılı görünmemeli")
	}
}

func TestNormalizeMailRecipients(t *testing.T) {
	got, err := normalizeMailRecipients([]string{" secops@example.com ", "", "SecOps@Example.com", "dba.team+alerts@corp.example"})
	if err != nil || strings.Join(got, ",") != "secops@example.com,dba.team+alerts@corp.example" {
		t.Fatalf("normalleştirme: %v %v", got, err)
	}
	for _, bad := range []string{
		"Ali <ali@example.com>",                   // display name is not written to the header
		"ali@example.com\r\nBcc: x@evil.test",     // header injection
		"ali@example.com\nSubject: x",             // bare LF
		"ali@example.com, veli@example.com",       // iki adres tek alanda
		"ali@example.com;veli@example.com",        //
		"\"a b\"@example.com",                     // quoted local part
		"not-an-address",                          //
		"a@@example.com",                          //
		strings.Repeat("a", 250) + "@example.com", // 254 character limit
	} {
		if _, err := normalizeMailRecipients([]string{bad}); err == nil {
			t.Errorf("%q reddedilmeli", bad)
		}
	}
	many := make([]string, maxRuleRecipients+1)
	for i := range many {
		many[i] = fmt.Sprintf("u%d@example.com", i)
	}
	if _, err := normalizeMailRecipients(many); err == nil || !strings.Contains(err.Error(), "en çok") {
		t.Fatalf("üst sınır: %v", err)
	}
	if got, err := normalizeMailRecipients(many[:maxRuleRecipients]); err != nil || len(got) != maxRuleRecipients {
		t.Fatalf("sınırda: %d %v", len(got), err)
	}
}

func TestNormalizeMailServerInput(t *testing.T) {
	for in, want := range map[string]string{"": "TLS", "none": "NONE", "TLS": "TLS", "ssl": "SSL", "STARTTLS": "TLS"} {
		s := GuardiumSMTPSettings{MailHost: " smtp.example.com ", MailStarttls: in, MailFrom: "qs@example.com"}
		if err := normalizeMailServerInput(&s); err != nil || s.MailStarttls != want || s.MailHost != "smtp.example.com" {
			t.Errorf("%q → %q: %+v %v", in, want, s, err)
		}
	}
	s := GuardiumSMTPSettings{MailHost: "smtp.example.com", MailStarttls: "SSL"}
	if err := normalizeMailServerInput(&s); err != nil || s.MailPort != 465 {
		t.Fatalf("SSL varsayılan portu: %+v %v", s, err)
	}
	for _, bad := range []GuardiumSMTPSettings{
		{MailHost: "smtp.example.com", MailFrom: "qs@example.com\r\nBcc: x@evil.test"},
		{MailHost: "smtp.example.com", MailFrom: "bozuk"},
		{MailHost: "smtp example.com"},
		{MailHost: "smtp.example.com", MailStarttls: "SSLv3"},
		{MailHost: "smtp.example.com", MailPort: 70000},
		{MailHost: "smtp.example.com", MailUsername: "u\nx"},
	} {
		b := bad
		if err := normalizeMailServerInput(&b); err == nil {
			t.Errorf("reddedilmeli: %+v", bad)
		}
	}
}

// When the test e-mail is tried with the values on screen, the saved password is used only for the same server and user (it is not sent to another server).
func TestMailTestSettingsKeepStoredPasswordOnlyForSameServer(t *testing.T) {
	stored := generalMailSettings{Host: "smtp.example.com", Username: "bot", Password: "stored-pw", From: "qs@example.com", Starttls: "TLS"}
	type st = struct {
		MailHost     string `json:"mail_host"`
		MailPort     int    `json:"mail_port"`
		MailUsername string `json:"mail_username"`
		MailPassword string `json:"mail_password"`
		MailFrom     string `json:"mail_from"`
		MailStarttls string `json:"mail_starttls"`
		MailCAPEM    string `json:"mail_ca_pem"`
	}
	g, err := mailTestSettings(stored, MailTestRequest{Settings: &st{MailHost: "SMTP.example.com", MailUsername: "bot", MailFrom: "qs@example.com", MailStarttls: "SSL"}})
	if err != nil || g.Password != "stored-pw" || g.Starttls != "SSL" {
		t.Fatalf("aynı sunucu: %+v %v", g, err)
	}
	if _, err := mailTestSettings(stored, MailTestRequest{Settings: &st{MailHost: "attacker.example", MailUsername: "bot"}}); err == nil {
		t.Fatal("kayıtlı parola başka sunucuya gönderilmemeli")
	}
	if g, err := mailTestSettings(stored, MailTestRequest{Settings: &st{MailHost: "other.example", MailUsername: "bot", MailPassword: "typed"}}); err != nil || g.Password != "typed" {
		t.Fatalf("girilen parola: %+v %v", g, err)
	}
	if g, err := mailTestSettings(stored, MailTestRequest{}); err != nil || g != stored {
		t.Fatalf("ayar verilmezse kayıtlı değerler: %+v %v", g, err)
	}
}

// ---- PostgreSQL gerektiren testler ----

type mailEnv struct {
	gm  *GuardiumManager
	pg  *sql.DB
	ns  *NotifyService
	eng *AlertEngine
}

func newMailEnv(t *testing.T) mailEnv {
	t.Helper()
	t.Parallel()
	pg := testutil.Postgres(t)
	gm := NewGuardiumManager(nil)
	gm.SetDB(pg)
	audit := NewAuditService(func() *sql.DB { return pg })
	ns := NewNotifyService(func() *sql.DB { return pg }, audit)
	ns.BackoffBase = 10 * time.Millisecond
	eng := NewAlertEngine(gm, ns, audit, nil)
	eng.PublicURL = "https://qs.example"
	return mailEnv{gm: gm, pg: pg, ns: ns, eng: eng}
}

// saveGeneralMail writes the outgoing mail server in Settings > General through the product's own save path (the password is encrypted).
func (m mailEnv) saveGeneralMail(t *testing.T, host string, port int, mode, user, pass, from string) {
	t.Helper()
	s := defaultSMTPSettings()
	s.MailHost, s.MailPort, s.MailStarttls, s.MailUsername, s.MailPassword, s.MailFrom = host, port, mode, user, pass, from
	if err := m.gm.saveSMTPSettings(context.Background(), s); err != nil {
		t.Fatal(err)
	}
}

func (m mailEnv) ruleWithRecipients(t *testing.T, rcpts []string) AlertRule {
	t.Helper()
	enabled := true
	r, err := m.eng.SaveRule(context.Background(), "", RuleInput{Name: "Yetki değişikliği (posta)", Kind: "priv_change", Category: AlertCatData, Severity: "high",
		Enabled: &enabled, Params: map[string]any{"max_event_age_hours": 72}, MailRecipients: rcpts}, "tester")
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func (m mailEnv) drain(t *testing.T) {
	t.Helper()
	for i := 0; i < 10; i++ {
		n, err := m.ns.ProcessDue(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			return
		}
	}
}

// When the rule triggers, the mail goes through the server in Settings > General to exactly the recipients set in the rule; when resolved they are notified too.
// An old e-mail channel that has its own server works unchanged and does not receive the rule recipients.
func TestRuleRecipientsGetMailThroughGeneralSMTP(t *testing.T) {
	m := newMailEnv(t)
	ctx := context.Background()
	cert, ca := notifytest.SelfSigned(t)
	general := notifytest.StartSMTP(t, &cert, false, "bot", "pw123")
	_, gport := general.Addr()
	m.saveGeneralMail(t, "localhost", gport, "TLS", "bot", "pw123", "QubeSight <qs@example.com>")
	// The test server's certificate is self-signed: a CA is added to the general setting (in production the system trust store is used).
	m.ns.Sender = func(ctx context.Context, ch channelRuntime, n notify.Notification) error {
		cfg, err := m.ns.smtpConfigFor(ctx, ch)
		if err != nil {
			return &notify.PermanentError{Err: err}
		}
		if cfg.Host == "localhost" {
			cfg.CAFile = ca
		}
		return notify.SendEmail(ctx, cfg, notify.EmailMessage{Subject: n.Subject(), Text: n.PlainText(), HTML: n.HTML()})
	}
	legacy := notifytest.StartSMTP(t, nil, false, "", "")
	lhost, lport := legacy.Addr()
	legacyCh, err := m.ns.SaveChannel(ctx, "", smtpInput("legacy-mail", lhost, lport, nil), "tester")
	if err != nil {
		t.Fatal(err)
	}

	rule := m.ruleWithRecipients(t, []string{"secops@example.com", "dba-lead@example.com", "SECOPS@example.com"})
	if strings.Join(rule.MailRecipients, ",") != "secops@example.com,dba-lead@example.com" {
		t.Fatalf("kayıtlı alıcılar: %v", rule.MailRecipients)
	}
	// Let it go only to the selected channel: the old channel must not receive the rule recipients, it must receive its own recipient.
	rule, err = m.eng.SaveRule(ctx, rule.ID, RuleInput{ChannelIDs: []string{legacyCh.ID}}, "tester")
	if err != nil || len(rule.MailRecipients) != 2 {
		t.Fatalf("kanal güncellemesi alıcıları korumalı: %+v %v", rule, err)
	}
	a, inserted, err := m.eng.raise(ctx, rule, Match{Fingerprint: "grant|dba1", Title: "GRANT ALL", Summary: "dba1 yetki verdi", RawSQL: "GRANT ALL ON *.* TO x"}, false)
	if err != nil || !inserted {
		t.Fatalf("alarm: %v %v", inserted, err)
	}
	m.drain(t)
	gm := general.Mails()
	if len(gm) != 1 {
		t.Fatalf("genel sunucuya 1 posta beklenirdi: %+v", gm)
	}
	if got := strings.Join(gm[0].To, ","); got != "secops@example.com,dba-lead@example.com" || !gm[0].TLS || !gm[0].Auth || gm[0].From != "qs@example.com" {
		t.Fatalf("kural postası tam olarak kural alıcılarına gitmeli: %+v", gm[0])
	}
	if strings.Contains(decodeMailBodies(gm[0].Data), "GRANT ALL ON") {
		t.Fatal("ham SQL kural alıcılarına gönderilmemeli")
	}
	lm := legacy.Mails()
	if len(lm) != 1 || strings.Join(lm[0].To, ",") != "sec@example.com" {
		t.Fatalf("eski kanal kendi alıcısına gitmeli: %+v", lm)
	}
	// The queue record shows the recipients and the rule channel.
	items, _ := m.ns.ListOutboxByAlert(ctx, a.ID, 10)
	var ruleRow *OutboxItem
	for i := range items {
		if items[i].ChannelID == RuleMailChannelID {
			ruleRow = &items[i]
		}
	}
	if ruleRow == nil || ruleRow.Status != "sent" || strings.Join(ruleRow.Recipients, ",") != "secops@example.com,dba-lead@example.com" {
		t.Fatalf("kuyruk kaydı: %+v", items)
	}
	// When resolved, a "resolved" mail goes to the same recipients.
	if err := m.eng.Resolve(ctx, a.ID, "tester", "tamam"); err != nil {
		t.Fatal(err)
	}
	m.drain(t)
	if gm = general.Mails(); len(gm) != 2 || strings.Join(gm[1].To, ",") != "secops@example.com,dba-lead@example.com" {
		t.Fatalf("çözüldü postası: %+v", gm)
	}
	// The rule recipients channel is not a user channel: not in the list, cannot be changed, cannot be deleted; the delivery summary is in Stats.
	chans, _ := m.ns.ListChannels(ctx)
	if len(chans) != 1 || chans[0].ID != legacyCh.ID {
		t.Fatalf("kanal listesi: %+v", chans)
	}
	if _, err := m.ns.SaveChannel(ctx, RuleMailChannelID, ChannelInput{Name: "x"}, "t"); err == nil {
		t.Fatal("kural kanalı değiştirilememeli")
	}
	if err := m.ns.DeleteChannel(ctx, RuleMailChannelID); err == nil {
		t.Fatal("kural kanalı silinememeli")
	}
	st, _ := m.ns.Stats(ctx)
	found := false
	for _, s := range st {
		if s.ChannelID == RuleMailChannelID {
			found = s.SentTotal == 2
		}
	}
	if !found {
		t.Fatalf("kural kanalı istatistiği: %+v", st)
	}
	// Recipients are removed with an empty list.
	rule, err = m.eng.SaveRule(ctx, rule.ID, RuleInput{MailRecipients: []string{}}, "tester")
	if err != nil || len(rule.MailRecipients) != 0 {
		t.Fatalf("alıcı kaldırma: %+v %v", rule.MailRecipients, err)
	}
	if _, err := m.eng.SaveRule(ctx, rule.ID, RuleInput{MailRecipients: []string{"Ali <ali@example.com>"}}, "tester"); err == nil {
		t.Fatal("geçersiz alıcı kaydedilmemeli")
	}
}

// If the rule has recipients while the outgoing mail server is not configured: the status endpoint reports the problem, the queue record falls to the dead letter with a clear error
// (retrying does not fix it), it appears in the statistics read by the "Notification channel problem" health rule; the test e-mail returns the same error.
func TestRuleRecipientsWithoutMailServerFailClearly(t *testing.T) {
	m := newMailEnv(t)
	ctx := context.Background()
	st := m.ns.mailServerStatus(ctx)
	if st.Configured || st.Ready || !strings.Contains(st.Problem, "yapılandırılmamış") {
		t.Fatalf("durum: %+v", st)
	}
	rule := m.ruleWithRecipients(t, []string{"secops@example.com"})
	if st = m.ns.mailServerStatus(ctx); st.RulesWithRecipients != 1 {
		t.Fatalf("alıcılı kural sayısı: %+v", st)
	}
	if _, _, err := m.eng.raise(ctx, rule, Match{Fingerprint: "f", Title: "GRANT"}, false); err != nil {
		t.Fatal(err)
	}
	m.drain(t)
	items, err := m.ns.ListOutbox(ctx, RuleMailChannelID, "", 10)
	if err != nil || len(items) != 1 {
		t.Fatalf("kuyruk: %+v %v", items, err)
	}
	if items[0].Status != "dead" || items[0].Attempts != 1 || !strings.Contains(items[0].LastError, "giden e-posta sunucusu yapılandırılmamış") {
		t.Fatalf("açık hatayla ölü mektup beklenirdi: %+v", items[0])
	}
	ms, err := evalHealthNotification(ctx, m.eng, evalContext{})
	if err != nil || len(ms.Matches) != 1 || !strings.Contains(ms.Matches[0].Summary, "yapılandırılmamış") {
		t.Fatalf("bildirim sağlığı alarmı: %+v %v", ms.Matches, err)
	}
	res, err := m.ns.SendTestMail(ctx, MailTestRequest{To: "secops@example.com"}, "tester")
	if err != nil || res.OK || !strings.Contains(res.Error, "yapılandırılmamış") {
		t.Fatalf("test e-postası: %+v %v", res, err)
	}
	if _, err := m.ns.SendTestMail(ctx, MailTestRequest{To: "a@b.co\r\nBcc: x@evil.test"}, "tester"); err == nil {
		t.Fatal("geçersiz test alıcısı reddedilmeli")
	}
	// After the server is entered, the dead record goes when retried again ("retry" in the Queue tab).
	srv := notifytest.StartSMTP(t, nil, false, "", "")
	host, port := srv.Addr()
	m.saveGeneralMail(t, host, port, "NONE", "", "", "qs@example.com")
	if err := m.ns.RetryOutbox(ctx, items[0].ID); err != nil {
		t.Fatal(err)
	}
	m.drain(t)
	if mails := srv.Mails(); len(mails) != 1 || strings.Join(mails[0].To, ",") != "secops@example.com" {
		t.Fatalf("yeniden deneme: %+v", mails)
	}
	if st = m.ns.mailServerStatus(ctx); !st.Ready || st.Security != "none" {
		t.Fatalf("hazır durum: %+v", st)
	}
	// The test e-mail really goes with the saved setting.
	res, err = m.ns.SendTestMail(ctx, MailTestRequest{To: "me@example.com"}, "tester")
	if err != nil || !res.OK || res.Server != fmt.Sprintf("%s:%d", host, port) {
		t.Fatalf("test e-postası: %+v %v", res, err)
	}
	if mails := srv.Mails(); len(mails) != 2 || strings.Join(mails[1].To, ",") != "me@example.com" {
		t.Fatalf("test e-postası alıcısı: %+v", mails)
	}
}

// An e-mail channel with an empty own server goes through the server in Settings > General; the channel's recipients are used.
func TestEmailChannelWithoutHostUsesGeneralSMTP(t *testing.T) {
	m := newMailEnv(t)
	ctx := context.Background()
	ch, err := m.ns.SaveChannel(ctx, "", ChannelInput{Name: "ops-mail", Type: ChanSMTP, Config: map[string]any{"to": []any{"ops@example.com"}}}, "tester")
	if err != nil {
		t.Fatalf("sunucusuz e-posta kanalı kabul edilmeli: %v", err)
	}
	if _, err := m.ns.SaveChannel(ctx, "", ChannelInput{Name: "bad", Type: ChanSMTP, Config: map[string]any{"to": []any{"ops@example.com"}, "username": "u"}}, "tester"); err == nil {
		t.Fatal("sunucusuz kanalda kullanıcı adı reddedilmeli")
	}
	// When there is no server the test fails with a clear error.
	res, err := m.ns.TestChannel(ctx, ch.ID, "tester")
	if err != nil || res.OK || !strings.Contains(res.Error, "yapılandırılmamış") {
		t.Fatalf("yapılandırılmamış test: %+v %v", res, err)
	}
	srv := notifytest.StartSMTP(t, nil, false, "", "")
	host, port := srv.Addr()
	m.saveGeneralMail(t, host, port, "NONE", "", "", "qs@example.com")
	if res, err = m.ns.TestChannel(ctx, ch.ID, "tester"); err != nil || !res.OK {
		t.Fatalf("genel sunucuyla test: %+v %v", res, err)
	}
	if mails := srv.Mails(); len(mails) != 1 || strings.Join(mails[0].To, ",") != "ops@example.com" || mails[0].From != "qs@example.com" {
		t.Fatalf("kanal postası: %+v", mails)
	}
}

// The outgoing e-mail password saved in Settings > General is stored encrypted, does not return in the GET response (not even masked); an empty submission keeps the saved one.
func TestGeneralMailPasswordNeverReturned(t *testing.T) {
	m := newMailEnv(t)
	const secret = "Sup3r-S3cret!"
	post := func(body map[string]any) map[string]any {
		b, _ := json.Marshal(body)
		rec := httptest.NewRecorder()
		m.gm.SMTPSettingsHandler(rec, httptest.NewRequest(http.MethodPost, "/api/v1/guardium/smtp", bytes.NewReader(b)))
		if rec.Code != http.StatusOK {
			t.Fatalf("kaydetme: %d %s", rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), secret) {
			t.Fatalf("kaydetme yanıtı parolayı içeriyor: %s", rec.Body.String())
		}
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return out
	}
	get := func() (string, map[string]any) {
		rec := httptest.NewRecorder()
		m.gm.SMTPSettingsHandler(rec, httptest.NewRequest(http.MethodGet, "/api/v1/guardium/smtp", nil))
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		s, _ := out["settings"].(map[string]any)
		return rec.Body.String(), s
	}
	base := map[string]any{"snmp_version": "v2c", "snmp_community": "qubesight", "mail_host": "smtp.example.com", "mail_port": 587, "mail_username": "bot",
		"mail_password": secret, "mail_from": "qs@example.com", "mail_starttls": "TLS"}
	out := post(base)
	if s, _ := out["settings"].(map[string]any); s["mail_password_set"] != true || s["mail_password"] != nil {
		t.Fatalf("kaydetme yanıtı: %+v", out["settings"])
	}
	raw, s := get()
	if strings.Contains(raw, secret) || s["mail_password"] != nil || s["mail_password_set"] != true {
		t.Fatalf("GET parolayı döndürmemeli: %s", raw)
	}
	var enc string
	_ = m.pg.QueryRow(`SELECT mail_password_enc FROM smtp_settings WHERE id = 0`).Scan(&enc)
	if enc == "" || strings.Contains(enc, secret) {
		t.Fatalf("parola şifresiz saklanmış: %q", enc)
	}
	// Saving again with an empty password keeps the saved one (the UI shows "saved", sends the field empty).
	base["mail_password"] = ""
	base["mail_starttls"] = "SSL"
	post(base)
	g, err := loadGeneralMail(context.Background(), m.pg)
	if err != nil || g.Password != secret || g.Starttls != "SSL" {
		t.Fatalf("kayıtlı parola korunmalı: %+v %v", g.Starttls, err)
	}
	// An invalid sender address is not saved.
	base["mail_from"] = "qs@example.com\r\nBcc: x@evil.test"
	b, _ := json.Marshal(base)
	rec := httptest.NewRecorder()
	m.gm.SMTPSettingsHandler(rec, httptest.NewRequest(http.MethodPost, "/api/v1/guardium/smtp", bytes.NewReader(b)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("geçersiz gönderen kabul edildi: %d", rec.Code)
	}
	// The status endpoint does not return the password either.
	stb, _ := json.Marshal(m.ns.mailServerStatus(context.Background()))
	if strings.Contains(string(stb), secret) {
		t.Fatalf("durum parolayı içeriyor: %s", stb)
	}
}

// In-house CA: with the PEM pasted into Settings > General, STARTTLS sending to a server with a self-signed certificate works; if no CA is given
// (system trust store) sending to the same server fails with a certificate error (negative check). An invalid PEM is not saved.
func TestGeneralMailInternalCAPEM(t *testing.T) {
	cert, caFile := notifytest.SelfSigned(t)
	pem, err := os.ReadFile(caFile)
	if err != nil {
		t.Fatal(err)
	}
	srv := notifytest.StartSMTP(t, &cert, false, "bot", "pw123")
	_, port := srv.Addr()
	send := func(caPEM string) error {
		cfg, err := generalMailSettings{Host: "localhost", Port: port, Starttls: "TLS", From: "qs@example.com", Username: "bot", Password: "pw123", CAPEM: caPEM}.smtpConfig()
		if err != nil {
			return err
		}
		cfg.TimeoutSeconds = 5
		return notify.SendEmail(context.Background(), cfg, notify.EmailMessage{Subject: "s", Text: "t", To: []string{"ops@example.com"}})
	}
	if err := send(""); err == nil {
		t.Fatal("CA verilmeden kendinden imzalı sunucuya gönderim başarılı olmamalı")
	}
	if err := send(string(pem)); err != nil {
		t.Fatalf("kurum içi CA ile gönderim: %v", err)
	}
	if n := len(srv.Mails()); n != 1 {
		t.Fatalf("1 posta beklenirdi, %d", n)
	}
	req := GuardiumSMTPSettings{MailHost: "mail.example.com", MailStarttls: "TLS", MailFrom: "qs@example.com", MailCAPEM: "not a certificate"}
	if err := normalizeMailServerInput(&req); err == nil {
		t.Fatal("geçersiz PEM kaydedilmemeli")
	}
	req.MailCAPEM = string(pem)
	if err := normalizeMailServerInput(&req); err != nil {
		t.Fatalf("geçerli PEM: %v", err)
	}
}

// If mail_include_sql is on in the rule, the SQL that triggered the alarm is added to the e-mail of the rule recipients; when off (default) it is not added.
func TestRuleMailIncludesSQLWhenEnabled(t *testing.T) {
	m := newMailEnv(t)
	ctx := context.Background()
	cert, ca := notifytest.SelfSigned(t)
	general := notifytest.StartSMTP(t, &cert, false, "bot", "pw123")
	_, gport := general.Addr()
	m.saveGeneralMail(t, "localhost", gport, "TLS", "bot", "pw123", "QubeSight <qs@example.com>")
	m.ns.Sender = func(ctx context.Context, ch channelRuntime, n notify.Notification) error {
		cfg, err := m.ns.smtpConfigFor(ctx, ch)
		if err != nil {
			return &notify.PermanentError{Err: err}
		}
		cfg.CAFile = ca
		return notify.SendEmail(ctx, cfg, notify.EmailMessage{Subject: n.Subject(), Text: n.PlainText(), HTML: n.HTML()})
	}
	rule := m.ruleWithRecipients(t, []string{"secops@example.com"})
	enabled := true
	rule, err := m.eng.SaveRule(ctx, rule.ID, RuleInput{Enabled: &enabled, Params: map[string]any{"max_event_age_hours": 72, "mail_include_sql": true}}, "tester")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := m.eng.raise(ctx, rule, Match{Fingerprint: "upd|x", Title: "UPDATE", Summary: "s", RawSQL: "UPDATE public.musteri SET adi = 'x' WHERE id = 7"}, false); err != nil {
		t.Fatal(err)
	}
	m.drain(t)
	gm := general.Mails()
	if len(gm) != 1 {
		t.Fatalf("1 posta beklenirdi: %d", len(gm))
	}
	body := decodeMailBodies(gm[0].Data)
	if !strings.Contains(body, "UPDATE public.musteri SET adi = &#39;x&#39; WHERE id = 7") || !strings.Contains(body, "Çalışan SQL") {
		t.Fatalf("SQL e-postada olmalı:\n%s", body)
	}
}
