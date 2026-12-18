// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package identnorm

import (
	"reflect"
	"testing"
)

func TestForms(t *testing.T) {
	cases := []struct {
		in   string
		rule Rule
		want []string
	}{
		{"johndoe", Rule{}, []string{"johndoe"}},
		{"corp/johndoe", Rule{}, []string{"corp/johndoe", "johndoe"}},
		{`CORP\johndoe`, Rule{}, []string{`CORP\johndoe`, "johndoe"}},
		{"johndoe@example.com", Rule{}, []string{"johndoe@example.com", "johndoe"}},
		{`CORP\johndoe@x.y`, Rule{}, []string{`CORP\johndoe@x.y`, "johndoe@x.y", `CORP\johndoe`, "johndoe"}},
		{"  U1042 ", Rule{}, []string{"U1042"}},
		{`"U1042"`, Rule{}, []string{`"U1042"`, "U1042"}},
		{"[u1042]", Rule{}, []string{"[u1042]", "u1042"}},
		{"APP_u1042", Rule{Regex: `^[A-Z]+_(u\d+)$`}, []string{"APP_u1042", "u1042"}},
		{"APP_u1042", Rule{StripPrefixes: []string{"app_"}}, []string{"APP_u1042", "u1042"}},
		{"u1042_svc", Rule{StripSuffixes: []string{"_SVC"}}, []string{"u1042_svc", "u1042"}},
		{"", Rule{}, nil},
		{"  ", Rule{}, nil},
	}
	for _, c := range cases {
		if got := Forms(c.in, c.rule); !reflect.DeepEqual(got, c.want) {
			t.Errorf("Forms(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestRuleValidate(t *testing.T) {
	good := []Rule{{}, {Regex: `^(u\d+)$`}, {StripPrefixes: []string{"A_"}}}
	bad := []Rule{{Regex: `(`}, {Regex: `^u\d+$`}, {Regex: `^(a)(b)$`}, {StripPrefixes: []string{""}}, {Regex: string(make([]byte, 300))}}
	for _, r := range good {
		if _, _, ok := r.Validate(); !ok {
			t.Errorf("%+v should be valid", r)
		}
	}
	for _, r := range bad {
		if _, _, ok := r.Validate(); ok {
			t.Errorf("%+v should be invalid", r)
		}
	}
}

func TestRuleNeverPanicsOnBadRegex(t *testing.T) {
	_ = Forms("abc", Rule{Regex: `(`})
}
