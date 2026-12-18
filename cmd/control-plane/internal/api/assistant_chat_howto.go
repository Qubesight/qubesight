// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

// A how-to question that is not about a product object the action table knows (2.0.141, lab build 19). "How do I delete a user?" is the fixed hint of assistant_chat_action.go; a how-to question whose object
// the table does not know ("how do I rotate the encryption key?") must still never become a data question (the lab counted DELETE events for "Where do I delete a user?"). It goes straight to the plain
// answer, like a definition question (assistant_chat_definition.go). The test is deliberately narrow: a how-to head with a first-person subject ("how do I", "where can we", "how to", "nasil ... -rim",
// "nereden ... -rim"), no data verb after it ("how can I see / find / list / count ..." asks for data), no number and no time of its own.

import (
	"regexp"
	"strings"
	"time"
	"unicode"
)

// howToFirstPerson: the subject words of a how-to question that is about the asker's own action (third persons, "where do users log in from", ask for data).
var howToFirstPerson = map[string]bool{"i": true, "we": true, "you": true, "one": true}

// howToDataVerbs: after a how-to head these verbs ask for the customer's data ("how can I find who deleted a table"): the question goes to the pipeline as before.
var howToDataVerbs = map[string]bool{"see": true, "find": true, "list": true, "show": true, "check": true, "view": true, "get": true, "know": true, "count": true, "identify": true, "detect": true,
	"track": true, "monitor": true, "audit": true, "filter": true, "query": true, "determine": true, "tell": true, "search": true, "look": true, "compare": true, "export": true, "download": true,
	"measure": true, "calculate": true, "report": true, "analyze": true, "analyse": true, "investigate": true, "trace": true, "learn": true, "understand": true, "read": true}

// trHowToDataStems: Turkish stems of the same data verbs ("nasil bulurum", "nereden gorurum").
var trHowToDataStems = []string{"bul", "goster", "listele", "gor", "ogren", "say", "sorgula", "takip", "izle", "tespit", "incele", "kontrol", "hesapla", "karsilastir", "ara", "oku", "anla"}

// trHowToFirstPersonEnd: the endings of a Turkish how-to verb ("nasil yapilir / yapabilirim / olusturulur / eklerim").
var trHowToFirstPersonEnd = regexp.MustCompile(`(abilirim|ebilirim|irim|urum|arim|erim|ayim|eyim|ilir|ulur|inir|unur|ilebilir|ulabilir|inebilir|unabilir|abilir|ebilir)$`)

// howToMeasureRe: a count or a ranking word makes the question a data question even with a how-to head.
var howToMeasureRe = regexp.MustCompile(`\b(number of|how many|how much|count|total|average|top|kac|sayisi|adet|toplam|ortalama)\b`)

// isHowToQuestion: the message asks HOW or WHERE to do something in the product (and nothing about the customer's data). Called after detectAction, so the objects of the table have their fixed answer.
func isHowToQuestion(q string) bool {
	q = strings.TrimSpace(q)
	if q == "" || hasFollowCue(q) {
		return false
	}
	toks := actionTokens(q)
	if len(toks) == 0 || len(toks) > 16 {
		return false
	}
	if strings.IndexFunc(q, unicode.IsDigit) >= 0 || howToMeasureRe.MatchString(strings.Join(toks, " ")) {
		return false
	}
	if _, _, ok := questionTimeRange(q, time.Now().UTC()); ok {
		return false
	}
	// English: the head at the start, after polite words only.
	for i := 0; i < len(toks); i++ {
		if i > 0 && !howToLead[toks[i-1]] {
			break
		}
		end := howToHeadEnd(toks, i)
		if end < 0 {
			continue
		}
		if (toks[i] == "how" || toks[i] == "where") && i+2 < len(toks) && howToAux[toks[i+1]] && !howToFirstPerson[toks[i+2]] {
			return false // "where do users log in from"
		}
		j := end
		for k := 0; k < 3 && j < len(toks) && howToFiller[toks[j]]; k++ {
			j++
		}
		if j >= len(toks) || howToDataVerbs[toks[j]] || actionDataVerbs[toks[j]] {
			return false
		}
		return true
	}
	// Turkish: "nasil" / "nereden" with a how-to verb form and no data verb.
	marker := false
	for i := range toks {
		if toks[i] == "nasil" || toks[i] == "nereden" {
			marker = true
		}
	}
	if !marker {
		return false
	}
	form := false
	for _, t := range toks {
		for _, st := range trHowToDataStems {
			if strings.HasPrefix(t, st) && t != "nasil" && trHowToFirstPersonEnd.MatchString(t) {
				return false
			}
		}
		if trHowToFirstPersonEnd.MatchString(t) {
			form = true
		}
	}
	return form
}
