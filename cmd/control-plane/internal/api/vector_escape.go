// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/qubesight/control-plane/internal/db"
)

// The texts of system policies (ignore / system alert / parsing rule) are EMBEDDED in the Vector configuration: into a VRL double-quoted string literal ("..."), a VRL regular expression literal (r'...')
// and field paths. These texts are user input (the quick policy wizard also turns the raw text of a real log into an EXACT: rule): if embedded without escaping, a quote can leave the literal and turn into
// VRL statements (event forgery, a condition that drops every event, syntax that stops the configuration from loading); a newline can break the indentation of the YAML block scalar ("source: |") and inject a
// new key/component into the configuration. The helpers below turn each text into a SINGLE-LINE literal escaped for its context; the policy record is also validated.

// noControlChars verifies that the value contains no control characters (newline included).
func noControlChars(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f || r == 0x85 || r == 0x2028 || r == 0x2029 {
			return false
		}
	}
	return true
}

// yamlBreakRune: characters that can end a block scalar because YAML 1.1 parsers (libyaml) count them as line breaks: NEL, LS, PS and the other C1 control
// characters. Since the configuration is embedded in "source: |" blocks, if these were written unescaped the block would end early, the VRL would be cut and the file could not be loaded
// (SEC-05 #8).
func yamlBreakRune(r rune) bool {
	return (r >= 0x80 && r <= 0x9f) || r == 0x2028 || r == 0x2029
}

// vectorSecretRef: the Vector configuration loader counts the "SECRET[backend.key]" pattern in the file text as a secret value reference (like an environment variable, BEFORE VRL); if the backend
// is not defined the configuration does not load at all. This sequence must not remain contiguous in any embedded text.
const vectorSecretRef = "SECRET["

// vrlText produces the CONTENT of a VRL double-quoted string literal: "\" and '"' are escaped, newline/tab are turned into escape sequences, other control characters become a space (NUL is dropped) and
// since the Vector configuration loader counts the "$name" / "${name}" pattern as an environment variable, "$" becomes "$$" ("$$" becomes a real "$" after loading).
// In VRL double-quoted strings "{{ name }}" is a template (an undefined variable stops the configuration from loading, an unclosed "{{" swallows the rest of the text): every "{" becomes "\{" ("\}" is
// invalid in VRL, a lone "}" is already plain text). There is no escape for "SECRET[" in VRL text: the text is split there into the concatenation of two literals ("...SECRET" + "[..."), so when the output is
// written inside quotes it is a string EXPRESSION ("+" binds before "==", so it gives the same value in a comparison too).
func vrlText(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\\':
			b.WriteString(`\\`)
		case r == '"':
			b.WriteString(`\"`)
		case r == '{':
			b.WriteString(`\{`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r == 0:
			// NUL is dropped
		case r < 0x20 || r == 0x7f || yamlBreakRune(r):
			b.WriteByte(' ')
		case r == '$':
			b.WriteString("$$")
		default:
			b.WriteRune(r)
		}
	}
	return strings.ReplaceAll(b.String(), vectorSecretRef, `SECRET" + "[`)
}

// vrlRegex produces the CONTENT of a VRL regular expression literal (r'...'). The literal's boundary is a single quote: every "'", escaped or not, is turned into "\x27" (it matches the same character),
// control characters are turned into \n \r \t \xNN escapes, other "\" + character pairs are kept as they are (the second character of an escape pair cannot close the literal) and "$" becomes "$$" for the
// reason above. The caller must verify that the pattern is a valid RE2 expression (it cannot end with a lone "\").
// In a raw literal (there is no {{ }} template) the sequence "SECRET[" is made "SECRE\x54[": in a contiguous "SECRET[" the "T" cannot be part of an escape pair, so it is a plain "T", and "\x54" matches the same character both outside and
// inside a character class (the meaning does not change, the loader sees no secret value reference).
func vrlRegex(pattern string) string {
	rs := []rune(pattern)
	var b strings.Builder
	esc := func(r rune) {
		switch r {
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r > 0xff {
				fmt.Fprintf(&b, `\x{%x}`, r) // Rust regex and RE2 match the same character
			} else {
				fmt.Fprintf(&b, `\x%02x`, r)
			}
		}
	}
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		switch {
		case r == '\\':
			if i+1 >= len(rs) {
				continue // a lone "\" at the end (an invalid expression; validation already rejects it): it must not close the literal
			}
			i++
			n := rs[i]
			switch {
			case n == '\'':
				b.WriteString(`\x27`)
			case n == '$':
				b.WriteString(`\$$`)
			case n < 0x20 || n == 0x7f || yamlBreakRune(n):
				esc(n)
			default:
				b.WriteRune('\\')
				b.WriteRune(n)
			}
		case r == '\'':
			b.WriteString(`\x27`)
		case r == '$':
			b.WriteString("$$")
		case r < 0x20 || r == 0x7f || yamlBreakRune(r):
			if r == 0 {
				continue
			}
			esc(r)
		default:
			b.WriteRune(r)
		}
	}
	return strings.ReplaceAll(b.String(), vectorSecretRef, `SECRE\x54[`)
}

var vrlIdentRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// regexPolicyTypes: policy types whose pattern text goes into the Vector configuration (DB_ALERT patterns are a JSON condition, they do not go into Vector).
var regexPolicyTypes = map[string]bool{"IGNORE": true, "SYSTEM_ALERT": true, "SYSTEM_INFO": true, "PARSER_RULE": true}

const (
	policyNameMax     = 256
	policyPatternMax  = 64 << 10
	policyRegexMax    = 8 << 10
	policyMappingsMax = 64
)

// validateSystemPolicy verifies that the texts that will go into the Vector configuration are safe and valid in the policy record (escaping is the second line of defence). The error message is shown to the user.
func validateSystemPolicy(p db.SystemPolicy) error {
	if len(p.Name) > policyNameMax {
		return fmt.Errorf("politika adı en çok %d bayt olabilir", policyNameMax)
	}
	if !noControlChars(p.Name) {
		return fmt.Errorf("politika adı satır sonu ya da denetim karakteri içeremez")
	}
	if strings.ContainsRune(p.RegexPattern, 0) {
		return fmt.Errorf("desen NUL karakteri içeremez")
	}
	// The exact-match text would be written into the VRL text as a space (line separators cannot be escaped), so it would match no line: instead of a silently useless
	// rule it is rejected explicitly. In regular expressions these characters are escaped as \x{...} and the meaning is kept.
	if strings.HasPrefix(p.RegexPattern, "EXACT:") && p.PolicyType != "PARSER_RULE" && strings.IndexFunc(p.RegexPattern, yamlBreakRune) >= 0 {
		return fmt.Errorf("birebir eşleşme metni satır ayırıcı karakter (U+2028, U+2029, U+0085) içeremez; bunun yerine düzenli ifade kullanın")
	}
	// When an "EXACT:" record is added the matching lines are deleted retroactively from the queue and the activity table; an empty text would select all lines with an empty payload.
	if strings.HasPrefix(p.RegexPattern, "EXACT:") && strings.TrimSpace(strings.TrimPrefix(p.RegexPattern, "EXACT:")) == "" {
		return fmt.Errorf("birebir eşleşme metni boş olamaz")
	}
	if !regexPolicyTypes[p.PolicyType] {
		return nil
	}
	if strings.TrimSpace(p.RegexPattern) == "" {
		return fmt.Errorf("desen boş olamaz")
	}
	if len(p.RegexPattern) > policyPatternMax {
		return fmt.Errorf("desen çok uzun")
	}
	// A PARSER_RULE pattern is always a regular expression (the "EXACT:" prefix means exact match only in ignore/alert rules): the compile check
	// is not skipped for it, otherwise an invalid expression would bring down the VRL compilation and the whole configuration (SEC-05 #8).
	if p.PolicyType == "PARSER_RULE" || !strings.HasPrefix(p.RegexPattern, "EXACT:") {
		if len(p.RegexPattern) > policyRegexMax {
			return fmt.Errorf("düzenli ifade en çok %d bayt olabilir", policyRegexMax)
		}
		re, err := regexp.Compile(p.RegexPattern)
		if err != nil {
			return fmt.Errorf("geçersiz düzenli ifade: %v", err)
		}
		// An ignore rule drops matching logs in Vector and deletes them retroactively from the queue; an alert/info rule reclassifies every matching log.
		// A pattern that matches everything (".*", "x|", `\S`) would ignore the whole live stream.
		if p.PolicyType != "PARSER_RULE" && regexMatchesEverything(re) {
			return fmt.Errorf("desen her kaydı eşliyor (boş metni ya da tek bir harfi, rakamı ve işareti birlikte eşleyen desen kabul edilmez); daha belirgin bir desen yazın")
		}
	}
	if p.PolicyType == "PARSER_RULE" {
		if _, dropped, err := sanitizeFieldMappings(p.FieldMappings); err != nil {
			return err
		} else if err := validateKVOptions(p.FieldMappings); err != nil {
			return err
		} else if len(dropped) > 0 {
			return fmt.Errorf("alan eşlemesi anahtarları ve değerleri yalnızca harf, rakam ve alt çizgi içeren tanımlayıcı olabilir (geçersiz: %s)", strings.Join(dropped, ", "))
		}
	}
	return nil
}

// matchEverythingProbes: single-character texts unlike each other; if a pattern matches all of them at once it in practice matches every log line.
var matchEverythingProbes = []string{"a", "Z", "0", "#", "{"}

// regexMatchesEverything says whether the pattern matches the empty text or all of the distinct single-character samples (such as ".*", "^", "a?", ".", `\S`).
func regexMatchesEverything(re *regexp.Regexp) bool {
	if re.MatchString("") {
		return true
	}
	for _, probe := range matchEverythingProbes {
		if !re.MatchString(probe) {
			return false
		}
	}
	return true
}

// sanitizeFieldMappings validates the field mapping of a parsing rule (log field -> system field): since the key and value are written bare into a VRL path they must be identifiers. It returns the valid
// mappings and the dropped keys; it returns an error if the JSON is not an object. Empty and "{}" values mean no mapping.
func sanitizeFieldMappings(raw string) (ok map[string]string, dropped []string, err error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "{}" {
		return nil, nil, nil
	}
	var m map[string]string
	if e := json.Unmarshal([]byte(raw), &m); e != nil {
		return nil, nil, fmt.Errorf("alan eşlemesi {\"log_alanı\":\"sistem_alanı\"} biçiminde bir JSON nesnesi olmalı")
	}
	if len(m) > policyMappingsMax {
		return nil, nil, fmt.Errorf("alan eşlemesi en çok %d girdi içerebilir", policyMappingsMax)
	}
	ok = map[string]string{}
	for k, v := range m {
		if vrlIdentRe.MatchString(k) && vrlIdentRe.MatchString(v) {
			ok[k] = v
		} else {
			dropped = append(dropped, k)
		}
	}
	return ok, dropped, nil
}

// Key=value parsing rule (New rule wizard): the (?P<kv_payload>...) group in the pattern is split in Vector with parse_key_value. The delimiters are chosen by name from a FIXED list and
// with reserved keys in the field mapping (mapping values must be identifiers; the delimiter text is not embedded freely in the configuration).
const (
	kvFieldKey = "__kv_field"
	kvValueKey = "__kv_value"
)

var kvFieldDelims = map[string]string{"space": " ", "pipe": "|", "comma": ",", "semicolon": ";", "tab": "\t", "amp": "&"}
var kvValueDelims = map[string]string{"eq": "=", "colon": ":"}

// kvPayloadGroupRe finds the capture group named kv_payload in the pattern.
var kvPayloadGroupRe = regexp.MustCompile(`\(\?P?<kv_payload>`)

type parserKV struct {
	Enabled  bool
	Field    string // the real delimiter character (written into the configuration escaped with vrlText)
	Value    string
	Mappings map[string]string // mapping with the reserved keys removed
}

// parserKVOptions resolves the key=value options of a parsing rule: reserved keys are removed from the mapping, the default delimiters are space and "=".
func parserKVOptions(pattern string, mappings map[string]string) parserKV {
	out := parserKV{Field: " ", Value: "=", Mappings: map[string]string{}}
	for k, v := range mappings {
		switch k {
		case kvFieldKey:
			if d, ok := kvFieldDelims[v]; ok {
				out.Field = d
			}
		case kvValueKey:
			if d, ok := kvValueDelims[v]; ok {
				out.Value = d
			}
		default:
			out.Mappings[k] = v
		}
	}
	out.Enabled = kvPayloadGroupRe.MatchString(pattern)
	return out
}

// validateKVOptions verifies that the reserved delimiter keys carry a known value.
func validateKVOptions(raw string) error {
	m, _, err := sanitizeFieldMappings(raw)
	if err != nil || m == nil {
		return err
	}
	if v, ok := m[kvFieldKey]; ok {
		if _, known := kvFieldDelims[v]; !known {
			return fmt.Errorf("bilinmeyen alan ayracı %q (space, pipe, comma, semicolon, tab, amp)", v)
		}
	}
	if v, ok := m[kvValueKey]; ok {
		if _, known := kvValueDelims[v]; !known {
			return fmt.Errorf("bilinmeyen anahtar/değer ayracı %q (eq, colon)", v)
		}
	}
	return nil
}
