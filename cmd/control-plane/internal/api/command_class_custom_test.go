// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"strings"
	"testing"
)

func TestCommandOverridesApplyAndGroups(t *testing.T) {
	defer applyCommandOverrides(nil)
	if strings.Contains(opVerbExprNow(), "QSFOO") {
		t.Fatal("başlangıçta özel fiil olmamalı")
	}
	ov := []commandOverride{{Verb: "QSFOO", Class: "DCL", By: "admin"}, {Verb: "GRANT", Class: "ADMIN", By: "admin"}}
	applyCommandOverrides(ov)
	tab := opClassesNow()
	if tab[0].class != "DCL" || !strings.Contains(tab[0].re, "QSFOO") {
		t.Fatalf("atama yerleşik kuralların önünde olmalı: %+v", tab[0])
	}
	if !strings.Contains(opVerbExprNow(), "QSFOO") {
		t.Fatal("fiil ifadesi atamayı tanımalı")
	}
	if toks := commandClassTokens([]string{"DCL"}); !containsStr(toks, "QSFOO") {
		t.Fatalf("ön süzgeç atanan fiili içermeli: %v", toks)
	}
	gs := commandGroups(ov)
	var dcl, admin *commandGroup
	for i := range gs {
		switch gs[i].Class {
		case "DCL":
			dcl = &gs[i]
		case "ADMIN":
			admin = &gs[i]
		}
	}
	if dcl == nil || admin == nil || dcl.Custom != 1 || dcl.MovedAway != 1 || admin.Custom != 1 {
		t.Fatalf("gruplar yanlış: dcl=%+v admin=%+v", dcl, admin)
	}
	var dml *commandGroup
	for i := range gs {
		if gs[i].Class == "DML" {
			dml = &gs[i]
		}
	}
	if dml == nil || !containsStr(dml.OpClasses, "INSERT") || !containsStr(dml.OpClasses, "DELETE") {
		t.Fatalf("DML = INSERT+UPDATE+DELETE olmalı: %+v", dml)
	}
	applyCommandOverrides(nil)
	if strings.Contains(opVerbExprNow(), "QSFOO") {
		t.Fatal("sıfırlama sonrası özel fiil kalmamalı")
	}
}
