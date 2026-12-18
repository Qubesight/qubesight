// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

// A plain question about the answer just above (2.0.141, lab build 20). "Summarise the numbers above" after "How many failed logins this week?" got a bracketed placeholder in 3 of 3 tries
// ("[summary statement generated from previous result; e.g. ...]") and no figure. Two causes in what the plain request SENT: the earlier data answer was replaced by a bracketed placeholder
// text ("[a computed data answer was shown to the user]", the guard of build 16 against an invented answer), so the model had no numbers to summarise and a bracketed template line to copy.
//
// Now: the placeholder is plain words (no bracket), and when the question refers to the previous answer ("summarise the numbers above", "explain that", "ozetle") the previous computed answer
// stays in the history as it was shown (clipped), with one line in the system text that it is correct and the only source of figures. A request that only asks to summarise or repeat the figures
// of a SHORT previous answer needs no model at all: the previous answer is the summary (a one-line count has nothing to shorten), shown with a line that no new query ran.

import (
	"strings"
	"unicode"
)

// prevRefWords: words that point back at the answer above ("above", "previous", "these", "that").
var prevRefWordsEN = map[string]bool{"above": true, "previous": true, "preceding": true, "prior": true, "earlier": true, "last": true, "these": true, "those": true, "that": true, "this": true, "it": true, "them": true}
var prevRefWordsTR = map[string]bool{"yukaridaki": true, "yukarida": true, "yukaridakileri": true, "onceki": true, "oncekini": true, "bunlari": true, "sunlari": true, "bunu": true, "sunu": true, "bu": true, "su": true, "son": true, "az": true}

// prevAskVerbs: the verbs that ask for work on the earlier answer: summarise, repeat, explain, compare, rephrase.
var prevAskVerbsEN = map[string]bool{"summarise": true, "summarize": true, "summary": true, "recap": true, "repeat": true, "restate": true, "explain": true, "rephrase": true, "interpret": true, "compare": true,
	"sum": true, "shorten": true, "elaborate": true, "clarify": true}
var prevAskStemsTR = []string{"ozet", "tekrarla", "acikla", "yorumla", "karsilastir", "kisalt", "yeniden", "ifade"}

// prevThingWords: what is being summarised: the figures of the answer.
var prevThingWordsEN = map[string]bool{"numbers": true, "number": true, "figures": true, "figure": true, "results": true, "result": true, "answer": true, "answers": true, "counts": true, "count": true,
	"data": true, "stats": true, "statistics": true, "findings": true, "output": true, "above": true, "previous": true, "it": true, "that": true, "this": true, "these": true, "those": true, "values": true}
var prevThingStemsTR = []string{"sayi", "rakam", "sonuc", "cevap", "yanit", "veri", "bulgu", "deger", "bunu", "bunlar", "sunlar", "yukari"}

// plainRefersToPrevious: the question asks for work on the earlier answer. Needs an ask verb AND a pointer back or a word for the figures; short; no digit of its own.
func plainRefersToPrevious(q string) bool {
	toks := actionTokens(q)
	if len(toks) == 0 || len(toks) > 12 || strings.IndexFunc(q, unicode.IsDigit) >= 0 {
		return false
	}
	verb, ref := false, false
	for _, t := range toks {
		if prevAskVerbsEN[t] {
			verb = true
		}
		for _, st := range prevAskStemsTR {
			if strings.HasPrefix(t, st) {
				verb = true
			}
		}
		if prevRefWordsEN[t] || prevRefWordsTR[t] || prevThingWordsEN[t] {
			ref = true
		}
		for _, st := range prevThingStemsTR {
			if strings.HasPrefix(t, st) {
				ref = true
			}
		}
	}
	return verb && ref
}

// plainSummariseOnly: the question only asks to summarise / repeat / recap the figures above (no explanation, no comparison, nothing new): the earlier answer itself is the summary.
func plainSummariseOnly(q string) bool {
	if !plainRefersToPrevious(q) {
		return false
	}
	toks := actionTokens(q)
	summarise := false
	for _, t := range toks {
		switch t {
		case "summarise", "summarize", "summary", "recap", "repeat", "restate", "sum":
			summarise = true
		case "explain", "compare", "interpret", "elaborate", "clarify", "why", "how", "what", "which", "who", "when", "trend", "reason", "cause", "than", "versus", "vs":
			return false
		}
		for _, st := range []string{"ozet", "tekrarla"} {
			if strings.HasPrefix(t, st) {
				summarise = true
			}
		}
		for _, st := range []string{"acikla", "yorumla", "karsilastir", "neden", "nicin", "nasil"} {
			if strings.HasPrefix(t, st) {
				return false
			}
		}
	}
	return summarise
}

// plainPrevAnswerMaxChars: a previous answer longer than this is not echoed as its own summary (the model gets it instead).
const plainPrevAnswerMaxChars = 700

// previousDataAnswer is the last assistant message before the final user message when it is a computed data answer (it carries figures or a pipeline marker), clipped of the card's own footer lines.
func previousDataAnswer(history []chatMessage) (string, bool) {
	last := -1
	for i := len(history) - 1; i >= 0; i-- {
		if history[i].Role == "user" {
			last = i
			break
		}
	}
	for i := last - 1; i >= 0; i-- {
		if history[i].Role != "assistant" {
			continue
		}
		t := plainAnswerBody(history[i].Content)
		if t == "" || !plainLooksLikeDataAnswer(t) {
			return "", false
		}
		return t, true
	}
	return "", false
}

// plainAnswerBody drops the UI's own lines from a stored answer ("Open in report", "local model - ... - 1 tool, 176 s").
func plainAnswerBody(text string) string {
	var keep []string
	for _, ln := range strings.Split(strings.TrimSpace(text), "\n") {
		l := strings.TrimSpace(ln)
		low := strings.ToLower(l)
		if low == "open in report" || low == "raporda aç" || strings.HasPrefix(low, "local model ·") || strings.HasPrefix(low, "yerel model ·") {
			continue
		}
		keep = append(keep, ln)
	}
	return strings.TrimSpace(strings.Join(keep, "\n"))
}

// plainSummaryFromPrevious is the fixed answer of a summarise-only request: the previous computed answer, shown as the summary with a line that no query ran. ok=false when there is no short previous answer.
func plainSummaryFromPrevious(lang string, history []chatMessage) (string, bool) {
	q := directQuestion(history)
	prev, ok := previousDataAnswer(history)
	if !ok || !plainSummariseOnly(q) || len([]rune(prev)) > plainPrevAnswerMaxChars {
		return "", false
	}
	if lang == "en" {
		return "Summary of the previous answer (no new query was run):\n\n" + prev, true
	}
	return "Önceki cevabın özeti (yeni sorgu çalıştırılmadı):\n\n" + prev, true
}

// chatPlainPrevNote: the line added to the plain system text when the earlier computed answer is kept in the history.
const chatPlainPrevNote = `The earlier answer from QubeSight in this conversation was computed from the logs and its figures are correct. When the question is about that answer, use only the figures it contains, in your own short words; never add a figure, a name or a date that is not in it, and never write bracketed text.`
