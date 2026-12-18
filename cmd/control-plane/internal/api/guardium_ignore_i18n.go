// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import "regexp"

// The excessive activity alarm's disk note ("host /var %85 (+3 puan/24 saat); ...") becomes "host /var 85% (+3 points/24 h)" in the English summary.
var (
	excessDiskPctRe    = regexp.MustCompile(`/var %(\d+)`)
	excessDiskGrowthRe = regexp.MustCompile(`\(([+-]\d+) puan/24 saat\)`)
)

// excessDiskNoteEN is the English of the diskSeverity note.
func excessDiskNoteEN(note string) string {
	note = excessDiskPctRe.ReplaceAllString(note, "/var ${1}%")
	return excessDiskGrowthRe.ReplaceAllString(note, "(${1} points/24 h)")
}
