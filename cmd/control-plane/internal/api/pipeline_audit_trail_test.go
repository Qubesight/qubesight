// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/db"
	"github.com/qubesight/control-plane/internal/testutil"
)

type capturedAudit struct {
	action, targetType, targetID string
	details                      map[string]any
}

func captureAudit(dst *[]capturedAudit) func(r *http.Request, category, action, outcome, targetType, targetID string, details map[string]any) {
	return func(r *http.Request, category, action, outcome, targetType, targetID string, details map[string]any) {
		*dst = append(*dst, capturedAudit{action: action, targetType: targetType, targetID: targetID, details: details})
	}
}

// 2.0.139 rc1 #15: previews and dry runs compute a result and change nothing, so a successful call leaves no generic
// "... created" record; a denied call is still recorded, and neighbouring write paths are not swallowed by the list.
func TestRequestHook_PreviewsAreNotConfigurationChanges(t *testing.T) {
	a, audited := hookTestAssurance(t)
	sess := &auth.Session{Username: "admin", Role: auth.RoleAdmin}
	post := func(path string, status int) []AuditEvent {
		req := httptest.NewRequest(http.MethodPost, path, nil)
		req = req.WithContext(auth.ContextWithAuditMark(req.Context()))
		a.requestHook(req, sess, status)
		return audited()
	}
	reads := []string{
		"/api/v1/system/policies/preview",
		"/api/v1/system/policies/simulate",
		"/api/v1/assurance/notifications/templates/preview",
		"/api/v1/reports/deliveries/preview",
		"/api/v1/assurance/alert-rules/preview",
		"/api/v1/assurance/report-alerts/preview",
		"/api/v1/automations/preview-config",
		"/api/v1/automations/42/preview",
		"/api/v1/person-tickets/settings/try-name",
		"/api/v1/assurance/cluster/rerender/preview",
		"/api/v1/assurance/cluster/vip-health/preview",
		"/api/v1/admin/infra-update/preview",
		"/api/v1/guardium/ignore/dry-run",
		"/api/v1/assurance/masking/rules/7/preview",
		"/api/v1/assistant/org-instructions/preview",
		"/api/v1/assurance/sensitive/rules/test",
	}
	for _, p := range reads {
		if got := post(p, http.StatusOK); len(got) != 0 {
			t.Errorf("%s: a preview is not a change: %+v", p, got)
		}
		if got := post(p, http.StatusForbidden); len(got) != 1 {
			t.Errorf("%s: a denied call stays recorded: %+v", p, got)
		}
	}
	writes := []string{
		"/api/v1/system/policies",
		"/api/v1/automations",
		"/api/v1/automations/42",
		"/api/v1/automations/42/preview/x",
		"/api/v1/assurance/cluster/rerender",
		"/api/v1/assurance/cluster/vip-health",
		"/api/v1/admin/infra-update",
	}
	for _, p := range writes {
		if got := post(p, http.StatusOK); len(got) != 1 {
			t.Errorf("%s: a write keeps its record: %+v", p, got)
		}
	}
}

func TestPathMatchesPattern(t *testing.T) {
	cases := []struct {
		pattern, path string
		want          bool
	}{
		{"/api/v1/automations/{id}/preview", "/api/v1/automations/7/preview", true},
		{"/api/v1/automations/{id}/preview", "/api/v1/automations//preview", false},
		{"/api/v1/automations/{id}/preview", "/api/v1/automations/7/8/preview", false},
		{"/api/v1/automations/{id}/preview", "/api/v1/automations/7/run", false},
	}
	for _, c := range cases {
		if got := pathMatchesPattern(c.pattern, c.path); got != c.want {
			t.Errorf("%s ~ %s = %v, want %v", c.pattern, c.path, got, c.want)
		}
	}
}

// Parse rules: create, update and delete each leave one specific record with the rule as target, and the request hook writes no
// second, generic one (auditReq marks the request).
func TestSystemPolicyChangesAreAuditedWithTarget(t *testing.T) {
	gm, conn := testGM(t)
	gm.SetDB(testutil.Postgres(t))
	pm := NewPolicyManager(&db.ClickHouseRepo{Conn: conn})
	pm.SetMetadataDB(gm.MetadataDB)
	var got []capturedAudit
	pm.audit = captureAudit(&got)
	do := func(method, url, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		pm.PoliciesHandler(rec, httptest.NewRequest(method, url, strings.NewReader(body)))
		return rec
	}
	if rec := do(http.MethodPost, "/api/v1/system/policies", `{"name":"büyük silme","regex_pattern":"{\"verb\":\"DELETE\"}","policy_type":"DB_ALERT","severity":"High"}`); rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	if len(got) != 1 || got[0].action != "system_policy_created" || got[0].targetType != "system_policy" || got[0].targetID == "" {
		t.Fatalf("create record: %+v", got)
	}
	id := got[0].targetID
	if rec := do(http.MethodPut, "/api/v1/system/policies", `{"id":"`+id+`","name":"yeni ad","regex_pattern":"{\"verb\":\"DROP\"}","policy_type":"DB_ALERT","severity":"Critical"}`); rec.Code != http.StatusOK {
		t.Fatalf("update: %d %s", rec.Code, rec.Body.String())
	}
	if rec := do(http.MethodDelete, "/api/v1/system/policies?id="+id, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete: %d", rec.Code)
	}
	if len(got) != 3 || got[1].action != "system_policy_updated" || got[1].targetID != id ||
		got[2].action != "system_policy_deleted" || got[2].targetID != id || got[2].details["policy_name"] != "yeni ad" {
		t.Fatalf("update/delete records: %+v", got)
	}
}

// Ingest policies: activate and deactivate are distinct codes; save, delete and both switches carry the policy as target.
func TestIngestPolicyChangesAreAuditedWithTarget(t *testing.T) {
	pm := newIngestPolicyTestManager(t)
	var got []capturedAudit
	pm.audit = captureAudit(&got)
	id := ingestPost(t, pm, pm.IngestPoliciesHandler, "/api/v1/ingest/policies", `{"name":"A","enabled":false,"rules":[]}`)["id"].(string)
	ingestPost(t, pm, pm.IngestPolicyActivateHandler, "/api/v1/ingest/policies/activate", `{"id":"`+id+`"}`)
	ingestPost(t, pm, pm.IngestPolicyActivateHandler, "/api/v1/ingest/policies/activate", `{"id":"`+id+`","enable":false}`)
	rec := httptest.NewRecorder()
	pm.IngestPoliciesHandler(rec, httptest.NewRequest(http.MethodDelete, "/api/v1/ingest/policies?id="+id, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body.String())
	}
	want := []string{"ingest_policy_saved", "ingest_policy_activated", "ingest_policy_deactivated", "ingest_policy_deleted"}
	if len(got) != len(want) {
		t.Fatalf("records: %+v", got)
	}
	for i, w := range want {
		if got[i].action != w || got[i].targetType != "ingest_policy" || got[i].targetID != id {
			t.Errorf("record %d: want %s on %s, got %+v", i, w, id, got[i])
		}
	}
	if got[3].details["name"] != "A" {
		t.Errorf("delete names the policy: %+v", got[3].details)
	}
}

// dryRunTags: request fields that turn a write endpoint into a read (count, dry run, preview). Every one of them in this package is
// found from the source; the file that reads it must suppress the generic record when the flag is set
// (`if x.Field { ... auth.SuppressRequestAudit(r) ... }`), or be listed in dryRunExemptions with the reason.
var dryRunTags = map[string]bool{"dry_run": true, "dryrun": true, "count_only": true, "preview": true, "preview_only": true,
	"validate_only": true, "check_only": true, "test_only": true, "simulate_only": true, "estimate_only": true}

// dryRunExemptions: "<file> <Field>" -> why no suppression is needed there.
var dryRunExemptions = map[string]string{
	"guardium_reports.go CountOnly":    "report execution and counting are read-only POSTs (readOnlyPostPrefixes): never recorded as a change",
	"coldtier_vault_upgrade.go DryRun": "a vault dry run is a real job (it loads the image onto the vault host); recorded as a vault job with dry_run in the details",
}

// previewRouteExemptions: POST routes named as a preview or dry run that are not read-only POSTs, with the reason.
var previewRouteExemptions = map[string]string{
	"/api/v1/agents/{id}/preview":                             "queues a real agent run in preview mode; recorded as agent_preview_requested",
	"/api/v1/flows/{id}/preview":                              "queues a real flow run in preview mode (applies nothing); recorded as flow_preview_requested",
	"/api/v1/assurance/identity/directory/db-sources/preview": "reads a customer database with the given credentials; recorded as directory_db_source_preview",
}

// rc3 RC2: a route that is a preview or dry run by its path (the request body carries the draft) must be a read-only POST, or the
// generic hook records it as a configuration change ("Noise reduction: dry run executed"). Every registered POST route is read
// from the source.
func TestPreviewRoutesAreNotChanges(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	route := regexp.MustCompile(`"POST (/api/v1/[^"\s]+)"`)
	previewSeg := regexp.MustCompile(`^(preview|dry-run|dry_run|dryrun)(-|$)`)
	checked := 0
	seen := map[string]bool{}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range route.FindAllStringSubmatch(string(src), -1) {
			pattern := m[1]
			isPreview := false
			for _, seg := range strings.Split(pattern, "/") {
				isPreview = isPreview || previewSeg.MatchString(seg)
			}
			if !isPreview || seen[pattern] {
				continue
			}
			seen[pattern] = true
			checked++
			if previewRouteExemptions[pattern] != "" {
				continue
			}
			path := regexp.MustCompile(`\{[^}]+\}`).ReplaceAllString(pattern, "7")
			if !readOnlyPost(path) {
				t.Errorf("%s: %s is a preview/dry run but not in readOnlyPostPaths/readOnlyPostPatterns (it would be recorded as a change); add it or an exemption with the reason", f, pattern)
			}
		}
	}
	if checked < 8 {
		t.Fatalf("only %d preview routes found: the source scan no longer works", checked)
	}
	for p := range previewRouteExemptions {
		if !seen[p] {
			t.Errorf("stale exemption %q", p)
		}
	}
}

func TestDryRunParametersAreNotChanges(t *testing.T) {
	fset := token.NewFileSet()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	type found struct{ file, field string }
	var fields []found
	suppressed := map[string]map[string]bool{} // file -> field names whose if-branch suppresses
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		af, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(af, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.StructType:
				for _, fl := range x.Fields.List {
					if fl.Tag == nil || len(fl.Names) == 0 {
						continue
					}
					tag, _ := strconv.Unquote(fl.Tag.Value)
					name := strings.Split(reflect.StructTag(tag).Get("json"), ",")[0]
					if dryRunTags[name] {
						fields = append(fields, found{f, fl.Names[0].Name})
					}
				}
			case *ast.IfStmt:
				calls := false
				ast.Inspect(x.Body, func(m ast.Node) bool {
					if c, ok := m.(*ast.CallExpr); ok {
						if sel, ok := c.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "SuppressRequestAudit" {
							calls = true
						}
					}
					return true
				})
				if !calls {
					return true
				}
				ast.Inspect(x.Cond, func(m ast.Node) bool {
					if sel, ok := m.(*ast.SelectorExpr); ok {
						if suppressed[f] == nil {
							suppressed[f] = map[string]bool{}
						}
						suppressed[f][sel.Sel.Name] = true
					}
					return true
				})
			}
			return true
		})
	}
	if len(fields) < 5 {
		t.Fatalf("only %d dry-run fields found: the source scan no longer works", len(fields))
	}
	seen := map[string]bool{}
	for _, fd := range fields {
		key := strings.Replace(fd.file, "_ee.go", ".go", 1) + " " + fd.field // an Enterprise file keeps the exemption of its original name
		if seen[key] {
			continue
		}
		seen[key] = true
		if why, ok := dryRunExemptions[key]; ok && why != "" {
			continue
		}
		if !suppressed[fd.file][fd.field] {
			t.Errorf("%s: the %s flag never suppresses the generic audit record (a dry run would be logged as a change); add `if x.%s { auth.SuppressRequestAudit(r) }` or an exemption with the reason", fd.file, fd.field, fd.field)
		}
	}
	for key := range dryRunExemptions {
		if file := strings.Fields(key)[0]; !seen[key] {
			if _, err := os.Stat(strings.Replace(file, ".go", "_ee.go", 1)); err != nil {
				continue // the Enterprise file is not part of this tree (exported Community source)
			}
			t.Errorf("stale exemption %q", key)
		}
	}
}
