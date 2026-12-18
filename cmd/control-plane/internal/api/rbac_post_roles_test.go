// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/auth"
)

// Every POST route of this package whose handler admits a role through requireRole must also be admitted for that role by the
// authorization middleware (auth.Decide). Otherwise the handler says "you may" and the middleware answers 403 first (2.0.139 rc1:
// the auditor's notification template preview). The route list and each handler's roles are read from the source, so a new
// read-only RPC endpoint cannot be forgotten in auth.readOnlyRPCPath.
//
// Roles come from the handler body: every requireRole(w, r, ...) call in it (inline auth.RoleX arguments or a package-level
// []auth.Role variable); with several calls the intersection counts (the strictest check wins). Handlers without requireRole are
// not covered here (their checks are written differently and tested elsewhere).

// postRoleExemptions: POST routes whose handler admits a role that the middleware deliberately refuses, with the reason.
var postRoleExemptions = map[string]string{
	// Applies (or cancels) a change the assistant proposed. The write tools behind it are refused for the auditor anyway; the
	// middleware keeps the auditor read-only here, so the confirm card cannot become a write path.
	"auditor POST /api/v1/analysis/chat/confirm": "applies a proposed change: a write, the auditor stays read-only",
	// Plain-language question (Soru sor, MCP ask_activity). The role matrix keeps it closed to the auditor on purpose (agents and
	// MCP tests pin it); the handler's own list is broader only because the middleware decides first.
	"auditor POST /api/v1/analysis/ask": "role matrix: ask_activity stays closed to the auditor",
}

// auditorClosedPosts: POST routes that stay closed to the auditor in BOTH places (handler role list and middleware), with the reason.
// The auditor role is strictly read-only; a route that stores state does not become an auditor route because it "only" records a
// review. TestAuditorClosedPosts pins both sides so a later role sweep cannot reopen them silently.
var auditorClosedPosts = map[string]string{
	// Marking the new members of a sensitive group reviewed stores who reviewed them and when: a write, admin only.
	"/api/v1/assurance/groups/{id}/review": "marking reviewed stores state; the auditor stays read-only",
}

type postRoute struct {
	path  string
	file  string
	roles []auth.Role
}

func TestPostRouteHandlerRolesMatchMiddleware(t *testing.T) {
	routes := derivePostRoutes(t)
	if len(routes) < 50 {
		t.Fatalf("only %d POST routes with requireRole found: the source scan no longer works", len(routes))
	}
	var problems []string
	seenAuditor := 0
	for _, rt := range routes {
		path := concretePath(rt.path)
		for _, role := range rt.roles {
			if role == auth.RoleAuditor {
				seenAuditor++
			}
			d := auth.Decide(role, nil, "POST", path, auth.SoDPolicy{})
			if d.Allowed {
				continue
			}
			key := string(role) + " POST " + rt.path
			if _, ok := postRoleExemptions[key]; ok {
				continue
			}
			problems = append(problems, key+" ("+rt.file+"): handler admits the role, middleware refuses: "+d.Message)
		}
	}
	for key := range postRoleExemptions {
		found := false
		for _, rt := range routes {
			for _, role := range rt.roles {
				if string(role)+" POST "+rt.path == key {
					found = true
				}
			}
		}
		if !found {
			problems = append(problems, "stale exemption: "+key)
		}
	}
	if seenAuditor == 0 {
		t.Fatal("no POST handler admits the auditor: the role resolution no longer works")
	}
	sort.Strings(problems)
	if len(problems) > 0 {
		t.Fatalf("%d mismatches:\n%s", len(problems), strings.Join(problems, "\n"))
	}
}

func TestAuditorClosedPosts(t *testing.T) {
	routes := derivePostRoutes(t)
	for path := range auditorClosedPosts {
		if d := auth.Decide(auth.RoleAuditor, nil, "POST", concretePath(path), auth.SoDPolicy{}); d.Allowed {
			t.Errorf("middleware admits the auditor to POST %s", path)
		}
		found := false
		for _, rt := range routes {
			if rt.path != path {
				continue
			}
			found = true
			for _, r := range rt.roles {
				if r == auth.RoleAuditor {
					t.Errorf("handler of POST %s (%s) admits the auditor", path, rt.file)
				}
			}
		}
		if !found {
			t.Errorf("POST %s was not derived from the source (route or requireRole changed)", path)
		}
	}
	// The real read-only RPCs stay open to the auditor.
	for _, p := range []string{"/api/v1/assurance/notifications/templates/preview", "/api/v1/person-tickets/settings/try-name", "/api/v1/assurance/compliance/runs/1/rule-summary"} {
		if d := auth.Decide(auth.RoleAuditor, nil, "POST", p, auth.SoDPolicy{}); !d.Allowed {
			t.Errorf("auditor refused on read-only POST %s: %s", p, d.Message)
		}
	}
}

// The auditor's template preview (rc1 #16) is one of the derived routes and is allowed.
func TestAuditorMayPreviewNotificationTemplates(t *testing.T) {
	d := auth.Decide(auth.RoleAuditor, nil, "POST", "/api/v1/assurance/notifications/templates/preview", auth.SoDPolicy{})
	if !d.Allowed {
		t.Fatalf("auditor preview refused: %s", d.Message)
	}
	found := false
	for _, rt := range derivePostRoutes(t) {
		if rt.path == "/api/v1/assurance/notifications/templates/preview" {
			found = true
		}
	}
	if !found {
		t.Fatal("the preview route was not derived from the source")
	}
}

func concretePath(p string) string {
	var b strings.Builder
	for {
		i := strings.IndexByte(p, '{')
		if i < 0 {
			b.WriteString(p)
			break
		}
		j := strings.IndexByte(p[i:], '}')
		if j < 0 {
			b.WriteString(p)
			break
		}
		b.WriteString(p[:i])
		b.WriteString("1")
		p = p[i+j+1:]
	}
	return b.String()
}

func derivePostRoutes(t *testing.T) []postRoute {
	t.Helper()
	fset := token.NewFileSet()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var parsed []*ast.File
	names := map[*ast.File]string{}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		af, err := parser.ParseFile(fset, f, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		parsed = append(parsed, af)
		names[af] = f
	}
	// package-level role lists and function/method bodies by name
	roleVars := map[string][]auth.Role{}
	funcs := map[string]*ast.BlockStmt{}
	for _, af := range parsed {
		for _, decl := range af.Decls {
			switch d := decl.(type) {
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					vs, ok := spec.(*ast.ValueSpec)
					if !ok {
						continue
					}
					for i, n := range vs.Names {
						if i < len(vs.Values) {
							if cl, ok := vs.Values[i].(*ast.CompositeLit); ok {
								if roles, ok := roleList(cl.Elts); ok {
									roleVars[n.Name] = roles
								}
							}
						}
					}
				}
			case *ast.FuncDecl:
				if d.Body != nil {
					funcs[d.Name.Name] = d.Body
				}
			}
		}
	}
	var out []postRoute
	for _, af := range parsed {
		ast.Inspect(af, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) != 2 {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "HandleFunc" {
				return true
			}
			lit, ok := call.Args[0].(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			pattern, _ := strconv.Unquote(lit.Value)
			path, ok := strings.CutPrefix(pattern, "POST ")
			if !ok {
				return true
			}
			roles, found := handlerRoles(call.Args[1], funcs, roleVars, map[string]bool{})
			if found && len(roles) > 0 {
				out = append(out, postRoute{path: path, file: names[af], roles: roles})
			}
			return true
		})
	}
	return out
}

// handlerRoles returns the intersection of the role sets of every requireRole call reachable in the handler expression:
// function literals passed to wrappers, and package functions/methods referenced by name (followed once each).
func handlerRoles(expr ast.Node, funcs map[string]*ast.BlockStmt, roleVars map[string][]auth.Role, visited map[string]bool) ([]auth.Role, bool) {
	var sets [][]auth.Role
	var walk func(n ast.Node)
	walk = func(n ast.Node) {
		ast.Inspect(n, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.CallExpr:
				if id, ok := x.Fun.(*ast.Ident); ok && id.Name == "requireRole" && len(x.Args) >= 3 {
					if roles, ok := requireRoleArgs(x.Args[2:], roleVars); ok {
						sets = append(sets, roles)
					}
				}
			case *ast.SelectorExpr:
				name := x.Sel.Name
				if body, ok := funcs[name]; ok && !visited[name] && strings.HasPrefix(name, "handle") {
					visited[name] = true
					walk(body)
				}
			}
			return true
		})
	}
	walk(expr)
	if len(sets) == 0 {
		return nil, false
	}
	out := sets[0]
	for _, s := range sets[1:] {
		var keep []auth.Role
		for _, r := range out {
			for _, q := range s {
				if r == q {
					keep = append(keep, r)
				}
			}
		}
		out = keep
	}
	return out, true
}

func requireRoleArgs(args []ast.Expr, roleVars map[string][]auth.Role) ([]auth.Role, bool) {
	if len(args) == 1 {
		if id, ok := args[0].(*ast.Ident); ok {
			r, ok := roleVars[id.Name]
			return r, ok
		}
	}
	return roleList(args)
}

func roleList(elts []ast.Expr) ([]auth.Role, bool) {
	consts := map[string]auth.Role{"RoleAdmin": auth.RoleAdmin, "RoleAnalyst": auth.RoleAnalyst, "RoleDBA": auth.RoleDBA,
		"RoleAuditor": auth.RoleAuditor, "RoleAccessManager": auth.RoleAccessManager}
	var out []auth.Role
	for _, e := range elts {
		sel, ok := e.(*ast.SelectorExpr)
		if !ok {
			return nil, false
		}
		if pkg, ok := sel.X.(*ast.Ident); !ok || pkg.Name != "auth" {
			return nil, false
		}
		r, ok := consts[sel.Sel.Name]
		if !ok {
			return nil, false
		}
		out = append(out, r)
	}
	return out, len(out) > 0
}
