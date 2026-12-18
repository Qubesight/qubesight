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
	"sort"
	"strconv"
	"strings"
	"testing"
)

// emittedAuditActions collects the self-audit action codes the module can write, straight from the Go source:
//   - the Action field of AuditEvent / auth.Event composite literals when it is a string literal;
//   - string-literal arguments in the "action" parameter position of any function or method that has one (auditReq, audit, emit
//     helpers ...), resolved by name across the module;
//   - string literals assigned to a variable named action (action := "x"; action = "y") and literal cases of a switch that sets it;
//   - closures assigned to a local name (audit := func(r *http.Request, action, target string, ...) { a.auditReq(..., action, ...) }) are
//     helpers too, and a local variable handed to a helper's action position (act := "x"; if ... { act = "y" }; audit(r, act, ...))
//     contributes the literals assigned to it.
//
// Generic request records ("<method>_<path>", classifyRequest) are not literals and are labelled by the UI's path parser instead.
func emittedAuditActions(t *testing.T, root string) map[string][]string {
	t.Helper()
	fset := token.NewFileSet()
	var files []*ast.File
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case "third_party", "testdata", "node_modules", "tools":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, p, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		files = append(files, f)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	isAuditEvent := func(pkg string, typ ast.Expr) bool {
		switch x := typ.(type) {
		case *ast.Ident:
			return x.Name == "AuditEvent" || (pkg == "auth" && x.Name == "Event")
		case *ast.SelectorExpr:
			id, ok := x.X.(*ast.Ident)
			return x.Sel.Name == "AuditEvent" || (ok && id.Name == "auth" && x.Sel.Name == "Event")
		}
		return false
	}
	// Helpers are keyed by name and arity: several types have an auditReq / audit method with different parameter lists.
	callName := func(c *ast.CallExpr) string {
		switch fn := c.Fun.(type) {
		case *ast.Ident:
			return fn.Name + "/" + strconv.Itoa(len(c.Args))
		case *ast.SelectorExpr:
			return fn.Sel.Name + "/" + strconv.Itoa(len(c.Args))
		}
		return ""
	}
	declName := func(fd *ast.FuncDecl) string {
		n := 0
		for _, field := range fd.Type.Params.List {
			if len(field.Names) == 0 {
				n++
			}
			n += len(field.Names)
		}
		return fd.Name.Name + "/" + strconv.Itoa(n)
	}
	isActionIdent := func(e ast.Expr) bool { id, ok := e.(*ast.Ident); return ok && id.Name == "action" }
	// writesAction: the function hands its local "action" unchanged to an audit record (Action: action) or to a known audit helper.
	helpers := map[string]map[int]bool{}
	setHelper := func(key string, i int) bool {
		if helpers[key] == nil {
			helpers[key] = map[int]bool{}
		}
		if helpers[key][i] {
			return false
		}
		helpers[key][i] = true
		return true
	}
	writesAction := func(pkg string, fd ast.Node) bool {
		found := false
		ast.Inspect(fd, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.CompositeLit:
				if isAuditEvent(pkg, x.Type) {
					for _, el := range x.Elts {
						if kv, ok := el.(*ast.KeyValueExpr); ok {
							if k, ok := kv.Key.(*ast.Ident); ok && k.Name == "Action" && isActionIdent(kv.Value) {
								found = true
							}
						}
					}
				}
			case *ast.CallExpr:
				for i := range helpers[callName(x)] {
					if i < len(x.Args) && isActionIdent(x.Args[i]) {
						found = true
					}
				}
			}
			return !found
		})
		return found
	}
	actionParamIndex := func(ft *ast.FuncType) int {
		if ft.Params == nil {
			return -1
		}
		i := 0
		for _, field := range ft.Params.List {
			n := len(field.Names)
			if n == 0 {
				n = 1
			}
			for k := 0; k < n; k++ {
				if k < len(field.Names) && field.Names[k].Name == "action" {
					if id, ok := field.Type.(*ast.Ident); ok && id.Name == "string" {
						return i
					}
				}
				i++
			}
		}
		return -1
	}
	// Seeds: injected audit callbacks, i.e. struct fields of function type with a string "action" parameter (Audit func(action, outcome ...)).
	funcTypeAction := func(ft *ast.FuncType) (idx, n int) {
		idx = -1
		for _, field := range ft.Params.List {
			names := len(field.Names)
			if names == 0 {
				names = 1
			}
			for k := 0; k < names; k++ {
				if k < len(field.Names) && field.Names[k].Name == "action" {
					if id, ok := field.Type.(*ast.Ident); ok && id.Name == "string" {
						idx = n
					}
				}
				n++
			}
		}
		return idx, n
	}
	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			st, ok := n.(*ast.StructType)
			if !ok {
				return true
			}
			for _, field := range st.Fields.List {
				if ft, ok := field.Type.(*ast.FuncType); ok {
					if idx, arity := funcTypeAction(ft); idx >= 0 {
						for _, name := range field.Names {
							setHelper(name.Name+"/"+strconv.Itoa(arity), idx)
						}
					}
				}
			}
			return true
		})
	}
	// Audit helpers: functions with a string "action" parameter that reaches an audit record, directly or through another helper.
	for changed := true; changed; {
		changed = false
		for _, f := range files {
			for _, decl := range f.Decls {
				fd, ok := decl.(*ast.FuncDecl)
				if !ok || fd.Body == nil {
					continue
				}
				if i := actionParamIndex(fd.Type); i >= 0 && !helpers[declName(fd)][i] && writesAction(f.Name.Name, fd) {
					changed = setHelper(declName(fd), i) || changed
				}
				// Closures bound to a local name inside the function.
				ast.Inspect(fd.Body, func(n ast.Node) bool {
					as, ok := n.(*ast.AssignStmt)
					if !ok {
						return true
					}
					for k, rhs := range as.Rhs {
						fl, ok := rhs.(*ast.FuncLit)
						id, ok2 := as.Lhs[min(k, len(as.Lhs)-1)].(*ast.Ident)
						if !ok || !ok2 {
							continue
						}
						arity := 0
						for _, field := range fl.Type.Params.List {
							arity += max(len(field.Names), 1)
						}
						key := id.Name + "/" + strconv.Itoa(arity)
						if i := actionParamIndex(fl.Type); i >= 0 && !helpers[key][i] && writesAction(f.Name.Name, fl) {
							changed = setHelper(key, i) || changed
						}
					}
					return true
				})
			}
		}
	}

	outcomes := map[string]bool{"success": true, "failure": true, "denied": true, "info": true}
	out := map[string][]string{}
	add := func(e ast.Expr) {
		bl, ok := e.(*ast.BasicLit)
		if !ok || bl.Kind != token.STRING {
			return
		}
		s, err := strconv.Unquote(bl.Value)
		// Outcome words can sit in the action position of a same-named helper of another type (name/arity is not a type).
		if err != nil || s == "" || outcomes[s] || !regexp.MustCompile(`^[a-z][a-z0-9_]*$`).MatchString(s) {
			return
		}
		pos := fset.Position(bl.Pos())
		rel, _ := filepath.Rel(root, pos.Filename)
		out[s] = append(out[s], rel+":"+strconv.Itoa(pos.Line))
	}
	for _, f := range files {
		pkg := f.Name.Name
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			// A local "action" variable only counts where the function writes it to an audit record.
			localAction := writesAction(pkg, fd)
			// Literals assigned to each local name, for a variable handed to a helper's action position.
			assigned := map[string][]ast.Expr{}
			ast.Inspect(fd, func(n ast.Node) bool {
				if as, ok := n.(*ast.AssignStmt); ok && len(as.Lhs) == len(as.Rhs) {
					for i, lhs := range as.Lhs {
						if id, ok := lhs.(*ast.Ident); ok {
							assigned[id.Name] = append(assigned[id.Name], as.Rhs[i])
						}
					}
				}
				return true
			})
			ast.Inspect(fd, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.CompositeLit:
					if !isAuditEvent(pkg, x.Type) {
						return true
					}
					for _, el := range x.Elts {
						if kv, ok := el.(*ast.KeyValueExpr); ok {
							if k, ok := kv.Key.(*ast.Ident); ok && k.Name == "Action" {
								add(kv.Value)
							}
						}
					}
				case *ast.CallExpr:
					for i := range helpers[callName(x)] {
						if i < len(x.Args) {
							add(x.Args[i])
							if id, ok := x.Args[i].(*ast.Ident); ok && id.Name != "action" {
								for _, e := range assigned[id.Name] {
									add(e)
								}
							}
						}
					}
				case *ast.AssignStmt:
					if localAction {
						for i, lhs := range x.Lhs {
							if isActionIdent(lhs) && i < len(x.Rhs) {
								add(x.Rhs[i])
							}
						}
					}
				case *ast.ValueSpec:
					if localAction {
						for i, id := range x.Names {
							if id.Name == "action" && i < len(x.Values) {
								add(x.Values[i])
							}
						}
					}
				}
				return true
			})
		}
	}
	return out
}

// dictionaryCodes reads the keys of the "codes" block of a UI audit-action dictionary.
func dictionaryCodes(t *testing.T, path string) map[string]bool {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	start := strings.Index(src, "\n    codes: {")
	if start < 0 {
		t.Fatalf("%s: no codes block", path)
	}
	body := src[start:]
	end := strings.Index(body, "\n    },")
	if end < 0 {
		t.Fatalf("%s: unterminated codes block", path)
	}
	keys := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?m)^\s+'?([a-z0-9_]+)'?\s*:`).FindAllStringSubmatch(body[:end], -1) {
		keys[m[1]] = true
	}
	return keys
}

// Every self-audit action code the server writes must have a readable label in both UI languages; a code without one is shown raw
// in the audit event list. The emitted set is derived from the source (emittedAuditActions), not from a hand-written list.
func TestEveryEmittedAuditActionHasLabels(t *testing.T) {
	module, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dictDir := filepath.Join(module, "..", "..", "ui", "src", "i18n", "dictionaries")
	if _, err := os.Stat(filepath.Join(dictDir, "auditActions.tr.ts")); err != nil {
		t.Skip("UI dictionaries are not part of this checkout")
	}
	emitted := emittedAuditActions(t, module)
	if len(emitted) < 50 {
		t.Fatalf("collector found only %d action codes: the source walk is broken", len(emitted))
	}
	// automation_rule_created is written through a local closure, automations_paused through a variable (rc3 RC1).
	// The automation codes are emitted by Enterprise files (*_ee.go), which an exported Community tree does not contain.
	musts := []string{"briefing_generated", "login_success"}
	if ee, _ := filepath.Glob(filepath.Join(module, "internal", "api", "*_ee.go")); len(ee) > 0 {
		musts = append(musts, "automation_rule_created", "automations_paused")
	}
	for _, must := range musts {
		if _, ok := emitted[must]; !ok {
			t.Fatalf("collector misses %q", must)
		}
	}
	methods := map[string]bool{"get": true, "post": true, "put": true, "patch": true, "delete": true, "view": true}
	for _, lang := range []string{"tr", "en"} {
		codes := dictionaryCodes(t, filepath.Join(dictDir, "auditActions."+lang+".ts"))
		var missing []string
		for code, at := range emitted {
			if codes[code] || methods[strings.SplitN(code, "_", 2)[0]] {
				continue
			}
			// "<code>_failed" is labelled from the base code by the UI.
			if base, ok := strings.CutSuffix(code, "_failed"); ok && codes[base] {
				continue
			}
			missing = append(missing, code+" ("+at[0]+")")
		}
		sort.Strings(missing)
		if len(missing) > 0 {
			t.Errorf("%s: %d emitted audit action codes have no label in auditActions.%s.ts codes:\n  %s", lang, len(missing), lang, strings.Join(missing, "\n  "))
		}
	}
}
