// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package sqlkey produces a mapping key stripped of constants from SQL text (the same rule as the Guardium SQL key, api/guardium_static_meta.go
// guardiumSQLKey, 2c29eae0): text and number constants become "?", whitespace is single, a trailing ";" is dropped, ASCII uppercase. It is used to tie statement measurements (PostgreSQL duration
// lines, MySQL/MongoDB slow operations) to the SQL event in the same session.
package sqlkey

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"
)

var (
	reString = regexp.MustCompile(`'(?:[^']|'')*'`)
	reNumber = regexp.MustCompile(`\b[0-9]+(?:\.[0-9]+)?\b`)
	reSpace  = regexp.MustCompile(`\s+`)
	reTrail  = regexp.MustCompile(`;\s*$`)
)

// Key is the mapping key.
func Key(s string) string {
	s = reString.ReplaceAllString(s, "?")
	s = reNumber.ReplaceAllString(s, "?")
	s = reSpace.ReplaceAllString(s, " ")
	s = reTrail.ReplaceAllString(s, "")
	b := []byte(strings.TrimSpace(s))
	for i, c := range b {
		if c >= 'a' && c <= 'z' {
			b[i] = c - 32
		}
	}
	return string(b)
}

// Hash is a short digest of the key (empty for empty text).
func Hash(s string) string {
	k := Key(s)
	if k == "" {
		return ""
	}
	h := sha256.Sum256([]byte(k))
	return hex.EncodeToString(h[:12])
}
