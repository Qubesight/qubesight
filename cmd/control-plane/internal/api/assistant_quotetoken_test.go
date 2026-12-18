// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"testing"
	"time"
)

// 2.0.138 D2: a word consisting only of quote characters ("'", "'", the "'" inside "x!!'\"<>") made the rule-based planner panic
// (strings.FieldsFunc(...)[0] on an empty slice). Every text coming from a user question must be planned without producing a panic.
func TestQuoteOnlyTokenDoesNotPanicThePlanner(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	for _, q := range []string{`x!!'"<>`, `'`, `’`, `''`, `'’'`, `ROOT '`, `' kullanıcısı ne yaptı`, `what did ' do in 2024?`, `x!! '`} {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("%q: panic: %v", q, r)
				}
			}()
			_ = questionEngineMentions(q, nil)
			_ = questionUsers(q, []string{"ROOT"})
			if _, err := askRuleBasedPlan(q, now); err != nil {
				t.Fatalf("%q: askRuleBasedPlan: %v", q, err)
			}
		}()
	}
	// Real names with quotes work as before.
	if got := questionEngineMentions("mongodb'de silme", nil); len(got) != 1 || got[0] != "MONGODB" {
		t.Fatalf("mongodb'de: %v", got)
	}
}
