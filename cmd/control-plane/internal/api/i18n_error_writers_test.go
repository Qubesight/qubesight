// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// 2.0.111 (open-findings sweep): no handler may answer with a Turkish-only error. writeJSONError / http.Error write one text for both
// languages, so a Turkish literal in their message reaches the English UI as is; bilingual texts go through writeJSONErrorLoc /
// writeJSONErrorFrom (error_en, detail_en). The scan found one such site ("Back up now" busy, backup_now.go).
func TestNoTurkishOnlyErrorWriters(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("glob: %v", err)
	}
	var miss []string
	calls := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		fset := token.NewFileSet()
		af, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		ast.Inspect(af, func(nd ast.Node) bool {
			c, ok := nd.(*ast.CallExpr)
			if !ok {
				return true
			}
			var msg ast.Expr
			switch callName(c) {
			case "writeJSONError":
				if len(c.Args) == 3 {
					msg = c.Args[2]
				}
			case "http.Error":
				if len(c.Args) >= 2 {
					msg = c.Args[1]
				}
			}
			if msg == nil {
				return true
			}
			calls++
			ast.Inspect(msg, func(m ast.Node) bool {
				if b, ok := m.(*ast.BasicLit); ok && b.Kind == token.STRING {
					if s, _ := strconv.Unquote(b.Value); looksTurkish(s) {
						miss = append(miss, fset.Position(b.Pos()).String()+"  "+strconv.Quote(s))
					}
				}
				return true
			})
			return true
		})
	}
	if calls < 1 {
		t.Fatalf("scan found only %d error writer calls: parsing broken", calls)
	}
	if len(miss) > 0 {
		t.Errorf("Turkish-only error responses (use writeJSONErrorLoc/writeJSONErrorFrom with English):\n%s", strings.Join(miss, "\n"))
	}
}

func TestBackupNowBusyIsBilingual(t *testing.T) {
	j := &BackupNowJob{StartedBy: "admin1", StartedAt: time.Date(2026, 11, 25, 8, 0, 0, 0, time.UTC), Node: "node-1"}
	e := newBackupNowBusy(j)
	l := locOfErr(e)
	if !strings.Contains(l.TR, "Şimdi yedekle") || l.EN != `a "Back up now" job is running (started by admin1, 25 Nov 2026 08:00:00 UTC, node-1)` {
		t.Fatalf("busy: %+v", l)
	}
	if n := backupNowBusyLoc(nil); n.EN == "" || looksTurkish(n.EN) {
		t.Fatalf("busy nil: %+v", n)
	}
}
