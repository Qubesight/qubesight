// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"regexp"
	"strings"
)

// English of the operational texts (job step details, status reasons, verification results). These texts are produced in Turkish and some
// are stored in the database (cold tier verification detail, cluster job steps, the "Back up now" job); the English is derived when reading from the known
// patterns, so old records are translated too. For an unrecognised text (e.g. the error message of an external system) "" is returned and the UI
// shows the Turkish text. Every table is listed in opsTextTables; TestOpsTextTablesEnglish searches the English texts for Turkish letters.

// enPattern: Turkish pattern (must match from start to end) -> English template. The ${1}... groups are substituted; a group named "rest" (a nested error
// prefix or the remainder of a combined text) is translated again with the same table and stays as it is if it cannot be translated.
// Groups named num... hold a number written with Turkish thousands separators ("1.234"); the English text gets "1,234".
type enPattern struct {
	re *regexp.Regexp
	en string
}

func enPat(re, en string) enPattern { return enPattern{re: regexp.MustCompile(re), en: en} }

// enTable is the translation table of a field.
type enTable struct {
	exact    map[string]string
	patterns []enPattern
	// split: the text may consist of parts joined with this separator (e.g. "; "); if the whole text is not recognised each part is translated separately,
	// and an unrecognised part stays as it is.
	split string
}

// translate returns the English of the text; "" if unknown.
func (t *enTable) translate(tr string) string {
	if strings.TrimSpace(tr) == "" {
		return ""
	}
	if en := t.one(tr, 0); en != "" {
		return en
	}
	if t.split != "" && strings.Contains(tr, t.split) {
		parts := strings.Split(tr, t.split)
		hit := false
		for i, p := range parts {
			if en := t.one(p, 0); en != "" {
				parts[i], hit = en, true
			}
		}
		if hit {
			return strings.Join(parts, t.split)
		}
	}
	return ""
}

func (t *enTable) one(tr string, depth int) string {
	if en, ok := t.exact[tr]; ok {
		return en
	}
	if depth > 4 {
		return ""
	}
	for _, p := range t.patterns {
		m := p.re.FindStringSubmatchIndex(tr)
		if m == nil {
			continue
		}
		tmpl, rest := p.en, ""
		for i, name := range p.re.SubexpNames() {
			if strings.HasPrefix(name, "num") && m[2*i] >= 0 {
				tmpl = strings.ReplaceAll(tmpl, "${"+name+"}", strings.ReplaceAll(tr[m[2*i]:m[2*i+1]], ".", ","))
			}
		}
		if i := p.re.SubexpIndex("rest"); i >= 0 && m[2*i] >= 0 {
			raw := tr[m[2*i]:m[2*i+1]]
			rest = raw
			if en := t.translateNested(raw, depth+1); en != "" {
				rest = en
			}
			tmpl = strings.ReplaceAll(tmpl, "${rest}", "\x00")
		}
		out := string(p.re.ExpandString(nil, tmpl, tr, m))
		return strings.ReplaceAll(out, "\x00", rest)
	}
	return ""
}

// translateNested translates the inner text (it may be a combined text).
func (t *enTable) translateNested(tr string, depth int) string {
	if en := t.one(tr, depth); en != "" {
		return en
	}
	if t.split != "" && strings.Contains(tr, t.split) {
		parts := strings.Split(tr, t.split)
		hit := false
		for i, p := range parts {
			if en := t.one(p, depth); en != "" {
				parts[i], hit = en, true
			}
		}
		if hit {
			return strings.Join(parts, t.split)
		}
	}
	return ""
}

// orTR returns the Turkish text if there is no English (e.g. a detail embedded in the English of an alarm summary).
func orTR(en, tr string) string {
	if en != "" {
		return en
	}
	return tr
}

// unknownUserTR: the placeholder for an empty / "?" DB user in alarms and dashboards (also used as a value: filter, grouping).
const unknownUserTR = "(bilinmeyen)"

// userEN puts the user name into the English text: the placeholder becomes "(unknown)", a real name stays as it is.
func userEN(u string) string {
	if u == unknownUserTR {
		return "(unknown)"
	}
	return u
}
