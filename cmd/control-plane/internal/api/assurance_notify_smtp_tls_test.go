// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/notify/notifytest"
)

// TestSMTPChannelPrivateCAAndSkipVerify (2.0.140, item 19): if the channel's OWN SMTP server is signed by an in-house CA
// the channel test fails without the "CA certificate (PEM)" or "skip certificate verification" option; it works with the option.
// Both STARTTLS and implicit TLS (SMTPS) are tried; in the old code ca_pem / insecure_skip_verify were not read from the channel setting.
func TestSMTPChannelPrivateCAAndSkipVerify(t *testing.T) {
	env := newNotifyEnv(t)
	ctx := context.Background()
	leaf, caPEM := notifytest.PrivateCA(t)
	for _, mode := range []struct {
		security string
		implicit bool
	}{{"starttls", false}, {"tls", true}} {
		mode := mode
		t.Run(mode.security, func(t *testing.T) {
			srv := notifytest.StartSMTP(t, &leaf, mode.implicit, "bot", "pw123")
			_, port := srv.Addr()
			in := smtpInput("priv-ca-"+mode.security, "localhost", port, map[string]any{"security": mode.security, "username": "bot"})
			in.Secrets = map[string]string{"password": "pw123"}
			ch, err := env.svc.SaveChannel(ctx, "", in, "tester")
			if err != nil {
				t.Fatal(err)
			}
			// 1) No option: the certificate cannot be verified.
			res, err := env.svc.TestChannel(ctx, ch.ID, "tester")
			if err != nil || res.OK || !strings.Contains(strings.ToLower(res.Error), "certificate") {
				t.Fatalf("CA'sız test sertifika hatasıyla başarısız olmalıydı: %+v %v", res, err)
			}
			if n := len(srv.Mails()); n != 0 {
				t.Fatalf("doğrulama başarısızken posta teslim edilmemeli: %d", n)
			}
			// 2) CA (PEM): works. The trust context changed: the saved password is not sent to the new context without being re-entered.
			withCA := smtpInput("", "localhost", port, map[string]any{"security": mode.security, "username": "bot", "ca_pem": caPEM})
			if _, err := env.svc.SaveChannel(ctx, ch.ID, withCA, "tester"); err == nil || !strings.Contains(err.Error(), "password") {
				t.Fatalf("CA değişince kayıtlı parola yeniden istenmeliydi: %v", err)
			}
			withCA.Secrets = map[string]string{"password": "pw123"}
			if _, err := env.svc.SaveChannel(ctx, ch.ID, withCA, "tester"); err != nil {
				t.Fatal(err)
			}
			if res, err = env.svc.TestChannel(ctx, ch.ID, "tester"); err != nil || !res.OK {
				t.Fatalf("CA (PEM) ile test başarısız: %+v %v", res, err)
			}
			mails := srv.Mails()
			if len(mails) != 1 || !mails[0].TLS || !mails[0].Auth {
				t.Fatalf("TLS + AUTH ile bir posta beklenirdi: %+v", mails)
			}
			// 3) "Skip verification" instead of the CA: works (the connection is still encrypted).
			skip := smtpInput("", "localhost", port, map[string]any{"security": mode.security, "username": "bot", "insecure_skip_verify": true})
			skip.Secrets = map[string]string{"password": "pw123"}
			if _, err := env.svc.SaveChannel(ctx, ch.ID, skip, "tester"); err != nil {
				t.Fatal(err)
			}
			if res, err = env.svc.TestChannel(ctx, ch.ID, "tester"); err != nil || !res.OK {
				t.Fatalf("doğrulamayı atla ile test başarısız: %+v %v", res, err)
			}
			if mails = srv.Mails(); len(mails) != 2 || !mails[1].TLS {
				t.Fatalf("ikinci posta TLS ile gelmeliydi: %+v", mails)
			}
			// 4) When the option is turned off (the default) verification comes back.
			off := smtpInput("", "localhost", port, map[string]any{"security": mode.security, "username": "bot", "insecure_skip_verify": false})
			off.Secrets = map[string]string{"password": "pw123"}
			if _, err := env.svc.SaveChannel(ctx, ch.ID, off, "tester"); err != nil {
				t.Fatal(err)
			}
			if res, _ = env.svc.TestChannel(ctx, ch.ID, "tester"); res.OK {
				t.Fatalf("doğrulamayı atla kapatılınca test yine başarısız olmalıydı: %+v", res)
			}
		})
	}
}

// TestSMTPChannelTLSOptionValidation: an invalid PEM, a very large PEM, CA/skip on an unencrypted connection and a CA on a channel with no server are rejected.
func TestSMTPChannelTLSOptionValidation(t *testing.T) {
	env := newNotifyEnv(t)
	ctx := context.Background()
	_, caPEM := notifytest.PrivateCA(t)
	cases := []struct {
		name  string
		host  string
		extra map[string]any
		want  string
	}{
		{"geçersiz PEM", "smtp.example.com", map[string]any{"security": "starttls", "ca_pem": "bu bir sertifika değil"}, "PEM"},
		{"çok büyük PEM", "smtp.example.com", map[string]any{"security": "starttls", "ca_pem": caPEM + strings.Repeat("A", 70<<10)}, "64 KiB"},
		{"şifresiz + CA", "smtp.example.com", map[string]any{"security": "none", "ca_pem": caPEM}, "STARTTLS"},
		{"şifresiz + atla", "smtp.example.com", map[string]any{"security": "none", "insecure_skip_verify": true}, "STARTTLS"},
		{"sunucusuz + CA", "", map[string]any{"ca_pem": caPEM}, "sertifika ayarı"},
		{"sunucusuz + atla", "", map[string]any{"insecure_skip_verify": true}, "sertifika ayarı"},
	}
	for _, c := range cases {
		if _, err := env.svc.SaveChannel(ctx, "", smtpInput("v-"+c.name, c.host, 587, c.extra), "tester"); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: hata %q içermeliydi, gelen: %v", c.name, c.want, err)
		}
	}
	// Valid combinations are accepted and the setting is read back.
	ok := smtpInput("v-ok", "smtp.example.com", 587, map[string]any{"security": "starttls", "ca_pem": caPEM, "insecure_skip_verify": false})
	ch, err := env.svc.SaveChannel(ctx, "", ok, "tester")
	if err != nil {
		t.Fatal(err)
	}
	got, _ := env.svc.GetChannel(ctx, ch.ID)
	if got.Config["ca_pem"] != caPEM {
		t.Fatalf("CA geri okunamadı: %v", got.Config["ca_pem"])
	}
}
