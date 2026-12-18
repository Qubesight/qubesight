// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"encoding/json"
	"fmt"

	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/apidocs"
)

// 2.0.125: the "no null where an array is required" check against the OpenAPI schema. In Go a nil slice is written to JSON as null; the UI reads .length / .join / .map and
// the page crashes (2.0.124 lab: "New automation"). The helper walks the response schema in the document and reports with path information wherever it sees null where the schema says array.

// openapiDoc is the combined OpenAPI document (built once in the test).
func openapiDoc(t testing.TB) map[string]any {
	t.Helper()
	doc, err := apidocs.Merge()
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

func derefSchema(doc map[string]any, s any) map[string]any {
	m, _ := s.(map[string]any)
	for i := 0; i < 20 && m != nil; i++ {
		ref, ok := m["$ref"].(string)
		if !ok {
			return m
		}
		cur := any(doc)
		for _, p := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
			mm, _ := cur.(map[string]any)
			cur = mm[p]
		}
		m, _ = cur.(map[string]any)
	}
	return m
}

// findNullArrays returns the paths in the value (decoded from JSON) that the schema says are array but came as null. Fields with nullable: true are skipped.
func findNullArrays(doc map[string]any, schema any, v any, path string) []string {
	s := derefSchema(doc, schema)
	if s == nil {
		return nil
	}
	var out []string
	if all, ok := s["allOf"].([]any); ok {
		for _, part := range all {
			out = append(out, findNullArrays(doc, part, v, path)...)
		}
	}
	isArr := s["type"] == "array" || (s["type"] == nil && s["items"] != nil)
	if v == nil {
		if isArr && s["nullable"] != true {
			out = append(out, path)
		}
		return out
	}
	switch x := v.(type) {
	case []any:
		if items := s["items"]; items != nil {
			for i, e := range x {
				out = append(out, findNullArrays(doc, items, e, fmt.Sprintf("%s[%d]", path, i))...)
			}
		}
	case map[string]any:
		props, _ := s["properties"].(map[string]any)
		for k, ps := range props {
			if pv, present := x[k]; present {
				out = append(out, findNullArrays(doc, ps, pv, path+"."+k)...)
			}
		}
		if ap, ok := s["additionalProperties"].(map[string]any); ok {
			for k, pv := range x {
				if _, named := props[k]; !named {
					out = append(out, findNullArrays(doc, ap, pv, path+"."+k)...)
				}
			}
		}
	}
	return out
}

// responseSchema is the JSON response schema for (path template, method, status) in the document.
func responseSchema(doc map[string]any, tpl, method, status string) any {
	paths, _ := doc["paths"].(map[string]any)
	item, _ := paths[tpl].(map[string]any)
	op, _ := item[strings.ToLower(method)].(map[string]any)
	resps, _ := op["responses"].(map[string]any)
	r := derefSchema(doc, resps[status])
	content, _ := r["content"].(map[string]any)
	js, _ := content["application/json"].(map[string]any)
	return js["schema"]
}

// assertNoNullArrays checks the body against the schema.
func assertNoNullArrays(t testing.TB, doc map[string]any, tpl, method, status string, body []byte) {
	t.Helper()
	sc := responseSchema(doc, tpl, method, status)
	if sc == nil {
		return
	}
	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		return
	}
	for _, p := range findNullArrays(doc, sc, v, "$") {
		t.Errorf("%s %s (%s): şemada dizi olan %s null döndü", method, tpl, status, p)
	}
}

func TestFindNullArraysWalker(t *testing.T) {
	doc := map[string]any{"components": map[string]any{"schemas": map[string]any{
		"Cfg": map[string]any{"type": "object", "properties": map[string]any{
			"tables": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			"ok":     map[string]any{"type": "array", "nullable": true, "items": map[string]any{"type": "string"}},
		}},
	}}}
	sch := map[string]any{"type": "object", "properties": map[string]any{
		"config": map[string]any{"$ref": "#/components/schemas/Cfg"},
		"list":   map[string]any{"type": "array", "items": map[string]any{"$ref": "#/components/schemas/Cfg"}},
	}}
	var v any
	_ = json.Unmarshal([]byte(`{"config":{"tables":null,"ok":null},"list":[{"tables":[]},{"tables":null}]}`), &v)
	got := findNullArrays(doc, sch, v, "$")
	if len(got) != 2 {
		t.Fatalf("beklenen 2 bulgu (config.tables, list[1].tables), gelen: %v", got)
	}
	var v2 any
	_ = json.Unmarshal([]byte(`{"config":{"tables":[],"ok":null},"list":[]}`), &v2)
	if g := findNullArrays(doc, sch, v2, "$"); len(g) != 0 {
		t.Fatalf("temiz yanıt bulgu vermemeli: %v", g)
	}
	var v3 any
	_ = json.Unmarshal([]byte(`{"list":null}`), &v3)
	if g := findNullArrays(doc, sch, v3, "$"); len(g) != 1 {
		t.Fatalf("null liste yakalanmalı: %v", g)
	}
}

// sweepPrefixes: the new endpoints of 2.0.119-2.0.124 (directory, ticket, compliance, AI jobs/center, report alarm/delivery, automation, sensitive data AI analysis).
var sweepPrefixes = []string{
	"/api/v1/automations", "/api/v1/person-tickets", "/api/v1/ai/", "/api/v1/assurance/compliance/", "/api/v1/assurance/identity/directory/",
	"/api/v1/assurance/report-alerts", "/api/v1/assurance/sensitive/ai-review/", "/api/v1/reports/deliveries", "/api/v1/analysis/assistant/local-wait",
}

func collectNulls(v any, path string) []string {
	var out []string
	switch x := v.(type) {
	case nil:
		out = append(out, path)
	case []any:
		for i, e := range x {
			if i > 2 {
				break
			}
			out = append(out, collectNulls(e, path+"[]")...)
		}
	case map[string]any:
		for k, e := range x {
			out = append(out, collectNulls(e, path+"."+k)...)
		}
	}
	return out
}

// nullAllowed: time fields for which "not yet happened" is meaningful may be null (..._at, ..._until, ..._from, ..._to or those beginning with last_/next_).
func nullAllowed(path string) bool {
	k := path[strings.LastIndex(path, ".")+1:]
	for _, suf := range []string{"_at", "_until", "_from", "_to"} {
		if strings.HasSuffix(k, suf) {
			return true
		}
	}
	return false
}
