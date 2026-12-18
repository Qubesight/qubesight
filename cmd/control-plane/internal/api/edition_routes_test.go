// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/buildinfo"
	"github.com/qubesight/control-plane/internal/capabilities"
)

// buildFiles: the production Go files of this package that the CURRENT build compiles (build constraints evaluated: the `ee` tag is set exactly
// when the test binary is an Enterprise build). Community builds therefore scan the generated route stubs instead of the Enterprise files, and
// both builds must produce the same inventory (testdata/route_editions.txt).
func buildFiles(t *testing.T) []string {
	t.Helper()
	ctx := build.Default
	ctx.UseAllFiles = false
	if buildinfo.EnterpriseCode {
		ctx.BuildTags = append(append([]string(nil), ctx.BuildTags...), "ee")
	}
	pkg, err := ctx.ImportDir(".", 0)
	if err != nil {
		t.Fatal(err)
	}
	return pkg.GoFiles
}

// Inventory of the edition gate's endpoints. The list is NOT maintained by hand: every mux.HandleFunc/Handle registration of the package is
// read from the source (go/ast), all of them are really called on an unlicensed (Community) setup and the answer is classified:
//   - 501 capability_disabled  -> Enterprise (the capability id is read from the answer)
//   - anything else            -> Community
// The result is compared with testdata/route_editions.txt. A new endpoint that is missing from that file fails the test: whoever adds it
// chooses its edition on purpose (QS_UPDATE_ROUTE_MANIFEST=1 go test -run TestEditionRouteManifest rewrites the file; review the diff).
// An endpoint registered as Enterprise that loses its gate (does not answer 501) or does not open with a licence fails the test too.

type routeInfo struct {
	Method, Path string
}

// pattern: the registration string of the ServeMux.
func (r routeInfo) pattern() string {
	if r.Method == "ANY" {
		return r.Path
	}
	return r.Method + " " + r.Path
}

func (r routeInfo) String() string { return r.Method + " " + r.Path }

// sourceRoutes: the mux registrations with a literal pattern in the production source of the package ("METHOD /path" or "/path"). Registrations
// without a literal are returned as the second result (the test compares them with the known list).
func sourceRoutes(t *testing.T) ([]routeInfo, []string) {
	t.Helper()
	fset := token.NewFileSet()
	files := buildFiles(t)
	var out []routeInfo
	var dynamic []string
	seen := map[string]bool{}
	addRoute := func(pat string) {
		// An endpoint of the separate internal listener (token protected, cluster-internal only): not on the main router.
		if strings.Contains(pat, " /internal/offsite-logs/") {
			return
		}
		ri := routeInfo{Method: "ANY", Path: pat}
		if i := strings.IndexByte(pat, ' '); i > 0 {
			ri = routeInfo{Method: pat[:i], Path: strings.TrimSpace(pat[i+1:])}
		}
		if !seen[ri.String()] {
			seen[ri.String()] = true
			out = append(out, ri)
		}
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		af, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(af, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) < 2 {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || (sel.Sel.Name != "HandleFunc" && sel.Sel.Name != "Handle") {
				return true
			}
			// only registrations on a variable named mux (other HandleFunc calls, e.g. test servers, are not routes of the product)
			if id, ok := sel.X.(*ast.Ident); !ok || id.Name != "mux" {
				return true
			}
			lit, ok := call.Args[0].(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				if be, ok := call.Args[0].(*ast.BinaryExpr); ok && be.Op == token.ADD {
					if pl, ok := be.X.(*ast.BasicLit); ok && pl.Kind == token.STRING {
						if id, ok := be.Y.(*ast.Ident); ok {
							// In "POST /x/"+path, path is a parameter of a helper: expand it from the helper's calls with literal arguments.
							prefix, _ := strconv.Unquote(pl.Value)
							expanded := expandHelperCalls(af, id.Name, prefix)
							if len(expanded) > 0 {
								for _, pat := range expanded {
									addRoute(pat)
								}
								return true
							}
						}
					}
				}
				dynamic = append(dynamic, fmt.Sprintf("%s:%d", f, fset.Position(call.Pos()).Line))
				return true
			}
			pat, _ := strconv.Unquote(lit.Value)
			addRoute(pat)
			return true
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].String() < out[j].String() })
	sort.Strings(dynamic)
	return out, dynamic
}

// expandHelperCalls: for a helper of the form `name := func(path string, ...) { ... "PREFIX"+path ... }` in the file, produces the full
// registration strings from the calls name("literal", ...).
func expandHelperCalls(af *ast.File, param, prefix string) []string {
	// find the helper's name: a function literal bound to a variable, taking param as its first parameter
	var helper string
	ast.Inspect(af, func(n ast.Node) bool {
		as, ok := n.(*ast.AssignStmt)
		if !ok || len(as.Lhs) != 1 || len(as.Rhs) != 1 {
			return true
		}
		fl, ok := as.Rhs[0].(*ast.FuncLit)
		if !ok || len(fl.Type.Params.List) == 0 || len(fl.Type.Params.List[0].Names) == 0 || fl.Type.Params.List[0].Names[0].Name != param {
			return true
		}
		found := false
		ast.Inspect(fl.Body, func(m ast.Node) bool {
			if be, ok := m.(*ast.BinaryExpr); ok && be.Op == token.ADD {
				if pl, ok := be.X.(*ast.BasicLit); ok && pl.Kind == token.STRING {
					if q, _ := strconv.Unquote(pl.Value); q == prefix {
						found = true
					}
				}
			}
			return true
		})
		if found {
			if id, ok := as.Lhs[0].(*ast.Ident); ok {
				helper = id.Name
			}
		}
		return true
	})
	if helper == "" {
		return nil
	}
	var out []string
	ast.Inspect(af, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) == 0 {
			return true
		}
		if id, ok := call.Fun.(*ast.Ident); !ok || id.Name != helper {
			return true
		}
		if l, ok := call.Args[0].(*ast.BasicLit); ok && l.Kind == token.STRING {
			q, _ := strconv.Unquote(l.Value)
			out = append(out, prefix+q)
		}
		return true
	})
	return out
}

// exportedRegisterFuncs: the exported Register*Routes methods on *Assurance (to verify that the test calls all of them).
func exportedRegisterFuncs(t *testing.T) []string {
	t.Helper()
	fset := token.NewFileSet()
	files := buildFiles(t)
	var names []string
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		af, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range af.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Recv == nil || !fd.Name.IsExported() || !strings.HasPrefix(fd.Name.Name, "Register") || !strings.HasSuffix(fd.Name.Name, "Routes") {
				continue
			}
			names = append(names, fd.Name.Name)
		}
	}
	sort.Strings(names)
	return names
}

// buildEditionMux: performs all the Assurance registrations of main.go (in the same order) on a zero-value Assurance.
func buildEditionMux(t *testing.T, reg *capabilities.Registry) (*http.ServeMux, []string) {
	t.Helper()
	a := &Assurance{}
	// services that NewAssurance creates and whose registration depends on them (created here without a database)
	a.Agents = NewAgentService(a)
	a.Flows = NewFlowService(a, a.Agents)
	a.ExplainPrefill = newExplainPrefill(a)
	mux := http.NewServeMux()
	return mux, registerEditionRoutes(t, mux, reg, a)
}

// registerEditionRoutes: the registrations of buildEditionMux on a given mux and Assurance (the equivalence tests use a real one).
func registerEditionRoutes(t *testing.T, mux *http.ServeMux, reg *capabilities.Registry, a *Assurance) []string {
	t.Helper()
	capFn := func(id capabilities.CapabilityID, h http.HandlerFunc) http.HandlerFunc {
		return capabilities.RequireCapabilityFunc(reg, id, h)
	}
	steps := []struct {
		name string
		fn   func()
	}{
		{"RegisterRoutes", func() { a.RegisterRoutes(mux, reg) }},
		{"RegisterPatchRoutes", func() { a.RegisterPatchRoutes(mux) }},
		{"RegisterLogRoutes", func() { a.RegisterLogRoutes(mux, capFn) }},
		{"RegisterBenchmarkRoutes", func() { a.RegisterBenchmarkRoutes(mux) }},
		{"RegisterLifecycleRoutes", func() { a.RegisterLifecycleRoutes(mux) }},
		{"RegisterReportDeliveryRoutes", func() { a.RegisterReportDeliveryRoutes(mux, reg) }},
		{"RegisterReportAlertRoutes", func() { a.RegisterReportAlertRoutes(mux, reg) }},
		{"RegisterAnalysisRoutes", func() { a.RegisterAnalysisRoutes(mux, reg) }},
		{"RegisterAssistantRoutes", func() { a.RegisterAssistantRoutes(mux, reg) }},
		{"RegisterMCPRoutes", func() { a.RegisterMCPRoutes(mux, reg) }},
		{"RegisterMCPKeyRoutes", func() { a.RegisterMCPKeyRoutes(mux, reg) }},
		{"RegisterChangeRoutes", func() { a.RegisterChangeRoutes(mux, reg) }},
		{"RegisterSensitiveReviewRoutes", func() { a.RegisterSensitiveReviewRoutes(mux, reg) }},
		{"RegisterMaskingRoutes", func() { a.RegisterMaskingRoutes(mux, reg) }},
		{"RegisterEntitlementRoutes", func() { a.RegisterEntitlementRoutes(mux, reg) }},
		{"RegisterInvestigateRoutes", func() { a.RegisterInvestigateRoutes(mux, reg) }},
		{"RegisterSessionTimelineRoutes", func() { a.RegisterSessionTimelineRoutes(mux, reg) }},
		{"RegisterAlertExplainRoutes", func() { a.RegisterAlertExplainRoutes(mux, reg) }},
		{"RegisterChatRoutes", func() { a.RegisterChatRoutes(mux, reg) }},
		{"RegisterBriefingRoutes", func() { a.RegisterBriefingRoutes(mux, reg) }},
		{"RegisterAssistantSessionRoutes", func() { a.RegisterAssistantSessionRoutes(mux, reg) }},
		{"RegisterUserPreferenceRoutes", func() { a.RegisterUserPreferenceRoutes(mux) }},
		{"RegisterOrgInstructionRoutes", func() { a.RegisterOrgInstructionRoutes(mux, reg) }},
		{"RegisterDirectoryRoutes", func() { a.RegisterDirectoryRoutes(mux, reg) }},
		{"RegisterPersonTicketRoutes", func() { a.RegisterPersonTicketRoutes(mux, reg) }},
		{"RegisterAutomationRoutes", func() { a.RegisterAutomationRoutes(mux, reg) }},
		{"RegisterComplianceRoutes", func() { a.RegisterComplianceRoutes(mux, reg) }},
		{"RegisterAIHubRoutes", func() { a.RegisterAIHubRoutes(mux, reg) }},
	}
	steps = append(steps,
		struct {
			name string
			fn   func()
		}{"StartTLSAdmin(register)", func() { newTLSAdmin(a).register(mux) }},
		struct {
			name string
			fn   func()
		}{"IngestAllowlistHandler.RegisterRoutes", func() { NewIngestAllowlistHandler(a, nil).RegisterRoutes(mux) }},
	)
	var names []string
	for _, s := range steps {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("%s panicked while registering: %v", s.name, r)
				}
			}()
			s.fn()
		}()
		names = append(names, s.name)
	}
	sort.Strings(names)
	return names
}

// probe calls the route; a handler without its dependencies may panic (which means the gate let it through): counted as 500.
func probe(mux *http.ServeMux, ri routeInfo) (code int, capID string) {
	defer func() {
		if recover() != nil {
			code, capID = http.StatusInternalServerError, ""
		}
	}()
	path := ri.Path
	for {
		i := strings.IndexByte(path, '{')
		if i < 0 {
			break
		}
		j := strings.IndexByte(path[i:], '}')
		if j < 0 {
			break
		}
		path = path[:i] + "1" + path[i+j+1:]
	}
	method := ri.Method
	if method == "ANY" {
		method = http.MethodGet
	}
	req := httptest.NewRequest(method, path, strings.NewReader("{}"))
	if _, pat := mux.Handler(req); pat != ri.pattern() {
		return -1, ""
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code == http.StatusNotImplemented {
		var body capabilities.CapabilityErrorResponse
		if json.Unmarshal(rec.Body.Bytes(), &body) == nil && body.Error == "capability_disabled" {
			return rec.Code, string(body.Capability)
		}
	}
	return rec.Code, ""
}

func classify(mux *http.ServeMux, routes []routeInfo) map[string]string {
	out := map[string]string{}
	for _, ri := range routes {
		code, capID := probe(mux, ri)
		if capID != "" {
			out[ri.String()] = "enterprise " + capID
		} else {
			// -1: the registration is not on this mux (the test's registration list is incomplete) -> reported as a separate error
			if code == -1 {
				out[ri.String()] = "unreachable"
				continue
			}
			out[ri.String()] = "community"
		}
	}
	return out
}

func TestEditionRouteManifest(t *testing.T) {
	capabilities.SetLicenseCheck(func() bool { return false })
	t.Cleanup(func() { capabilities.SetLicenseCheck(nil) })
	reg := capabilities.DefaultRegistry()
	mux, names := buildEditionMux(t, reg)

	// 1) Does the test call every exported Register*Routes method of the package?
	have := map[string]bool{}
	for _, n := range names {
		have[n] = true
	}
	for _, n := range exportedRegisterFuncs(t) {
		if !have[n] {
			t.Errorf("%s is exported but buildEditionMux does not call it: add it (and register it in main.go) so its routes are classified", n)
		}
	}

	routes, dynamic := sourceRoutes(t)
	if len(routes) < 500 {
		t.Fatalf("only %d routes found in source; the scanner is broken", len(routes))
	}
	// The only registration without a literal: the person-ticket reply endpoint (method loop); wrapped with the same capability.
	for _, d := range dynamic {
		if !strings.HasPrefix(d, "person_ticket_reply") {
			t.Errorf("mux registration with a non-literal pattern at %s: use a string literal so the edition inventory sees it", d)
		}
	}
	got := classify(mux, routes)

	// 2) No registration may be unreachable.
	for _, ri := range routes {
		if strings.HasPrefix(got[ri.String()], "unreachable") {
			t.Errorf("%s is in the source but not registered on the test mux: the registration list in buildEditionMux is incomplete", ri)
		}
	}

	// 3) Compare with the manifest.
	manifestPath := filepath.Join("testdata", "route_editions.txt")
	var lines []string
	for _, ri := range routes {
		lines = append(lines, ri.String()+" => "+got[ri.String()])
	}
	body := "# Generated by TestEditionRouteManifest (QS_UPDATE_ROUTE_MANIFEST=1). One line per mux registration in internal/api:\n" +
		"#   <METHOD> <path> => community | enterprise <capability>\n" +
		"# enterprise = answers 501 capability_disabled without a licence. Review every change to this file as an edition decision.\n" +
		strings.Join(lines, "\n") + "\n"
	if os.Getenv("QS_UPDATE_ROUTE_MANIFEST") == "1" {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(manifestPath, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("manifest rewritten: %d routes", len(routes))
	}
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatalf("read manifest: %v (run with QS_UPDATE_ROUTE_MANIFEST=1 once)", err)
	}
	want := map[string]string{}
	for _, l := range strings.Split(string(raw), "\n") {
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		k, v, ok := strings.Cut(l, " => ")
		if !ok {
			t.Fatalf("bad manifest line %q", l)
		}
		want[k] = v
	}
	for k, v := range got {
		w, ok := want[k]
		switch {
		case !ok:
			t.Errorf("new route %s is %q but is not in %s: decide its edition; an Enterprise route must be gated with a capability (RequireCapability) and listed as enterprise", k, v, manifestPath)
		case w != v:
			t.Errorf("route %s: manifest says %q, code now answers %q (an Enterprise route lost its gate, or the edition changed on purpose: regenerate and review)", k, w, v)
		}
	}
	for k := range want {
		if _, ok := got[k]; !ok {
			t.Errorf("manifest lists %s but the route no longer exists: regenerate the manifest", k)
		}
	}

	// 4) With a licence every Enterprise route opens (no 501 left), and the number of Enterprise routes is plausible. Only an Enterprise build
	// can open them: in a Community build the stubs answer 501 whatever the licence says (TestCommunityBuildAnswers501ForEnterpriseRoutes).
	nEE := 0
	capsSeen := map[string]bool{}
	capabilities.SetLicenseCheck(func() bool { return true })
	for _, ri := range routes {
		if !strings.HasPrefix(want[ri.String()], "enterprise ") {
			continue
		}
		nEE++
		capsSeen[strings.TrimPrefix(want[ri.String()], "enterprise ")] = true
		if !buildinfo.EnterpriseCode {
			continue
		}
		if code, capID := probe(mux, ri); capID != "" {
			t.Errorf("licensed: %s still answers %d capability_disabled (%s)", ri, code, capID)
		}
	}
	if nEE < 100 {
		t.Fatalf("only %d enterprise routes classified; expected well over 100", nEE)
	}
	// 5) Every new capability id must guard at least one route.
	for _, id := range []capabilities.CapabilityID{capabilities.CapExternalLLM, capabilities.CapMCPServer, capabilities.CapOrchestration,
		capabilities.CapEntitlements, capabilities.CapReportAlerts, capabilities.CapAlertDelivery, capabilities.CapDataMasking, capabilities.CapChangeReconciliation} {
		if !capsSeen[string(id)] {
			t.Errorf("capability %s guards no route", id)
		}
	}
}
