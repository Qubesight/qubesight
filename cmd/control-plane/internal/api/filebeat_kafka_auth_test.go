// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/auth"
)

const testFilebeatPass = "fbpass0123456789abcdef0123456789abcdef01234567"

func filebeatAuthEnv(user, pass string) func(string) string {
	return envOf(map[string]string{"QS_FILEBEAT_KAFKA_USERNAME": user, "QS_FILEBEAT_KAFKA_PASSWORD": pass})
}

type auditCall struct{ action, outcome, target string }

func filebeatRequest(t *testing.T, fm *FilebeatManager, role auth.Role, query string) (*httptest.ResponseRecorder, filebeatStatusResponse) {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, "/api/v1/filebeat/integrations"+query, nil)
	r = r.WithContext(auth.ContextWithUser(r.Context(), &auth.User{Username: "u-" + string(role), Role: role}))
	w := httptest.NewRecorder()
	fm.FilebeatIntegrationsHandler(w, r)
	var resp filebeatStatusResponse
	if w.Code == http.StatusOK {
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
	}
	return w, resp
}

// Filebeat's Kafka identity (SASL/SCRAM): the user name to everyone, the password only to the administrator and with ?reveal=1; a placeholder in the sample configuration.
func TestFilebeatKafkaCredentialsAreAdminOnlyAndAudited(t *testing.T) {
	var audits []auditCall
	fm := &FilebeatManager{getenv: filebeatAuthEnv("qs-filebeat", testFilebeatPass)}
	fm.audit = func(r *http.Request, category, action, outcome, targetType, targetID string, details map[string]any) {
		if category != AuditCatAccess || targetType != "kafka_user" {
			t.Fatalf("beklenmeyen audit: %s %s", category, targetType)
		}
		for _, v := range details {
			if strings.Contains(strings.ToLower(strings.TrimSpace(toString(v))), "fbpass") {
				t.Fatal("audit ayrıntısı parolayı içermemeli")
			}
		}
		audits = append(audits, auditCall{action, outcome, targetID})
	}

	// Request without a password (analyst included): the user name and the "password exists" information are returned, the password is not; a placeholder in the configuration.
	for _, role := range []auth.Role{auth.RoleAdmin, "analyst"} {
		w, resp := filebeatRequest(t, fm, role, "")
		if w.Code != http.StatusOK || resp.KafkaUsername != "qs-filebeat" || !resp.KafkaPasswordSet || resp.KafkaPassword != "" || resp.KafkaSASLMechanism != "SCRAM-SHA-256" {
			t.Fatalf("%s: %d %+v", role, w.Code, resp)
		}
		if strings.Contains(w.Body.String(), testFilebeatPass) {
			t.Fatalf("%s: parola istenmeden dönmemeli", role)
		}
		for _, yml := range []string{resp.Docs.FilebeatYml, resp.Docs.FilebeatYmlMongodb, resp.Docs.FilebeatYmlCouchbase} {
			// The placeholder sits in one place (on the password line): on "show" the UI replaces only it with the real value.
			if !strings.Contains(yml, `username: "qs-filebeat"`) || !strings.Contains(yml, `password: "<FILEBEAT_PASSWORD>"`) || !strings.Contains(yml, "sasl.mechanism: SCRAM-SHA-256") ||
				strings.Count(yml, "<FILEBEAT_PASSWORD>") != 1 {
				t.Fatalf("filebeat.yml SASL bloğu eksik:\n%s", yml)
			}
		}
	}
	if len(audits) != 0 {
		t.Fatalf("parola gösterilmeden audit yazılmamalı: %v", audits)
	}

	// Reveal by a non-administrator: 403 and the rejected attempt is written to the self-audit.
	if w, _ := filebeatRequest(t, fm, "analyst", "?reveal=1"); w.Code != http.StatusForbidden || strings.Contains(w.Body.String(), testFilebeatPass) {
		t.Fatalf("analist parolayı görmemeli: %d %s", w.Code, w.Body.String())
	}
	// Administrator reveal: the password is returned, not cached, written to the self-audit.
	w, resp := filebeatRequest(t, fm, auth.RoleAdmin, "?reveal=1")
	if w.Code != http.StatusOK || resp.KafkaPassword != testFilebeatPass || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("yönetici reveal: %d %q %q", w.Code, resp.KafkaPassword, w.Header().Get("Cache-Control"))
	}
	// 2.0.114 (H14): when the password is explicitly requested the sample file also carries the real password (administrator only, no-store, self-audit); the UI's own replacement stays harmless.
	if !strings.Contains(resp.Docs.FilebeatYml, testFilebeatPass) || strings.Contains(resp.Docs.FilebeatYml, filebeatPasswordPlaceholder) {
		t.Fatal("reveal ile yapılandırma metni gerçek parolayı taşımalı")
	}
	// 2.0.116: the per-engine configs follow the same rule (placeholder without reveal, real password with it).
	for _, e := range resp.Docs.Engines {
		for _, m := range e.Methods {
			for _, va := range m.Variants {
				if m.ID == "winlogbeat" || strings.HasPrefix(va.YML, "filebeat.inputs") {
					if strings.Contains(va.YML, filebeatPasswordPlaceholder) || !strings.Contains(va.YML, testFilebeatPass) {
						t.Fatalf("%s/%s: reveal must fill the password", e.ID, va.ID)
					}
				}
			}
		}
	}
	want := []auditCall{{"filebeat_kafka_password_reveal", "denied", "qs-filebeat"}, {"filebeat_kafka_password_reveal", "success", "qs-filebeat"}}
	if len(audits) != 2 || audits[0] != want[0] || audits[1] != want[1] {
		t.Fatalf("audit kayıtları: %v", audits)
	}

	// A (old) install without SASL: the identity fields are empty, no SASL block in the configuration, reveal 409.
	old := &FilebeatManager{getenv: filebeatAuthEnv("", "")}
	w, resp = filebeatRequest(t, old, auth.RoleAdmin, "")
	if w.Code != http.StatusOK || resp.KafkaUsername != "" || resp.KafkaPasswordSet || strings.Contains(resp.Docs.FilebeatYml, "sasl.mechanism") || strings.Contains(resp.Docs.FilebeatYml, "FILEBEAT_PASSWORD") {
		t.Fatalf("SASL'sız kurulum: %+v", resp)
	}
	if w, _ := filebeatRequest(t, old, auth.RoleAdmin, "?reveal=1"); w.Code != http.StatusConflict {
		t.Fatalf("SASL'sız kurulumda reveal 409 olmalı: %d", w.Code)
	}
}

func toString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// H14 (2.0.112 AWS HA test): when the password is explicitly requested with ?reveal=1 the sample filebeat.yml also carries the real password (no placeholder remains); special characters are escaped.
func TestFillFilebeatPassword(t *testing.T) {
	yml := generateFilebeatYML("both", []string{"qs:19092"}, filebeatKafkaAuth{Username: "qs-filebeat", Password: "x", Mechanism: "SCRAM-SHA-256"})
	if !strings.Contains(yml, filebeatPasswordPlaceholder) {
		t.Fatal("placeholder expected without reveal")
	}
	got := fillFilebeatPassword(yml, `p"a\ss`)
	if strings.Contains(got, filebeatPasswordPlaceholder) || !strings.Contains(got, `password: "p\"a\\ss"`) {
		t.Fatalf("revealed yml:\n%s", got)
	}
}
