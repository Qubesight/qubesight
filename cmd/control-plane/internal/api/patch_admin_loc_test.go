// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/updater"
)

// 2.0.133: the update service's error body is relayed bilingually (message Turkish, message_en the original text).
func TestRelayLocalizesUpdaterErrors(t *testing.T) {
	p := &patchAdmin{}
	rec := httptest.NewRecorder()
	p.relay(rec, 404, []byte(`{"error":"not_found","message":"no such staged patch"}`))
	var m map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	if m["message"] != "böyle bir hazırlanmış yama yok" || m["message_en"] != "no such staged patch" || m["error"] != "not_found" {
		t.Fatalf("%v", m)
	}
	rec = httptest.NewRecorder()
	p.relay(rec, 409, []byte(`{"error":"too_late","message":"something dynamic"}`))
	_ = json.Unmarshal(rec.Body.Bytes(), &m)
	if m["message_en"] != "something dynamic" || m["message"] == "something dynamic" {
		t.Fatalf("%v", m)
	}
	rec = httptest.NewRecorder()
	p.relay(rec, 200, []byte(`{"message":"no such staged patch"}`))
	if rec.Body.String() != `{"message":"no such staged patch"}` {
		t.Fatalf("2xx must stay untouched: %s", rec.Body.String())
	}
}

// 2.0.140 lab round 4 (F4): the rollback refusal's 409 carried the Turkish sentence in message_en. No *_en field of an updater error body may
// hold Turkish: the real error text of the update service, an older service's bilingual text, and every fixed message of the table.
func TestRelayEnglishFieldsOfUpdaterErrorsHaveNoTurkish(t *testing.T) {
	p := &patchAdmin{}
	relay := func(code, msg string) map[string]string {
		raw, _ := json.Marshal(map[string]string{"error": code, "message": msg})
		rec := httptest.NewRecorder()
		p.relay(rec, 409, raw)
		var m map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	check := func(name string, m map[string]string) {
		t.Helper()
		if textLooksTurkish(m["message_en"]) || m["message_en"] == "" {
			t.Errorf("%s: message_en must be English: %q", name, m["message_en"])
		}
		if !textLooksTurkish(m["message"]) {
			t.Errorf("%s: message must be Turkish: %q", name, m["message"])
		}
		if strings.Contains(m["message"], m["message_en"]) {
			t.Errorf("%s: the two languages must not be mixed: %q", name, m["message"])
		}
	}
	// the real refusal of this version's update service
	e := &updater.RollbackImagesError{Version: "2.0.138", Missing: []string{"worker", "control-plane"}}
	m := relay("rollback_images_missing", e.Error())
	check("rollback (service text)", m)
	if !strings.Contains(m["message"], "2.0.138 sürümüne geri dönülemez") || !strings.Contains(m["message"], "worker, control-plane") || !strings.Contains(m["message_en"], "rollback to 2.0.138 is not possible") {
		t.Errorf("rollback refusal: %v", m)
	}
	// an update service from before the fix sent both languages in one string (the lab's case)
	old := "2.0.138 sürümüne geri dönülemez: worker imajları bu sunucuda artık yok (imaj temizliğinde silinmiş) / rollback to 2.0.138 is not possible: the images of worker are no longer on this host"
	m = relay("rollback_images_missing", old)
	check("rollback (older service)", m)
	if m["message_en"] != "rollback to 2.0.138 is not possible: the images of worker are no longer on this host" {
		t.Errorf("older bilingual text must be split: %v", m)
	}
	for src := range updaterErrTR {
		m := relay("x", src)
		if m["message_en"] != src || textLooksTurkish(src) {
			t.Errorf("fixed message %q: message_en %q", src, m["message_en"])
		}
	}
}
