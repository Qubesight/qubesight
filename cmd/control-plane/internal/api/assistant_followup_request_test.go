// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"strings"
	"testing"
)

// The plan request is the same for every turn: there is no follow-up form of it (the model plans the new message alone, so the prompt and the cache are the first-turn ones).
func TestPlanRequestHasNoFollowUpForm(t *testing.T) {
	req := planRequest("and yesterday?", followNow)
	for _, m := range append([]struct{ Content string }{{req.System}}, func() []struct{ Content string } {
		var out []struct{ Content string }
		for _, m := range req.Messages {
			out = append(out, struct{ Content string }{m.Content})
		}
		return out
	}()...) {
		for _, bad := range []string{"Follow-up", "Previous question", "Previous plan", "New message", "standalone_question"} {
			if strings.Contains(m.Content, bad) {
				t.Fatalf("the plan request carries %q", bad)
			}
		}
	}
	if string(req.JSONSchema) != string(assistantPlanSchema()) || req.MaxTokens != 300 {
		t.Fatalf("schema/budget: %d %s", req.MaxTokens, req.JSONSchema)
	}
	if n := len(req.Messages); n != 2*len(assistantShots)+1 || req.Messages[n-1].Content != "and yesterday?" {
		t.Fatalf("messages: %d", n)
	}
}

// The announced minimum is the first-turn request's, for every turn (there is no larger follow-up request).
func TestDirectMinimumIsTheFirstTurnFigure(t *testing.T) {
	a := &Assurance{}
	need, _ := a.chatLocalDirectMinimum(context.Background(), strings.Repeat("x", chatMinQuestionChars))
	req := a.directPlanRequest(context.Background(), strings.Repeat("x", chatMinQuestionChars))
	if want := localNeedFrom(chatRequestTokens(req), req.MaxTokens, 0) + chatDirectReaskTokens; need != want {
		t.Fatalf("minimum %d, want %d", need, want)
	}
	t.Logf("direct minimum (estimate, characters/3): %d", need)
}
