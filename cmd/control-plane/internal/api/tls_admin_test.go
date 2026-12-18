// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/qubesight/control-plane/internal/auth"
)

// fakeGateway records what the control plane sends to the gateway's management endpoint and answers from a table.
type fakeGateway struct {
	mu     sync.Mutex
	calls  []gwCall
	status map[string]int
	reply  map[string]string
}

type gwCall struct {
	Method, URI, Token, Body string
}

func newFakeGateway() *fakeGateway {
	return &fakeGateway{status: map[string]int{}, reply: map[string]string{}}
}

func (f *fakeGateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	key := r.Method + " " + r.URL.Path
	f.mu.Lock()
	f.calls = append(f.calls, gwCall{r.Method, r.URL.RequestURI(), r.Header.Get(auth.HeaderInternalToken), string(b)})
	st, ok := f.status[key]
	if !ok {
		st = http.StatusOK
	}
	body := f.reply[key]
	if body == "" {
		body = `{"ok":true}`
	}
	f.mu.Unlock()
	if strings.HasSuffix(r.URL.Path, "/certificate") && st == http.StatusOK {
		w.Header().Set("Content-Type", "application/x-pem-file")
	} else {
		w.Header().Set("Content-Type", "application/json")
	}
	w.WriteHeader(st)
	_, _ = io.WriteString(w, body)
}

func (f *fakeGateway) last() gwCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.calls) == 0 {
		return gwCall{}
	}
	return f.calls[len(f.calls)-1]
}

func (f *fakeGateway) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

type tlsAuditRecord struct {
	Action, Outcome, Target string
	Details                 map[string]any
}

type tlsAuditLog struct {
	mu   sync.Mutex
	recs []tlsAuditRecord
}

func (l *tlsAuditLog) add(_ *http.Request, action, outcome, target string, details map[string]any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.recs = append(l.recs, tlsAuditRecord{action, outcome, target, details})
}

func (l *tlsAuditLog) all() []tlsAuditRecord {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]tlsAuditRecord{}, l.recs...)
}

func tlsRouter(t *testing.T, gwURL string, role auth.Role) (http.Handler, *tlsAuditLog) {
	t.Helper()
	t.Setenv("GATEWAY_TLS_URL", gwURL)
	t.Setenv("GATEWAY_TLS_TOKEN", "tls-token-789")
	t.Setenv("INTERNAL_API_TOKEN", "svc-token-123") // stack-wide: the gateway must never receive it
	t.Setenv("GATEWAY_ADMIN_TOKEN", "gw-admin-456") // the updater's token: not the one for certificates
	a := &Assurance{}
	a.Audit = NewAuditService(func() *sql.DB { return nil })
	ta := newTLSAdmin(a)
	log := &tlsAuditLog{}
	ta.audit = log.add
	mux := http.NewServeMux()
	ta.register(mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := auth.ContextWithUser(r.Context(), &auth.User{Username: "alice", Role: role})
		mux.ServeHTTP(w, r.WithContext(ctx))
	}), log
}

func doReq(h http.Handler, method, path string, body any, hdr ...string) *httptest.ResponseRecorder {
	var rd io.Reader
	switch v := body.(type) {
	case nil:
	case string:
		rd = strings.NewReader(v)
	default:
		b, _ := json.Marshal(v)
		rd = strings.NewReader(string(b))
	}
	req := httptest.NewRequest(method, path, rd)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestTLSAdmin_OnlyAdministratorsPass(t *testing.T) {
	gw := newFakeGateway()
	ts := httptest.NewServer(gw)
	defer ts.Close()
	for _, role := range []auth.Role{auth.RoleAnalyst, auth.RoleDBA, auth.RoleAuditor, auth.RoleAccessManager} {
		h, log := tlsRouter(t, ts.URL, role)
		for _, c := range []struct{ method, path string }{
			{"GET", "/api/v1/admin/tls"}, {"GET", "/api/v1/admin/tls/certificate"}, {"POST", "/api/v1/admin/tls/validate"}, {"POST", "/api/v1/admin/tls/apply"},
			{"POST", "/api/v1/admin/tls/regenerate"}, {"POST", "/api/v1/admin/tls/rollback"}, {"POST", "/api/v1/admin/tls/csr"}, {"DELETE", "/api/v1/admin/tls/csr"},
		} {
			rec := doReq(h, c.method, c.path, `{}`)
			if rec.Code != http.StatusForbidden {
				t.Errorf("role %s %s %s: %d, want 403", role, c.method, c.path, rec.Code)
			}
		}
		if len(log.all()) != 0 {
			t.Errorf("a refused role must not produce audit records: %v", log.all())
		}
	}
	if gw.count() != 0 {
		t.Fatalf("a refused role must never reach the gateway (%d calls)", gw.count())
	}
}

func TestTLSAdmin_UsesItsOwnTokenAndAsksAboutTheHostTheOperatorUses(t *testing.T) {
	gw := newFakeGateway()
	gw.reply["GET /tls"] = `{"enabled":true,"status":{"active":{"fingerprint_sha256":"AA:BB","source":"self-signed"},"persistent":true},"coverage":{"qs.example":true}}`
	ts := httptest.NewServer(gw)
	defer ts.Close()
	h, _ := tlsRouter(t, ts.URL, auth.RoleAdmin)

	rec := doReq(h, "GET", "/api/v1/admin/tls", nil, "X-Forwarded-Host", "qs.example:8443")
	if rec.Code != 200 || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("status: %d %v", rec.Code, rec.Header())
	}
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out["manageable"] != true || out["enabled"] != true || out["current_host"] != "qs.example" || out["current_host_covered"] != true {
		t.Fatalf("status payload: %v", out)
	}
	if st, _ := out["status"].(map[string]any); st == nil || st["persistent"] != true {
		t.Fatalf("the gateway's status must be passed on: %v", out)
	}
	last := gw.last()
	if last.Token != "tls-token-789" {
		t.Fatalf("the gateway must be called with GATEWAY_TLS_TOKEN only, got %q", last.Token)
	}
	if u, _ := url.Parse(last.URI); u.Path != "/tls" || u.Query().Get("host") != "qs.example" {
		t.Fatalf("the status call must ask about the operator's host: %s", last.URI)
	}
	for _, c := range gw.calls {
		if c.Token == "svc-token-123" || c.Token == "gw-admin-456" {
			t.Fatalf("another service's token was sent to the gateway: %q", c.Token)
		}
	}
}

func TestTLSAdmin_StatusDegradesInsteadOfFailing(t *testing.T) {
	// not configured (no token)
	t.Setenv("GATEWAY_TLS_URL", "http://127.0.0.1:1")
	t.Setenv("GATEWAY_TLS_TOKEN", "")
	a := &Assurance{}
	a.Audit = NewAuditService(func() *sql.DB { return nil })
	mux := http.NewServeMux()
	newTLSAdmin(a).register(mux)
	as := func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h.ServeHTTP(w, r.WithContext(auth.ContextWithUser(r.Context(), &auth.User{Username: "alice", Role: auth.RoleAdmin})))
		})
	}
	rec := doReq(as(mux), "GET", "/api/v1/admin/tls", nil)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if rec.Code != 200 || out["manageable"] != false || out["reason"] != "not_configured" {
		t.Fatalf("no token: %d %v", rec.Code, out)
	}
	if rec := doReq(as(mux), "POST", "/api/v1/admin/tls/apply", `{"certificate":"x"}`); rec.Code != 503 || !strings.Contains(rec.Body.String(), "tls_not_configured") {
		t.Fatalf("a change without a configured token: %d %s", rec.Code, rec.Body.String())
	}

	// gateway down
	h, _ := tlsRouter(t, "http://127.0.0.1:1", auth.RoleAdmin)
	rec = doReq(h, "GET", "/api/v1/admin/tls", nil)
	out = nil
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if rec.Code != 200 || out["manageable"] != false || out["reason"] != "gateway_unreachable" {
		t.Fatalf("gateway down: %d %v", rec.Code, out)
	}
	if rec := doReq(h, "POST", "/api/v1/admin/tls/rollback", nil); rec.Code != 503 || !strings.Contains(rec.Body.String(), "tls_gateway_unavailable") {
		t.Fatalf("rollback with the gateway down: %d %s", rec.Code, rec.Body.String())
	}
}

func TestTLSAdmin_AGatewayWithoutATokenIsReportedAsNotConfigured(t *testing.T) {
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"error":"tls_management_disabled"}`)
	}))
	defer gw.Close()
	h, _ := tlsRouter(t, gw.URL, auth.RoleAdmin)
	rec := doReq(h, "GET", "/api/v1/admin/tls", nil)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if rec.Code != 200 || out["manageable"] != false || out["reason"] != "not_configured" {
		t.Fatalf("the gateway has no management token: %d %v", rec.Code, out)
	}
}

func TestTLSAdmin_ARejectedTokenIsNotASessionExpiry(t *testing.T) {
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusUnauthorized) }))
	defer gw.Close()
	h, log := tlsRouter(t, gw.URL, auth.RoleAdmin)
	rec := doReq(h, "POST", "/api/v1/admin/tls/regenerate", `{}`)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "tls_service_rejected") {
		t.Fatalf("a 401 from the gateway is a configuration fault, not the operator's session: %d %s", rec.Code, rec.Body.String())
	}
	if recs := log.all(); len(recs) != 1 || recs[0].Outcome != "failure" {
		t.Fatalf("the attempt is audited as a failure: %+v", recs)
	}
	rec = doReq(h, "GET", "/api/v1/admin/tls", nil)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if rec.Code != 200 || out["reason"] != "token_mismatch" {
		t.Fatalf("status with a rejected token: %d %v", rec.Code, out)
	}
}

func TestTLSAdmin_ApplyForwardsTheKeyOnceAddsTheHostAndAuditsWithoutKeyMaterial(t *testing.T) {
	gw := newFakeGateway()
	gw.reply["POST /tls/apply"] = `{"ok":true,"info":{"fingerprint_sha256":"AA:BB:CC","source":"custom","common_name":"qs.example","issuer_common_name":"Corp CA","not_after":"2027-01-01T00:00:00Z","key_type":"ECDSA P-256","self_signed":false,"dns_names":["qs.example"],"ip_addresses":[],"serial":"01"},"report":{"ok":true,"findings":[]},"self_check":{"ok":true}}`
	ts := httptest.NewServer(gw)
	defer ts.Close()
	h, log := tlsRouter(t, ts.URL, auth.RoleAdmin)

	const key = "-----BEGIN PRIVATE KEY-----\nTOP-SECRET-KEY-BYTES\n-----END PRIVATE KEY-----"
	rec := doReq(h, "POST", "/api/v1/admin/tls/apply", map[string]any{"certificate": "-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----", "private_key": key, "hosts": []string{"other.example"}},
		"X-Forwarded-Host", "qs.example:8443")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Fatalf("apply: %d %s", rec.Code, rec.Body.String())
	}
	call := gw.last()
	if call.Method != "POST" || call.URI != "/tls/apply" {
		t.Fatalf("forwarded to %s %s", call.Method, call.URI)
	}
	var sent tlsCertBody
	_ = json.Unmarshal([]byte(call.Body), &sent)
	if sent.PrivateKey != key || !strings.Contains(sent.Certificate, "BEGIN CERTIFICATE") {
		t.Fatalf("the certificate and key must reach the gateway intact: %+v", sent)
	}
	if strings.Join(sent.Hosts, ",") != "other.example,qs.example" {
		t.Fatalf("the operator's own host must be added for the coverage check: %v", sent.Hosts)
	}

	recs := log.all()
	if len(recs) != 1 || recs[0].Action != "gui_certificate_apply" || recs[0].Outcome != "success" || recs[0].Target != "AA:BB:CC" {
		t.Fatalf("audit: %+v", recs)
	}
	if recs[0].Details["key_source"] != "uploaded" || recs[0].Details["issuer_common_name"] != "Corp CA" || recs[0].Details["source"] != "custom" {
		t.Fatalf("audit details: %v", recs[0].Details)
	}
	dump, _ := json.Marshal(recs)
	for _, secret := range []string{"TOP-SECRET-KEY-BYTES", "PRIVATE KEY", "BEGIN CERTIFICATE"} {
		if strings.Contains(string(dump), secret) {
			t.Fatalf("the audit trail must never hold key material or PEM: %s", dump)
		}
	}
}

func TestTLSAdmin_AFailedApplyIsAuditedWithItsErrorCodesOnly(t *testing.T) {
	gw := newFakeGateway()
	gw.status["POST /tls/apply"] = http.StatusUnprocessableEntity
	gw.reply["POST /tls/apply"] = `{"ok":false,"report":{"ok":false,"findings":[{"level":"error","code":"key_mismatch"},{"level":"warning","code":"host_not_covered","detail":"x"},{"level":"error","code":"expired","detail":"2020"}]}}`
	ts := httptest.NewServer(gw)
	defer ts.Close()
	h, log := tlsRouter(t, ts.URL, auth.RoleAdmin)
	rec := doReq(h, "POST", "/api/v1/admin/tls/apply", map[string]any{"certificate": "c", "private_key": ""})
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "key_mismatch") {
		t.Fatalf("the validation report must reach the UI: %d %s", rec.Code, rec.Body.String())
	}
	recs := log.all()
	if len(recs) != 1 || recs[0].Outcome != "failure" {
		t.Fatalf("audit: %+v", recs)
	}
	codes, _ := recs[0].Details["errors"].([]string)
	if strings.Join(codes, ",") != "key_mismatch,expired" || recs[0].Details["key_source"] != "pending_csr" {
		t.Fatalf("only error codes are recorded (and where the key came from): %v", recs[0].Details)
	}
}

func TestTLSAdmin_RegenerateRollbackAndCSR(t *testing.T) {
	gw := newFakeGateway()
	gw.reply["POST /tls/regenerate"] = `{"ok":true,"info":{"fingerprint_sha256":"11:22","source":"self-signed","dns_names":["a.example","qs.example"]}}`
	gw.reply["POST /tls/rollback"] = `{"ok":true,"info":{"fingerprint_sha256":"33:44","source":"custom"}}`
	gw.reply["POST /tls/csr"] = `{"ok":true,"csr":{"csr_pem":"-----BEGIN CERTIFICATE REQUEST-----\nAAA\n-----END CERTIFICATE REQUEST-----","hosts":["qs.example"]}}`
	ts := httptest.NewServer(gw)
	defer ts.Close()
	h, log := tlsRouter(t, ts.URL, auth.RoleAdmin)

	if rec := doReq(h, "POST", "/api/v1/admin/tls/regenerate", map[string]any{"hosts": []string{"a.example"}}, "X-Forwarded-Host", "qs.example"); rec.Code != 200 {
		t.Fatalf("regenerate: %d %s", rec.Code, rec.Body.String())
	}
	var sent tlsHostsBody
	_ = json.Unmarshal([]byte(gw.last().Body), &sent)
	if strings.Join(sent.Hosts, ",") != "a.example,qs.example" {
		t.Fatalf("regenerate hosts: %v", sent.Hosts)
	}

	if rec := doReq(h, "POST", "/api/v1/admin/tls/rollback", nil); rec.Code != 200 {
		t.Fatalf("rollback: %d %s", rec.Code, rec.Body.String())
	}
	gw.status["POST /tls/rollback"] = http.StatusConflict
	gw.reply["POST /tls/rollback"] = `{"error":"no_previous"}`
	if rec := doReq(h, "POST", "/api/v1/admin/tls/rollback", nil); rec.Code != http.StatusConflict {
		t.Fatalf("a rollback with nothing to go back to is relayed as 409, got %d", rec.Code)
	}

	// a CSR without names defaults to the host the operator uses
	if rec := doReq(h, "POST", "/api/v1/admin/tls/csr", map[string]any{"key_type": "rsa-2048"}, "X-Forwarded-Host", "qs.example"); rec.Code != 200 {
		t.Fatalf("csr: %d %s", rec.Code, rec.Body.String())
	}
	var csr tlsCSRBody
	_ = json.Unmarshal([]byte(gw.last().Body), &csr)
	if strings.Join(csr.Hosts, ",") != "qs.example" || csr.KeyType != "rsa-2048" {
		t.Fatalf("csr body: %+v", csr)
	}
	if rec := doReq(h, "DELETE", "/api/v1/admin/tls/csr", nil); rec.Code != 200 || gw.last().Method != "DELETE" {
		t.Fatalf("discard: %d %v", rec.Code, gw.last())
	}

	actions := []string{}
	for _, r := range log.all() {
		actions = append(actions, r.Action+":"+r.Outcome)
	}
	want := "gui_certificate_regenerate:success,gui_certificate_rollback:success,gui_certificate_rollback:failure,gui_certificate_csr_create:success,gui_certificate_csr_discard:success"
	if strings.Join(actions, ",") != want {
		t.Fatalf("audit trail:\n got %v\nwant %s", actions, want)
	}
	dump, _ := json.Marshal(log.all())
	if strings.Contains(string(dump), "CERTIFICATE REQUEST") {
		t.Fatalf("the CSR itself is not audited: %s", dump)
	}
}

func TestTLSAdmin_DownloadAndValidate(t *testing.T) {
	gw := newFakeGateway()
	gw.reply["GET /tls/certificate"] = "-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n"
	gw.reply["POST /tls/validate"] = `{"ok":true,"findings":[{"level":"warning","code":"host_not_covered","detail":"qs.example"}]}`
	ts := httptest.NewServer(gw)
	defer ts.Close()
	h, log := tlsRouter(t, ts.URL, auth.RoleAdmin)

	rec := doReq(h, "GET", "/api/v1/admin/tls/certificate", nil)
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "application/x-pem-file" ||
		!strings.Contains(rec.Header().Get("Content-Disposition"), `attachment; filename="qubesight-gui-certificate.pem"`) ||
		!strings.HasPrefix(rec.Body.String(), "-----BEGIN CERTIFICATE-----") {
		t.Fatalf("download: %d %v %q", rec.Code, rec.Header(), rec.Body.String())
	}
	gw.status["GET /tls/certificate"] = http.StatusConflict
	gw.reply["GET /tls/certificate"] = `{"error":"tls_disabled"}`
	if rec := doReq(h, "GET", "/api/v1/admin/tls/certificate", nil); rec.Code != http.StatusConflict || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("download with TLS off: %d %v", rec.Code, rec.Header())
	}

	rec = doReq(h, "POST", "/api/v1/admin/tls/validate", map[string]any{"certificate": "c", "private_key": "k"}, "X-Forwarded-Host", "qs.example")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "host_not_covered") {
		t.Fatalf("validate: %d %s", rec.Code, rec.Body.String())
	}
	if len(log.all()) != 0 {
		t.Fatalf("read-only calls are not audited: %+v", log.all())
	}
}

func TestTLSAdmin_RequestBodiesAreBoundedAndStrict(t *testing.T) {
	gw := newFakeGateway()
	ts := httptest.NewServer(gw)
	defer ts.Close()
	h, _ := tlsRouter(t, ts.URL, auth.RoleAdmin)
	big := `{"certificate":"` + strings.Repeat("A", 2<<20) + `"}`
	if rec := doReq(h, "POST", "/api/v1/admin/tls/apply", big); rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized: %d", rec.Code)
	}
	if rec := doReq(h, "POST", "/api/v1/admin/tls/apply", `{"certificate":"x","privatekey":"y"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("a misspelt field must not silently drop the key: %d", rec.Code)
	}
	if rec := doReq(h, "POST", "/api/v1/admin/tls/regenerate", `{not json`); rec.Code != http.StatusBadRequest {
		t.Fatalf("malformed JSON: %d", rec.Code)
	}
	if gw.count() != 0 {
		t.Fatalf("a rejected request must not reach the gateway (%d calls)", gw.count())
	}
}

func TestRequestHost(t *testing.T) {
	for _, c := range []struct {
		forwarded, host, want string
	}{
		{"qs.example:8443", "gateway:8080", "qs.example"},
		{"qs.example", "", "qs.example"},
		{"[2001:db8::1]:8443", "", "2001:db8::1"},
		{"10.0.0.5:8080, 192.168.1.1", "", "10.0.0.5"},
		{"", "direct.example:3000", "direct.example"},
		{"evil.example/../x", "", ""},
		{"a b", "", ""},
		{"", "", ""},
		{strings.Repeat("a", 300), "", ""},
	} {
		req := httptest.NewRequest("GET", "/", nil)
		req.Host = c.host
		if c.forwarded != "" {
			req.Header.Set("X-Forwarded-Host", c.forwarded)
		}
		if c.host == "" {
			req.Host = ""
		}
		if got := requestHost(req); got != c.want {
			t.Errorf("X-Forwarded-Host %q Host %q → %q, want %q", c.forwarded, c.host, got, c.want)
		}
	}
	if got := withHost([]string{"A.example"}, "a.example"); len(got) != 1 {
		t.Errorf("the host is not duplicated (case-insensitive): %v", got)
	}
	if got := withHost([]string{"a"}, ""); len(got) != 1 {
		t.Errorf("an empty host adds nothing: %v", got)
	}
}
