// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"errors"
	"fmt"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/license"
)

func TestLicenseErrMessagesAreBilingual(t *testing.T) {
	tr := regexp.MustCompile(`[çğıöşüÇĞİÖŞÜ]`)
	for _, s := range licenseSentinelTR {
		en, trs := licenseErrMessages(fmt.Errorf("licence validation failed: %w", s.err))
		if !tr.MatchString(trs) && !strings.Contains(trs, "RFC") {
			t.Errorf("Türkçe karşılık yok: %q -> %q", en, trs)
		}
		if strings.Contains(trs, s.err.Error()) || strings.Contains(trs, "licence validation failed") {
			t.Errorf("çeviri İngilizce metin bırakıyor: %q", trs)
		}
	}
	en, trs := licenseErrMessages(fmt.Errorf("%w: unrecognized AWS plan 'x'", license.ErrInvalidMarketplacePlan))
	if !strings.Contains(trs, "tanınmayan AWS planı") || !strings.Contains(en, "unrecognized AWS plan") {
		t.Fatalf("en=%q tr=%q", en, trs)
	}
	// The raw internal error stays as is in both languages.
	_, trs = licenseErrMessages(errors.New("dial tcp 10.0.0.1:443: i/o timeout"))
	if !strings.Contains(trs, "i/o timeout") {
		t.Fatal(trs)
	}
}

func TestWriteLicenseErrBodyShape(t *testing.T) {
	rec := httptest.NewRecorder()
	writeLicenseErr(rec, 422, "license_activation_failed", fmt.Errorf("licence validation failed: %w", license.ErrInvalidTokenFormat), nil)
	b := rec.Body.String()
	for _, want := range []string{`"error":"license_activation_failed"`, `"message_en":"licence validation failed: invalid license token format`, `"message_tr":"lisans doğrulanamadı: geçersiz lisans belirteci biçimi`} {
		if !strings.Contains(b, want) {
			t.Errorf("gövdede %q yok: %s", want, b)
		}
	}
}
