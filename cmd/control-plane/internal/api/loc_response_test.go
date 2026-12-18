// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"testing"

	"github.com/qubesight/control-plane/internal/auth"
)

func decodeBody(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatalf("yanıt JSON değil: %v (%s)", err, rec.Body.String())
	}
	return m
}

// Bilingual error: "error"/"detail" stay Turkish (old clients), "error_en"/"detail_en" are English.
func TestWriteJSONErrorLocShape(t *testing.T) {
	rec := httptest.NewRecorder()
	writeJSONErrorLoc(rec, 404, L("ortam bulunamadı", "environment not found"))
	if rec.Code != 404 || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("durum/başlık: %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	m := decodeBody(t, rec)
	want := map[string]any{"status": "failed", "error": "ortam bulunamadı", "detail": "ortam bulunamadı",
		"error_en": "environment not found", "detail_en": "environment not found"}
	if fmt.Sprint(m) != fmt.Sprint(want) {
		t.Fatalf("gövde: %v", m)
	}
}

// Same fields as the old writeJSONError: if the English is the same as the Turkish or empty, "_en" is not written.
func TestWriteJSONErrorLocMatchesLegacyWhenNotBilingual(t *testing.T) {
	legacy := httptest.NewRecorder()
	writeJSONError(legacy, 400, "dial tcp: refused")
	for _, l := range []Loc{L("dial tcp: refused", "dial tcp: refused"), L("dial tcp: refused", "")} {
		rec := httptest.NewRecorder()
		writeJSONErrorLoc(rec, 400, l)
		if rec.Body.String() != legacy.Body.String() {
			t.Fatalf("eski biçimle aynı olmalı:\n%s\n%s", rec.Body.String(), legacy.Body.String())
		}
	}
}

func TestWriteJSONErrorFrom(t *testing.T) {
	plain := httptest.NewRecorder()
	writeJSONErrorFrom(plain, 500, errors.New("ham hata"))
	legacy := httptest.NewRecorder()
	writeJSONError(legacy, 500, "ham hata")
	if plain.Body.String() != legacy.Body.String() {
		t.Fatalf("iki dilli olmayan hata eski biçimde yazılmalı: %s", plain.Body.String())
	}

	rec := httptest.NewRecorder()
	writeJSONErrorFrom(rec, 409, errL("zaten çalışıyor", "already running"))
	if m := decodeBody(t, rec); m["error"] != "zaten çalışıyor" || m["error_en"] != "already running" || m["detail_en"] != "already running" {
		t.Fatalf("iki dilli hata: %v", m)
	}

	// auth.LocErr is also counted as bilingual.
	rec = httptest.NewRecorder()
	writeJSONErrorFrom(rec, 400, &auth.LocErr{TR: "geçersiz", EN: "invalid"})
	if m := decodeBody(t, rec); m["error"] != "geçersiz" || m["error_en"] != "invalid" {
		t.Fatalf("auth.LocErr: %v", m)
	}
}

// Wrapped bilingual error: the full text is kept, only the Turkish part of the inner error is replaced with its English.
func TestLocOfErrWrapped(t *testing.T) {
	inner := errL("ortam bulunamadı: e1", "environment not found: e1")
	wrapped := fmt.Errorf("dış önek: %w", inner)
	got := locOfErr(wrapped)
	if got.TR != "dış önek: ortam bulunamadı: e1" || got.EN != "dış önek: environment not found: e1" {
		t.Fatalf("sarılmış: %+v", got)
	}
	if !errors.Is(wrapped, inner) {
		t.Fatal("errors.Is sarılmış iki dilli hatayı bulmalı")
	}
	if l := locOfErr(nil); l != (Loc{}) {
		t.Fatalf("nil: %+v", l)
	}
}

func TestErrLfAndLocPrefix(t *testing.T) {
	base := errors.New("bağlantı reddedildi")
	e := errLf("kayıt başarısız (%s): %w", "save failed (%s): %w", "pg", base)
	if e.Error() != "kayıt başarısız (pg): bağlantı reddedildi" {
		t.Fatalf("TR: %q", e.Error())
	}
	if l := locOfErr(e); l.EN != "save failed (pg): bağlantı reddedildi" {
		t.Fatalf("EN: %q", l.EN)
	}
	if !errors.Is(e, base) {
		t.Fatal("%w ile sarılan hata errors.Is ile bulunmalı")
	}

	p := locPrefix("kaydedilemedi: ", "could not be saved: ", e)
	if p.TR != "kaydedilemedi: kayıt başarısız (pg): bağlantı reddedildi" || p.EN != "could not be saved: save failed (pg): bağlantı reddedildi" {
		t.Fatalf("locPrefix: %+v", p)
	}
	if p := locPrefix("a: ", "b: ", errors.New("x")); p.TR != "a: x" || p.EN != "b: x" {
		t.Fatalf("locPrefix düz hata: %+v", p)
	}
	if l := Lf("%d ortam", "%d environments", 3); l.TR != "3 ortam" || l.EN != "3 environments" {
		t.Fatalf("Lf: %+v", l)
	}
}

func TestWriteErrorLocShape(t *testing.T) {
	rec := httptest.NewRecorder()
	writeErrorLoc(rec, 404, L("gönderim bulunamadı", "delivery not found"))
	m := decodeBody(t, rec)
	if len(m) != 2 || m["error"] != "gönderim bulunamadı" || m["error_en"] != "delivery not found" {
		t.Fatalf("gövde: %v", m)
	}
	rec = httptest.NewRecorder()
	writeErrorLoc(rec, 400, L("x", "x"))
	if m := decodeBody(t, rec); len(m) != 1 || m["error"] != "x" {
		t.Fatalf("tek dilli gövde yalnız error içermeli: %v", m)
	}
}

// The reason for a skipped log copy is bilingual; if ReasonEN is missing the Turkish text stays.
func TestErrOffsiteSkippedLoc(t *testing.T) {
	if l := locOfErr(&ErrOffsiteSkipped{Reason: "tr", ReasonEN: "en"}); l.TR != "tr" || l.EN != "en" {
		t.Fatalf("%+v", l)
	}
	if l := locOfErr(&ErrOffsiteSkipped{Reason: "tr"}); l.EN != "tr" {
		t.Fatalf("%+v", l)
	}
}

// Validation errors are written to the response with writeJSONErrorFrom: the Turkish text stays as is, its English goes to error_en.
func TestValidationErrorsCarryEnglish(t *testing.T) {
	_, mailErr := normalizeMailRecipients([]string{"not-an-address"})
	smtpErr := normalizeMailServerInput(&GuardiumSMTPSettings{MailHost: "smtp.example.com", MailPort: 70000})
	for _, err := range []error{mailErr, smtpErr, validateGuardiumSNMPProfile(GuardiumSMTPSettings{SnmpVersion: "v1"}, GuardiumSMTPSettings{})} {
		if err == nil {
			t.Fatal("hata bekleniyordu")
		}
		rec := httptest.NewRecorder()
		writeJSONErrorFrom(rec, 400, err)
		body := decodeBody(t, rec)
		en, _ := body["error_en"].(string)
		if body["error"] != err.Error() || en == "" || en == err.Error() {
			t.Fatalf("iki dilli değil: %v", body)
		}
	}
}
