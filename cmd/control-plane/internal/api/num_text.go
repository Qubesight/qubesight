// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"math"
	"strconv"
	"strings"
)

// Numbers inside server-generated sentences: Turkish uses "." for thousands and "," for decimals (1.234,5), English the reverse
// (1,234.5). Machine fields stay plain numbers; only text goes through these helpers.

// decTR formats v with prec decimals in Turkish notation (thousands ".", decimal ",").
func decTR(v float64, prec int) string { return decText(v, prec, '.', ',') }

// decEN formats v with prec decimals in English notation (thousands ",", decimal ".").
func decEN(v float64, prec int) string { return decText(v, prec, ',', '.') }

func decText(v float64, prec int, thousands, decimal byte) string {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return strconv.FormatFloat(v, 'f', -1, 64)
	}
	intPart, frac, _ := strings.Cut(strconv.FormatFloat(v, 'f', prec, 64), ".")
	out := groupDigits(intPart, thousands)
	if frac != "" {
		out += string(decimal) + frac
	}
	return out
}

// groupDigits inserts sep between groups of three digits of an integer string ("-1234567" -> "-1.234.567").
func groupDigits(s string, sep byte) string {
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	var b strings.Builder
	if neg {
		b.WriteByte('-')
	}
	for i := 0; i < len(s); i++ {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(sep)
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
