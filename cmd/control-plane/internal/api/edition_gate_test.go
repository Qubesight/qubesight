// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/buildinfo"
	"github.com/qubesight/control-plane/internal/capabilities"
)

// Community edition (no licence): the Enterprise endpoints return 501 capability_disabled on the server side; the endpoints that remain in Community
// (users, LDAP, MFA, alarms, e-mail/webhook channels, backup, sensitive-data log discovery, audit log viewing) reach the handler.
// When the licence arrives the Enterprise endpoints open.
func TestCommunityEditionGatesEnterpriseRoutes(t *testing.T) {
	licensed := false
	capabilities.SetLicenseCheck(func() bool { return licensed })
	t.Cleanup(func() { capabilities.SetLicenseCheck(nil) })

	reg := capabilities.DefaultRegistry()
	a := &Assurance{}
	mux := http.NewServeMux()
	a.RegisterRoutes(mux, reg)
	a.RegisterReportDeliveryRoutes(mux, reg)
	a.RegisterReportAlertRoutes(mux, reg)

	enterprise := []string{
		"GET /api/v1/assurance/identity/sso",
		"GET /api/v1/assurance/identity/sod",
		"GET /api/v1/assurance/dr/readiness",
		"GET /api/v1/assurance/cluster/status",
		"GET /api/v1/assurance/sensitive/scan/targets",
		"GET /api/v1/assurance/audit/export",
		"GET /api/v1/assurance/evidence",
		"GET /api/v1/assurance/evidence/verify",
		"GET /api/v1/assurance/sources/health",
		"GET /api/v1/guardium/health/overview",
		"GET /api/v1/guardium/ignore/overview",
		"GET /api/v1/reports/deliveries",
		"GET /api/v1/assurance/report-alerts",
		"POST /api/v1/assurance/report-alerts/test",
		"POST /api/v1/assurance/coldtier/vault",
	}
	community := []string{
		"GET /api/v1/assurance/users",
		"GET /api/v1/assurance/identity/ldap",
		"GET /api/v1/assurance/identity/mfa-policy",
		"GET /api/v1/assurance/alerts",
		"GET /api/v1/assurance/alert-rules",
		"GET /api/v1/assurance/notifications/channels",
		"GET /api/v1/assurance/backup/overview",
		"GET /api/v1/assurance/backup/config",
		"GET /api/v1/assurance/sensitive/log/findings",
		"GET /api/v1/assurance/sensitive/findings",
		"GET /api/v1/assurance/audit/events",
		"GET /api/v1/assurance/coldtier/status",
	}
	// The handler dependencies (the database) are not in this test: a request that passes the gate may panic in the handler; that too means "it passed the gate".
	code := func(route string) (status int) {
		defer func() {
			if recover() != nil {
				status = http.StatusInternalServerError
			}
		}()
		var m, p string
		for i := range route {
			if route[i] == ' ' {
				m, p = route[:i], route[i+1:]
				break
			}
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(m, p, nil))
		return rec.Code
	}
	for _, r := range enterprise {
		if c := code(r); c != http.StatusNotImplemented {
			t.Errorf("community: %s = %d, want 501", r, c)
		}
	}
	for _, r := range community {
		if c := code(r); c == http.StatusNotImplemented {
			t.Errorf("community: %s must stay available, got 501", r)
		}
	}
	licensed = true
	if !buildinfo.EnterpriseCode {
		// A Community build has no Enterprise code: a licence opens nothing (TestCommunityBuildAnswers501ForEnterpriseRoutes checks the separated routes).
		return
	}
	for _, r := range enterprise {
		if c := code(r); c == http.StatusNotImplemented {
			t.Errorf("enterprise: %s still 501 with a license", r)
		}
	}
}

// In Community the e-mail and webhook channels can be set up; the Slack/Teams/PagerDuty/syslog channel is rejected with 403 enterprise_required.
func TestCommunityEditionRejectsEnterpriseChannelTypes(t *testing.T) {
	capabilities.SetLicenseCheck(func() bool { return false })
	t.Cleanup(func() { capabilities.SetLicenseCheck(nil) })
	a := &Assurance{capReg: capabilities.DefaultRegistry()}
	admin := &auth.User{Username: "admin", Role: auth.RoleAdmin}
	for _, typ := range []string{ChanSlack, ChanTeams, ChanPagerDuty, ChanSyslog} {
		body, _ := json.Marshal(map[string]any{"name": "x", "type": typ, "enabled": true, "config": map[string]any{}})
		req := httptest.NewRequest(http.MethodPost, "/api/v1/assurance/notifications/channels", bytes.NewReader(body))
		req = req.WithContext(auth.ContextWithUser(req.Context(), admin))
		rec := httptest.NewRecorder()
		a.handleChannelSave(rec, req)
		if rec.Code != http.StatusForbidden || !bytes.Contains(rec.Body.Bytes(), []byte("enterprise_required")) {
			t.Fatalf("%s: %d %s", typ, rec.Code, rec.Body.String())
		}
	}
}
