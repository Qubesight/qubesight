// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

//go:build !ee

package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/qubesight/control-plane/internal/capabilities"
)

// The Community build answers every Guardium management path of the Enterprise build with 501 capability_disabled (guardium_management).
func TestGuardiumManagementPathsMatch(t *testing.T) {
	src, err := os.ReadFile("guardium_mgmt_routes_ee.go")
	if os.IsNotExist(err) {
		t.Skip("guardium_mgmt_routes_ee.go is not in this tree (Community export); the private tree pins the list")
	}
	if err != nil {
		t.Fatal(err)
	}
	var ee []string
	for _, m := range regexp.MustCompile(`http\.HandleFunc\("([^"]+)"`).FindAllStringSubmatch(string(src), -1) {
		ee = append(ee, m[1])
	}
	if strings.Join(ee, ",") != strings.Join(guardiumManagementPaths, ",") {
		t.Fatalf("paths differ:\nee %v\nce %v", ee, guardiumManagementPaths)
	}
	h := capabilities.AlwaysDisabled(capabilities.CapGuardiumManagement)
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodGet, guardiumManagementPaths[0], nil))
	if rec.Code != http.StatusNotImplemented || !strings.Contains(rec.Body.String(), string(capabilities.CapGuardiumManagement)) {
		t.Fatalf("answer: %d %s", rec.Code, rec.Body.String())
	}
}
