// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/auth"
)

func notifyLangReq(t *testing.T, a *Assurance, method, body string, role auth.Role) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, "/api/v1/assurance/notifications/language", strings.NewReader(body))
	r = r.WithContext(auth.ContextWithUser(r.Context(), &auth.User{Username: "u-" + string(role), Role: role}))
	rec := httptest.NewRecorder()
	if method == http.MethodGet {
		a.handleNotifyLanguageGet(rec, r)
	} else {
		a.handleNotifyLanguagePut(rec, r)
	}
	return rec
}

// Every notification field has an English name: either NameEN is written in the literal or it is in the notifyFieldNameEN table. If a new field is added and its
// English is forgotten this test catches it (so that no Turkish field name shows in an English notification).
func TestNotifyFieldNamesHaveEnglish(t *testing.T) {
	fieldRE := regexp.MustCompile(`\{Name: "([^"]+)", (NameEN|Value)`)
	machineKeys := map[string]bool{"seq": true, "hash": true, "actor": true, "role": true, "outcome": true, "src": true, "target": true, "request": true}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range fieldRE.FindAllStringSubmatch(string(src), -1) {
			name := m[1]
			if m[2] == "NameEN" || machineKeys[name] {
				continue
			}
			checked++
			if notifyFieldEN(name) == name && name != "Disk" && name != "Central Manager" {
				t.Errorf("%s: bildirim alanı %q için İngilizce ad yok (notifyFieldNameEN'e ekleyin ya da NameEN yazın)", f, name)
			}
		}
	}
	if checked < 40 {
		t.Fatalf("yalnız %d alan bulundu; desen eskimiş olabilir", checked)
	}
}
