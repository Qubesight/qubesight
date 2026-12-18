// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// pseudoPluralRe matches "(s)"-style pseudo-plurals such as "row(s)", "match(es)",
// "entr(ies)" and the Turkish "rol(ler)" / "kayıt(lar)" forms.
var pseudoPluralRe = regexp.MustCompile(`[A-Za-zÇĞİÖŞÜçğıöşü]\((s|es|ies|ler|lar)\)`)

// pseudoPluralAllow lists literals that may keep the pattern, keyed by
// "<path relative to cmd/control-plane>: <literal>". Every entry needs a reason.
var pseudoPluralAllow = map[string]string{}

// pseudoPluralExemptCalls are developer-facing output calls whose literals are not user text.
var pseudoPluralExemptCalls = map[string]bool{
	"log.Printf": true, "log.Println": true, "log.Print": true,
	"log.Fatalf": true, "log.Fatal": true, "log.Fatalln": true,
	"fmt.Printf": true,
}

// TestPluralParensNoPseudoPlurals fails when a string literal in the server code
// uses "(s)" instead of a real singular/plural form.
func TestPluralParensNoPseudoPlurals(t *testing.T) {
	bad := scanServerLiterals(t, func(rel, text string) bool {
		text = strings.ReplaceAll(text, "http(s)", "")
		text = strings.ReplaceAll(text, "HTTP(S)", "")
		if !pseudoPluralRe.MatchString(text) {
			return false
		}
		_, ok := pseudoPluralAllow[rel+": "+text]
		return !ok
	})
	if len(bad) > 0 {
		t.Errorf("pseudo-plural string literals found: %d; use a real singular/plural form instead of forms like \"row(s)\":\n%s",
			len(bad), strings.Join(bad, "\n"))
	}
}

// roleCodeInTextRe matches a role code shown to people next to (or instead of) its label: "Yönetici (admin)", "only access_manager can".
var roleCodeInTextRe = regexp.MustCompile(`\((admin|auditor|analyst|dba|access_manager)\)|(^|[\s(,])access_manager([\s),.;:]|$)`)

var trLabelInENRe = regexp.MustCompile(`(?i)(yönetici|denetçi|analist) (role|roles|account|accounts|cannot|can)\b`)

// TestServerTextsUseRoleLabels fails when a sentence in the server code names a role by its code ("access_manager", "(auditor)")
// instead of its label (hesap yöneticisi / access manager, denetçi / auditor).
func TestServerTextsUseRoleLabels(t *testing.T) {
	bad := scanServerLiterals(t, func(rel, text string) bool {
		// Only sentences (two words or more) are user text; identifiers and SQL are not.
		if !strings.Contains(strings.TrimSpace(text), " ") || strings.Contains(text, "'access_manager'") {
			return false
		}
		// A Turkish role label inside an English sentence ("the hesap yöneticisi role") is the same mistake the other way round.
		return roleCodeInTextRe.MatchString(text) || trLabelInENRe.MatchString(text)
	})
	if len(bad) > 0 {
		t.Errorf("role codes in user texts (use the role label): %d\n%s", len(bad), strings.Join(bad, "\n"))
	}
}

// scanServerLiterals returns "<position>: <literal>" for every string literal of the non-test server code (outside developer output
// calls such as log.Printf) for which hit(relative path, literal source text) is true.
func scanServerLiterals(t *testing.T, hit func(rel, text string) bool) []string {
	t.Helper()
	root := filepath.Join("..", "..")
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("module root not found at %s: %v", root, err)
	}
	fset := token.NewFileSet()
	var bad []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if rel == "tools" || rel == "setup" || d.Name() == "vendor" || d.Name() == "node_modules" || d.Name() == "testdata" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, perr := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if perr != nil {
			return perr
		}
		type span struct{ from, to token.Pos }
		var exempt []span
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
				if pkg, ok := sel.X.(*ast.Ident); ok && pseudoPluralExemptCalls[pkg.Name+"."+sel.Sel.Name] {
					exempt = append(exempt, span{call.Pos(), call.End()})
				}
			}
			return true
		})
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			for _, s := range exempt {
				if lit.Pos() >= s.from && lit.End() <= s.to {
					return true
				}
			}
			if hit(rel, lit.Value) {
				bad = append(bad, fset.Position(lit.Pos()).String()+": "+lit.Value)
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return bad
}
