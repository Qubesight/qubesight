// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"github.com/qubesight/control-plane/internal/sensitive"
)

// agentScrub: unless the policy is open, e-mail and national ID number (TC kimlik no) formats in the stored text are replaced with a token (on top of the masking sent to the model, as an extra
// guarantee for storage: even if the model carries a value from the evidence into its answer or argument, it does not land in the record). The boundary is a digit, not a word boundary (2.0.139 D1:
// the ID number inside "\\b10000000146\\b" is also masked); e-mail is also caught when written as %40 / @.
func agentScrub(text string, pol dataPolicy) string {
	if pol == dataOpen || text == "" {
		return text
	}
	text = sensitive.ReplaceEmails(text, "<EMAIL>")
	// Only 11-digit numbers that pass the T.C. ID number check are masked (ordinary 11-digit numbers such as byte counts are left).
	return sensitive.ReplaceTCKN(text, "<TCKN>")
}

func agentScrubValue(v any, pol dataPolicy) any {
	switch x := v.(type) {
	case string:
		return agentScrub(x, pol)
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = agentScrubValue(e, pol)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = agentScrubValue(e, pol)
		}
		return out
	}
	return v
}
