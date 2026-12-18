// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

// Checking the numbers and the comparison direction in the summary text (2.0.125, L4). 2.0.124 local model test: "2131 events, noticeably higher than the typical daily average (9493)"
// (actually lower) and "8 new alarms: 6 + 6 + 8" (total 20). A small model cannot compute/compare numbers: the comparisons
// and totals are computed in code and given as READY facts ("78% lower", "total 20"), every number and direction word in the output is
// checked against the facts; a text that does not hold falls back to the template text.

// briefCmp is the code-computed comparison of a current/baseline number pair.
type briefCmp struct {
	Cur, Base int64
	Dir       string // higher | lower | same | none (taban 0)
	Pct       int
}

// compareNums: the direction and percentage of the current value relative to the baseline (a percentage below 5% is "the same").
func compareNums(cur, base int64) briefCmp {
	c := briefCmp{Cur: cur, Base: base, Dir: "none"}
	if base <= 0 {
		return c
	}
	pct := int(math.Round(math.Abs(float64(cur-base)) * 100 / float64(base)))
	c.Pct = pct
	switch {
	case pct < 5:
		c.Dir = "same"
	case cur > base:
		c.Dir = "higher"
	default:
		c.Dir = "lower"
	}
	return c
}

// text: the ready comparison sentence that goes to the model (English; the prompt is English).
func (c briefCmp) text(what string) string {
	switch c.Dir {
	case "higher":
		return fmt.Sprintf("%d %% higher than %s", c.Pct, what)
	case "lower":
		return fmt.Sprintf("%d %% lower than %s", c.Pct, what)
	case "same":
		return fmt.Sprintf("about the same as %s", what)
	}
	return "no " + what + " to compare with"
}

// briefingComparisons are all the (current, baseline) pairs in the facts: total/median, product groups, security categories (the previous 24 hours).
func briefingComparisons(f briefingFacts) []briefCmp {
	var out []briefCmp
	if in := f.Ingest; in != nil {
		out = append(out, compareNums(in.Last24h, in.Median7d))
		for i, g := range in.Groups {
			if i >= 6 {
				break
			}
			out = append(out, compareNums(g.Last24h, g.Median7d))
		}
	}
	if s := f.Security; s != nil {
		for _, c := range s.Categories {
			out = append(out, compareNums(c.Count, c.Prev))
		}
	}
	return out
}

var (
	briefNumRe      = regexp.MustCompile(`\d+(?:[.,]\d+)*`)
	briefNewAlarmRe = regexp.MustCompile(`(\d+(?:[.,]\d+)*)\s+(?:new|yeni)\s+(?:alarm|alert|uyarı)`)
	// Direction words (TR/EN, lower case). Stem matching: "yüksek", "yükseldi", "higher", "increase"...
	briefUpRe   = regexp.MustCompile(`\b(higher|above|increas\w*|rose|rise[ns]?|surg\w*|spik\w*|more than|exceed\w*|up from)\b|yüksek|artış|artt\w*|arttı|fazla|üzerinde|aştı|sıçra\w*|çıktı`)
	briefDownRe = regexp.MustCompile(`\b(lower|below|decreas\w*|dropp?\w*|fell|fall\w*|fewer|less than|down from|declin\w*)\b|düşük|düşt\w*|azal\w*|daha az|altında|geriled\w*|geriye`)
)

func briefNorm(s string) string {
	return strings.NewReplacer(",", "", ".", "").Replace(strings.TrimRight(s, ".,"))
}

// briefAllowedNumbers: the numbers in the prompt (facts + items), without separators.
func briefAllowedNumbers(prompt string, cmps []briefCmp) map[string]bool {
	ok := map[string]bool{}
	for _, m := range briefNumRe.FindAllString(prompt, -1) {
		ok[briefNorm(m)] = true
	}
	for _, c := range cmps {
		ok[fmt.Sprint(c.Pct)] = true
	}
	return ok
}

// checkBriefingSentence: the numbers in the sentence must be in the facts (small numbers up to 10 are free); a direction word must agree with a comparison in the facts;
// if the sentence mentions a current/baseline pair together the direction must be that pair's. An empty return = valid.
func checkBriefingSentence(s string, allowed map[string]bool, cmps []briefCmp, newAlarms map[string]bool) string {
	low := strings.ToLower(s)
	// remove dates and times from the number scan
	scrub := regexp.MustCompile(`\d{4}-\d{2}-\d{2}|\d{1,2}:\d{2}`).ReplaceAllString(low, " ")
	present := map[string]bool{}
	for _, m := range briefNumRe.FindAllString(scrub, -1) {
		k := briefNorm(m)
		present[k] = true
		if n, _ := strconv.Atoi(k); (n <= 10 && len(k) <= 2) || allowed[k] {
			continue
		}
		return "number not in the facts: " + m
	}
	// "N yeni alarm" / "N new alarms": N must be the total of newly opened alarms (not the category count; the "8 = 6+6+8" error).
	for _, m := range briefNewAlarmRe.FindAllStringSubmatch(low, -1) {
		if len(newAlarms) > 0 && !newAlarms[briefNorm(m[1])] {
			return "new-alarm total " + m[1] + " is not the total in the facts"
		}
	}
	up, down := briefUpRe.MatchString(low), briefDownRe.MatchString(low)
	has := func(dir string) bool {
		for _, c := range cmps {
			if c.Dir == dir {
				return true
			}
		}
		return false
	}
	if up && !has("higher") && !down {
		return "direction 'higher' is not in the facts"
	}
	if down && !has("lower") && !up {
		return "direction 'lower' is not in the facts"
	}
	for _, c := range cmps {
		if c.Dir == "none" || !present[fmt.Sprint(c.Cur)] || !present[fmt.Sprint(c.Base)] {
			continue
		}
		if (up && !down && c.Dir != "higher") || (down && !up && c.Dir != "lower") {
			return fmt.Sprintf("direction contradicts %d vs %d (%s)", c.Cur, c.Base, c.Dir)
		}
	}
	return ""
}

// briefTextIsEnglish: is it English text written into the Turkish field? The small local model sometimes mixes up the fields (summary_tr came in English,
// 2.0.138 lab). If there is no Turkish letter and at least three English function words it counts as English.
func briefTextIsEnglish(s string) bool {
	if strings.ContainsAny(s, "ğüşıöçĞÜŞİÖÇ") {
		return false
	}
	stop := map[string]bool{"the": true, "and": true, "with": true, "are": true, "is": true, "was": true, "were": true, "there": true, "of": true,
		"to": true, "in": true, "for": true, "that": true, "this": true, "from": true, "has": true, "have": true, "been": true, "which": true,
		"including": true, "currently": true, "should": true, "team": true, "notably": true, "than": true}
	n := 0
	for _, w := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) }) {
		if stop[w] {
			n++
		}
	}
	return n >= 3
}

// verifyBriefingLoc: all the sentences of the summary in one language are checked; if one does not hold (the reason) returns.
func verifyBriefingText(text, prompt string, cmps []briefCmp, newAlarms map[string]bool) string {
	allowed := briefAllowedNumbers(prompt, cmps)
	for _, s := range explainSentences(text) {
		if why := checkBriefingSentence(s, allowed, cmps, newAlarms); why != "" {
			return why
		}
	}
	return ""
}

// briefCatList: "a 6, b 12" (sorted by name; the Go form of the map does not go to the model).
func briefCatList(m map[string]int64) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s %d", k, m[k]))
	}
	return strings.Join(parts, ", ")
}

// verifyBriefingVariant: the number/direction check of the model summary (TR and EN separately) and the notes; the summary of the language that does not hold falls back to the template sentences and a
// visible explanation (Fallback) is written. The focus list and the notes that hold are kept.
func verifyBriefingVariant(v *briefingVariant, f briefingFacts, items []briefingItem, prompt string) *briefingVariant {
	cmps := briefingComparisons(f)
	newAlarms := map[string]bool{}
	if a := f.Alerts; a != nil {
		newAlarms[fmt.Sprint(a.New24h)] = true
		newAlarms[fmt.Sprint(a.New24h-a.NewByCat["source_health"])] = true
	}
	var tmpl *briefingVariant
	var whyTR, whyEN []string
	for _, lang := range []string{"tr", "en"} {
		text := v.Summary.TR
		if lang == "en" {
			text = v.Summary.EN
		}
		why := verifyBriefingText(text, prompt, cmps, newAlarms)
		if why == "" && lang == "tr" && briefTextIsEnglish(text) {
			why = "Turkish summary is written in English"
		}
		if why == "" {
			continue
		}
		if tmpl == nil {
			tmpl = templateBriefing(f, items)
		}
		if lang == "tr" {
			v.Summary.TR = tmpl.Summary.TR
			whyTR = append(whyTR, why)
		} else {
			v.Summary.EN = tmpl.Summary.EN
			whyEN = append(whyEN, why)
		}
	}
	for id, n := range v.Notes {
		if verifyBriefingText(n.TR, prompt, cmps, newAlarms) != "" || verifyBriefingText(n.EN, prompt, cmps, newAlarms) != "" || briefTextIsEnglish(n.TR) {
			delete(v.Notes, id)
		}
	}
	if len(whyTR)+len(whyEN) > 0 {
		v.Fallback = "modelin özet metni olgularla doğrulanamadı (sayı ya da karşılaştırma yönü); şablon cümleler kullanıldı: " + strings.Join(append(whyTR, whyEN...), "; ")
		v.FallbackEN = "the model's summary could not be verified against the facts (number or comparison direction); template sentences were used: " + strings.Join(append(whyTR, whyEN...), "; ")
	}
	return v
}
