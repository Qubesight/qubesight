// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"go/ast"
	"go/parser"
	"go/token"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"os"
)

// 2.0.139 rc1 #31: a point-in-time fact carries an RFC 3339 "at" and no time zone word in its text.
func TestScanBasisLastScanIsMachineTime(t *testing.T) {
	at := time.Date(2026, 11, 25, 15, 48, 0, 0, time.FixedZone("x", 3*3600))
	it := &ScoreItem{}
	addScanBasis(it, &ScanSummary{LastScanAt: &at, Targets: ScanTargetCounts{Total: 2, OK: 1}})
	var f *ScoreFact
	for i := range it.Facts {
		if it.Facts[i].Label.EN == "Last scan" {
			f = &it.Facts[i]
		}
	}
	if f == nil {
		t.Fatalf("no last-scan fact: %+v", it.Facts)
	}
	if f.At != "2026-11-25T12:48:00Z" || f.Value != f.At || strings.Contains(f.Value, "UTC") {
		t.Fatalf("last-scan fact: %+v", *f)
	}
	if _, err := time.Parse(time.RFC3339, f.At); err != nil {
		t.Fatal(err)
	}
}

// 2.0.139 rc1 #29: user-facing TR/EN texts (L/Lf/errL/fact... arguments) of the SoD checks and the overview name the access
// manager role by its label, never by the role code.
// sodRoleWordRe: the admin role code used as a word ("admin performed ...") and "account manager", which is not the role's English
// label (access manager), in the SoD/overview sentences (rc3 RB2).
var sodRoleWordRe = regexp.MustCompile(`(?i)(^|[\s(])admin([\s,.)]|$)|account manager\b`)

func TestSoDTextsUseRoleLabels(t *testing.T) {
	textFuncs := map[string]bool{"L": true, "Lf": true, "errL": true, "errLf": true, "fact": true, "factL": true, "factYN": true, "factCode": true, "factAt": true}
	for _, file := range []string{"assurance_identity_sod_ee.go", "assurance_overview.go"} {
		if _, err := os.Stat(file); err != nil && strings.HasSuffix(file, "_ee.go") {
			continue // Enterprise file: absent in the Community build and in the exported tree
		}
		fset := token.NewFileSet()
		af, err := parser.ParseFile(fset, file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(af, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			id, ok := call.Fun.(*ast.Ident)
			if !ok || !textFuncs[id.Name] {
				return true
			}
			ast.Inspect(call, func(m ast.Node) bool {
				if lit, ok := m.(*ast.BasicLit); ok && lit.Kind == token.STRING {
					v, _ := strconv.Unquote(lit.Value)
					if strings.Contains(v, "access_manager") || sodRoleWordRe.MatchString(v) {
						t.Errorf("%s: raw role code or a wrong role word in a user text: %q", fset.Position(lit.Pos()), v)
					}
				}
				return true
			})
			return true
		})
	}
}
