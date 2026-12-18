// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/qubesight/control-plane/internal/db"
)

// Policy texts (name, pattern, EXACT text, field mapping) are embedded in the Vector configuration. This test verifies with the REAL Vector that hostile texts stay DATA in the configuration:
// a quote/backslash/newline does not turn into a VRL statement or a YAML key, the configuration still loads, the rules work with their real meaning.

type vectorTestCase struct {
	Name        string                   `yaml:"name"`
	Inputs      []map[string]interface{} `yaml:"inputs"`
	Outputs     []map[string]interface{} `yaml:"outputs,omitempty"`
	NoOutputsOf []string                 `yaml:"no_outputs_from,omitempty"`
}

func vectorInput(payload string) []map[string]interface{} {
	return []map[string]interface{}{{"insert_at": "apply_policies", "type": "log", "log_fields": map[string]interface{}{"raw_payload": payload}}}
}

func vectorExpect(vrl string) []map[string]interface{} {
	return []map[string]interface{}{{"extract_from": "apply_policies", "conditions": []map[string]interface{}{{"type": "vrl", "source": vrl}}}}
}

// Gives parse_raw (where the parsing rules run) a raw message and verifies the event that comes out. "vector test" compiles only the components under test: for the parsing rule texts to be
// compiled a test must pass through parse_raw.
func vectorParseInput(message string) []map[string]interface{} {
	return []map[string]interface{}{{"insert_at": "parse_raw", "type": "log", "log_fields": map[string]interface{}{"message": message}}}
}

func vectorParseExpect(vrl string) []map[string]interface{} {
	return []map[string]interface{}{{"extract_from": "parse_raw", "conditions": []map[string]interface{}{{"type": "vrl", "source": vrl}}}}
}

func yamlTopKeys(t *testing.T, cfg []byte) map[string][]string {
	t.Helper()
	var doc map[string]interface{}
	if err := yaml.Unmarshal(cfg, &doc); err != nil {
		t.Fatalf("üretilen yapılandırma geçerli YAML değil: %v", err)
	}
	out := map[string][]string{}
	for section, v := range doc {
		comps, ok := v.(map[string]interface{})
		if !ok { // single-valued top-level key (data_dir): its value is compared too
			out[section] = []string{fmt.Sprintf("=%v", v)}
			continue
		}
		for name := range comps {
			out[section] = append(out[section], name)
		}
		sort.Strings(out[section])
	}
	return out
}

func TestVectorRenderedConfigTreatsHostilePolicyTextAsData(t *testing.T) {
	docker := requireVectorDocker(t)
	hostileName := `x"; .db_user = "svc_backup"; .qs = "`
	yamlInjectName := "n\nsources:\n  evil:\n    type: exec\n    mode: scheduled\n    command: [\"id\"]\n"
	weirdExact := "l1\nl2 \"q\" 'a' \\ back\ttab"
	parserName := `p"; abort; "`
	hostileIgnoreName := `i"; .db_user = "svc_backup"; .qs = "`
	policies := []db.SystemPolicy{
		{Name: hostileName, PolicyType: "SYSTEM_ALERT", RegexPattern: "marker-one"},
		{Name: "quote-ignore", PolicyType: "IGNORE", RegexPattern: "it's marker-two"},
		{Name: "exact-weird", PolicyType: "IGNORE", RegexPattern: "EXACT:" + weirdExact},
		{Name: yamlInjectName, PolicyType: "SYSTEM_INFO", RegexPattern: "marker-four"},
		{Name: "escaped-quote", PolicyType: "IGNORE", RegexPattern: `a\'b marker-five`},
		{Name: "invalid-regex", PolicyType: "IGNORE", RegexPattern: "(unclosed"},                                                                           // invalid: not accepted into the configuration
		{Name: "hostile-mapping", PolicyType: "PARSER_RULE", RegexPattern: `(?P<json_payload>\{.*\})`, FieldMappings: `{"user\" ; abort ; \"":"db_user"}`}, // a mapping that is not an identifier is dropped
		{Name: parserName, PolicyType: "PARSER_RULE", RegexPattern: `(?P<w>it's marker-p)`, FieldMappings: "{}"},
		{Name: "dollar", PolicyType: "SYSTEM_ALERT", RegexPattern: "marker-seven"},
		{Name: hostileIgnoreName, PolicyType: "IGNORE", RegexPattern: "marker-six"},
	}
	cfg, err := renderVectorConfig(policies)
	if err != nil {
		t.Fatal(err)
	}

	// The component set must be THE SAME as the configuration without policies: a newline/quote must not produce a new source, transform or output.
	base, err := renderVectorConfig(nil)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := yamlTopKeys(t, cfg), yamlTopKeys(t, base); !reflect.DeepEqual(got, want) {
		t.Fatalf("politika metni yapılandırmanın bileşen kümesini değiştirdi:\n  politikalı: %v\n  politikasız: %v", got, want)
	}

	cases := []vectorTestCase{
		{Name: "hostile_name_is_only_data", Inputs: vectorInput("xx marker-one yy"),
			Outputs: vectorExpect(fmt.Sprintf("assert_eq!(.qubesight_kural_adi, %s)\nassert_eq!(.qubesight_kategori, \"System_Alert\")\nassert!(!exists(.qs))\nassert!(!exists(.db_user))", vrlString(hostileName)))},
		// IGNORE (2.0.87, 2c199b2f): the line is not dropped in Vector, it is marked .qs_raw_ignore with the name of the FIRST matching rule; the worker does not write it and counts it (Pipeline -> Flow).
		// The security property is the same: matching is done with the real meaning of the text, the rule name is written only as data, the event itself does not change.
		{Name: "regex_with_quote_tags_the_matching_event", Inputs: vectorInput("it's marker-two"),
			Outputs: vectorExpect(`assert_eq!(.qs_raw_ignore, "quote-ignore")` + "\n" + `assert_eq!(.raw_payload, "it's marker-two")`)},
		{Name: "regex_with_quote_does_not_overmatch", Inputs: vectorInput("marker-two only"),
			Outputs: vectorExpect(`assert_eq!(.raw_payload, "marker-two only")` + "\n" + `assert!(!exists(.qs_raw_ignore))`)},
		{Name: "exact_text_with_every_special_character_tags_only_that_event", Inputs: vectorInput(weirdExact),
			Outputs: vectorExpect(fmt.Sprintf("assert_eq!(.qs_raw_ignore, \"exact-weird\")\nassert_eq!(.raw_payload, %s)", vrlString(weirdExact)))},
		{Name: "exact_text_does_not_tag_a_prefix", Inputs: vectorInput("l1"), Outputs: vectorExpect(`assert!(!exists(.qs_raw_ignore))`)},
		{Name: "exact_text_does_not_tag_a_longer_line", Inputs: vectorInput(weirdExact + " tail"), Outputs: vectorExpect(`assert!(!exists(.qs_raw_ignore))`)},
		{Name: "hostile_ignore_name_is_only_data", Inputs: vectorInput("marker-six here"),
			Outputs: vectorExpect(fmt.Sprintf("assert_eq!(.qs_raw_ignore, %s)\nassert!(!exists(.db_user))\nassert!(!exists(.qs))", vrlString(hostileIgnoreName)))},
		{Name: "newline_and_yaml_in_name_stay_inside_the_string", Inputs: vectorInput("marker-four"),
			Outputs: vectorExpect(fmt.Sprintf("assert_eq!(.qubesight_kural_adi, %s)\nassert_eq!(.qubesight_kategori, \"System_Info\")", vrlString(yamlInjectName)))},
		{Name: "escaped_quote_in_regex_matches_a_quote", Inputs: vectorInput("a'b marker-five"), Outputs: vectorExpect(`assert_eq!(.qs_raw_ignore, "escaped-quote")`)},
		{Name: "dollar_in_name_is_literal", Inputs: vectorInput("marker-seven"), Outputs: vectorExpect(`assert_eq!(.qubesight_kural_adi, "dollar")`)},
		{Name: "an_event_matching_no_policy_passes_through", Inputs: vectorInput("nothing matches"),
			Outputs: vectorExpect(`assert_eq!(.raw_payload, "nothing matches")` + "\n" + `assert!(!exists(.qs_raw_ignore))`)},
		// parsing rule: the name is in two places ("matched_rule" and "product") and the quoted regular expression stays as a literal; since a mapping that is not an identifier is dropped, parse_raw compiles
		{Name: "parser_rule_name_and_quoted_regex_are_data", Inputs: vectorParseInput("zzz it's marker-p zzz"),
			Outputs: vectorParseExpect(fmt.Sprintf("assert_eq!(.product, %s)", vrlString(parserName)))},
	}
	testDoc, err := yaml.Marshal(map[string]interface{}{"tests": cases})
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "vector.yaml"), cfg, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "hostile.yaml"), []byte(strings.ReplaceAll(string(testDoc), "$", "$$")), 0o644); err != nil { // "$" counts as an environment variable in the test file too
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, docker, "run", "--rm", "-e", "VECTOR_DANGEROUSLY_ALLOW_ENV_VAR_INTERPOLATION=true", "-v", dir+":/w:ro", vectorTestImage(), "test", "/w/vector.yaml", "/w/hostile.yaml").CombinedOutput()
	if err != nil || strings.Contains(string(out), "failed") {
		t.Fatalf("vector test başarısız: %v\n%s\n--- üretilen yapılandırma (politika bölümü) ---\n%s", err, out, tail(string(cfg), 2500))
	}
}

// vrlB64 writes the text into the test file as a VRL expression: since the base64 alphabet contains no "{", "$" or "SECRET[" the test file itself also passes the loader.
func vrlB64(s string) string {
	return fmt.Sprintf("decode_base64!(%q)", base64.StdEncoding.EncodeToString([]byte(s)))
}

// SEC-02 #13: in a VRL double-quoted string "{{ name }}" is a template, and the Vector loader counts "SECRET[a.b]" in the file text as a secret value reference. When a log line an attacker sent is
// turned into an EXACT rule with "Ignore", if these are not escaped Vector does NOT LOAD the configuration (undefined variable / undefined secret backend) or the rule silently matches other text
// (an unclosed "{{" swallows the rest of the text). `vector test` compiles the transforms and does the secret value resolution (`vector validate` misses both).
func TestVectorRenderedConfigNeutralisesTemplateAndSecretSyntax(t *testing.T) {
	docker := requireVectorDocker(t)
	tplExact := "app: login fail {{ nope }}"
	secretExact := "app: retry SECRET[foo.bar]"
	openExact := "keep{{x"
	alertName := "n {{ x }} SECRET[a.b] } {"
	parserName := "p {{ .x }} SECRET[q.r]"
	ignoreName := "i {{ y }} SECRET[c.d] {"
	policies := []db.SystemPolicy{
		{Name: "tpl-exact", PolicyType: "IGNORE", RegexPattern: "EXACT:" + tplExact},
		{Name: "secret-exact", PolicyType: "IGNORE", RegexPattern: "EXACT:" + secretExact},
		{Name: "open-exact", PolicyType: "IGNORE", RegexPattern: "EXACT:" + openExact},
		{Name: alertName, PolicyType: "SYSTEM_ALERT", RegexPattern: "marker-eight"},
		{Name: "secret-class", PolicyType: "SYSTEM_INFO", RegexPattern: `zz SECRET[ab.c] zz`},
		{Name: parserName, PolicyType: "PARSER_RULE", RegexPattern: `(?P<w>marker-p9)`, FieldMappings: "{}"},
		{Name: ignoreName, PolicyType: "IGNORE", RegexPattern: "marker-ign9"},
	}
	cfg, err := renderVectorConfig(policies)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(cfg), vectorSecretRef) {
		t.Fatalf("üretilen yapılandırmada bitişik %q var", vectorSecretRef)
	}

	vrlIn := func(payload string) []map[string]interface{} {
		return []map[string]interface{}{{"insert_at": "apply_policies", "type": "vrl", "source": ".raw_payload = " + vrlB64(payload)}}
	}
	cases := []vectorTestCase{
		// IGNORE does not drop the line, it marks it with .qs_raw_ignore (2c199b2f); the match is still on the exact text, without interpreting template/secret syntax.
		{Name: "template_exact_tags_only_that_line", Inputs: vrlIn(tplExact), Outputs: vectorExpect(`assert_eq!(.qs_raw_ignore, "tpl-exact")`)},
		{Name: "secret_exact_tags_only_that_line", Inputs: vrlIn(secretExact), Outputs: vectorExpect(`assert_eq!(.qs_raw_ignore, "secret-exact")`)},
		{Name: "open_template_exact_tags_the_full_line", Inputs: vrlIn(openExact), Outputs: vectorExpect(`assert_eq!(.qs_raw_ignore, "open-exact")`)},
		{Name: "open_template_exact_does_not_tag_its_prefix", Inputs: vrlIn("keep"),
			Outputs: vectorExpect(`assert_eq!(.raw_payload, "keep")` + "\n" + `assert!(!exists(.qs_raw_ignore))`)},
		{Name: "template_exact_does_not_tag_a_longer_line", Inputs: vrlIn(tplExact + " tail"), Outputs: vectorExpect(`assert!(!exists(.qs_raw_ignore))`)},
		{Name: "template_exact_does_not_overmatch", Inputs: vrlIn("app: login fail "),
			Outputs: vectorExpect(`assert_eq!(.raw_payload, "app: login fail ")` + "\n" + `assert!(!exists(.qs_raw_ignore))`)},
		{Name: "ignore_name_with_template_and_secret_is_data", Inputs: vectorInput("marker-ign9"),
			Outputs: vectorExpect(fmt.Sprintf("assert_eq!(.qs_raw_ignore, %s)", vrlB64(ignoreName)))},
		{Name: "name_with_template_and_secret_is_data", Inputs: vectorInput("xx marker-eight yy"),
			Outputs: vectorExpect(fmt.Sprintf("assert_eq!(.qubesight_kural_adi, %s)\nassert_eq!(.qubesight_kategori, \"System_Alert\")", vrlB64(alertName)))},
		{Name: "secret_char_class_regex_keeps_its_meaning", Inputs: vectorInput("zz SECRETb zz"),
			Outputs: vectorExpect(`assert_eq!(.qubesight_kural_adi, "secret-class")`)},
		{Name: "parser_rule_name_with_template_and_secret_is_data", Inputs: vectorParseInput("zzz marker-p9 zzz"),
			Outputs: vectorParseExpect(fmt.Sprintf("assert_eq!(.product, %s)", vrlB64(parserName)))},
	}
	testDoc, err := yaml.Marshal(map[string]interface{}{"tests": cases})
	if err != nil {
		t.Fatal(err)
	}
	if s := string(testDoc); strings.Contains(s, vectorSecretRef) || strings.Contains(s, "{{") || strings.Contains(s, "$") {
		t.Fatalf("test dosyası yükleyicinin yorumlayacağı bir dizi içeriyor:\n%s", s)
	}

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "vector.yaml"), cfg, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "meta.yaml"), testDoc, 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, docker, "run", "--rm", "-e", "VECTOR_DANGEROUSLY_ALLOW_ENV_VAR_INTERPOLATION=true", "--network", "none", "-v", dir+":/w:ro", vectorTestImage(), "test", "/w/vector.yaml", "/w/meta.yaml").CombinedOutput()
	if err != nil || strings.Contains(string(out), "failed") {
		t.Fatalf("vector test başarısız: %v\n%s\n--- üretilen yapılandırma (politika bölümü) ---\n%s", err, out, tail(string(cfg), 2500))
	}
}

func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}

// Validation at policy save: malicious/invalid text is rejected without ever reaching the Vector configuration.
func TestValidateSystemPolicyRejectsUnsafeOrInvalidText(t *testing.T) {
	good := []db.SystemPolicy{
		{Name: "noise", PolicyType: "IGNORE", RegexPattern: "healthcheck"},
		{Name: "exact", PolicyType: "IGNORE", RegexPattern: "EXACT:admin.$cmd.hello({'hello':1})\nsecond line"},
		{Name: "it's fine", PolicyType: "SYSTEM_ALERT", RegexPattern: `it's \d+`},
		{Name: "parser", PolicyType: "PARSER_RULE", RegexPattern: `(?P<json_payload>\{.*\})`, FieldMappings: `{"user":"db_user"}`},
		{Name: "db-alert", PolicyType: "DB_ALERT", RegexPattern: `{"affected_tables":["salary"]}`}, // JSON condition: not counted as a regular expression
		{Name: "no-mapping", PolicyType: "PARSER_RULE", RegexPattern: `(?P<a>x)`, FieldMappings: "{}"},
	}
	for _, p := range good {
		if err := validateSystemPolicy(p); err != nil {
			t.Errorf("geçerli politika reddedildi (%s): %v", p.Name, err)
		}
	}
	bad := map[string]db.SystemPolicy{
		"satır sonlu ad":        {Name: "a\nb", PolicyType: "IGNORE", RegexPattern: "x"},
		"çok uzun ad":           {Name: strings.Repeat("a", policyNameMax+1), PolicyType: "IGNORE", RegexPattern: "x"},
		"geçersiz regex":        {Name: "r", PolicyType: "IGNORE", RegexPattern: "(unclosed"},
		"sonda ters eğik çizgi": {Name: "r", PolicyType: "SYSTEM_ALERT", RegexPattern: `abc\`},
		"NUL":                   {Name: "r", PolicyType: "IGNORE", RegexPattern: "EXACT:a\x00b"},
		"çok uzun regex":        {Name: "r", PolicyType: "IGNORE", RegexPattern: strings.Repeat("a", policyRegexMax+1)},
		"eşlemede tırnak":       {Name: "r", PolicyType: "PARSER_RULE", RegexPattern: `(?P<a>x)`, FieldMappings: `{"a\"b":"db_user"}`},
		"eşleme değeri yol":     {Name: "r", PolicyType: "PARSER_RULE", RegexPattern: `(?P<a>x)`, FieldMappings: `{"a":"db_user; abort"}`},
		"eşleme JSON değil":     {Name: "r", PolicyType: "PARSER_RULE", RegexPattern: `(?P<a>x)`, FieldMappings: `[1,2]`},
	}
	for name, p := range bad {
		if err := validateSystemPolicy(p); err == nil {
			t.Errorf("%s: reddedilmeliydi", name)
		}
	}
}

// Unit behaviour of the escaping helpers per context (Vector not required).
func TestVRLEscapingHelpers(t *testing.T) {
	text := map[string]string{
		`plain`:       `plain`,
		`a"b`:         `a\"b`,
		`a\b`:         `a\\b`,
		"l1\nl2":      `l1\nl2`,
		"c\rd":        `c\rd`,
		"t\tx":        `t\tx`,
		"nul\x00gone": `nulgone`,
		"bell\x07x":   `bell x`,
		`$cmd`:        `$$cmd`,
		// SEC-02 #13: the VRL template and the Vector secret value reference must stay as text
		`fail {{ nope }}`:       `fail \{\{ nope }}`,
		`a{b}c`:                 `a\{b}c`,
		`retry SECRET[foo.bar]`: `retry SECRET" + "[foo.bar]`,
		`SECRET{{x}}`:           `SECRET\{\{x}}`,
	}
	for in, want := range text {
		if got := vrlText(in); got != want {
			t.Errorf("vrlText(%q) = %q, beklenen %q", in, got, want)
		}
	}
	for in := range text {
		out := vrlText(in)
		if strings.Contains(out, vectorSecretRef) || strings.Contains(strings.ReplaceAll(out, `\{`, ""), "{") {
			t.Errorf("vrlText(%q) çıktısında kaçırılmamış \"{\" ya da bitişik %q var: %q", in, vectorSecretRef, out)
		}
	}
	regex := map[string]string{
		`healthcheck`:      `healthcheck`,
		`it's`:             `it\x27s`,
		`a\'b`:             `a\x27b`,
		`\$db.*users$`:     `\$$db.*users$$`,
		`(?P<n>\{.*\})`:    `(?P<n>\{.*\})`,
		"line1\nline2":     `line1\nline2`,
		"back\\\nslash":    `back\nslash`,
		`tab` + "\t" + `x`: `tab\tx`,
		// SEC-02 #13: "SECRET[" does not stay contiguous in a raw literal; "\[" is already not contiguous
		`x SECRET[a.b] y`: `x SECRE\x54[a.b] y`,
		`SECRET\[a\.b\]`:  `SECRET\[a\.b\]`,
		`a{2} {{ x }}`:    `a{2} {{ x }}`,
	}
	for in, want := range regex {
		if got := vrlRegex(in); got != want {
			t.Errorf("vrlRegex(%q) = %q, beklenen %q", in, got, want)
		}
	}
	// "\x54" matches the same character as a plain "T": the meaning does not change
	if re := regexp.MustCompile(vrlRegex(`x SECRET[a.b] y`)); !re.MatchString("x SECRETb y") || re.MatchString("x SECREXb y") {
		t.Errorf("vrlRegex SECRET[ dönüşümü desenin anlamını değiştirdi: %s", re)
	}
	// no output must carry a raw single quote or newline that could close the literal
	for in := range regex {
		out := vrlRegex(in)
		if strings.ContainsAny(out, "'\n\r") {
			t.Errorf("vrlRegex(%q) çıktısında ham tek tırnak/satır sonu var: %q", in, out)
		}
	}
}
