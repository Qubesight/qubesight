// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"
)

// Worker twin of the control-plane test. The licence gate fails closed (OSS phase A). Every Enterprise background job asks capabilities.Licensed() each round, so the licence
// manager must be loaded and the check installed BEFORE anything that can start such a job. Before 2.0.140 SetLicenseCheck ran after
// assurance.Start, Guardium schedulers and the dashboard roll-up: a licensed install saw "not licensed" for its first seconds.
//
// Allowed before the check: calls that cannot reach an Enterprise decision (listed with the reason).
var startBeforeLicenceAllowed = map[string]string{
	"StartWorkerBeat":    "worker heartbeat for cluster status (Community)",
	"NewGuardiumManager": "constructor only, starts no goroutine (checked); the Guardium schedulers start via gm.Start* after the check",
}

func TestWorkerLicenceCheckInstalledBeforeAnyStarter(t *testing.T) {
	assertLicenceCheckFirst(t, "main.go", "main")
}

func assertLicenceCheckFirst(t *testing.T, file, fn string) {
	t.Helper()
	src, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, file, src, 0)
	if err != nil {
		t.Fatal(err)
	}
	var body *ast.BlockStmt
	for _, d := range f.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Name.Name == fn && fd.Recv == nil {
			body = fd.Body
		}
	}
	if body == nil {
		t.Fatalf("%s: func %s not found", file, fn)
	}
	check := token.NoPos
	type call struct {
		pos  token.Pos
		name string
	}
	var starters []call
	ast.Inspect(body, func(n ast.Node) bool {
		ce, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		var name string
		switch fun := ce.Fun.(type) {
		case *ast.SelectorExpr:
			name = fun.Sel.Name
			// The licence manager's own refreshers feed the licence; they are not consumers of the gate.
			if id, ok := fun.X.(*ast.Ident); ok && id.Name == "licMgr" {
				return true
			}
		case *ast.Ident:
			name = fun.Name
		}
		switch {
		case name == "SetLicenseCheck":
			if check == token.NoPos || ce.Pos() < check {
				check = ce.Pos()
			}
		case strings.HasPrefix(name, "Start"), name == "NewAssurance", name == "NewGuardiumManager":
			starters = append(starters, call{ce.Pos(), name})
		}
		return true
	})
	if check == token.NoPos {
		t.Fatalf("%s: capabilities.SetLicenseCheck is not called in %s", file, fn)
	}
	for _, c := range starters {
		if c.pos < check {
			if _, ok := startBeforeLicenceAllowed[c.name]; ok {
				continue
			}
			t.Errorf("%s:%d: %s runs before capabilities.SetLicenseCheck (line %d): a licensed install would see 'not licensed' at start",
				file, fset.Position(c.pos).Line, c.name, fset.Position(check).Line)
		}
	}
}
