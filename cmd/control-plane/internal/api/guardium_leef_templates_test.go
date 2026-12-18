// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/guardiumtpl"
)

// The two templates shown on the Live Flow screen come from the same source as the document; the no-latency one has no latency variable, and in both SQL is the last field.
func TestLeefTemplatesForTheLiveScreen(t *testing.T) {
	got := leefTemplates()
	std, delayed := got["standard"].(string), got["with_delayed"].(string)
	if std != guardiumtpl.Template(false) || delayed != guardiumtpl.Template(true) {
		t.Fatal("ekrandaki şablon guardiumtpl'den üretilmeli")
	}
	vars := got["delayed_vars"].([]string)
	if len(vars) != 5 {
		t.Fatalf("gecikmeli değişkenler: %v", vars)
	}
	for _, v := range vars {
		if strings.Contains(std, v+"|") || !strings.Contains(delayed, v+"|") {
			t.Fatalf("%s: gecikmesiz şablonda olmamalı, gecikmelide olmalı", v)
		}
	}
	for _, tpl := range []string{std, delayed} {
		if !strings.HasPrefix(tpl, "LEEF:1.0|") || !strings.HasSuffix(tpl, "|sql=%%SQLString") || strings.ContainsAny(tpl, "\r\n") {
			t.Fatalf("şablon tek satır LEEF olmalı ve SQL ile bitmeli: %s", tpl)
		}
	}
}
