// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"testing"

	"github.com/qubesight/control-plane/internal/db"
)

// When an ignore rule is saved, matching rows are retroactively deleted from the quarantine queue and the live stream is dropped in Vector:
// an empty or match-everything pattern is rejected.
func TestValidateSystemPolicyRejectsEmptyAndMatchAllPatterns(t *testing.T) {
	bad := map[string]db.SystemPolicy{
		"boş desen":            {Name: "r", PolicyType: "IGNORE", RegexPattern: ""},
		"boşluk desen":         {Name: "r", PolicyType: "IGNORE", RegexPattern: "   "},
		"boş EXACT":            {Name: "r", PolicyType: "IGNORE", RegexPattern: "EXACT:"},
		"boş EXACT, başka tür": {Name: "r", PolicyType: "SYSTEM_EVENT", RegexPattern: "EXACT:  "},
		".*":                   {Name: "r", PolicyType: "IGNORE", RegexPattern: ".*"},
		"^":                    {Name: "r", PolicyType: "IGNORE", RegexPattern: "^"},
		"x|":                   {Name: "r", PolicyType: "IGNORE", RegexPattern: "x|"},
		"a?":                   {Name: "r", PolicyType: "IGNORE", RegexPattern: "a?"},
		"(?s).*":               {Name: "r", PolicyType: "IGNORE", RegexPattern: "(?s).*"},
		".":                    {Name: "r", PolicyType: "IGNORE", RegexPattern: "."},
		`\S`:                   {Name: "r", PolicyType: "IGNORE", RegexPattern: `\S`},
		"uyarı .*":             {Name: "r", PolicyType: "SYSTEM_ALERT", RegexPattern: ".*"},
		"bilgi boş":            {Name: "r", PolicyType: "SYSTEM_INFO", RegexPattern: ""},
		"ayrıştırıcı boş":      {Name: "r", PolicyType: "PARSER_RULE", RegexPattern: ""},
	}
	for name, p := range bad {
		if err := validateSystemPolicy(p); err == nil {
			t.Errorf("%s: reddedilmeliydi", name)
		}
	}
	good := map[string]db.SystemPolicy{
		"sabit metin":         {Name: "r", PolicyType: "IGNORE", RegexPattern: "healthcheck"},
		"çapalı":              {Name: "r", PolicyType: "IGNORE", RegexPattern: `^LEEF:1\.0\|IBM\|Guardium`},
		"kelime":              {Name: "r", PolicyType: "IGNORE", RegexPattern: `\w+@\w+`},
		"EXACT":               {Name: "r", PolicyType: "IGNORE", RegexPattern: "EXACT:SELECT 1"},
		"DB_ALERT boş JSON":   {Name: "r", PolicyType: "DB_ALERT", RegexPattern: ""},
		"ayrıştırıcı geniş":   {Name: "r", PolicyType: "PARSER_RULE", RegexPattern: `(?P<a>.*)`},
		"ayrıştırıcı JSON":    {Name: "r", PolicyType: "PARSER_RULE", RegexPattern: `(?P<json_payload>\{.*\})`},
		"uyarı belirli metin": {Name: "r", PolicyType: "SYSTEM_ALERT", RegexPattern: `(?i)login failed`},
	}
	for name, p := range good {
		if err := validateSystemPolicy(p); err != nil {
			t.Errorf("%s: kabul edilmeliydi: %v", name, err)
		}
	}
}

// Reprocessing: an empty/match-everything pattern would select the whole quarantine queue; for the DB_RULE/DB_ALERT type no filter would ever be applied.
func TestValidateReprocessPattern(t *testing.T) {
	bad := []struct{ pattern, typ string }{
		{"", "IGNORE"}, {" ", "PARSER_RULE"}, {"EXACT:", "IGNORE"}, {".*", "PARSER_RULE"}, {"x|", "IGNORE"},
		{"(unclosed", "IGNORE"}, {"healthcheck", "DB_ALERT"}, {"healthcheck", "DB_RULE"},
	}
	for _, c := range bad {
		if err := validateReprocessPattern(c.pattern, c.typ); err == nil {
			t.Errorf("%q (%s): reddedilmeliydi", c.pattern, c.typ)
		}
	}
	good := []struct{ pattern, typ string }{
		{"EXACT:LEEF:1.0|IBM", "IGNORE"}, {`(?P<json_payload>\{.*\})`, "PARSER_RULE"}, {"healthcheck", "SYSTEM_ALERT"},
	}
	for _, c := range good {
		if err := validateReprocessPattern(c.pattern, c.typ); err != nil {
			t.Errorf("%q (%s): kabul edilmeliydi: %v", c.pattern, c.typ, err)
		}
	}
}
