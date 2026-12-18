// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/notify"
)

func withTestUser(r *http.Request, role string) *http.Request {
	return r.WithContext(auth.ContextWithUser(r.Context(), &auth.User{Username: "u-" + role, Role: auth.Role(role)}))
}

// API: an invalid template returns 400 and an error with the part name, previous templates are kept; the preview saves nothing; writing only by admin.
func TestNotifyTemplatesAPI(t *testing.T) {
	env := newNotifyEnv(t)
	a := &Assurance{Notify: env.svc, Audit: env.audit}
	put := func(role string, body any) *httptest.ResponseRecorder {
		b, _ := json.Marshal(body)
		r := httptest.NewRequest(http.MethodPut, "/api/v1/assurance/notifications/templates", bytes.NewReader(b))
		w := httptest.NewRecorder()
		a.handleNotifyTemplatesPut(w, withTestUser(r, role))
		return w
	}
	if w := put("admin", notify.TemplateSet{MailSubject: "ok {{.Title}}"}); w.Code != 200 {
		t.Fatalf("geçerli kayıt: %d %s", w.Code, w.Body)
	}
	w := put("admin", notify.TemplateSet{MailSubject: "ok", MailHTML: "{{if}}"})
	if w.Code != 400 || !strings.Contains(w.Body.String(), `"part":"mail_html"`) {
		t.Fatalf("geçersiz şablon 400 olmalı: %d %s", w.Code, w.Body)
	}
	if got, _ := loadNotifyTemplates(context.Background(), env.db); got.MailSubject != "ok {{.Title}}" {
		t.Fatalf("önceki şablon korunmalı: %+v", got)
	}
	if w := put("auditor", notify.TemplateSet{}); w.Code != http.StatusForbidden {
		t.Fatalf("denetçi yazamamalı: %d", w.Code)
	}
	pb, _ := json.Marshal(map[string]any{"mail_subject": "P {{.Field \"Nesne\"}}", "syslog": "{{.CEFExt}}", "format": "cef", "lang": "en"})
	r := httptest.NewRequest(http.MethodPost, "/api/v1/assurance/notifications/templates/preview", bytes.NewReader(pb))
	pw := httptest.NewRecorder()
	a.handleNotifyTemplatesPreview(pw, withTestUser(r, "auditor"))
	var prev struct {
		Subject, HTML, Syslog string
		Errors                []notify.TemplateError
	}
	_ = json.Unmarshal(pw.Body.Bytes(), &prev)
	// 2.0.107 hot-fix #16: syslog/CEF keys follow the notification language (EN: Operation, TR: Islem).
	if pw.Code != 200 || prev.Subject != "P PAGILA.public.customer" || !strings.Contains(prev.Syslog, "Operation=UPDATE") || strings.Contains(prev.Syslog, "Islem=") || len(prev.Errors) != 0 || !strings.Contains(prev.HTML, "PAGILA.public.customer") {
		t.Fatalf("önizleme: %d %+v", pw.Code, prev)
	}
	pbTR, _ := json.Marshal(map[string]any{"mail_subject": "P {{.Field \"Nesne\"}}", "syslog": "{{.CEFExt}}", "format": "cef", "lang": "tr"})
	rTR := httptest.NewRequest(http.MethodPost, "/api/v1/assurance/notifications/templates/preview", bytes.NewReader(pbTR))
	pwTR := httptest.NewRecorder()
	a.handleNotifyTemplatesPreview(pwTR, withTestUser(rTR, "auditor"))
	var prevTR struct{ Syslog string }
	_ = json.Unmarshal(pwTR.Body.Bytes(), &prevTR)
	if pwTR.Code != 200 || !strings.Contains(prevTR.Syslog, "Islem=UPDATE") {
		t.Fatalf("TR önizleme anahtarları değişmemeli: %d %q", pwTR.Code, prevTR.Syslog)
	}
	if got, _ := loadNotifyTemplates(context.Background(), env.db); got.MailSubject != "ok {{.Title}}" {
		t.Fatalf("önizleme kaydetmemeli: %+v", got)
	}
}
