// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"unicode"
)

// Texts that people read (alert titles and summaries, L(...) pairs, sentences built with fmt.Sprintf, API messages) write dates in
// the house shape through the humantime package ("5 Dec 2026 14:05" / "5 Ara 2026 14:05"). A machine layout such as
// t.Format("2006-01-02 15:04") inside such a text is a regression; machine fields (JSON, SQL, keys, file names) are not checked.

// dateShapeTextDirs are the packages whose non-test files are scanned (paths relative to this package).
// ../../ee/persontickets exists in a private checkout only (the export drops ee/): a missing directory is skipped.
var dateShapeTextDirs = []string{".", "../../ee/persontickets", "../notify"}

// dateShapeTextFields are struct fields (and assignment targets) that carry text people read.
var dateShapeTextFields = map[string]bool{
	"Title": true, "TitleEN": true, "Summary": true, "SummaryEN": true, "Detail": true,
	"Reason": true, "ReasonEN": true, "Message": true, "MessageEN": true,
}

// dateShapeMachineConsts are time package layouts that are machine shapes.
var dateShapeMachineConsts = map[string]bool{"RFC3339": true, "RFC3339Nano": true, "DateTime": true, "DateOnly": true}

// dateShapeTextAllow lists deliberate machine dates inside text-like calls: "<file>:<enclosing func>" -> reason.
var dateShapeTextAllow = map[string]string{
	"assistant_query.go:offerOlder": "OlderHint is an instruction to the LLM tool loop: from/to must stay RFC 3339 for the next ask_activity call",
	"coldtier_daily.go:checkSourceDigests": "stored single-language event text; coldtier_i18n.go translates it to EN with patterns that capture the block " +
		"as one RFC 3339 token (a spaced, Turkish-month date would break the EN text)",
	"coldtier_late.go:reserveLateSlot": "internal invariant error naming the block instant (key material), not a message written for people",
}

// dateShapeSentence reports whether a format string reads as a sentence: at least three consecutive words of letters that
// contain a lowercase letter (so SQL such as "SELECT count() FROM" does not count).
func dateShapeSentence(s string) bool {
	run := 0
	for _, tok := range strings.Fields(s) {
		w := strings.Trim(tok, ".,:;!?()[]\"'«»—–-")
		ok, lower := w != "", false
		for _, r := range w {
			if !unicode.IsLetter(r) && r != '\'' {
				ok = false
				break
			}
			if unicode.IsLower(r) {
				lower = true
			}
		}
		if ok && lower {
			run++
			if run >= 3 {
				return true
			}
		} else {
			run = 0
		}
	}
	return false
}

// dateShapeLiterals is the text of a format argument: a string literal, a concatenation of literals, or the literal arguments of a
// language picker call such as b.tr("...", "...") (joined by a newline).
func dateShapeLiterals(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.BasicLit:
		if x.Kind == token.STRING {
			if v, err := strconv.Unquote(x.Value); err == nil {
				return v
			}
		}
	case *ast.BinaryExpr:
		if x.Op == token.ADD {
			return dateShapeLiterals(x.X) + dateShapeLiterals(x.Y)
		}
	case *ast.ParenExpr:
		return dateShapeLiterals(x.X)
	case *ast.CallExpr:
		var parts []string
		for _, a := range x.Args {
			if v := dateShapeLiterals(a); v != "" {
				parts = append(parts, v)
			}
		}
		return strings.Join(parts, "\n")
	}
	return ""
}

// dateShapeMachineFormat reports whether e is x.Format(<layout>) with a machine date layout (a literal containing "2006" or
// "Jan", or one of time.RFC3339 / RFC3339Nano / DateTime / DateOnly).
func dateShapeMachineFormat(e ast.Expr) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok || len(call.Args) != 1 {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Format" {
		return false
	}
	switch a := call.Args[0].(type) {
	case *ast.BasicLit:
		if a.Kind != token.STRING {
			return false
		}
		v, err := strconv.Unquote(a.Value)
		return err == nil && (strings.Contains(v, "2006") || strings.Contains(v, "Jan"))
	case *ast.SelectorExpr:
		pkg, ok := a.X.(*ast.Ident)
		return ok && pkg.Name == "time" && dateShapeMachineConsts[a.Sel.Name]
	}
	return false
}

// dateShapeFindings returns "<pos>: <context>" for every machine date layout found inside a text context of the file.
func dateShapeFindings(fset *token.FileSet, f *ast.File) []string {
	var out []string
	seen := map[token.Pos]bool{}
	scan := func(ctx string, nodes ...ast.Node) {
		for _, n := range nodes {
			ast.Inspect(n, func(x ast.Node) bool {
				if e, ok := x.(ast.Expr); ok && dateShapeMachineFormat(e) && !seen[e.Pos()] {
					seen[e.Pos()] = true
					out = append(out, fset.Position(e.Pos()).String()+": "+ctx)
				}
				return true
			})
		}
	}
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		name := fn.Name.Name
		check := func(ctx string, nodes ...ast.Node) {
			if _, ok := dateShapeTextAllow[filepath.Base(fset.Position(fn.Pos()).Filename)+":"+name]; ok {
				return
			}
			scan(ctx, nodes...)
		}
		ast.Inspect(fn.Body, func(x ast.Node) bool {
			switch n := x.(type) {
			case *ast.CallExpr:
				switch fun := n.Fun.(type) {
				case *ast.Ident:
					if fun.Name == "L" {
						check("L(...)", n)
					}
				case *ast.SelectorExpr:
					if pkg, ok := fun.X.(*ast.Ident); ok && pkg.Name == "fmt" && (fun.Sel.Name == "Sprintf" || fun.Sel.Name == "Errorf") && len(n.Args) > 1 {
						if dateShapeSentence(dateShapeLiterals(n.Args[0])) {
							for _, a := range n.Args[1:] {
								check("fmt."+fun.Sel.Name+" sentence", a)
							}
						}
					}
				}
			case *ast.KeyValueExpr:
				if k, ok := n.Key.(*ast.Ident); ok && dateShapeTextFields[k.Name] {
					check("field "+k.Name, n.Value)
				}
			case *ast.AssignStmt:
				for i, lhs := range n.Lhs {
					if sel, ok := lhs.(*ast.SelectorExpr); ok && dateShapeTextFields[sel.Sel.Name] && i < len(n.Rhs) {
						check("field "+sel.Sel.Name, n.Rhs[i])
					}
				}
			}
			return true
		})
	}
	return out
}

func TestDateShapeInPeopleText(t *testing.T) {
	var all []string
	for _, dir := range dateShapeTextDirs {
		entries, err := os.ReadDir(dir)
		if errors.Is(err, os.ErrNotExist) && strings.Contains(dir, "/ee/") {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			name := e.Name()
			if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				continue
			}
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			all = append(all, dateShapeFindings(fset, f)...)
		}
	}
	sort.Strings(all)
	for _, s := range all {
		t.Errorf("machine date layout in text people read (use humantime): %s", s)
	}
}

// The checker itself: a converted case written back in the old shape must be caught, and machine uses must not.
func TestDateShapeCheckerCatchesOldShape(t *testing.T) {
	src := `package x
func a() {
	_ = Match{Title: "Log data differs: " + v.BlockStart.Format("2006-01-02 15:04") + " UTC"}
	_ = L(fmt.Sprintf("Son kayıt %s.", c.At.Format("2006-01-02")), "x")
	_ = fmt.Sprintf("The last restore drill failed (%s): %s", last.At.Format("2006-01-02 15:04"), n)
	m.SummaryEN = fmt.Sprintf("Exported through %s", st.At.Format(time.RFC3339))
	_ = fmt.Sprintf("SELECT count() FROM t WHERE day = '%s'", d.Format("2006-01-02"))
	_ = map[string]any{"last_event": t.Format(time.RFC3339)}
	name := fmt.Sprintf("qubesight-%s.zip", t.Format("20060102"))
	_ = fmt.Sprintf(b.tr("Gözden geçiren notu: %s, %s UTC", "Reviewer note: %s, %s UTC"), n.Note, n.At.UTC().Format("2006-01-02 15:04"))
	_ = fmt.Sprintf("No events in the window, but older "+"data exists from %s.", from.Format(time.RFC3339))
}`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "x.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	got := dateShapeFindings(fset, f)
	if len(got) != 6 {
		t.Fatalf("want 6 findings (title, L, sentence, assigned summary, picker sentence, joined sentence), got %d: %v", len(got), got)
	}
}
