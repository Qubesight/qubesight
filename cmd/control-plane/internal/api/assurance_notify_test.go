// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/notify"
	"github.com/qubesight/control-plane/internal/notify/notifytest"
	"github.com/qubesight/control-plane/internal/testutil"
)

type notifyEnv struct {
	svc   *NotifyService
	audit *AuditService
	db    *sql.DB
}

func newNotifyEnv(t *testing.T) notifyEnv {
	t.Helper()
	t.Parallel()
	db := testutil.Postgres(t)
	audit := NewAuditService(func() *sql.DB { return db })
	svc := NewNotifyService(func() *sql.DB { return db }, audit)
	svc.BackoffBase = 10 * time.Millisecond
	return notifyEnv{svc: svc, audit: audit, db: db}
}

func smtpInput(name, host string, port int, extra map[string]any) ChannelInput {
	cfg := map[string]any{"host": host, "port": port, "from": "QubeSight <qs@example.com>", "to": []any{"sec@example.com"}, "timeout_seconds": 5}
	for k, v := range extra {
		cfg[k] = v
	}
	return ChannelInput{Name: name, Type: ChanSMTP, Config: cfg}
}

func TestMailPasswordKeptOnlyForSameServer(t *testing.T) {
	cur := GuardiumSMTPSettings{MailHost: "smtp.corp.local", MailUsername: "alerts", MailPasswordSet: true}
	cases := []struct {
		req GuardiumSMTPSettings
		ok  bool
	}{
		{GuardiumSMTPSettings{MailHost: "SMTP.corp.local", MailUsername: "alerts"}, true},
		{GuardiumSMTPSettings{MailHost: "smtp.corp.local", MailUsername: "alerts", MailPassword: "********"}, true},
		{GuardiumSMTPSettings{MailHost: "evil.example", MailUsername: "alerts"}, false},
		{GuardiumSMTPSettings{MailHost: "evil.example", MailUsername: "alerts", MailPassword: "********"}, false},
		{GuardiumSMTPSettings{MailHost: "smtp.corp.local", MailUsername: "other"}, false},
		{GuardiumSMTPSettings{MailHost: "evil.example", MailUsername: "alerts", MailPassword: "yeni"}, true},
		{GuardiumSMTPSettings{MailHost: "evil.example"}, true}, // send without authentication: the password is not used
	}
	for _, c := range cases {
		if err := mailPasswordKeptForNewServer(c.req, cur); (err == nil) != c.ok {
			t.Errorf("%+v: hata %v, beklenen kabul=%v", c.req, err, c.ok)
		}
	}
	if err := mailPasswordKeptForNewServer(GuardiumSMTPSettings{MailHost: "evil.example", MailUsername: "alerts"}, GuardiumSMTPSettings{}); err != nil {
		t.Errorf("kayıtlı parola yokken engel olmamalı: %v", err)
	}
}

func boolPtr(b bool) *bool { return &b }

func TestSMTPChannelRealDelivery(t *testing.T) {
	env := newNotifyEnv(t)
	ctx := context.Background()
	cert, ca := notifytest.SelfSigned(t)
	srv := notifytest.StartSMTP(t, &cert, false, "bot", "pw123")
	_, port := srv.Addr()
	ch, err := env.svc.SaveChannel(ctx, "", ChannelInput{Name: "mail-tls", Type: ChanSMTP, Secrets: map[string]string{"password": "pw123"},
		Config: map[string]any{"host": "localhost", "port": port, "security": "starttls", "username": "bot", "from": "qs@example.com", "to": []any{"sec@example.com", "ops@example.com"}, "ca_file": ca, "subject_prefix": "[QS]"}}, "tester")
	if err != nil {
		t.Fatal(err)
	}
	// 1) Channel test: a real e-mail (STARTTLS + AUTH) goes.
	res, err := env.svc.TestChannel(ctx, ch.ID, "tester")
	if err != nil || !res.OK {
		t.Fatalf("test başarısız: %+v %v", res, err)
	}
	mails := srv.Mails()
	if len(mails) != 1 || !mails[0].TLS || !mails[0].Auth || len(mails[0].To) != 2 {
		t.Fatalf("test e-postası: %+v", mails)
	}
	got, _ := env.svc.GetChannel(ctx, ch.ID)
	if got.LastTestOK == nil || !*got.LastTestOK || got.LastTestAt == nil {
		t.Fatalf("test sonucu kaydedilmedi: %+v", got)
	}
	// 2) Wrong password: the test appears failed, the error is recorded.
	bad, _ := env.svc.SaveChannel(ctx, ch.ID, ChannelInput{Secrets: map[string]string{"password": "wrong"}}, "tester")
	res, _ = env.svc.TestChannel(ctx, bad.ID, "tester")
	if res.OK || !strings.Contains(res.Error, "kimlik doğrulama") {
		t.Fatalf("yanlış parola başarılı görünüyor: %+v", res)
	}
	got, _ = env.svc.GetChannel(ctx, ch.ID)
	if got.LastTestOK == nil || *got.LastTestOK || got.LastTestError == "" {
		t.Fatalf("başarısız test kaydı: %+v", got)
	}
	// 3) The alarm notification is delivered from the queue; raw SQL is NOT SENT by default.
	_, _ = env.svc.SaveChannel(ctx, ch.ID, ChannelInput{Secrets: map[string]string{"password": "pw123"}}, "tester")
	n := notify.Notification{Kind: "alert", Severity: notify.SeverityCritical, Title: "Hassas tabloda DELETE", Summary: "cards tablosundan silme",
		Fields: []notify.Field{{Name: "Kullanıcı", Value: "ali"}}, RawSQL: "DELETE FROM cards WHERE id < 100", RuleID: "sensitive-delete"}
	ids, err := env.svc.Dispatch(ctx, n, DispatchOptions{})
	if err != nil || len(ids) != 1 {
		t.Fatalf("dispatch: %v %v", ids, err)
	}
	if cnt, err := env.svc.ProcessDue(ctx); err != nil || cnt != 1 {
		t.Fatalf("process: %d %v", cnt, err)
	}
	mails = srv.Mails()
	if len(mails) != 2 {
		t.Fatalf("alarm e-postası gelmedi: %d", len(mails))
	}
	body := mails[1].Data
	if !strings.Contains(body, "Subject:") || strings.Contains(body, "DELETE FROM cards") {
		t.Fatalf("ham SQL sızdı ya da konu yok: %q", body)
	}
	// When include_sql is turned on the SQL is sent.
	_, _ = env.svc.SaveChannel(ctx, ch.ID, ChannelInput{IncludeSQL: boolPtr(true)}, "tester")
	_, _ = env.svc.Dispatch(ctx, n, DispatchOptions{})
	_, _ = env.svc.ProcessDue(ctx)
	mails = srv.Mails()
	if len(mails) != 3 || !strings.Contains(decodeMailBodies(mails[2].Data), "DELETE FROM cards") {
		t.Fatalf("include_sql=true iken SQL bulunamadı (%d posta)", len(mails))
	}
	st, _ := env.svc.Stats(ctx)
	if len(st) != 1 || st[0].SentTotal < 3 || st[0].LastSuccessAt == nil {
		all, _ := env.svc.ListOutbox(ctx, "", "", 20)
		t.Fatalf("istatistik: %+v kuyruk: %+v", st, all)
	}
}

func TestDispatchFiltersBySeverityCategoryAndEnabled(t *testing.T) {
	env := newNotifyEnv(t)
	ctx := context.Background()
	mk := func(name, sev string, cats []string, enabled bool) string {
		ch, err := env.svc.SaveChannel(ctx, "", ChannelInput{Name: name, Type: ChanWebhook, Config: map[string]any{"url": "http://127.0.0.1:9/x"}, MinSeverity: sev, Categories: cats, Enabled: boolPtr(enabled)}, "t")
		if err != nil {
			t.Fatal(err)
		}
		return ch.ID
	}
	all := mk("all", "info", nil, true)
	high := mk("high-only", "high", nil, true)
	auth := mk("auth-only", "info", []string{"authentication"}, true)
	_ = mk("off", "info", nil, false)
	ids := func(n notify.Notification, opt DispatchOptions) map[string]bool {
		got, err := env.svc.Dispatch(ctx, n, opt)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]bool{}
		items, _ := env.svc.ListOutbox(ctx, "", "", 100)
		for _, it := range items {
			for _, id := range got {
				if it.ID == id {
					out[it.ChannelID] = true
				}
			}
		}
		return out
	}
	r := ids(notify.Notification{Severity: notify.SeverityMedium, Title: "t"}, DispatchOptions{Category: "data_activity"})
	if !r[all] || r[high] || r[auth] || len(r) != 1 {
		t.Fatalf("orta/veri aktivitesi: %v", r)
	}
	r = ids(notify.Notification{Severity: notify.SeverityCritical, Title: "t"}, DispatchOptions{Category: "authentication"})
	if !r[all] || !r[high] || !r[auth] || len(r) != 3 {
		t.Fatalf("kritik/kimlik doğrulama: %v", r)
	}
	r = ids(notify.Notification{Severity: notify.SeverityCritical, Title: "t"}, DispatchOptions{ChannelIDs: []string{high}})
	if !r[high] || len(r) != 1 {
		t.Fatalf("açık kanal yönlendirmesi: %v", r)
	}
}

func decodeMailBodies(data string) string {
	// the body is base64 parts; a simple decoder
	var out strings.Builder
	for _, part := range strings.Split(data, "\r\n\r\n") {
		compact := strings.ReplaceAll(strings.ReplaceAll(part, "\r\n", ""), "\n", "")
		if dec, err := decodeB64(compact); err == nil {
			out.Write(dec)
		}
	}
	out.WriteString(data)
	return out.String()
}

func TestOutboxRetryBackoffDeadLetterAndRecovery(t *testing.T) {
	env := newNotifyEnv(t)
	ctx := context.Background()
	srv := notifytest.StartSMTP(t, nil, false, "", "")
	_, port := srv.Addr()
	ch, err := env.svc.SaveChannel(ctx, "", smtpInput("retry", "127.0.0.1", port, nil), "t")
	if err != nil {
		t.Fatal(err)
	}
	n := notify.Notification{Kind: "alert", Severity: notify.SeverityHigh, Title: "retry-me", RuleID: "r1"}

	// Transient error (4xx): stays pending, the attempt count grows, postponed with backoff.
	srv.FailAll = true
	env.svc.BackoffBase = 50 * time.Millisecond
	ids, _ := env.svc.Dispatch(ctx, n, DispatchOptions{})
	if cnt, _ := env.svc.ProcessDue(ctx); cnt != 1 {
		t.Fatalf("ilk işlem: %d", cnt)
	}
	items, _ := env.svc.ListOutbox(ctx, ch.ID, "", 10)
	if items[0].Status != "pending" || items[0].Attempts != 1 || items[0].LastError == "" {
		t.Fatalf("geçici hata sonrası: %+v", items[0])
	}
	// When the server recovers it is delivered in the next round (the queue is kept across a restart too: the same row).
	srv.FailAll = false
	time.Sleep(300 * time.Millisecond)
	if cnt, _ := env.svc.ProcessDue(ctx); cnt != 1 {
		t.Fatalf("ikinci işlem: %d", cnt)
	}
	items, _ = env.svc.ListOutbox(ctx, ch.ID, "sent", 10)
	if len(items) != 1 || items[0].ID != ids[0] || items[0].Attempts != 2 || len(srv.Mails()) != 1 {
		t.Fatalf("kurtarma: %+v mails=%d", items, len(srv.Mails()))
	}
	// Permanent error (5xx RCPT): dead letter at once; not retried.
	srv.RejectRcpt["sec@example.com"] = true
	ids, _ = env.svc.Dispatch(ctx, n, DispatchOptions{})
	_, _ = env.svc.ProcessDue(ctx)
	dead, _ := env.svc.ListOutbox(ctx, ch.ID, "dead", 10)
	if len(dead) != 1 || dead[0].ID != ids[0] || dead[0].Attempts != 1 {
		t.Fatalf("kalıcı hata ölü mektup olmalı: %+v", dead)
	}
	// When the address is corrected it is sent again with RetryOutbox.
	delete(srv.RejectRcpt, "sec@example.com")
	if err := env.svc.RetryOutbox(ctx, dead[0].ID); err != nil {
		t.Fatal(err)
	}
	_, _ = env.svc.ProcessDue(ctx)
	if sent, _ := env.svc.ListOutbox(ctx, ch.ID, "sent", 10); len(sent) != 2 {
		t.Fatalf("yeniden deneme sonrası teslim: %d", len(sent))
	}
	// If the maximum attempts are exceeded a transient error also falls into the dead letter.
	env.svc.MaxAttempts = 2
	srv.FailAll = true
	_, _ = env.svc.Dispatch(ctx, n, DispatchOptions{})
	for i := 0; i < 3; i++ {
		_, _ = env.svc.ProcessDue(ctx)
		time.Sleep(150 * time.Millisecond)
	}
	if dead, _ = env.svc.ListOutbox(ctx, ch.ID, "dead", 10); len(dead) != 1 || dead[0].Attempts != 2 {
		t.Fatalf("azami deneme: %+v", dead)
	}
	// Every attempt is recorded.
	var attempts int
	_ = env.db.QueryRow(`SELECT count(*) FROM notification_attempts WHERE channel_id=$1`, ch.ID).Scan(&attempts)
	if attempts < 6 {
		t.Fatalf("deneme geçmişi eksik: %d", attempts)
	}
}

func TestRateLimitDelaysWithoutLosingNotifications(t *testing.T) {
	env := newNotifyEnv(t)
	ctx := context.Background()
	srv := notifytest.StartSMTP(t, nil, false, "", "")
	_, port := srv.Addr()
	in := smtpInput("limited", "127.0.0.1", port, nil)
	in.RateLimitPerMin = 2
	ch, err := env.svc.SaveChannel(ctx, "", in, "t")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		_, _ = env.svc.Dispatch(ctx, notify.Notification{Severity: notify.SeverityHigh, Title: fmt.Sprintf("n%d", i)}, DispatchOptions{})
	}
	_, _ = env.svc.ProcessDue(ctx)
	if got := len(srv.Mails()); got != 2 {
		t.Fatalf("hız sınırı 2 posta bekleniyordu: %d", got)
	}
	pending, _ := env.svc.ListOutbox(ctx, ch.ID, "pending", 10)
	if len(pending) != 3 || pending[0].Attempts != 0 || !strings.Contains(pending[0].LastError, "hız") {
		t.Fatalf("ertelenenler kaybolmamalı ve deneme sayılmamalı: %+v", pending)
	}
}

func TestStartRecoversStuckSendingRows(t *testing.T) {
	env := newNotifyEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srv := notifytest.StartSMTP(t, nil, false, "", "")
	_, port := srv.Addr()
	ch, _ := env.svc.SaveChannel(ctx, "", smtpInput("recover", "127.0.0.1", port, nil), "t")
	ids, _ := env.svc.Dispatch(ctx, notify.Notification{Severity: notify.SeverityHigh, Title: "stuck"}, DispatchOptions{})
	// As if the process crashed during sending: the record stayed 'sending'.
	if _, err := env.db.Exec(`UPDATE notification_outbox SET status='sending' WHERE id=$1`, ids[0]); err != nil {
		t.Fatal(err)
	}
	env.svc.Start(ctx)
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) && len(srv.Mails()) == 0 {
		time.Sleep(200 * time.Millisecond)
	}
	if len(srv.Mails()) != 1 {
		items, _ := env.svc.ListOutbox(ctx, ch.ID, "", 5)
		t.Fatalf("takılı kayıt yeniden başlatmada teslim edilmedi: %+v", items)
	}
}

// During a blue/green update the new control-plane replica boots while the previous one may be in the middle of
// sending: its claimed rows must not be put back in the queue (that would deliver the notification twice).
func TestStartLeavesRowsClaimedByARunningInstanceAlone(t *testing.T) {
	env := newNotifyEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srv := notifytest.StartSMTP(t, nil, false, "", "")
	_, port := srv.Addr()
	_, _ = env.svc.SaveChannel(ctx, "", smtpInput("overlap", "127.0.0.1", port, nil), "t")
	ids, _ := env.svc.Dispatch(ctx, notify.Notification{Severity: notify.SeverityHigh, Title: "in flight"}, DispatchOptions{})
	if _, err := env.db.Exec(`UPDATE notification_outbox SET status='sending', claimed_at=NOW() WHERE id=$1`, ids[0]); err != nil {
		t.Fatal(err)
	}
	// a second control-plane instance starts
	other := NewNotifyService(func() *sql.DB { return env.db }, env.audit)
	other.BackoffBase = 10 * time.Millisecond
	other.Start(ctx)
	time.Sleep(3 * time.Second)
	var status string
	if err := env.db.QueryRow(`SELECT status FROM notification_outbox WHERE id=$1`, ids[0]).Scan(&status); err != nil || status != "sending" {
		t.Fatalf("a row claimed seconds ago by a running instance must stay claimed, got %q (%v)", status, err)
	}
	if n := len(srv.Mails()); n != 0 {
		t.Fatalf("the in-flight notification must not be delivered a second time, got %d mails", n)
	}
	// once the claim is stale (the sender is gone) a restart recovers it
	if _, err := env.db.Exec(`UPDATE notification_outbox SET claimed_at = NOW() - interval '5 minutes' WHERE id=$1`, ids[0]); err != nil {
		t.Fatal(err)
	}
	third := NewNotifyService(func() *sql.DB { return env.db }, env.audit)
	third.BackoffBase = 10 * time.Millisecond
	third.Start(ctx)
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) && len(srv.Mails()) == 0 {
		time.Sleep(200 * time.Millisecond)
	}
	if len(srv.Mails()) != 1 {
		t.Fatalf("a stale claim must be recovered and delivered once, got %d", len(srv.Mails()))
	}
}

// SEC-02 review: an e-mail channel switched to an unauthenticated relay (its user name emptied) must be saveable on the same server. The password is sent
// only with a user name; since it will go nowhere while the user name is empty it is silently deleted, the administrator does not have to enter a fake password.
func TestSMTPChannelPasswordDroppedWhenUsernameCleared(t *testing.T) {
	env := newNotifyEnv(t)
	ctx := context.Background()
	in := smtpInput("relay", "smtp.example.com", 587, map[string]any{"security": "starttls", "username": "bot"})
	in.Secrets = map[string]string{"password": "eski-parola"}
	ch, err := env.svc.SaveChannel(ctx, "", in, "t")
	if err != nil || !ch.SecretsSet["password"] {
		t.Fatalf("kanal parolayla oluşturulmalı: %v %+v", err, ch)
	}
	cfg := map[string]any{"host": "smtp.example.com", "port": 587, "security": "starttls", "username": "", "from": "qs@example.com", "to": []any{"a@example.com"}}
	upd, err := env.svc.SaveChannel(ctx, ch.ID, ChannelInput{Config: cfg}, "t")
	if err != nil {
		t.Fatalf("kullanıcı adı boşaltılan kanal parola istenmeden kaydedilmeli: %v", err)
	}
	if upd.SecretsSet["password"] {
		t.Fatalf("kullanıcı adı boşken kayıtlı parola silinmeli: %+v", upd.SecretsSet)
	}
	rt, err := env.svc.getRuntime(ctx, ch.ID)
	if err != nil || rt.Secrets["password"] != "" {
		t.Fatalf("parola kayıtta kalmamalı: %v", err)
	}
}
