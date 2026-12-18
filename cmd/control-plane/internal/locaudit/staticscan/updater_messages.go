// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package staticscan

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
)

// UpdaterMessages extracts the English messages of the update service (internal/updater) and the patch package (internal/patch) that can reach the UI:
// errors.New / fmt.Errorf constant texts, the third argument of writeErr, and the Message/Reason/Detail/Error/Step/Hint fields.
// Format verbs are filled with sample values (%s -> x, %d -> 1, %w/%v -> x, %q -> "x"); the UI's translation layer (ui/src/lib/updaterText.ts) must translate all
// of them without falling back to the generic "technical detail" fallback (ui/scripts/fix133-ui.test.cjs).
func UpdaterMessages(root string) []string {
	set := map[string]bool{}
	fset := token.NewFileSet()
	verbs := regexp.MustCompile(`%[-+# 0-9.]*[wsdvqxXtfgT]`)
	fill := func(s string) string {
		return verbs.ReplaceAllStringFunc(s, func(v string) string {
			switch v[len(v)-1] {
			case 'd':
				return "1"
			case 'q':
				return `"x"`
			}
			return "x"
		})
	}
	keys := map[string]bool{"Message": true, "Reason": true, "Detail": true, "Error": true, "Step": true, "Hint": true, "message": true, "reason": true, "detail": true, "error": true, "step": true}
	for _, dir := range []string{"internal/updater", "internal/patch"} {
		_ = filepath.Walk(filepath.Join(root, dir), func(p string, info os.FileInfo, err error) error {
			if err != nil || info.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return nil
			}
			f, err := parser.ParseFile(fset, p, nil, 0)
			if err != nil {
				return nil
			}
			add := func(e ast.Expr) {
				s, ok := litString(e)
				if !ok {
					return
				}
				s = strings.TrimSpace(fill(s))
				if len(s) < 4 || !strings.Contains(s, " ") {
					return
				}
				set[s] = true
			}
			ast.Inspect(f, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.CallExpr:
					name, pkg := "", ""
					switch fn := x.Fun.(type) {
					case *ast.Ident:
						name = fn.Name
					case *ast.SelectorExpr:
						name = fn.Sel.Name
						if id, ok := fn.X.(*ast.Ident); ok {
							pkg = id.Name
						}
					}
					switch {
					case (pkg == "errors" && name == "New") || (pkg == "fmt" && name == "Errorf"):
						if len(x.Args) > 0 {
							add(x.Args[0])
						}
					case name == "writeErr" && len(x.Args) >= 4:
						add(x.Args[3])
					}
				case *ast.KeyValueExpr:
					k := ""
					if id, ok := x.Key.(*ast.Ident); ok {
						k = id.Name
					} else if s, ok := litString(x.Key); ok {
						k = s
					}
					if keys[k] {
						add(x.Value)
					}
				}
				return true
			})
			return nil
		})
	}
	out := make([]string, 0, len(set))
	for s := range set {
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

var _ = strconv.Itoa
