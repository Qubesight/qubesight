// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package vectorup

import (
	"os"
	"regexp"
	"strings"
)

// ComposeEnv returns the node's Vector environment as KEY=value pairs, the ${VAR}, ${VAR:-default} and ${VAR:+alt} forms of docker compose expanded
// against lookup (the install's .env). The throwaway `vector validate` of the NEW image runs with exactly the environment the node's Vector gets, plus the
// interpolation switch (the old file may not carry it yet). Unset variables expand to the empty string, as compose does.
func ComposeEnv(content string, lookup func(string) (string, bool)) (map[string]string, error) {
	lines := strings.Split(content, "\n")
	start, end, err := serviceRange(lines)
	if err != nil {
		return nil, err
	}
	at := envLine(lines, start, end)
	if at < 0 {
		return nil, ErrNoEnvironment
	}
	items, _, ok := envItemsStyled(lines, at, end)
	if !ok {
		return nil, ErrEnvironmentStyle
	}
	out := map[string]string{SwitchVar: "true"}
	for _, it := range items {
		k, v, found := strings.Cut(strings.TrimSpace(it), "=")
		if !found {
			continue
		}
		out[k] = ExpandVars(unquote(v), lookup)
	}
	return out, nil
}

func unquote(v string) string {
	if len(v) >= 2 && (v[0] == '"' && v[len(v)-1] == '"' || v[0] == '\'' && v[len(v)-1] == '\'') {
		return v[1 : len(v)-1]
	}
	return v
}

var varRe = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)(?:(:?[-+])([^}]*))?\}|\$\$`)

// ExpandVars expands the compose variable forms in s. "$$" is a literal dollar sign.
func ExpandVars(s string, lookup func(string) (string, bool)) string {
	if lookup == nil {
		lookup = os.LookupEnv
	}
	return varRe.ReplaceAllStringFunc(s, func(m string) string {
		if m == "$$" {
			return "$"
		}
		sub := varRe.FindStringSubmatch(m)
		name, op, arg := sub[1], sub[2], sub[3]
		val, set := lookup(name)
		colon := strings.HasPrefix(op, ":")
		unsetOrEmpty := !set || (colon && val == "")
		switch strings.TrimPrefix(op, ":") {
		case "-":
			if unsetOrEmpty {
				return arg
			}
			return val
		case "+":
			if unsetOrEmpty {
				return ""
			}
			return arg
		}
		return val
	})
}
