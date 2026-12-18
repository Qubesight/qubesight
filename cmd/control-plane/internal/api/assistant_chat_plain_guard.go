// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

// Guards around the plain answer of Ask AI on the built-in local model (2.0.141, lab build 16). The plain request has no data and must never show a number: after "How many queries yesterday?" (44,644, right)
// the message "and the day before?" went to the model, which imitated the earlier answer's format and wrote "43,945 events. Most: QS141T (29,682). Filters applied - range: 15 Dec ..." (the truth was 2,940,836).
// On a starved node (0.38 tok/s) a plain answer took 1,226 s and degenerated into a repeated list. So: earlier data answers are replaced in the history the model sees, a text that carries the pipeline's own
// markers is discarded, a repeated line or sentence is cut, and the whole answer has a time budget.

import (
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"
)

// pipelineMarkers are the fixed words of a computed answer (taken from the templates' constants): a model text that carries one of them is imitating the pipeline.
func pipelineMarkers() []string {
	return []string{askFiltersAppliedEN, askFiltersAppliedTR, followUpOpenEN, followUpCloseTR}
}

// plainImitatesPipeline: the text carries a marker of a computed answer.
func plainImitatesPipeline(text string) bool {
	low := strings.ToLower(text)
	for _, m := range pipelineMarkers() {
		if strings.Contains(low, strings.ToLower(m)) {
			return true
		}
	}
	return false
}

// plainLooksLikeDataAnswer: an earlier assistant message of the history is (or may be) a computed data answer: it carries a pipeline marker or any digit (every computed answer has a count or a range;
// a plain explanation rarely has a digit, and replacing it by the placeholder costs nothing).
func plainLooksLikeDataAnswer(text string) bool {
	if plainImitatesPipeline(text) {
		return true
	}
	return strings.IndexFunc(text, unicode.IsDigit) >= 0
}

func plainNeedsDataQuestion(lang string) string {
	if lang == "en" {
		return "This needs a data question: rephrase it with what, who and when (for example “How many failed logins did QS141T have yesterday?”)."
	}
	return "Bu bir veri sorusu gerektiriyor: ne, kim ve ne zaman olduğunu belirterek yeniden sorun (örneğin “QS141T dün kaç başarısız giriş yaptı?”)."
}

func plainTooSlow(lang string) string {
	if lang == "en" {
		return "The local model is too slow on this server to finish this answer."
	}
	return "Yerel model bu sunucuda bu cevabı bitirmek için çok yavaş."
}

// plainTooSlowOn is the fixed line when the plain answer ended by its own run budget (which starts when the turn leaves the queue): it says which node's model it was, that the question was routed
// there when it was a peer (never "this server" for another node's model), how long the model had, and how long the question waited in a queue before that. node "" = a single server.
func plainTooSlowOn(lang, node string, onLocal bool, run, waited time.Duration) string {
	secs := int(run.Round(time.Second).Seconds())
	var line string
	switch {
	case node == "":
		line = plainTooSlow(lang)
	case onLocal:
		line = map[bool]string{
			true:  fmt.Sprintf("The local model on %s did not finish this answer within %d s (too slow).", nodeWordEN(node), secs),
			false: fmt.Sprintf("%s düğümündeki yerel model bu cevabı %d sn içinde bitiremedi (çok yavaş).", node, secs)}[lang == "en"]
	default:
		line = map[bool]string{
			true:  fmt.Sprintf("The question was routed to %s, and the model there did not finish this answer within %d s (too slow).", nodeWordEN(node), secs),
			false: fmt.Sprintf("Soru %s düğümüne yönlendirildi ve oradaki model bu cevabı %d sn içinde bitiremedi (çok yavaş).", node, secs)}[lang == "en"]
	}
	if w := int(waited.Round(time.Second).Seconds()); w > 0 {
		if lang == "en" {
			line += fmt.Sprintf(" Before that it waited %d s in the queue behind another request (that time is not part of the %d s).", w, secs)
		} else {
			line += fmt.Sprintf(" Bundan önce başka bir isteğin arkasında %d sn kuyrukta bekledi (bu süre %d sn'ye dahil değil).", w, secs)
		}
	}
	return line
}

// plainTooSlowTried is the fixed line when the answer ended on every node that was tried (the first node and the peer that took the turn over).
func plainTooSlowTried(lang string, tried []string) string {
	list := strings.Join(tried, ", ")
	if lang == "en" {
		return "The local model was too slow to finish this answer on every node that was tried (" + list + ")."
	}
	return "Yerel model denenen hiçbir düğümde bu cevabı bitiremedi, çok yavaş (" + list + ")."
}

// errPlainBothFailed: the first node failed and the peer that took the turn over failed too; the text names the nodes and what each said.
func errPlainBothFailed(tried []string, first, second error) error {
	a, b := locOfErr(first), locOfErr(second)
	list := strings.Join(tried, ", ")
	return &locErr{
		tr:    "yerel model denenen hiçbir düğümde yanıt veremedi (" + list + "): " + tried[0] + ": " + a.TR + "; " + tried[len(tried)-1] + ": " + b.TR,
		en:    "the local model could not answer on any node that was tried (" + list + "): " + tried[0] + ": " + a.EN + "; " + tried[len(tried)-1] + ": " + b.EN,
		cause: errAssistantUnavailable}
}

// plainMetaLead / plainMetaTail: a bracketed marker the model puts in front of or behind its sentence in the form of the answer slot ("[answer: 0] - no count was provided yet", lab build 19) and the
// placeholder text of the history (chatPlainDataPlaceholder) when it echoes it. Narrow on purpose: only a bracket that starts with the label word of an answer slot, or that is the placeholder itself.
var (
	plainMetaLead = regexp.MustCompile(`(?is)^\s*\[\s*(?:answer|answers|response|reply|cevap|yanıt|yanit)\b[^\]\n]{0,60}\]\s*(?:[-–—:]\s*)?`)
	plainMetaTail = regexp.MustCompile(`(?is)\s*\[\s*(?:answer|answers|response|reply|cevap|yanıt|yanit)\b[^\]\n]{0,60}\]\s*$`)
)

// stripPlainMeta removes those bracketed meta markers from the start and the end of a plain answer (and the echoed placeholder anywhere at the edges); the rest of the text is untouched.
func stripPlainMeta(text string) string {
	for {
		before := text
		text = strings.TrimSpace(plainMetaTail.ReplaceAllString(plainMetaLead.ReplaceAllString(text, ""), ""))
		text = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(text, chatPlainDataPlaceholder), chatPlainDataPlaceholder))
		if text == before {
			return text
		}
	}
}

// plainRepeatLimit: the same line or sentence this many times is a degenerate repeat; the text is cut before the second copy.
const plainRepeatLimit = 3

// plainDanglingMarker: a list marker ("2.", "-") left at the end of a cut text, before the copy that was removed.
var plainDanglingMarker = regexp.MustCompile(`(?:^|\n)[ \t]*(?:[-*•]|\d+[.)])?[ \t]*$`)

var plainSentenceSplit = regexp.MustCompile(`[^.!?\n]+[.!?]*`)

// cutRepetition cuts a degenerate repeat: when a line or a sentence (at least 8 characters, compared without case, digits of a list marker and spaces) appears plainRepeatLimit times, the text is cut
// before its second copy and repeated=true. Text without such a repeat is returned unchanged.
func cutRepetition(text string) (cut string, repeated bool) {
	norm := func(s string) string {
		s = strings.ToLower(strings.TrimSpace(s))
		s = strings.TrimLeft(s, "-*•0123456789.) \t")
		return strings.Join(strings.Fields(s), " ")
	}
	count := map[string]int{}
	second := map[string]int{}
	for _, m := range plainSentenceSplit.FindAllStringIndex(text, -1) {
		raw := text[m[0]:m[1]]
		key := norm(raw)
		if len([]rune(key)) < 8 {
			continue
		}
		count[key]++
		switch count[key] {
		case 2:
			second[key] = m[0]
		case plainRepeatLimit:
			return strings.TrimRight(plainDanglingMarker.ReplaceAllString(text[:second[key]], ""), " \t\n"), true
		}
	}
	return text, false
}
