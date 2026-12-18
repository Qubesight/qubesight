// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"strings"
	"testing"
)

const prevFailedLogins = "396 events in total. Most: appuser1 (328). Filters applied — range: 14 Dec 2026 00:00 – 18 Dec 2026 00:00 Europe/Istanbul.\n\nLogin attempts are not SQL statements: failed sign-in rows are counted.\n\nOpen in report\nlocal model · Bilge-9B-Instruct-TR-Q4_K_M · 1 tool, 176 s, 1137 tokens"

func prevHistory(q string) []chatMessage {
	return []chatMessage{{Role: "user", Content: "How many failed logins this week?"}, {Role: "assistant", Content: prevFailedLogins}, {Role: "user", Content: q}}
}

// Lab build 20: "summarise the numbers above" got a bracketed placeholder 3 of 3 times. The plain request must CONTAIN the previous answer's figures when the question is about it, and no
// bracketed template line anywhere (system text, placeholder).
func TestPlainRequestCarriesThePreviousAnswerFiguresWhenAskedAboutIt(t *testing.T) {
	for _, q := range []string{"summarise the numbers above", "explain the numbers above", "Önceki sayıları açıkla"} {
		req := chatPlainRequest("en", prevHistory(q))
		all := req.System
		for _, m := range req.Messages {
			all += "\n" + m.Content
		}
		for _, want := range []string{"396", "appuser1 (328)"} {
			if !strings.Contains(all, want) {
				t.Errorf("%q: the request lacks %q:\n%s", q, want, all)
			}
		}
		if strings.Contains(all, "[") {
			t.Errorf("%q: a bracketed line is in the request:\n%s", q, all)
		}
		if strings.Contains(all, "Open in report") || strings.Contains(all, "local model ·") {
			t.Errorf("%q: the card's own lines must not be sent:\n%s", q, all)
		}
		if !strings.Contains(req.System, "figures are correct") {
			t.Errorf("%q: the system text must say the earlier answer is the source of figures", q)
		}
	}
}

// Any other plain question keeps the earlier data answer OUT of the request (build 16) and the placeholder has no bracket.
func TestPlainRequestStillHidesTheEarlierAnswerFromOtherQuestions(t *testing.T) {
	for _, lang := range []string{"en", "tr"} {
		req := chatPlainRequest(lang, prevHistory("What is a failed login?"))
		all := req.System
		for _, m := range req.Messages {
			all += "\n" + m.Content
		}
		if strings.Contains(all, "396") || strings.Contains(all, "appuser1") || strings.Contains(all, "[") || !strings.Contains(all, chatPlainDataPlaceholder) {
			t.Errorf("%s: %s", lang, all)
		}
	}
}

func TestSummariseOnlyAboutAShortPreviousAnswerNeedsNoModel(t *testing.T) {
	for _, q := range []string{"summarise the numbers above", "Summarize the above results", "recap the figures above", "yukarıdaki sayıları özetle", "Önceki sonuçları özetle"} {
		got, ok := plainSummaryFromPrevious("en", prevHistory(q))
		if !ok || !strings.Contains(got, "396 events in total") || strings.Contains(got, "[") || strings.Contains(got, "Open in report") {
			t.Errorf("%q: ok=%v %q", q, ok, got)
		}
	}
	tr, _ := plainSummaryFromPrevious("tr", prevHistory("summarise the numbers above"))
	if !strings.HasPrefix(tr, "Önceki cevabın özeti") {
		t.Errorf("tr: %q", tr)
	}
	// Not summarise-only: explanation, comparison, a long previous answer, nothing above.
	for _, q := range []string{"explain the numbers above", "compare the numbers above with last week", "why are the numbers above so high", "What is a failed login?", "and last week?"} {
		if _, ok := plainSummaryFromPrevious("en", prevHistory(q)); ok {
			t.Errorf("%q must go to the model", q)
		}
	}
	long := prevHistory("summarise the numbers above")
	long[1].Content = "1 event. " + strings.Repeat("A long table row with 12 figures. ", 40)
	if _, ok := plainSummaryFromPrevious("en", long); ok {
		t.Error("a long previous answer is not its own summary")
	}
	if _, ok := plainSummaryFromPrevious("en", []chatMessage{{Role: "user", Content: "summarise the numbers above"}}); ok {
		t.Error("nothing above")
	}
	// An earlier answer that is no data answer (no figure): nothing to echo.
	plain := prevHistory("summarise the numbers above")
	plain[1].Content = "A failed login is an unsuccessful attempt to sign in."
	if _, ok := plainSummaryFromPrevious("en", plain); ok {
		t.Error("a plain answer is not a data answer")
	}
}

// The turn itself: runPlain answers from the previous answer, no model request is made.
func TestRunPlainSummariseAboveMakesNoModelCall(t *testing.T) {
	prov := answerProv("[summary statement generated from previous result]")
	ag := plainAgent("en", prov)
	hist := prevHistory("summarise the numbers above")
	ans, err := ag.runPlain(context.Background(), prov, hist, chatAnswer{})
	if err != nil || !strings.Contains(ans.Text, "396 events in total") || len(prov.reqs) != 0 || ag.plainOutcome != "previous_answer" {
		t.Fatalf("err=%v text=%q requests=%d outcome=%q", err, ans.Text, len(prov.reqs), ag.plainOutcome)
	}
}
