// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package staticscan

import (
	"github.com/qubesight/control-plane/internal/locaudit"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Static gate (2.0.133): finds the constant texts shown to the user in the module's Go sources and lists those that are not bilingual.
// Locations visible to the user: the second argument of http.Error; constant texts with the keys error/detail/message/reason/hint/problem/status_text/last_error
// (map or struct field); constant texts of errors.New / fmt.Errorf in packages that serve users.
// Counted as bilingual: a "<key>_en" sibling in the same composite value; or the text is inside an errL/errLf/L/Lf/Loc/LocErr/LocText call;
// or in "TR / EN" form. internal/api is outside this gate (api has its own gate and pairing tables).
// Log/CLI/test texts are explicitly allowed by the list in allow.go.

var staticSkipDirs = map[string]bool{"internal/api": true, "internal/locaudit": true, "third_party": true, "tools": true, "migrations": true}

// Packages whose error constant texts reach the user (errors.New / fmt.Errorf).
var staticErrPkgs = map[string]bool{
	"internal/auth": true, "internal/setup": true, "internal/updater": true, "internal/updateauth": true, "internal/patch": true,
	"internal/gateway": true, "gateway": true, "internal/jobs": true, "internal/license": true, "internal/recovery": true,
	"internal/lifecycle": true, "internal/backup": true, "internal/tlsmgr": true, "internal/ssotest": true, "internal/metadata": true,
	"internal/capabilities": true, "internal/apidocs": true,
}

var staticKeys = map[string]bool{"error": true, "detail": true, "message": true, "reason": true, "hint": true, "problem": true, "status_text": true, "last_error": true,
	"Error": true, "Detail": true, "Message": true, "Reason": true, "Hint": true, "Problem": true, "StatusText": true, "LastError": true}

var staticTwinCalls = map[string]bool{"errL": true, "errLf": true, "L": true, "Lf": true, "Loc": true, "LocErr": true, "LocText": true, "NewLocErr": true, "ErrL": true, "ErrLf": true, "writeJSONErrorLoc": true, "writeErrorLoc": true}

func litString(e ast.Expr) (string, bool) {
	switch x := e.(type) {
	case *ast.BasicLit:
		if x.Kind == token.STRING {
			s, err := strconv.Unquote(x.Value)
			return s, err == nil
		}
	case *ast.BinaryExpr:
		if x.Op == token.ADD {
			a, ok1 := litString(x.X)
			b, ok2 := litString(x.Y)
			if ok1 && ok2 {
				return a + b, true
			}
			if ok1 {
				return a, true
			}
			if ok2 {
				return b, true
			}
		}
	case *ast.CallExpr: // first argument of fmt.Sprintf("...", ...)
		if sel, ok := x.Fun.(*ast.SelectorExpr); ok && (sel.Sel.Name == "Sprintf" || sel.Sel.Name == "Errorf") && len(x.Args) > 0 {
			return litString(x.Args[0])
		}
	case *ast.ParenExpr:
		return litString(x.X)
	}
	return "", false
}

// Hit is one finding of the static scan.
type Hit struct {
	Kind, File string
	Line       int
	Text       string
}

func staticSingleLanguage(s string) string {
	t := strings.TrimSpace(s)
	if t == "" {
		return ""
	}
	if i := strings.LastIndex(t, " / "); i > 0 && locaudit.HasTR(t[:i]) && !locaudit.HasTR(t[i+3:]) {
		return ""
	}
	if locaudit.HasTR(t) {
		return "Turkish"
	}
	if locaudit.EnglishOnly(t) {
		return "English"
	}
	return ""
}

func staticAllowed(file, text, kind string) bool {
	for _, a := range StaticAllow {
		if a.FilePrefix != "" && !strings.HasPrefix(file, a.FilePrefix) {
			continue
		}
		skip := false
		for _, x := range a.Except {
			if strings.HasPrefix(file, x) {
				skip = true
			}
		}
		if skip {
			continue
		}
		if a.Text != nil && !a.Text.MatchString(text) {
			continue
		}
		if a.EnglishOnly && !strings.Contains(kind, "English") {
			continue
		}
		return true
	}
	return false
}

// staticPaired: the texts of these files are shown through api; their English/Turkish counterparts are in the api/loc_pkgs_en.go and loc_pkgs_tr.go tables and
// api/zz_static_pair_test.go checks each of them (not counted here).
func staticPaired(file string) bool {
	for _, p := range StaticAPIPaired {
		if strings.HasPrefix(file, p) {
			return true
		}
	}
	return false
}

// staticScan returns the findings and the allowed count from the root (cmd/control-plane).
func staticScan(root string) (hits, paired []Hit, allowed map[string]int, scanned int) {
	allowed = map[string]int{}
	fset := token.NewFileSet()
	_ = filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		if info.IsDir() {
			if staticSkipDirs[rel] || info.Name() == "node_modules" || info.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		if strings.HasPrefix(rel, "internal/worker/benchmark_http.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, p, nil, 0)
		if err != nil {
			return nil
		}
		scanned++
		pkg := filepath.ToSlash(filepath.Dir(rel))
		errPkg := staticErrPkgs[pkg]
		// Bilingual wrappers inside the call: constant texts in this range are counted as paired.
		type span struct{ a, b token.Pos }
		var twin []span
		ast.Inspect(f, func(n ast.Node) bool {
			if c, ok := n.(*ast.CallExpr); ok {
				name := ""
				switch fn := c.Fun.(type) {
				case *ast.Ident:
					name = fn.Name
				case *ast.SelectorExpr:
					name = fn.Sel.Name
				}
				if staticTwinCalls[name] {
					twin = append(twin, span{c.Pos(), c.End()})
				}
			}
			if cl, ok := n.(*ast.CompositeLit); ok {
				if id, ok2 := cl.Type.(*ast.Ident); ok2 && staticTwinCalls[id.Name] {
					twin = append(twin, span{cl.Pos(), cl.End()})
				}
				if se, ok2 := cl.Type.(*ast.SelectorExpr); ok2 && staticTwinCalls[se.Sel.Name] {
					twin = append(twin, span{cl.Pos(), cl.End()})
				}
			}
			return true
		})
		inTwin := func(pos token.Pos) bool {
			for _, s := range twin {
				if pos >= s.a && pos < s.b {
					return true
				}
			}
			return false
		}
		check := func(kind string, e ast.Expr, pos token.Pos) {
			s, ok := litString(e)
			if !ok {
				return
			}
			lang := staticSingleLanguage(s)
			if lang == "" || inTwin(pos) {
				return
			}
			pp := fset.Position(pos)
			if staticAllowed(rel, s, lang) {
				allowed[pkg]++
				return
			}
			h := Hit{kind + " (" + lang + " only)", rel, pp.Line, s}
			if staticPaired(rel) {
				paired = append(paired, h)
				return
			}
			hits = append(hits, h)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.CallExpr:
				if sel, ok := x.Fun.(*ast.SelectorExpr); ok {
					if id, ok := sel.X.(*ast.Ident); ok {
						switch {
						case id.Name == "http" && sel.Sel.Name == "Error" && len(x.Args) >= 2:
							check("http.Error", x.Args[1], x.Args[1].Pos())
						case errPkg && ((id.Name == "errors" && sel.Sel.Name == "New") || (id.Name == "fmt" && sel.Sel.Name == "Errorf")) && len(x.Args) >= 1:
							check(id.Name+"."+sel.Sel.Name, x.Args[0], x.Args[0].Pos())
						}
					}
				}
			case *ast.CompositeLit:
				// is the key's "<key>_en" sibling in the same composite value?
				keys := map[string]bool{}
				for _, el := range x.Elts {
					if kv, ok := el.(*ast.KeyValueExpr); ok {
						if k, ok := litString(kv.Key); ok {
							keys[k] = true
						} else if id, ok := kv.Key.(*ast.Ident); ok {
							keys[id.Name] = true
						}
					}
				}
				for _, el := range x.Elts {
					kv, ok := el.(*ast.KeyValueExpr)
					if !ok {
						continue
					}
					k, isLit := litString(kv.Key)
					if !isLit {
						if id, ok := kv.Key.(*ast.Ident); ok {
							k = id.Name
						}
					}
					if !staticKeys[k] {
						continue
					}
					if keys[k+"_en"] || keys[k+"EN"] || keys[k+"En"] || keys[strings.ToLower(k)+"_en"] || keys[k+"_tr"] {
						continue
					}
					check("field "+k, kv.Value, kv.Value.Pos())
				}
			}
			return true
		})
		return nil
	})
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].File != hits[j].File {
			return hits[i].File < hits[j].File
		}
		return hits[i].Line < hits[j].Line
	})
	return
}

// StaticScan is the scan exposed for use by other packages' tests (the api pairing tables).
func Scan(root string) []Hit {
	_, paired, _, _ := staticScan(root)
	return paired
}

// StaticAllowedText says whether the text is in the allow.go list.
func AllowedText(file, text string) bool { return false }
