// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"go/ast"
	"regexp"
	"strings"
)

// Shared by the Community and Enterprise i18n tests (moved out of cluster_jobs_i18n_sites_ee_test.go in 2.0.140 phase B6).

var trWordRe = regexp.MustCompile(`(?i)(^|[^\p{L}])(yok|kurulum|kopya|kopyası|portu|iletimi|sanal|konsol|metrik|yönetim|veri|sunucu|dosya|dosyası|tablo|konular|servis|servisi|imaj|imajı|tanım|tanımda|zaten|ama|ve|ile|bu|bir|için|değil|olarak|henüz|yeniden|alınamadı|okunamadı|yazılamadı|başlatılamadı|bulunamadı|açılamadı)([^\p{L}]|$)`)

func looksTurkish(s string) bool {
	return strings.ContainsAny(s, turkishLetters) || trWordRe.MatchString(s)
}

func callName(c *ast.CallExpr) string {
	switch f := c.Fun.(type) {
	case *ast.Ident:
		return f.Name
	case *ast.SelectorExpr:
		if x, ok := f.X.(*ast.Ident); ok {
			return x.Name + "." + f.Sel.Name
		}
		return f.Sel.Name
	}
	return ""
}
