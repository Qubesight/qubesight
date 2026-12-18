// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package locerr is the bilingual (Turkish + English) response writer and audit hook for responses returned to the user (2.0.133). It is a leaf (depends on no other internal package),
// so every package can use it. Hook is nil in production; tests set it up with locaudit.Install and every written response goes through the bilingual check.
package locerr

import (
	"encoding/json"
	"net/http"
	"regexp"
)

// Hook is called for every written response (set only in tests).
var Hook func(status int, body []byte)

// Audit hands the bodies of packages that have their own writer to the audit.
func Audit(status int, body []byte) {
	if h := Hook; h != nil {
		h(status, body)
	}
}

// WriteError writes a bilingual error body: {"status":"failed","error":TR,"detail":TR,"error_en":EN,"detail_en":EN}; the UI picks the field according to the selected language
// (ui/src/lib/apiError.ts). If EN is empty or the same as TR the "_en" fields are not written.
func WriteError(w http.ResponseWriter, status int, tr, en string) {
	body := map[string]any{"status": "failed", "error": tr, "detail": tr}
	if en != "" && en != tr {
		body["error_en"], body["detail_en"] = en, en
	}
	b, _ := json.Marshal(body)
	Audit(status, b)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(append(b, '\n'))
}

// MethodNotAllowed writes a "method not supported" response (405).
func MethodNotAllowed(w http.ResponseWriter) {
	WriteError(w, http.StatusMethodNotAllowed, "yöntem desteklenmiyor", "method not allowed")
}

// TurkishRE: a Turkish character or a common Turkish word (so that messages written in ASCII only are also caught: "sunucu adresi zorunlu").
var TurkishRE = regexp.MustCompile(`[ğüşıöçĞÜŞİÖÇ]|\b(?:zorunlu|gerekli|olmal[ıi]|olmali|geçersiz|gecersiz|bulunamad[ıi]|listelenemedi|kaydedilemedi|silinemedi|desteklenmiyor|bilinmeyen|yetkilendirilemedi|birlikte|ve|ile|bir|için|icin|veya|ya da|adresi|sunucu|kural|hedef)\b`)
