// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package sensitive

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Rule-based extra evidence: ID/card/IBAN/e-mail/phone appearing inside free text, a date distribution that resembles birth dates and
// a person photo signature. All of them work only on the in-memory sample; only counts and the masked shape are stored.

// innerRuleIDs are the value rules that are also searched for inside free text: those with a checksum (a random number is unlikely to pass) and those whose format
// makes itself evident. List rules and short patterns without a checksum (plate, ICD) are not searched for since they would match wrongly a lot inside text.
var innerRuleIDs = map[string]bool{"val_card": true, "val_tckn": true, "val_iban": true, "val_email": true, "val_phone_tr": true, "val_private_key": true,
	"val_conn_string": true, "val_aws_key": true, "val_jwt": true}

// freeTextMinMatches: for in-text evidence it must appear in at least this many values (a single coincidental match must not become a finding).
const freeTextMinMatches = 2

// innerPattern derives an expression that searches inside text from a value expression anchored with ^...$ (what comes before/after must not be a letter or digit).
func innerPattern(r Rule) *regexp.Regexp {
	if r.EffectiveKind() != KindRegex || !innerRuleIDs[r.ID] {
		return nil
	}
	p := strings.TrimSpace(r.Pattern)
	if !strings.HasPrefix(p, "^") || !strings.HasSuffix(p, "$") || strings.HasSuffix(p, `\$`) {
		return nil
	}
	re, err := regexp.Compile(`(?:^|[^\p{L}\p{N}])(` + p[1:len(p)-1] + `)(?:$|[^\p{L}\p{N}])`)
	if err != nil {
		return nil
	}
	return re
}

// isFreeText: if most samples are long texts containing spaces the column is free text (note, description, discharge summary).
func isFreeText(vals []string) bool {
	if len(vals) == 0 {
		return false
	}
	total, spaced := 0, 0
	for _, v := range vals {
		total += len(v)
		if strings.Count(v, " ") >= 3 {
			spaced++
		}
	}
	return total/len(vals) >= 30 && 2*spaced >= len(vals)
}

// hasNameRule says whether the column name matches the given column rule.
func (s *Scanner) hasNameRule(col ColumnMeta, ruleID string) bool {
	for _, e := range s.NameEvidence(col) {
		if e.RuleID == ruleID {
			return true
		}
	}
	return false
}

// freeTextEvidence: ID/card/IBAN/e-mail/phone appearing inside the values of a free text column. The column name condition (NameHints) is not required:
// a phone does not appear in the name of a "discharge summary" column but a phone may be inside it. If the same rule already matched as a whole value it is not added again.
func (s *Scanner) freeTextEvidence(have []ColumnEvidence, samples []string) []ColumnEvidence {
	vals := make([]string, 0, len(samples))
	for _, v := range samples {
		if v = capValue(v); v != "" {
			vals = append(vals, v)
		}
	}
	if !isFreeText(vals) {
		return nil
	}
	got := map[string]bool{}
	for _, e := range have {
		got[e.RuleID] = true
	}
	var out []ColumnEvidence
	for _, c := range s.valueRules {
		if c.inner == nil || got[c.rule.ID] {
			continue
		}
		matches, shape := 0, ""
		for _, v := range vals {
			for _, m := range c.inner.FindAllStringSubmatch(v, 4) {
				if Validate(c.rule.Validator, strings.TrimSpace(m[1])) {
					if matches == 0 {
						shape = Shape(strings.TrimSpace(m[1]))
						if c.rule.ID == "val_conn_string" {
							shape = connStringShape
						}
					}
					matches++
					break
				}
			}
		}
		if matches < freeTextMinMatches {
			continue
		}
		w := c.rule.Weight - 15
		if w < 1 {
			w = 1
		}
		ratio := 100 * float64(matches) / float64(len(vals))
		out = append(out, ColumnEvidence{RuleID: c.rule.ID, Rule: c.rule.Name + " (metin içinde)", Label: c.rule.Label, How: "value", Weight: w,
			Matched: "metin içinde: " + shape, Sampled: len(vals), Matches: matches, Ratio: float64(int(ratio*10+0.5)) / 10, Regulations: c.rule.Regulations})
	}
	return out
}

// Birth date distribution rule: a date column whose values resemble a birth date column whatever its name (dgm_trh, dt1).
const (
	birthRuleID     = "val_birthdate"
	birthRuleName   = "Değer: doğum tarihine benzeyen tarih dağılımı"
	birthRuleWeight = 56
	birthMinValues  = 10
)

func parseDay(v string) (time.Time, bool, bool) {
	v = strings.TrimSpace(v)
	if len(v) < 10 {
		return time.Time{}, false, false
	}
	d, err := time.Parse("2006-01-02", v[:10])
	if err != nil {
		if d, err = time.Parse("02.01.2006", v[:10]); err != nil {
			return time.Time{}, false, false
		}
	}
	rest := strings.TrimLeft(v[10:], "T ")
	timed := rest != "" && !strings.HasPrefix(rest, "00:00:00") && !strings.HasPrefix(rest, "+") && !strings.HasPrefix(rest, "Z")
	return d, timed, true
}

// placeholderDay are the fixed dates applications write instead of "no date".
func placeholderDay(d time.Time) bool {
	switch d.Format("2006-01-02") {
	case "1900-01-01", "1899-12-30", "1899-12-31", "1970-01-01", "0001-01-01", "1753-01-01", "9999-12-31":
		return true
	}
	return false
}

// birthDateEvidence: if most samples are dates without a time of day, in the past, spread over many distinct years and falling into the adult range when converted to age,
// the column may be a birth date. Registration/transaction dates (concentrated in the last few years, with a time of day) and hire dates (low median age) are eliminated.
func birthDateEvidence(samples []string, now time.Time) (ColumnEvidence, bool) {
	var ages []float64
	parsed, timed, nonEmpty := 0, 0, 0
	years := map[int]bool{}
	recent := 0
	for _, v := range samples {
		if strings.TrimSpace(v) == "" {
			continue
		}
		d, t, ok := parseDay(v)
		if ok && placeholderDay(d) {
			continue // "unknown" placeholder (1900-01-01, 1970-01-01...): does not take part in the distribution
		}
		nonEmpty++
		if !ok {
			continue
		}
		parsed++
		if t {
			timed++
		}
		if d.After(now) {
			return ColumnEvidence{}, false // a date in the future: not a birth date (due date, planned date)
		}
		age := now.Sub(d).Hours() / (24 * 365.25)
		ages = append(ages, age)
		years[d.Year()] = true
		if age < 2 {
			recent++
		}
	}
	if parsed < birthMinValues || 10*parsed < 8*nonEmpty || 5*timed > parsed {
		return ColumnEvidence{}, false
	}
	sort.Float64s(ages)
	inRange := 0
	for _, a := range ages {
		if a >= 0 && a <= 110 {
			inRange++
		}
	}
	median := ages[len(ages)/2]
	span := ages[len(ages)-1] - ages[0]
	needYears := 10
	if parsed/3 < needYears {
		needYears = parsed / 3
	}
	if 10*inRange < 9*parsed || len(years) < needYears || span < 15 || median < 15 || median > 90 || 10*recent > parsed {
		return ColumnEvidence{}, false
	}
	return ColumnEvidence{RuleID: birthRuleID, Rule: birthRuleName, Label: LabelPII, How: "value", Weight: birthRuleWeight,
		Matched: fmt.Sprintf("yaş dağılımı: medyan %d, %d farklı yıl", int(median), len(years)), Sampled: parsed, Matches: inRange,
		Ratio: float64(int(1000*float64(inRange)/float64(parsed)+0.5)) / 10, Regulations: regPII}, true
}

// imageEvidence: if the samples of a binary column start with an image file (PNG/JPEG/GIF) signature. Product images are images too; so it counts as evidence only
// in columns whose name suggests a photo/passport photo (Evaluate).
func imageEvidence(samples []string) (ColumnEvidence, bool) {
	n, img := 0, 0
	for _, v := range samples {
		if v == "" {
			continue
		}
		n++
		l := strings.ToLower(v)
		if strings.HasPrefix(l, `\x89504e47`) || strings.HasPrefix(l, `\xffd8ff`) || strings.HasPrefix(l, `\x47494638`) ||
			strings.HasPrefix(v, "\x89PNG") || strings.HasPrefix(v, "\xff\xd8\xff") || strings.HasPrefix(v, "GIF8") {
			img++
		}
	}
	if n == 0 || 2*img < n {
		return ColumnEvidence{}, false
	}
	return ColumnEvidence{RuleID: "val_image", Rule: "Değer: resim dosyası (kişi fotoğrafı)", Label: LabelPII, How: "value", Weight: 60,
		Matched: "resim imzası", Sampled: n, Matches: img, Ratio: float64(int(1000*float64(img)/float64(n)+0.5)) / 10, Regulations: regPII}, true
}
