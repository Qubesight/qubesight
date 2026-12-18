// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package apidocs is the control plane's HTTP API document (OpenAPI 3.0, English). The document is built from openapi/*.yaml parts:
// 00-base.yaml holds the general information, the security schemes and the common components; every other file adds the endpoints (paths) of one area and,
// if needed, its own components. The parts are embedded in the binary and merged into a single document at start-up.
//
// Rule: when a new endpoint is added, its documentation is added here in the same change. TestEveryRouteIsDocumented finds every registered path
// from the source code and fails if a path is missing from the document.
package apidocs

import (
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"sort"
	"strings"
	"sync"

	"github.com/qubesight/control-plane/internal/locerr"
	"gopkg.in/yaml.v3"
)

//go:embed openapi/*.yaml
var fragments embed.FS

// SpecPath is the path at which the merged document is served (it requires a session; the authentication middleware protects it).
const SpecPath = "/api/v1/docs/openapi.json"

var (
	once    sync.Once
	merged  []byte
	mergeEr error
)

// Spec returns the merged OpenAPI document as JSON.
func Spec() ([]byte, error) {
	once.Do(func() {
		doc, err := Merge()
		if err != nil {
			mergeEr = err
			return
		}
		merged, mergeEr = json.Marshal(doc)
	})
	return merged, mergeEr
}

// Merge merges the parts into a single document in file name order. It returns an error if the same path+method or a component with the same name is defined twice.
func Merge() (map[string]any, error) {
	names, err := fs.Glob(fragments, "openapi/*.yaml")
	if err != nil {
		return nil, err
	}
	sort.Strings(names)
	var doc map[string]any
	for _, name := range names {
		raw, err := fragments.ReadFile(name)
		if err != nil {
			return nil, err
		}
		var part map[string]any
		if err := yaml.Unmarshal(raw, &part); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		if doc == nil {
			if _, ok := part["openapi"]; !ok {
				return nil, fmt.Errorf("%s: ilk parça (00-base.yaml) openapi başlığını taşımalı", name)
			}
			doc = part
			if doc["paths"] == nil {
				doc["paths"] = map[string]any{}
			}
			continue
		}
		if err := mergePart(doc, part, name); err != nil {
			return nil, err
		}
	}
	if doc == nil {
		return nil, fmt.Errorf("openapi parçası yok")
	}
	return doc, nil
}

func mergePart(doc, part map[string]any, name string) error {
	for key, val := range part {
		switch key {
		case "paths":
			dst := doc["paths"].(map[string]any)
			src, _ := val.(map[string]any)
			for path, ops := range src {
				opsMap, _ := ops.(map[string]any)
				existing, ok := dst[path].(map[string]any)
				if !ok {
					dst[path] = opsMap
					continue
				}
				for method, op := range opsMap {
					if _, dup := existing[method]; dup {
						return fmt.Errorf("%s: %s %s iki kez tanımlı", name, strings.ToUpper(method), path)
					}
					existing[method] = op
				}
			}
		case "components":
			comps, _ := doc["components"].(map[string]any)
			if comps == nil {
				comps = map[string]any{}
				doc["components"] = comps
			}
			src, _ := val.(map[string]any)
			for kind, items := range src {
				dstKind, _ := comps[kind].(map[string]any)
				if dstKind == nil {
					dstKind = map[string]any{}
					comps[kind] = dstKind
				}
				itemMap, _ := items.(map[string]any)
				for n, v := range itemMap {
					if _, dup := dstKind[n]; dup {
						return fmt.Errorf("%s: components.%s.%s iki kez tanımlı", name, kind, n)
					}
					dstKind[n] = v
				}
			}
		case "tags":
			list, _ := doc["tags"].([]any)
			add, _ := val.([]any)
			doc["tags"] = append(list, add...)
		default:
			return fmt.Errorf("%s: alan parçasında yalnız paths, components ve tags olabilir (%q)", name, key)
		}
	}
	return nil
}

// Handler serves the merged document.
func Handler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		locerr.MethodNotAllowed(w)
		return
	}
	b, err := Spec()
	if err != nil {
		http.Error(w, "api documentation unavailable", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(b)
}
