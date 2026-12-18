// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package metadata

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// pgText converts values that cannot be written to PostgreSQL text/varchar columns (NUL bytes and invalid UTF-8) into visible escapes (\x00, \xff);
// valid text stays as is. This way a binary payload (e.g. a message arriving as Avro on Event Hubs) cannot make the quarantine record be rejected and send the consumer into
// retrying the same batch forever. The SHA-256 digest of the original bytes is stored separately in raw_hash.
func pgText(s string) string {
	if utf8.ValidString(s) && !strings.ContainsRune(s, 0) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s) + 16)
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == 0 || (r == utf8.RuneError && size == 1) {
			fmt.Fprintf(&b, `\x%02x`, s[i])
		} else {
			b.WriteString(s[i : i+size])
		}
		i += size
	}
	return b.String()
}
