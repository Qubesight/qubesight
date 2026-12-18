// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import "fmt"

// enCount writes "1 <one>" or "<n> <many>" (n with "," thousands separators) for English text; Turkish needs no plural form. Use it wherever n can be 1 ("1 warnings").
func enCount[T ~int | ~int64 | ~uint64 | ~int32 | ~uint32](n T, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return groupDigits(fmt.Sprintf("%d", n), ',') + " " + many
}

// pluralWord returns one when n is 1 and many otherwise, without the number.
func pluralWord[T ~int | ~int64 | ~uint64 | ~int32 | ~uint32](n T, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
