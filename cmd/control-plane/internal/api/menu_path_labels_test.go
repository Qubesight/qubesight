// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// Server texts that point the user to a screen ("Ayarlar -> Bildirimler", "Data and Backup -> Retention") must use the names the
// menu shows today. The menu tree comes from the UI's single source (ui/src/lib/nav.ts: sidebar groups -> pages -> tabs) and its labels
// from the UI dictionaries, so a renamed or moved tab breaks this test instead of leaving stale directions behind (2.0.139 rc1 #26:
// "Alarmlar ve Bildirim -> Bildirim -> Giden e-posta sunucusu" after the mail server moved to Settings).
//
// Rule: wherever a group or page label is followed by " -> ", the next step must be one of that group's pages or that page's tabs
// (prefix match, so Turkish suffixes such as "Durum'daki" pass). Steps below a tab (cards, sections) are not checked.

var (
	navLeafRE   = regexp.MustCompile(`\{\s*id:\s*'[^']+',\s*labelKey:\s*'([^']+)'([^}]*)\}`)
	navHubRE    = regexp.MustCompile(`hub:\s*'([^']+)'`)
	groupKeyRE  = regexp.MustCompile(`(?m)^    labelKey:\s*'([^']+)'`)
	hubBlockRE  = regexp.MustCompile(`(?m)^  ([\w-]+|'[\w-]+'):\s*\[\s*$`)
	labelKeyRE  = regexp.MustCompile(`labelKey:\s*'([^']+)'`)
	dictLeafRE  = regexp.MustCompile(`^\s*([\w$]+|'[^']+'):\s*('(?:[^'\\]|\\.)*'|"(?:[^"\\]|\\.)*")\s*,?\s*$`)
	dictOpenRE  = regexp.MustCompile(`^\s*([\w$]+|'[^']+'):\s*\{\s*$`)
	dictCloseRE = regexp.MustCompile(`^\s*\}\s*,?\s*;?\s*$`)
)

// flattenDictionary reads a UI dictionary fragment (nested object literal, one key per line) into "a.b.c" -> text.
func flattenDictionary(t *testing.T, path string) map[string]string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	out := map[string]string{}
	var stack []string
	started := false
	for _, line := range strings.Split(string(b), "\n") {
		if !started {
			if strings.Contains(line, "= {") {
				started = true
			}
			continue
		}
		if m := dictOpenRE.FindStringSubmatch(line); m != nil {
			stack = append(stack, strings.Trim(m[1], "'"))
			continue
		}
		if m := dictLeafRE.FindStringSubmatch(line); m != nil {
			v := m[2]
			if v[0] == '\'' {
				v = `"` + strings.ReplaceAll(strings.ReplaceAll(v[1:len(v)-1], `\'`, `'`), `"`, `\"`) + `"`
			}
			s, err := strconv.Unquote(v)
			if err == nil {
				out[strings.Join(append(append([]string{}, stack...), strings.Trim(m[1], "'")), ".")] = s
			}
			continue
		}
		if dictCloseRE.MatchString(line) && len(stack) > 0 {
			stack = stack[:len(stack)-1]
		}
	}
	return out
}

type navLabels struct {
	dictDir string
	dicts   map[string]map[string]string
	t       *testing.T
}

func (n *navLabels) label(key, lang string) string {
	file := strings.SplitN(key, ".", 2)[0] + "." + lang
	d, ok := n.dicts[file]
	if !ok {
		d = flattenDictionary(n.t, filepath.Join(n.dictDir, file+".ts"))
		n.dicts[file] = d
	}
	return d[key]
}

// menuChildren returns, per language, label of a group or page -> labels of its pages or tabs.
func menuChildren(t *testing.T, root string) map[string]map[string][]string {
	t.Helper()
	src, err := os.ReadFile(filepath.Join(root, "ui", "src", "lib", "nav.ts"))
	if err != nil {
		t.Fatal(err)
	}
	nav := string(src)
	labels := &navLabels{dictDir: filepath.Join(root, "ui", "src", "i18n", "dictionaries"), dicts: map[string]map[string]string{}, t: t}

	// HUB_TABS: hub id -> tab label keys.
	hubStart := strings.Index(nav, "HUB_TABS")
	if hubStart < 0 {
		t.Fatal("nav.ts: HUB_TABS not found")
	}
	hubTabs := map[string][]string{}
	body := nav[hubStart:]
	locs := hubBlockRE.FindAllStringSubmatchIndex(body, -1)
	for i, l := range locs {
		name := strings.Trim(body[l[2]:l[3]], "'")
		end := len(body)
		if i+1 < len(locs) {
			end = locs[i+1][0]
		}
		block := body[l[1]:end]
		if j := strings.Index(block, "\n  ],"); j >= 0 {
			block = block[:j]
		}
		for _, m := range labelKeyRE.FindAllStringSubmatch(block, -1) {
			hubTabs[name] = append(hubTabs[name], m[1])
		}
	}
	if len(hubTabs) < 8 {
		t.Fatalf("nav.ts: only %d hubs parsed", len(hubTabs))
	}

	out := map[string]map[string][]string{"tr": {}, "en": {}}
	add := func(parentKey string, childKeys []string) {
		for _, lang := range []string{"tr", "en"} {
			p := labels.label(parentKey, lang)
			if p == "" {
				t.Fatalf("no %s label for %s", lang, parentKey)
			}
			for _, k := range childKeys {
				if c := labels.label(k, lang); c != "" {
					out[lang][p] = append(out[lang][p], c)
				}
			}
		}
	}
	navStart := strings.Index(nav, "export const NAV")
	if navStart < 0 {
		t.Fatal("nav.ts: NAV not found")
	}
	groups := strings.Split(nav[navStart:], "\n  {\n")[1:]
	if len(groups) < 4 {
		t.Fatalf("nav.ts: only %d sidebar groups parsed", len(groups))
	}
	for _, g := range groups {
		gk := groupKeyRE.FindStringSubmatch(g)
		if gk == nil {
			t.Fatalf("nav.ts: sidebar group without a label: %.80s", g)
		}
		var pages []string
		for _, leaf := range navLeafRE.FindAllStringSubmatch(g, -1) {
			pages = append(pages, leaf[1])
			if h := navHubRE.FindStringSubmatch(leaf[2]); h != nil {
				if tabs := hubTabs[h[1]]; len(tabs) > 0 {
					add(leaf[1], tabs)
				}
			}
		}
		add(gk[1], pages)
	}
	return out
}

func TestServerMenuPathsUseNavLabels(t *testing.T) {
	module, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(module, "..", "..")
	if _, err := os.Stat(filepath.Join(root, "ui", "src", "lib", "nav.ts")); err != nil {
		t.Skip("the UI is not part of this checkout")
	}
	children := menuChildren(t, root)
	// Spot check of the parse: the mail server lives under Settings -> Notifications.
	if !containsString(children["tr"]["Ayarlar"], "Bildirimler") || !containsString(children["en"]["Settings"], "Notifications") {
		t.Fatalf("menu parse: Settings tabs %v / %v", children["tr"]["Ayarlar"], children["en"]["Settings"])
	}

	type parent struct{ label, lower string }
	var parents []parent
	childrenOf := map[string][]string{}
	for _, lang := range []string{"tr", "en"} {
		for p, cs := range children[lang] {
			lp := strings.ToLower(p)
			if _, seen := childrenOf[lp]; !seen {
				parents = append(parents, parent{p, lp})
			}
			childrenOf[lp] = append(childrenOf[lp], cs...)
		}
	}
	var allLabels []string
	for lp, cs := range childrenOf {
		allLabels = append(allLabels, lp)
		for _, c := range cs {
			allLabels = append(allLabels, strings.ToLower(c))
		}
	}
	// Longest label first: "Sistem ve Küme" before a shorter label it may contain.
	sort.Slice(parents, func(i, j int) bool { return len(parents[i].lower) > len(parents[j].lower) })

	var problems []string
	err = filepath.Walk(filepath.Join(module, "internal"), func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		// Released built-in rule descriptions, kept verbatim to recognise unedited stored copies.
		if filepath.Base(p) == "assurance_alert_rule_texts.go" {
			return nil
		}
		fset := token.NewFileSet()
		af, err := parser.ParseFile(fset, p, nil, parser.SkipObjectResolution)
		if err != nil {
			return nil
		}
		// Map keys are lookups of texts stored by older versions (translation tables); they must keep the old wording.
		mapKeys := map[*ast.BasicLit]bool{}
		ast.Inspect(af, func(n ast.Node) bool {
			if kv, ok := n.(*ast.KeyValueExpr); ok {
				if k, ok := kv.Key.(*ast.BasicLit); ok {
					mapKeys[k] = true
				}
			}
			return true
		})
		ast.Inspect(af, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if ok && mapKeys[lit] {
				return true
			}
			if !ok || lit.Kind != token.STRING || !strings.Contains(lit.Value, "→") {
				return true
			}
			v, err := strconv.Unquote(lit.Value)
			if err != nil || strings.HasPrefix(v, "^") { // regular expressions match texts stored by older versions
				return true
			}
			lower := strings.ToLower(v)
			for _, par := range parents {
				needle := par.lower + " → "
				for from := 0; ; {
					i := strings.Index(lower[from:], needle)
					if i < 0 {
						break
					}
					at := from + i
					from = at + len(needle)
					// Must start at a word boundary ("Guardium SNMP -> ..." is not the Guardium page).
					if at > 0 {
						if r := lower[at-1]; r != ' ' && r != '(' && r != '"' && r != '\'' && r != '\n' {
							continue
						}
					}
					// A longer menu label ending here wins: "Backup settings -> Backup location" is the Backup settings tab.
					if longerLabelEndsAt(lower[:from-len(" → ")], par.lower, allLabels) {
						continue
					}
					// Only the first step is checked against the tree: "Ayarlar -> Asistan -> MCP" is Settings' Assistant tab, not
					// the Assistant page.
					if strings.HasSuffix(strings.TrimRight(lower[:at], " "), "→") {
						continue
					}
					next := lower[from:]
					okNext := false
					for _, c := range childrenOf[par.lower] {
						if strings.HasPrefix(next, strings.ToLower(c)) {
							okNext = true
							break
						}
					}
					if !okNext {
						rel, _ := filepath.Rel(module, fset.Position(lit.Pos()).Filename)
						end := from + 40
						if end > len(lower) {
							end = len(lower)
						}
						problems = append(problems, rel+":"+strconv.Itoa(fset.Position(lit.Pos()).Line)+": "+par.label+" → "+strings.TrimSpace(safeSlice(lower, from, end))+"…  (menu: "+strings.Join(childrenOf[par.lower], " | ")+")")
					}
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(problems)
	if len(problems) > 0 {
		t.Fatalf("%d server texts name a screen the menu does not have:\n%s", len(problems), strings.Join(problems, "\n"))
	}
}

func longerLabelEndsAt(prefix, label string, all []string) bool {
	for _, l := range all {
		if len(l) > len(label) && strings.HasSuffix(l, label) && strings.HasSuffix(prefix, l) {
			return true
		}
	}
	return false
}

func containsString(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

// safeSlice cuts s[from:end] on rune boundaries (from is a byte offset found in the lower-cased copy, which keeps the byte
// length for the letters these texts use).
func safeSlice(s string, from, end int) string {
	if from > len(s) {
		return ""
	}
	for end < len(s) && end > from && !utf8RuneStart(s[end]) {
		end++
	}
	return s[from:end]
}

func utf8RuneStart(b byte) bool { return b&0xC0 != 0x80 }
