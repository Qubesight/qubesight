// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package apidocs

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/auth"
)

var methods = []string{"get", "post", "put", "patch", "delete"}

// route is a registered path found in the source code; if Method is empty the path accepts every method (the handler chooses the method).
type route struct {
	Method string
	Path   string
	File   string
}

var (
	// mux.HandleFunc("GET /api/v1/x", ...), http.Handle("/x", ...), register("/api/v1/worker/x", ...)
	reRegister = regexp.MustCompile(`(?:HandleFunc|Handle|register)\(\s*"((?:GET|POST|PUT|PATCH|DELETE) )?(/[^"]*)"`)
	// Path lists in main.go (e.g. archive restore proxy paths): only one "/api/..." string on the line.
	reListEntry = regexp.MustCompile(`^\s*"(/api/[^"]+)",\s*(//.*)?$`)
	// Go 1.22 patterns: the {$} end and the {name...} wildcard -> OpenAPI {name}
	reTrailAny = regexp.MustCompile(`\{([A-Za-z0-9_]+)\.\.\.\}`)
)

// registeredRoutes extracts all the registered HTTP paths of the control plane from the source code (main.go + internal/api).
func registeredRoutes(t *testing.T) []route {
	t.Helper()
	files := []string{filepath.Join("..", "..", "main.go")}
	apiFiles, err := filepath.Glob(filepath.Join("..", "api", "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	files = append(files, apiFiles...)
	// Main-package route files of the edition split (cloud ingest registers its routes in cloud_ingest_ee.go / cloud_ingest_ce.go).
	if mainFiles, err := filepath.Glob(filepath.Join("..", "..", "cloud_ingest_*.go")); err == nil {
		files = append(files, mainFiles...)
	}
	// Guardium management (round 6): guardium_mgmt_routes_ee.go registers the handlers, guardium_mgmt_routes_ce.go lists the same paths (501).
	if mainFiles, err := filepath.Glob(filepath.Join("..", "..", "guardium_mgmt_routes_*.go")); err == nil {
		files = append(files, mainFiles...)
	}
	seen := map[string]bool{}
	var out []route
	add := func(method, path, file string) {
		path = strings.TrimSuffix(path, "{$}")
		path = reTrailAny.ReplaceAllString(path, "{$1}")
		key := method + " " + path
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, route{Method: strings.ToLower(method), Path: path, File: filepath.Base(file)})
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range reRegister.FindAllStringSubmatch(string(raw), -1) {
			add(strings.TrimSpace(m[1]), m[2], f)
		}
		if b := filepath.Base(f); b == "main.go" || b == "guardium_mgmt_routes_ce.go" {
			for _, line := range strings.Split(string(raw), "\n") {
				if m := reListEntry.FindStringSubmatch(line); m != nil {
					add("", m[1], f)
				}
			}
		}
	}
	// SSO redirect paths registered with a constant.
	add("", auth.SSOAuthorizePath, "main.go")
	add("", auth.SSOCallbackPath, "main.go")
	add("GET", SpecPath, "main.go")
	sort.Slice(out, func(i, j int) bool { return out[i].Path+out[i].Method < out[j].Path+out[j].Method })
	return out
}

func specPaths(t *testing.T) map[string]map[string]any {
	t.Helper()
	doc, err := Merge()
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]map[string]any{}
	for p, v := range doc["paths"].(map[string]any) {
		ops, _ := v.(map[string]any)
		out[p] = ops
	}
	return out
}

// Every registered path must be in the document: when a new endpoint is added its documentation is added to openapi/*.yaml in the same change.
func TestEveryRouteIsDocumented(t *testing.T) {
	paths := specPaths(t)
	routes := registeredRoutes(t)
	if len(routes) < 100 {
		t.Fatalf("yol taraması şüpheli derecede az yol buldu (%d); kayıt biçimi değişmiş olabilir", len(routes))
	}
	var missing []string
	for _, r := range routes {
		switch {
		case strings.HasSuffix(r.Path, "/") && r.Path != "/":
			// Prefix registration (the handler separates the sub-paths): the document must have at least one path starting with this prefix.
			found := false
			for p := range paths {
				if strings.HasPrefix(p, r.Path) {
					found = true
					break
				}
			}
			if !found {
				missing = append(missing, "prefix "+r.Path+" ("+r.File+")")
			}
		case r.Method == "":
			ops, ok := paths[r.Path]
			if !ok || !hasOperation(ops) {
				missing = append(missing, "ANY "+r.Path+" ("+r.File+")")
			}
		default:
			ops, ok := paths[r.Path]
			if !ok || ops[r.Method] == nil {
				missing = append(missing, strings.ToUpper(r.Method)+" "+r.Path+" ("+r.File+")")
			}
		}
	}
	if len(missing) > 0 {
		t.Fatalf("belgelenmemiş %d yol (internal/apidocs/openapi/*.yaml'a ekleyin):\n  %s", len(missing), strings.Join(missing, "\n  "))
	}
}

func hasOperation(ops map[string]any) bool {
	for _, m := range methods {
		if ops[m] != nil {
			return true
		}
	}
	return false
}

var rePathParam = regexp.MustCompile(`\{([^}]+)\}`)

// Every operation must be complete: summary, tag, at least one response, path parameters defined; an operation marked public must really be a path reachable
// without authentication (and vice versa).
func TestOperationsAreComplete(t *testing.T) {
	doc, err := Merge()
	if err != nil {
		t.Fatal(err)
	}
	comps, _ := doc["components"].(map[string]any)
	shared, _ := comps["parameters"].(map[string]any)
	paramNames := func(v any) map[string]bool { return paramNamesWith(v, shared) }
	var problems []string
	for path, ops := range specPaths(t) {
		pathLevel := paramNames(ops["parameters"])
		for _, m := range methods {
			raw := ops[m]
			if raw == nil {
				continue
			}
			op, _ := raw.(map[string]any)
			id := strings.ToUpper(m) + " " + path
			if s, _ := op["summary"].(string); strings.TrimSpace(s) == "" {
				problems = append(problems, id+": summary yok")
			}
			if tags, _ := op["tags"].([]any); len(tags) == 0 {
				problems = append(problems, id+": tags yok")
			}
			if resp, _ := op["responses"].(map[string]any); len(resp) == 0 {
				problems = append(problems, id+": responses yok")
			}
			declared := paramNames(op["parameters"])
			for k := range pathLevel {
				declared[k] = true
			}
			for _, pm := range rePathParam.FindAllStringSubmatch(path, -1) {
				if !declared["path:"+pm[1]] {
					problems = append(problems, id+": yol parametresi tanımlı değil: "+pm[1])
				}
			}
			sec, hasSec := op["security"]
			public := hasSec && sec != nil && len(sec.([]any)) == 0
			if public != auth.IsPublicEndpoint(path) {
				problems = append(problems, id+": herkese açık işareti (security: []) kimlik doğrulama ara katmanıyla uyuşmuyor")
			}
		}
	}
	sort.Strings(problems)
	if len(problems) > 0 {
		t.Fatalf("%d belge sorunu:\n  %s", len(problems), strings.Join(problems, "\n  "))
	}
}

// paramNamesWith are the "in:name" pairs in the parameter list; #/components/parameters/... references are resolved from the common definition.
func paramNamesWith(v any, shared map[string]any) map[string]bool {
	out := map[string]bool{}
	list, _ := v.([]any)
	for _, p := range list {
		pm, _ := p.(map[string]any)
		if ref, ok := pm["$ref"].(string); ok {
			out["ref:"+ref] = true
			if def, ok := shared[strings.TrimPrefix(ref, "#/components/parameters/")].(map[string]any); ok {
				pm = def
			} else {
				continue
			}
		}
		in, _ := pm["in"].(string)
		name, _ := pm["name"].(string)
		out[in+":"+name] = true
	}
	return out
}

func TestSpecServesAsJSON(t *testing.T) {
	b, err := Spec()
	if err != nil || len(b) == 0 || !strings.Contains(string(b), `"openapi":"3.0.3"`) {
		t.Fatalf("belge JSON olarak üretilemedi: %v", err)
	}
}

// Every operation in the document must correspond to a really registered path: an endpoint that was removed or whose method was narrowed must not stay in the document.
func TestNoStaleDocumentation(t *testing.T) {
	routes := registeredRoutes(t)
	exact := map[string]map[string]bool{} // path -> methods ("" = every method)
	var prefixes []string
	for _, r := range routes {
		if strings.HasSuffix(r.Path, "/") && r.Path != "/" {
			prefixes = append(prefixes, r.Path)
			continue
		}
		if exact[r.Path] == nil {
			exact[r.Path] = map[string]bool{}
		}
		exact[r.Path][r.Method] = true
	}
	var stale []string
	for path, ops := range specPaths(t) {
		for _, m := range methods {
			if ops[m] == nil {
				continue
			}
			ms, ok := exact[path]
			switch {
			case ok && (ms[""] || ms[m]):
				continue
			case ok:
				stale = append(stale, strings.ToUpper(m)+" "+path+" (yol kayıtlı, bu yöntem değil)")
				continue
			}
			covered := false
			for _, p := range prefixes {
				if strings.HasPrefix(path, p) {
					covered = true
					break
				}
			}
			if !covered {
				stale = append(stale, strings.ToUpper(m)+" "+path)
			}
		}
	}
	sort.Strings(stale)
	if len(stale) > 0 {
		t.Fatalf("belgede olup kayıtlı olmayan %d işlem:\n  %s", len(stale), strings.Join(stale, "\n  "))
	}
}
