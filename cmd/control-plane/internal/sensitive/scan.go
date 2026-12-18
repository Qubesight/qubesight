// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package sensitive

import (
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Scan engine: classifies a database column both by its name (column rules) and by its sampled values (regex / list rules,
// with validators). Values are evaluated only in memory; only match counts,
// ratios and a masked "shape" (e.g. NNNN NNNN NNNN NNNN) are persisted. This upholds the KVKK/GDPR data minimization principle.

// ColumnKind is the column's sampleability class.
type ColumnKind string

const (
	ColText   ColumnKind = "text"
	ColNumber ColumnKind = "number"
	ColDate   ColumnKind = "date"
	ColBinary ColumnKind = "binary"
	ColOther  ColumnKind = "other"
)

// KindOfType reduces the engine's data type name (varchar, number, bytea, nvarchar(max)...) to a common class.
func KindOfType(dataType string) ColumnKind {
	t := strings.ToLower(strings.TrimSpace(dataType))
	if t == "" {
		return ColOther
	}
	if IsArrayType(t) {
		// Arrays are evaluated by expanding them into their elements (Evaluate); only arrays with text elements go into value rules.
		if t == "array" {
			return ColText
		}
		if base := strings.TrimSuffix(strings.TrimPrefix(t, "_"), "[]"); KindOfType(base) == ColText {
			return ColText
		}
		return ColOther
	}
	switch {
	case t == "binary_double", t == "binary_float": // Oracle numeric types (contain "binary" but are not binary)
		return ColNumber
	case strings.Contains(t, "char"), strings.Contains(t, "text"), strings.Contains(t, "clob"):
		return ColText
	case strings.Contains(t, "binary"), strings.Contains(t, "blob"), strings.Contains(t, "bytea"), strings.Contains(t, "image"), t == "raw", t == "long raw", t == "bfile",
		strings.Contains(t, "geometry"), strings.Contains(t, "geography"):
		return ColBinary
	case strings.HasPrefix(t, "timestamp"), strings.HasPrefix(t, "date"), strings.HasPrefix(t, "time"), strings.HasPrefix(t, "interval"), t == "year":
		return ColDate
	}
	base := t
	if i := strings.IndexAny(base, "( "); i > 0 {
		base = base[:i]
	}
	switch base {
	case "int", "tinyint", "smallint", "mediumint", "bigint", "integer", "int2", "int4", "int8", "serial", "bigserial", "smallserial", "numeric", "decimal", "dec",
		"number", "float", "float4", "float8", "double", "real", "money", "smallmoney", "binary_double", "binary_float", "unsigned":
		return ColNumber
	case "json", "jsonb", "xml", "string", "name", "citext", "enum", "set":
		return ColText
	}
	return ColOther
}

// IsArrayType says whether the data type is an array: "array" in schemaless engines (elements joined with commas), "_text" / "text[]" in PostgreSQL.
func IsArrayType(dataType string) bool {
	t := strings.ToLower(strings.TrimSpace(dataType))
	return t == "array" || strings.HasPrefix(t, "_") || strings.HasSuffix(t, "[]")
}

// expandArray splits an array value into its elements: the PostgreSQL notation ({a,"b,c"}) or the comma-joined notation of schemaless engines (a,b).
func expandArray(v string) []string {
	v = strings.TrimSpace(v)
	if strings.HasPrefix(v, "{") && strings.HasSuffix(v, "}") {
		v = v[1 : len(v)-1]
		var out []string
		var cur strings.Builder
		inQ := false
		flush := func() {
			if e := strings.TrimSpace(cur.String()); e != "" && !strings.EqualFold(e, "NULL") {
				out = append(out, e)
			}
			cur.Reset()
		}
		for i := 0; i < len(v); i++ {
			switch c := v[i]; {
			case c == '\\' && inQ && i+1 < len(v):
				i++
				cur.WriteByte(v[i])
			case c == '"':
				inQ = !inQ
			case c == ',' && !inQ:
				flush()
			default:
				cur.WriteByte(c)
			}
		}
		flush()
		return out
	}
	parts := strings.Split(v, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// connStringShape: in a connection address finding the shape is fixed; so that the length and punctuation of an embedded password are not visible in the catalog.
const connStringShape = "scheme://user:***@host"

// ColumnMeta is the metadata of a scanned column.
type ColumnMeta struct {
	Name string     `json:"name"`
	Type string     `json:"type"`
	Kind ColumnKind `json:"kind"`
}

// ColumnEvidence is the reason a column was counted as sensitive.
type ColumnEvidence struct {
	RuleID      string   `json:"rule_id"`
	Rule        string   `json:"rule"`
	Label       string   `json:"label"`
	How         string   `json:"how"`     // name | value
	Weight      int      `json:"weight"`  // the evidence's contribution score (lower than the rule's weight for name-based evidence)
	Matched     string   `json:"matched"` // name-based: the matched word; value-based: the masked sample shape
	Sampled     int      `json:"sampled"` // number of non-empty values sampled
	Matches     int      `json:"matches"` // number of values that matched the rule
	Ratio       float64  `json:"ratio"`   // percent
	Regulations []string `json:"regulations"`
}

// ColumnResult is the classification of a column.
type ColumnResult struct {
	Column      string           `json:"column"`
	Type        string           `json:"type"`
	Level       string           `json:"level"`
	Score       int              `json:"score"`
	Labels      []string         `json:"labels"`
	Regulations []string         `json:"regulations"`
	Evidence    []ColumnEvidence `json:"evidence"`
}

// nameOnlyPenalty: evidence that comes only from the name is weaker than evidence verified by content.
const nameOnlyPenalty = 10

// bothBonus: if name and value evidence combine on the same column, confidence increases.
const bothBonus = 8

type compiledValueRule struct {
	rule       Rule
	re         *regexp.Regexp
	inner      *regexp.Regexp // search expression inside free text (only rules that are checksummed and have a distinctive format; see innerRuleIDs)
	set        map[string]struct{}
	hints      []string
	minRatio   int
	minMatches int
}

// Scanner is the compiled rule set; it is safe for concurrent use (read-only).
type Scanner struct {
	tableRules  []Rule
	columnRules []Rule
	valueRules  []*compiledValueRule
	// Absolute lower bound: even if the sample is small, value evidence requires at least absMin matches (except the absExcept rules). So that in samples of
	// only a few values, such as constants in logs, a single coincidental match (e.g. an 11-digit number passing the T.C. ID algorithm) does not become a finding.
	absMin    int
	absExcept map[string]bool
}

// WithAbsoluteMinMatches sets the minimum match count for value evidence independent of the sample size; except rules (those whose structure is strong on its own) are excluded.
func (s *Scanner) WithAbsoluteMinMatches(n int, except ...string) *Scanner {
	s.absMin = n
	s.absExcept = map[string]bool{}
	for _, id := range except {
		s.absExcept[id] = true
	}
	return s
}

// NewScanner separates the rules by target and compiles the value rules. Invalid rules are skipped; their reasons are returned.
func NewScanner(rules []Rule) (*Scanner, []error) {
	s := &Scanner{}
	var errs []error
	for _, r := range rules {
		switch r.EffectiveTarget() {
		case TargetTable:
			if r.EffectiveKind() == KindTokens {
				s.tableRules = append(s.tableRules, r)
			}
		case TargetColumn:
			if r.EffectiveKind() == KindTokens {
				s.columnRules = append(s.columnRules, r)
			}
		case TargetValue:
			c, err := compileValueRule(r)
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", r.ID, err))
				continue
			}
			s.valueRules = append(s.valueRules, c)
		}
	}
	return s, errs
}

// ValidateRule checks whether a rule can be saved (the regex is compiled, the list and the validator are tested).
func ValidateRule(r Rule) error {
	switch r.EffectiveTarget() {
	case TargetTable, TargetColumn, TargetValue:
	default:
		return fmt.Errorf("hedef table, column ya da value olmalı")
	}
	switch r.EffectiveKind() {
	case KindTokens, KindRegex, KindList:
	default:
		return fmt.Errorf("tür tokens, regex ya da list olmalı")
	}
	if r.EffectiveTarget() == TargetValue {
		if r.EffectiveKind() == KindTokens {
			return fmt.Errorf("değer kuralı regex ya da list olmalı")
		}
		_, err := compileValueRule(r)
		return err
	}
	if r.EffectiveKind() != KindTokens {
		return fmt.Errorf("tablo ve sütun adı kuralları sözcük listesiyle (tokens) tanımlanır")
	}
	if len(r.Tokens) == 0 && len(r.Prefixes) == 0 {
		return fmt.Errorf("en az bir sözcük ya da önek zorunlu")
	}
	return nil
}

const (
	maxPatternLen = 600
	maxListValues = 5000
	maxListValLen = 128
)

func compileValueRule(r Rule) (*compiledValueRule, error) {
	c := &compiledValueRule{rule: r, minRatio: r.MinRatio, minMatches: r.MinMatches}
	if c.minRatio <= 0 {
		c.minRatio = 20
	}
	if c.minRatio > 100 {
		return nil, fmt.Errorf("en az oran 1-100 arasında olmalı")
	}
	if c.minMatches <= 0 {
		c.minMatches = 3
	}
	if !ValidatorKnown(r.Validator) {
		return nil, fmt.Errorf("bilinmeyen doğrulayıcı %q", r.Validator)
	}
	switch r.EffectiveKind() {
	case KindRegex:
		if strings.TrimSpace(r.Pattern) == "" {
			return nil, fmt.Errorf("düzenli ifade boş")
		}
		if len(r.Pattern) > maxPatternLen {
			return nil, fmt.Errorf("düzenli ifade en çok %d karakter olabilir", maxPatternLen)
		}
		re, err := regexp.Compile(r.Pattern)
		if err != nil {
			return nil, fmt.Errorf("düzenli ifade geçersiz: %w", err)
		}
		c.re = re
	case KindList:
		if len(r.Values) == 0 {
			return nil, fmt.Errorf("değer listesi boş")
		}
		if len(r.Values) > maxListValues {
			return nil, fmt.Errorf("liste en çok %d değer içerebilir", maxListValues)
		}
		c.set = make(map[string]struct{}, len(r.Values))
		for _, v := range r.Values {
			f := foldValue(v)
			if f == "" {
				continue
			}
			if len(f) > maxListValLen {
				return nil, fmt.Errorf("liste değeri en çok %d karakter olabilir", maxListValLen)
			}
			c.set[f] = struct{}{}
		}
		if len(c.set) == 0 {
			return nil, fmt.Errorf("değer listesi boş")
		}
	default:
		return nil, fmt.Errorf("değer kuralı regex ya da list olmalı")
	}
	for _, h := range r.NameHints {
		if h = strings.ToLower(foldTR(strings.TrimSpace(h))); h != "" {
			c.hints = append(c.hints, h)
		}
	}
	c.inner = innerPattern(r)
	return c, nil
}

// foldValue reduces the value to lowercase, ASCII and single spaces for list comparison.
func foldValue(v string) string {
	return strings.Join(strings.Fields(strings.ToLower(foldTR(v))), " ")
}

func (c *compiledValueRule) match(v string) bool {
	if c.re != nil {
		if !c.re.MatchString(v) {
			return false
		}
		return Validate(c.rule.Validator, v)
	}
	f := foldValue(v)
	if f == "" {
		return false
	}
	if _, ok := c.set[f]; ok {
		return true
	}
	if c.rule.Match == "token" {
		// ALL words in the value must be in the list (at most 5 words): "Ali Yılmaz" matches, "serbest metin" (free text) does not (even if Metin is a name).
		toks := strings.FieldsFunc(f, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
		if len(toks) == 0 || len(toks) > 5 {
			return false
		}
		for _, t := range toks {
			if _, ok := c.set[t]; !ok {
				return false
			}
		}
		return true
	}
	return false
}

// nameTokens gives the words of the column name and its joined form without spaces.
func nameTokens(name string) ([]string, string) {
	toks := Tokenize(name)
	return toks, strings.Join(toks, "")
}

// nameEntryMatches: single-word entries match as a whole word (or inside the joined name if 7+ characters), multi-word entries ("card number")
// match as consecutive words (or inside the joined name).
func nameEntryMatches(entry string, toks []string, compact string) bool {
	e := strings.ToLower(foldTR(strings.TrimSpace(entry)))
	if e == "" {
		return false
	}
	if strings.HasPrefix(e, "=") { // exact name: the whole name of the column must be this word(s) ("=ad" -> "ad", "AD"; not "urun_adi")
		want := strings.Join(Tokenize(e[1:]), "")
		return want != "" && compact == want
	}
	if strings.ContainsAny(e, " _") {
		seq := strings.Fields(strings.ReplaceAll(e, "_", " "))
		for i := 0; i+len(seq) <= len(toks); i++ {
			ok := true
			for j := range seq {
				if toks[i+j] != seq[j] {
					ok = false
					break
				}
			}
			if ok {
				return true
			}
		}
		return len(seq) > 1 && strings.Contains(compact, strings.Join(seq, ""))
	}
	for _, t := range toks {
		if t == e {
			return true
		}
	}
	return len(e) >= 7 && strings.Contains(compact, e)
}

func (c *compiledValueRule) applies(toks []string, compact string) bool {
	if len(c.hints) == 0 {
		return true
	}
	for _, h := range c.hints {
		if nameEntryMatches(h, toks, compact) {
			return true
		}
	}
	return false
}

// Shape is the masked shape of a value: digit -> N, letter -> A, other characters preserved (at most 24 characters).
func Shape(v string) string {
	var b strings.Builder
	n := 0
	for _, r := range v {
		if n >= 24 {
			b.WriteRune('…')
			break
		}
		switch {
		case unicode.IsDigit(r):
			b.WriteByte('N')
		case unicode.IsLetter(r):
			b.WriteByte('A')
		case unicode.IsSpace(r):
			b.WriteByte(' ')
		default:
			b.WriteRune(r)
		}
		n++
	}
	return b.String()
}

// SampleValueCap is the greatest length (bytes) of a value taken into evaluation; long texts are truncated.
const SampleValueCap = 256

func capValue(v string) string {
	v = strings.TrimSpace(v)
	if len(v) > SampleValueCap {
		v = v[:SampleValueCap]
		for !utf8.ValidString(v) {
			v = v[:len(v)-1]
		}
	}
	return v
}

// TableEvidence classifies the table/collection name with the table rules (system objects are not counted as sensitive).
func (s *Scanner) TableEvidence(table string) Result {
	return ClassifyTyped(table, "TABLE", s.tableRules, nil)
}

// NameEvidence tests the column name with the column rules.
func (s *Scanner) NameEvidence(col ColumnMeta) []ColumnEvidence {
	toks, compact := nameTokens(col.Name)
	// address_id, customer_id: a numeric foreign key is the number of a record in another table, it is not personal data itself. If the matched word
	// does not contain "id" (national_id does) the personal/financial name rule is not applied; the health rule (patient_id) remains.
	fkRef := col.Kind == ColNumber && len(toks) > 1 && toks[len(toks)-1] == "id"
	// email_verified, email_enabled (boolean), phone_model, address_type, password_length: the column holds not the data named in its name itself but a
	// flag / number / type information about it. The name rule of the identifier types is not applied (the health, special-category and demographic rules remain).
	attrOnly := isFlagType(col.Type) || (len(toks) > 1 && attributeSuffix[toks[len(toks)-1]])
	var out []ColumnEvidence
	for _, r := range s.columnRules {
		matched := ""
		for _, e := range r.Tokens {
			if nameEntryMatches(e, toks, compact) {
				matched = e
				break
			}
		}
		if matched == "" {
			for _, p := range r.Prefixes {
				p = strings.ToLower(foldTR(p))
				for _, t := range toks {
					if strings.HasPrefix(t, p) {
						matched = t
						break
					}
				}
				if matched != "" {
					break
				}
			}
		}
		if matched == "" {
			continue
		}
		if attrOnly && identifierRules[r.ID] {
			continue
		}
		if fkRef && r.Label != LabelPHI && !strings.Contains(" "+strings.ReplaceAll(strings.ToLower(matched), "_", " ")+" ", " id ") {
			continue
		}
		w := r.Weight - nameOnlyPenalty
		if w < 1 {
			w = 1
		}
		out = append(out, ColumnEvidence{RuleID: r.ID, Rule: r.Name, Label: r.Label, How: "name", Weight: w, Matched: matched, Regulations: r.Regulations})
	}
	return out
}

// MatchFlags returns whether the first value rule matches each sample value (for the rule testing tool).
func (s *Scanner) MatchFlags(values []string) []bool {
	out := make([]bool, len(values))
	if len(s.valueRules) == 0 {
		return out
	}
	for i, v := range values {
		if v = capValue(v); v != "" {
			out[i] = s.valueRules[0].match(v)
		}
	}
	return out
}

// NeedsSampling says whether the column is suitable for a value scan (text and numeric columns).
func (s *Scanner) NeedsSampling(col ColumnMeta) bool {
	switch col.Kind {
	case ColDate:
		return true // birth date distribution (birthDateEvidence)
	case ColBinary:
		return s.hasNameRule(col, "col_photo") // person photo signature (imageEvidence)
	}
	if col.Kind != ColText && col.Kind != ColNumber {
		return false
	}
	if needsConsistencySample(s.NameEvidence(col)) {
		return true // consistency between name and data (scan_consistency.go)
	}
	if len(s.valueRules) == 0 {
		return false
	}
	toks, compact := nameTokens(col.Name)
	for _, c := range s.valueRules {
		if c.applies(toks, compact) {
			return true
		}
	}
	return false
}

// Evaluate classifies the column by its name and sample values. If samples is empty only name evidence is used.
func (s *Scanner) Evaluate(col ColumnMeta, samples []string) ColumnResult {
	res := ColumnResult{Column: col.Name, Type: col.Type, Level: LevelNone, Labels: []string{}, Regulations: []string{}, Evidence: []ColumnEvidence{}}
	res.Evidence = append(res.Evidence, s.NameEvidence(col)...)

	if col.Kind == ColText || col.Kind == ColNumber {
		var vals []string
		isArr := IsArrayType(col.Type)
		for _, v := range samples {
			if isArr {
				for _, el := range expandArray(v) {
					if el = capValue(el); el != "" {
						vals = append(vals, el)
					}
				}
				continue
			}
			if v = capValue(v); v != "" {
				vals = append(vals, v)
			}
		}
		if len(vals) > 0 {
			toks, compact := nameTokens(col.Name)
			for _, c := range s.valueRules {
				if !c.applies(toks, compact) {
					continue
				}
				matches, shape := 0, ""
				distinctM := map[string]struct{}{}
				for _, v := range vals {
					if c.match(v) {
						if len(distinctM) < 2 {
							distinctM[v] = struct{}{}
						}
						if matches == 0 {
							shape = Shape(v)
							if c.rule.ID == "val_conn_string" {
								shape = connStringShape
							}
						}
						matches++
					}
				}
				need := c.minMatches
				if need > len(vals) {
					need = len(vals)
				}
				if s.absMin > need && !s.absExcept[c.rule.ID] {
					need = s.absMin
				}
				ratio := 100 * float64(matches) / float64(len(vals))
				if matches == 0 || matches < need || ratio < float64(c.minRatio) {
					continue
				}
				if matches >= 3 && len(distinctM) == 1 && c.rule.Label != LabelCRED {
					// repetition of a single value (a test/sample value like 4111111111111111): not evidence of personal data. A secret key/password
					// is secret even if repeated; those rules are excluded.
					continue
				}
				res.Evidence = append(res.Evidence, ColumnEvidence{RuleID: c.rule.ID, Rule: c.rule.Name, Label: c.rule.Label, How: "value", Weight: c.rule.Weight,
					Matched: shape, Sampled: len(vals), Matches: matches, Ratio: float64(int(ratio*10+0.5)) / 10, Regulations: c.rule.Regulations})
			}
			res.Evidence = applyConsistency(col.Name, res.Evidence, vals)
		}
	}
	switch col.Kind {
	case ColText:
		res.Evidence = append(res.Evidence, s.freeTextEvidence(res.Evidence, samples)...)
	case ColDate:
		if ev, ok := birthDateEvidence(samples, time.Now()); ok {
			res.Evidence = append(res.Evidence, ev)
		}
	case ColBinary:
		if ev, ok := imageEvidence(samples); ok && s.hasNameRule(col, "col_photo") {
			res.Evidence = append(res.Evidence, ev)
		}
	}
	finalize(&res)
	return res
}

// finalize computes the score, level, labels and regulations from the evidence (common to Evaluate and context evidence added later).
func finalize(res *ColumnResult) {
	res.Level, res.Score, res.Labels, res.Regulations = LevelNone, 0, []string{}, []string{}
	if len(res.Evidence) == 0 {
		return
	}
	labelSet := map[string]bool{}
	regSet := map[string]bool{}
	maxW, hasName, hasValue := 0, false, false
	for _, e := range res.Evidence {
		labelSet[e.Label] = true
		for _, g := range e.Regulations {
			regSet[g] = true
		}
		if e.Weight > maxW {
			maxW = e.Weight
		}
		hasName = hasName || e.How == "name"
		hasValue = hasValue || e.How == "value"
	}
	score := maxW + 5*(len(labelSet)-1)
	if hasName && hasValue {
		score += bothBonus
	}
	if score > 100 {
		score = 100
	}
	res.Score = score
	res.Level = levelFor(score)
	for l := range labelSet {
		res.Labels = append(res.Labels, l)
	}
	for g := range regSet {
		res.Regulations = append(res.Regulations, g)
	}
	sort.Strings(res.Labels)
	sort.Strings(res.Regulations)
	sort.SliceStable(res.Evidence, func(i, j int) bool { return res.Evidence[i].Weight > res.Evidence[j].Weight })
}

// MergeLevel returns the more sensitive of the two levels.
func MergeLevel(a, b string) string {
	if LevelRank(b) > LevelRank(a) {
		return b
	}
	return a
}

// LevelForScore converts the score to a level (the same thresholds as table/column classification).
func LevelForScore(score int) string { return levelFor(score) }

// attributeSuffix: if the last word of the column name is one of these, the column holds a property of the data named by the earlier words, not the data itself.
var attributeSuffix = map[string]bool{
	"enabled": true, "verified": true, "confirmed": true, "validated": true, "flag": true, "count": true, "cnt": true, "model": true, "brand": true,
	"type": true, "format": true, "length": true, "len": true, "status": true, "consent": true, "allowed": true, "required": true, "visible": true,
	"onay": true, "sayisi": true, "turu": true, "tipi": true, "durumu": true,
}

// identifierRules: name rules for types whose value identifies a person/account or is secret; not applied to flag/property columns.
var identifierRules = map[string]bool{
	"col_card": true, "col_national_id": true, "col_tax_id": true, "col_bank_account": true, "col_credential": true, "col_token_hash": true,
	"col_email": true, "col_phone": true, "col_person_name": true, "col_birth": true, "col_ip": true, "col_plate": true, "col_address": true, "col_username": true,
}

// isFlagType: a yes/no type (PostgreSQL boolean, MySQL/SQL Server bit(1)/bit); it cannot hold a card, e-mail or ID number.
func isFlagType(dataType string) bool {
	switch strings.ToLower(strings.TrimSpace(dataType)) {
	case "bool", "boolean", "bit", "bit(1)":
		return true
	}
	return false
}
