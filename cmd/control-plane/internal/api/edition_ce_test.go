// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build !ee

package api

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/buildinfo"
	"github.com/qubesight/control-plane/internal/capabilities"
)

// A Community build (no `ee` tag) has no Enterprise code, so a licence cannot unlock anything: every route the manifest lists as Enterprise answers
// 501 capability_disabled with the capability id the UI keys its lock cards on - the SAME answer an unlicensed official build gives - even when the
// licence check says "licensed". Decision (OSS phase B0): the Enterprise routes stay registered in the Community build as generated stubs instead of
// disappearing (404) because the UI and API clients rely on the 501 body.
func TestCommunityBuildAnswers501ForEnterpriseRoutes(t *testing.T) {
	if buildinfo.EnterpriseCode {
		t.Fatal("this test belongs to the Community build")
	}
	capabilities.SetLicenseCheck(func() bool { return true })
	t.Cleanup(func() { capabilities.SetLicenseCheck(nil) })
	reg := capabilities.DefaultRegistry()
	mux, _ := buildEditionMux(t, reg)

	// The separated families are the routes of the generated stub file; routes of families that are not separated yet still run their real
	// (Enterprise-licence gated) code in this build and are covered by TestEditionRouteManifest.
	stubs, err := os.ReadFile("ee_routes_ce.go")
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`mux\.HandleFunc\("([^"]+)", capabilities\.AlwaysDisabled\(capabilities\.CapabilityID\("(\w+)"\)\)\)`)
	n := 0
	for _, m := range re.FindAllStringSubmatch(string(stubs), -1) {
		pat, capID := m[1], m[2]
		ri := routeInfo{Method: "ANY", Path: pat}
		if method, path, ok := strings.Cut(pat, " "); ok {
			ri = routeInfo{Method: method, Path: path}
		}
		code, got := probe(mux, ri)
		n++
		if code != 501 || got != capID {
			t.Errorf("%s: Community build answered %d %q, want 501 capability_disabled %q", pat, code, got, capID)
		}
	}
	if n == 0 {
		t.Fatal("no stub routes found in ee_routes_ce.go")
	}
	t.Logf("%d separated Enterprise routes answer 501 in the Community build", n)
}
