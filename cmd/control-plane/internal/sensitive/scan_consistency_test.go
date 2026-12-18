// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package sensitive

import (
	"strings"
	"testing"
)

func consistencyScanner(t *testing.T) *Scanner {
	t.Helper()
	s, errs := NewScanner(BuiltinScanRules())
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	return s
}

func evalCol(s *Scanner, name, typ string, vals []string) ColumnResult {
	return s.Evaluate(ColumnMeta{Name: name, Type: typ, Kind: KindOfType(typ)}, vals)
}

// The name says a sensitive type but the values are small numbers: the name evidence drops (lab graybench false alarms).
func TestConsistencySmallNumbersDropImpossibleNameEvidence(t *testing.T) {
	s := consistencyScanner(t)
	small := []string{"8", "12", "16", "10", "9", "14", "11", "8"}
	for _, name := range []string{"sifre_uzunlugu", "dogum_tarihi_indirimi", "telefon_sayisi"} {
		if r := evalCol(s, name, "integer", small); r.Level != LevelNone {
			t.Errorf("%s: küçük sayılar için bulgu olmamalı, %s %v", name, r.Level, r.Evidence)
		}
	}
	// Place of birth can be a province code: the small-number rule is not applied.
	if r := evalCol(s, "dogum_yeri", "integer", []string{"34", "6", "35", "16", "7", "1", "34"}); r.Level == LevelNone {
		t.Errorf("dogum_yeri il kodu bulgu olarak kalmalı: %v", r.Evidence)
	}
	// Few samples or an empty table: the name evidence does not change.
	if r := evalCol(s, "sifre_uzunlugu", "integer", []string{"8", "12"}); r.Level == LevelNone {
		t.Error("iki değerle tutarlılık kuralı uygulanmamalı")
	}
	if r := evalCol(s, "sifre_uzunlugu", "integer", nil); r.Level == LevelNone {
		t.Error("örnek yokken ad kanıtı kalmalı")
	}
}

// Card name + unverifiable data (token, masked card) drops to a low level; real card numbers stay critical.
func TestConsistencyUnverifiedCardNameIsLow(t *testing.T) {
	s := consistencyScanner(t)
	tokens := []string{"4111111111111112", "4555555555554443", "4234567890123456", "4876543210987654", "4111222233334445", "4105105105105101"}
	masked := []string{"411111******1111", "555555******4444", "424242******4242", "601111******1117", "353011******0000", "400005******5556"}
	cards := []string{"4111111111111111", "4012888888881881", "5555555555554444", "5105105105105100", "4242424242424242", "5200828282828210"}
	for _, c := range []struct {
		vals []string
		want string
	}{{tokens, LevelLow}, {masked, LevelLow}, {cards, LevelCritical}} {
		r := evalCol(s, "kart_no", "varchar(19)", c.vals)
		if r.Level != c.want {
			t.Errorf("kart_no %v: seviye %s, beklenen %s — %v", c.vals[:1], r.Level, c.want, r.Evidence)
		}
		if c.want == LevelLow && (len(r.Evidence) == 0 || !strings.Contains(r.Evidence[0].Matched, "doğrulamadı")) {
			t.Errorf("doğrulanmadı notu eksik: %v", r.Evidence)
		}
	}
	// Card numbers that pass Luhn are a critical finding whatever the column name (PCI DSS).
	for _, name := range []string{"sicil", "kk", "aciklama"} {
		if r := evalCol(s, name, "varchar(19)", cards); r.Level != LevelCritical {
			t.Errorf("%s içindeki kart numaraları kritik olmalı: %s", name, r.Level)
		}
	}
	// E-mail name + data that is not e-mail.
	if r := evalCol(s, "email", "varchar(60)", []string{"yok", "belirtilmedi", "-", "x", "bilinmiyor", "yok"}); r.Level != LevelLow {
		t.Errorf("e-posta biçimi olmayan değerler: %s %v", r.Level, r.Evidence)
	}
}
