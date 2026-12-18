// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

// Equivalence tests (OSS phase B, round 4). Owner rule of Dec 9 2026: whatever an UNLICENSED official build (tag `ee`, gate closed) shows or does
// must also work in the Community SOURCE build (no tag). These tests send the same requests to a real Assurance + PostgreSQL in both builds and
// compare the answer with ONE golden file under testdata/ce_equiv/. The Enterprise build writes the golden (QS_UPDATE_EQUIV=1, only there), so a
// green run in the Community build proves "equals the unlicensed ee build's answer"; a green run in the Enterprise build proves the golden still
// is what the official build answers. Rows of docs/testing/2.0.140/oss-phase-b4.md.

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/auditheartbeat"
	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/buildinfo"
	"github.com/qubesight/control-plane/internal/capabilities"
	"github.com/qubesight/control-plane/internal/testutil"
)

type equivEnv struct {
	t     *testing.T
	pg    *sql.DB
	a     *Assurance
	h     http.Handler
	admin string
}

// newEquivEnv: a real Assurance (NewAssurance, so every service exists as in production) on a fresh PostgreSQL, every route registered the way main
// does it, the licence gate CLOSED (an unlicensed install), signed in as the bootstrap admin.
func newEquivEnv(t *testing.T) *equivEnv {
	t.Helper()
	capabilities.SetLicenseCheck(func() bool { return false })
	t.Cleanup(func() { capabilities.SetLicenseCheck(nil) })
	t.Setenv("BOOTSTRAP_ADMIN_USER", "admin")
	t.Setenv("BOOTSTRAP_ADMIN_PASSWORD", "SecretAdminPass123!")
	t.Setenv("INTERNAL_API_TOKEN", "equiv-test-internal-token")
	pg := testutil.Postgres(t)
	store, err := auth.NewSessionStore()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetDB(pg); err != nil {
		t.Fatal(err)
	}
	gm := NewGuardiumManager(nil)
	gm.SetDB(pg)
	a := NewAssurance(gm)
	a.Audit = NewAuditService(func() *sql.DB { return pg })
	a.SetAuthStore(store)
	top := http.NewServeMux()
	authH := auth.NewAuthHandler(store)
	top.HandleFunc("/api/v1/auth/login", authH.LoginHandler)
	top.HandleFunc("/api/v1/auth/me", authH.MeHandler)
	top.HandleFunc("/api/v1/auth/sso/status", authH.SSOStatusHandler)
	top.HandleFunc(auth.SSOAuthorizePath, authH.OIDCAuthorizeHandler)
	top.HandleFunc(auth.SSOCallbackPath, authH.OIDCCallbackHandler)
	registerEditionRoutes(t, top, capabilities.DefaultRegistry(), a)
	auth.SetRequestHook(a.requestHook)
	t.Cleanup(func() { auth.SetRequestHook(nil) })
	e := &equivEnv{t: t, pg: pg, a: a, h: auth.AuthMiddleware(store)(top)}
	code, body, _ := e.do("", "POST", "/api/v1/auth/login", nil, map[string]string{"username": "admin", "password": "SecretAdminPass123!"})
	var lr struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal([]byte(body), &lr)
	if code != 200 || lr.Token == "" {
		t.Fatalf("admin sign-in: %d %s", code, body)
	}
	e.admin = lr.Token
	return e
}

// do sends one request and returns status, raw body and headers.
func (e *equivEnv) do(token, method, path string, hdr map[string]string, body any) (int, string, http.Header) {
	e.t.Helper()
	var rd *bytes.Reader
	if s, ok := body.(string); ok {
		rd = bytes.NewReader([]byte(s))
	} else if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	} else {
		rd = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, rd)
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "192.0.2.10:5555"
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range hdr {
		if k == "_remote" {
			req.RemoteAddr = v
			continue
		}
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String(), rec.Header()
}

// equivGolden compares got with testdata/ce_equiv/<name>.json. Only the Enterprise build may write it (QS_UPDATE_EQUIV=1).
func equivGolden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", "ce_equiv", name+".json")
	if os.Getenv("QS_UPDATE_EQUIV") == "1" {
		if !buildinfo.EnterpriseCode {
			t.Fatal("the golden answers are written by the Enterprise build only (the unlicensed official build is the reference)")
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (the Enterprise build writes it: QS_UPDATE_EQUIV=1 go test -tags ee -run <test> ./internal/api)", err)
	}
	if string(want) != got {
		t.Fatalf("%s differs from the unlicensed official build's answer (%s):\n--- want\n%s\n--- got\n%s", name, path, want, got)
	}
}

// canon renders a JSON body with sorted keys and the volatile keys removed, one line per leaf: stable across runs.
func canon(t *testing.T, raw string, drop ...string) string {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		return strings.TrimSpace(raw)
	}
	dropSet := map[string]bool{}
	for _, d := range drop {
		dropSet[d] = true
	}
	var walk func(v any) any
	walk = func(v any) any {
		switch x := v.(type) {
		case map[string]any:
			for k := range x {
				if dropSet[k] {
					delete(x, k)
					continue
				}
				x[k] = walk(x[k])
			}
		case []any:
			for i := range x {
				x[i] = walk(x[i])
			}
		}
		return v
	}
	b, _ := json.MarshalIndent(walk(v), "", "  ")
	return string(b) + "\n"
}

// answer renders "<status> <selected headers>\n<canonical body>" of a request, the unit the golden files hold.
func (e *equivEnv) answer(token, method, path string, hdr map[string]string, body any, headers ...string) string {
	e.t.Helper()
	code, raw, h := e.do(token, method, path, hdr, body)
	var b strings.Builder
	b.WriteString(strconv.Itoa(code) + "\n")
	sort.Strings(headers)
	for _, k := range headers {
		if v := h.Get(k); v != "" {
			b.WriteString(k + ": " + v + "\n")
		}
	}
	b.WriteString(canon(e.t, raw))
	return b.String()
}

var _ = context.Background

// Row 1: the masking suggestion list.
func TestParityMaskingSuggestionsList(t *testing.T) {
	e := newEquivEnv(t)
	got := e.answer(e.admin, "GET", "/api/v1/assurance/masking/suggestions", nil, nil)
	equivGolden(t, "masking_suggestions", got)
}

// Rows 1/12 (hub side): the AI hub overview, the hub inbox and the Decision Centre on an install with no data.
func TestParityAIHubAndDecisions(t *testing.T) {
	e := newEquivEnv(t)
	volatile := []string{"generated_at", "at", "checked_at", "updated_at", "now", "ts"}
	for name, path := range map[string]string{
		"hub_overview":  "/api/v1/ai/overview",
		"hub_inbox":     "/api/v1/ai/inbox",
		"hub_decisions": "/api/v1/agents/decisions",
	} {
		code, raw, _ := e.do(e.admin, "GET", path, nil, nil)
		equivGolden(t, name, strconv.Itoa(code)+"\n"+canon(t, raw, volatile...))
	}
}

// Row 2: the read-only agents list and flows map (list, catalogue) of an unlicensed install; also as a non-admin reader.
func TestParityAgentsAndFlowsReadOnlyMap(t *testing.T) {
	e := newEquivEnv(t)
	for name, path := range map[string]string{
		"agents_list":   "/api/v1/agents",
		"flows_list":    "/api/v1/flows",
		"flows_catalog": "/api/v1/flows/catalog",
	} {
		equivGolden(t, name, e.answer(e.admin, "GET", path, nil, nil))
	}
	// unauthenticated: the same 401 in both builds
	equivGolden(t, "flows_catalog_noauth", e.answer("", "GET", "/api/v1/flows/catalog", nil, nil))
}

// Row 3: the AI job wrapper in front of the refused assess route; row 4: the public ticket-reply links (method, media type, size, field and rate
// limit checks before the one "not accepted" answer). Every request is answered the same in an unlicensed official build and in the source build.
func TestParityPersonTicketReplyLinks(t *testing.T) {
	e := newEquivEnv(t)
	var out strings.Builder
	rec := func(label, method, path string, hdr map[string]string, body any) {
		hdr2 := map[string]string{"_remote": "198.51.100.7:1000"}
		for k, v := range hdr {
			hdr2[k] = v
		}
		out.WriteString("## " + label + "\n" + e.answer("", method, path, hdr2, body, "Allow", "Retry-After", "Cache-Control", "Content-Security-Policy", "Referrer-Policy",
			"X-Content-Type-Options", "Content-Type"))
	}
	rec("preview unknown token", "GET", "/api/v1/person-tickets/reply/preview?token=aaa", nil, nil)
	rec("preview long token", "GET", "/api/v1/person-tickets/reply/preview?token="+strings.Repeat("x", 500), nil, nil)
	rec("preview HEAD", "HEAD", "/api/v1/person-tickets/reply/preview?token=hh", nil, nil)
	rec("preview POST (mux 405)", "POST", "/api/v1/person-tickets/reply/preview", nil, nil)
	for _, m := range []string{"GET", "PUT", "PATCH", "DELETE", "HEAD"} {
		rec("reply wrong method "+m, m, "/api/v1/person-tickets/reply", nil, nil)
	}
	rec("reply no content type", "POST", "/api/v1/person-tickets/reply", map[string]string{"Content-Type": "text/plain"}, `{"token":"t1","text":"hi"}`)
	rec("reply form content type", "POST", "/api/v1/person-tickets/reply", map[string]string{"Content-Type": "application/x-www-form-urlencoded"}, "token=t1&text=hi")
	rec("reply bad json", "POST", "/api/v1/person-tickets/reply", nil, `{"token":`)
	rec("reply too big", "POST", "/api/v1/person-tickets/reply", nil, `{"token":"t2","text":"`+strings.Repeat("a", 40000)+`"}`)
	rec("reply bad choice", "POST", "/api/v1/person-tickets/reply", nil, `{"token":"t3","text":"x","choice":"nope"}`)
	rec("reply bad task newline", "POST", "/api/v1/person-tickets/reply", nil, `{"token":"t4","text":"x","task":"a\nb"}`)
	rec("reply bad task long", "POST", "/api/v1/person-tickets/reply", nil, `{"token":"t5","text":"x","task":"`+strings.Repeat("b", 121)+`"}`)
	rec("reply empty text", "POST", "/api/v1/person-tickets/reply", nil, `{"token":"t6","text":"  "}`)
	rec("reply empty text with choice", "POST", "/api/v1/person-tickets/reply", nil, `{"token":"t7","text":"","choice":"expected"}`)
	rec("reply text too long", "POST", "/api/v1/person-tickets/reply", nil, `{"token":"t8","text":"`+strings.Repeat("c", 4001)+`"}`)
	rec("reply text 4000", "POST", "/api/v1/person-tickets/reply", nil, `{"token":"t9","text":"`+strings.Repeat("c", 4000)+`"}`)
	rec("reply ok shape", "POST", "/api/v1/person-tickets/reply", nil, `{"token":"t10","text":"done"}`)
	// the token limit: 20 per minute for one token, the 21st is refused
	for i := 1; i <= 22; i++ {
		rec("preview flood "+strconv.Itoa(i), "GET", "/api/v1/person-tickets/reply/preview?token=flood", map[string]string{"_remote": "198.51.100." + strconv.Itoa(20+i) + ":1"}, nil)
	}
	// the POST limit: 10 per token and 10 minutes
	for i := 1; i <= 12; i++ {
		rec("post flood "+strconv.Itoa(i), "POST", "/api/v1/person-tickets/reply", map[string]string{"_remote": "198.51.100." + strconv.Itoa(60+i) + ":1"}, `{"token":"flood2","text":"x"}`)
	}
	equivGolden(t, "person_ticket_reply_links", out.String())

	// Row 3: assess as an async client and as a plain client, then no job row is left behind.
	var before, after int
	_ = e.pg.QueryRow(`SELECT count(*) FROM ai_jobs`).Scan(&before)
	var o2 strings.Builder
	o2.WriteString(e.answer(e.admin, "POST", "/api/v1/person-tickets/1/assess", map[string]string{"Prefer": "respond-async"}, "{}"))
	o2.WriteString(e.answer(e.admin, "POST", "/api/v1/person-tickets/1/assess", nil, "{}"))
	o2.WriteString(e.answer("", "POST", "/api/v1/person-tickets/1/assess", map[string]string{"Prefer": "respond-async"}, "{}"))
	_ = e.pg.QueryRow(`SELECT count(*) FROM ai_jobs`).Scan(&after)
	o2.WriteString("ai_jobs rows left behind: " + strconv.Itoa(after-before) + "\n")
	equivGolden(t, "person_ticket_assess_async", o2.String())
}

// Row 9: the account-directory name normalisation rule (a stored installation setting) is applied by every build.
func TestParityDirectoryNameRule(t *testing.T) {
	e := newEquivEnv(t)
	ctx := context.Background()
	if r := e.a.Directory.Norm(ctx); len(r.StripPrefixes) != 0 || r.Regex != "" {
		t.Fatalf("no stored rule must mean no rule, got %+v", r)
	}
	raw, _ := json.Marshal(map[string]any{"strip_prefixes": []string{`corp\`}, "regex": `^(u\d+)$`})
	if _, err := e.pg.Exec(`INSERT INTO person_ticket_settings (id, name_rule) VALUES (0, $1) ON CONFLICT (id) DO UPDATE SET name_rule = EXCLUDED.name_rule`, string(raw)); err != nil {
		t.Fatal(err)
	}
	e.a.wireDirectoryNorm() // a fresh cache
	r := e.a.Directory.Norm(ctx)
	if len(r.StripPrefixes) != 1 || r.StripPrefixes[0] != `corp\` || r.Regex != `^(u\d+)$` {
		t.Fatalf("the stored rule is not applied: %+v", r)
	}
}

// Row 12: marking an application account from a ticket (and by account name, the case that needs no ticket).
func TestParityServiceMarkFromTicket(t *testing.T) {
	e := newEquivEnv(t)
	var out strings.Builder
	out.WriteString("## GET ticket\n" + e.answer(e.admin, "GET", "/api/v1/assurance/identity/service-mark?source=ticket&ref=TCK-404", nil, nil))
	out.WriteString("## POST ticket\n" + e.answer(e.admin, "POST", "/api/v1/assurance/identity/service-mark", nil, map[string]any{"source": "ticket", "ref": "TCK-404"}))
	out.WriteString("## POST ticket undo\n" + e.answer(e.admin, "POST", "/api/v1/assurance/identity/service-mark", nil, map[string]any{"source": "ticket", "ref": "TCK-404", "undo": true}))
	out.WriteString("## POST alert (unknown)\n" + e.answer(e.admin, "POST", "/api/v1/assurance/identity/service-mark", nil, map[string]any{"source": "alert", "ref": "99999"}))
	out.WriteString("## POST bad source\n" + e.answer(e.admin, "POST", "/api/v1/assurance/identity/service-mark", nil, map[string]any{"source": "nope", "ref": "1"}))
	out.WriteString("## POST account\n" + e.answer(e.admin, "POST", "/api/v1/assurance/identity/service-mark", nil, map[string]any{"source": "account", "db_user": "svc_app", "server": "srv1"}))
	out.WriteString("## GET account\n" + e.answer(e.admin, "GET", "/api/v1/assurance/identity/service-mark?source=account&db_user=svc_app&server=srv1", nil, nil))
	// a ticket row (stored by an earlier Enterprise period) is found by both builds
	if _, err := e.pg.Exec(`INSERT INTO person_tickets (id, db_user, db_server) VALUES ('TCK-1', 'svc_two', 'srv2')`); err != nil {
		t.Fatal(err)
	}
	out.WriteString("## GET existing ticket\n" + e.answer(e.admin, "GET", "/api/v1/assurance/identity/service-mark?source=ticket&ref=TCK-1", nil, nil))
	equivGolden(t, "service_mark_ticket", canonDrop(out.String(), "at", "updated_at", "marked_at", "created_at"))
}

// canonDrop removes lines that carry a volatile key from an already rendered answer text.
func canonDrop(s string, keys ...string) string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		skip := false
		for _, k := range keys {
			if strings.Contains(l, `"`+k+`":`) {
				skip = true
			}
		}
		if !skip {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

// Row 10 (masking health rule): the drift and unmasked-access checks over stored state, in every build.
func TestParityHealthMaskingRule(t *testing.T) {
	e := newEquivEnv(t)
	ctx := context.Background()
	eval := func(check string, params map[string]any) string {
		p := map[string]any{"check": check}
		for k, v := range params {
			p[k] = v
		}
		er, err := evalHealthMasking(ctx, &AlertEngine{gm: e.a.GM}, evalContext{Rule: AlertRule{Kind: "health_masking", Params: p}, Now: time.Now()})
		var b strings.Builder
		b.WriteString("## " + check + " err=" + strconv.FormatBool(err != nil) + "\n")
		for _, m := range er.Matches {
			b.WriteString(m.Fingerprint + " | " + m.Title + " | " + m.TitleEN + " | " + m.Summary + "\n")
		}
		return b.String()
	}
	out := eval("drift", nil) + eval("exemption", nil)
	if _, err := e.pg.Exec(`INSERT INTO scan_targets (id, engine, host, port, display_name) VALUES ('tg-1', 'sqlserver', 'db1.example.test', 1433, 'CRM')`); err != nil {
		t.Fatal(err)
	}
	var rid int64
	if err := e.pg.QueryRow(`INSERT INTO masking_rules (target_id, engine, db_name, schema_name, table_name, column_name, status, last_error)
		VALUES ('tg-1', 'sqlserver', 'crm', 'dbo', 'customer', 'card_no', 'drift', 'mask removed') RETURNING id`).Scan(&rid); err != nil {
		t.Fatal(err)
	}
	if _, err := e.pg.Exec(`INSERT INTO masking_events (rule_id, target_id, action, details) VALUES ($1, 'tg-1', 'exemption',
		'{"principal":"report_user","kind":"UNMASK","scope":"database","object":"crm"}')`, rid); err != nil {
		t.Fatal(err)
	}
	out += eval("drift", nil) + eval("exemption", map[string]any{"window_hours": 24})
	equivGolden(t, "health_masking_rule", strings.ReplaceAll(out, "|masking|drift|"+strconv.FormatInt(rid, 10), "|masking|drift|N"))
}

// Row 10 (scan health rule): a scan target that failed three times in a row raises the same alert in every build.
func TestParityHealthScanFailedRule(t *testing.T) {
	e := newEquivEnv(t)
	ctx := context.Background()
	eval := func() string {
		er, err := evalHealthScanFailed(ctx, e.a.Alerts, evalContext{Rule: AlertRule{Kind: "health_scan_failed", Params: map[string]any{}}, Now: time.Now()})
		var b strings.Builder
		b.WriteString("err=" + strconv.FormatBool(err != nil) + " matches=" + strconv.Itoa(len(er.Matches)) + "\n")
		for _, m := range er.Matches {
			b.WriteString(m.Fingerprint + " | " + m.Title + " | " + m.TitleEN + " | " + m.Summary + " | " + m.SummaryEN + "\n")
		}
		return b.String()
	}
	out := eval()
	if _, err := e.pg.Exec(`INSERT INTO scan_targets (id, engine, host, port, display_name, status, enabled, consecutive_failures, last_error_kind, last_error)
		VALUES ('tg-f', 'postgresql', 'db2.example.test', 5432, 'Billing', 'failed', TRUE, 3, 'auth', 'password authentication failed')`); err != nil {
		t.Fatal(err)
	}
	out += eval()
	if _, err := e.pg.Exec(`UPDATE scan_targets SET consecutive_failures = 2 WHERE id = 'tg-f'`); err != nil {
		t.Fatal(err)
	}
	out += eval()
	equivGolden(t, "health_scan_failed_rule", out)
}

// Row 10 (history import health rule): a history import paused on disk for more than two minutes and one stuck in error raise the same alerts in every build.
func TestParityHealthHistoryImportRule(t *testing.T) {
	e := newEquivEnv(t)
	ctx := context.Background()
	now := time.Now()
	eval := func() string {
		er, err := evalHealthHistoryImport(ctx, &AlertEngine{gm: e.a.GM}, evalContext{Rule: AlertRule{Kind: "health_history_import", Params: map[string]any{}}, Now: now})
		var b strings.Builder
		b.WriteString("err=" + strconv.FormatBool(err != nil) + " matches=" + strconv.Itoa(len(er.Matches)) + "\n")
		for _, m := range er.Matches {
			b.WriteString(m.Fingerprint + " | " + m.Title + " | " + m.TitleEN + " | " + m.Summary + " | " + m.SummaryEN + "\n")
		}
		return b.String()
	}
	out := eval()
	for _, q := range []string{
		`INSERT INTO cloudwatch_logs_integrations (id, name, region) VALUES ('cwl-1', 'orders-audit', 'eu-central-1'), ('cwl-2', 'billing-audit', 'eu-central-1')`,
		`INSERT INTO cloudwatch_logs_history (integration_id, log_group, state, cursor_ms, pause_percent, pause_reason, pause_since, updated_at)
			VALUES ('cwl-1', '/aws/rds/orders/audit', 'paused_disk', 1700000000000, 74.5, 'disk', NOW() - INTERVAL '10 minutes', NOW())`,
		`INSERT INTO cloudwatch_logs_history (integration_id, log_group, state, last_error, updated_at)
			VALUES ('cwl-2', '/aws/rds/billing/audit', 'error', 'AccessDenied: logs:FilterLogEvents', NOW() - INTERVAL '30 minutes')`,
	} {
		if _, err := e.pg.Exec(q); err != nil {
			t.Fatalf("%v\n%s", err, q)
		}
	}
	out += eval()
	equivGolden(t, "health_history_import_rule", out)
}

// Row 10 (audit heartbeat "stopped" health rule, round 5): the worker writes the heartbeat records in every build, so the source-silence rule must mark a
// source whose audit log stopped as silent and raise "Audit log stopped" in the Community source build exactly as the unlicensed official build does.
func TestParityHealthAuditHeartbeatRule(t *testing.T) {
	e := newEquivEnv(t)
	ctx := context.Background()
	now := time.Now().UTC()
	put := func(key string, v any) {
		b, _ := json.Marshal(v)
		if _, err := e.pg.Exec(`INSERT INTO system_settings (key, value, updated_at) VALUES ($1, $2::jsonb, NOW()) ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`, key, string(b)); err != nil {
			t.Fatal(err)
		}
	}
	hour := now.Truncate(time.Hour).Unix()
	rec := func(asset string, last time.Time) auditheartbeat.Record {
		return auditheartbeat.Record{Asset: asset, First: now.Add(-72 * time.Hour), Last: last, Gaps: map[int64]int64{hour: 12}}
	}
	put(auditheartbeat.PipelineKey, auditheartbeat.Pipeline{AliveAt: now, Since: now.Add(-96 * time.Hour)})
	put(auditheartbeat.Key("db-stopped"), rec("db-stopped", now.Add(-3*time.Hour-30*time.Second)))
	put(auditheartbeat.Key("db-alive"), rec("db-alive", now.Add(-5*time.Second)))
	rep := AssetHealthReport{Mode: "live", Reference: now, Assets: []AssetHealth{
		{Asset: "db-stopped", Engine: "PERCONA", Status: "ok"},
		{Asset: "db-alive", Engine: "PERCONA", Status: "silent", AuditOffSuspect: true},
		{Asset: "db-unknown", Engine: "MYSQL", Status: "ok"},
	}}
	(&AlertEngine{gm: e.a.GM}).applyAuditHeartbeats(ctx, &rep, map[string]any{})
	var b strings.Builder
	for _, a := range rep.Assets {
		b.WriteString(a.Asset + " status=" + a.Status + " heartbeat=" + strconv.FormatBool(a.Heartbeat) + " suspect=" + strconv.FormatBool(a.AuditOffSuspect) +
			" silent=" + strconv.FormatInt(a.SilentMinutes, 10) + " expected=" + strconv.FormatInt(a.ExpectedMax, 10) + "\n")
		if a.Heartbeat && a.Status == "silent" {
			m := auditStoppedMatch(a, a.Engine+" "+a.Asset, a.Asset+" ("+a.Engine+")", humanSpan(a.SilentMinutes), humanSpan(a.ExpectedMax), rep.Mode)
			b.WriteString(m.Fingerprint + " | " + m.Title + " | " + m.TitleEN + "\n")
		}
	}
	equivGolden(t, "health_audit_heartbeat_rule", b.String())
}
