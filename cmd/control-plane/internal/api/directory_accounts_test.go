// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/qubesight/control-plane/internal/auth"
	"github.com/qubesight/control-plane/internal/capabilities"
)

// The account directory paths must be open to access_manager in the middleware (separation of duties: only the /assurance/identity/ prefix), the auditor cannot write.
func TestDirectoryPathsFollowTheIdentityAccessRules(t *testing.T) {
	base := "/api/v1/assurance/identity/directory/"
	sod := auth.DefaultSoDPolicy()
	for _, c := range []struct {
		method, path string
	}{
		{"GET", base + "accounts"}, {"POST", base + "accounts"}, {"PUT", base + "accounts/7"}, {"DELETE", base + "accounts/7"},
		{"POST", base + "accounts/import"}, {"GET", base + "accounts/export"}, {"GET", base + "unmapped"}, {"GET", base + "ldap-suggest"},
	} {
		if d := auth.Decide(auth.RoleAccessManager, nil, c.method, c.path, sod); !d.Allowed {
			t.Errorf("access_manager %s %s refused by the middleware: %s", c.method, c.path, d.Message)
		}
		if c.method != "GET" {
			if d := auth.Decide(auth.RoleAuditor, nil, c.method, c.path, sod); d.Allowed {
				t.Errorf("auditor %s %s must not mutate", c.method, c.path)
			}
		}
	}
}

// When there is no store (Directory nil) every endpoint returns 503 and does not crash; an unauthenticated request is stopped first by the identity/role gate.
func TestDirectoryRoutesWithoutStoreAnswer503(t *testing.T) {
	a := &Assurance{}
	mux := http.NewServeMux()
	a.RegisterDirectoryRoutes(mux, capabilities.DefaultRegistry())
	for _, p := range []string{"accounts", "unmapped", "accounts/export"} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("GET", "/api/v1/assurance/identity/directory/"+p, nil))
		if rec.Code != http.StatusServiceUnavailable {
			t.Errorf("%s: %d", p, rec.Code)
		}
	}
}

func TestClampInt(t *testing.T) {
	if clampInt(0, 1, 200) != 1 || clampInt(999, 1, 200) != 200 || clampInt(50, 1, 200) != 50 {
		t.Fatal("clampInt")
	}
}

// Unmapped account list: all 159 accounts are reached by paging, search filters the count, the order is the event count.
func TestSelectUnmappedPagesAllAccountsAndSearches(t *testing.T) {
	var all []directoryUnmapped
	for i := 0; i < 159; i++ {
		all = append(all, directoryUnmapped{Account: fmt.Sprintf("ACC%03d", i), Events: int64(1000 - i), Servers: []string{fmt.Sprintf("srv-%d", i%3)}})
	}
	seen := map[string]bool{}
	for off := 0; off < 159; off += 50 {
		items, total := selectUnmapped(all, "", off, 50)
		if total != 159 {
			t.Fatalf("total %d", total)
		}
		for _, u := range items {
			seen[u.Account] = true
		}
	}
	if len(seen) != 159 {
		t.Fatalf("reached %d of 159 accounts", len(seen))
	}
	items, total := selectUnmapped(all, "  acc01 ", 0, 50)
	if total != 10 || len(items) != 10 || items[0].Account != "ACC010" {
		t.Fatalf("search: total=%d first=%v", total, items)
	}
	if items, total := selectUnmapped(all, "SRV-2", 0, 5); total != 53 || len(items) != 5 {
		t.Fatalf("search by server: %d %d", total, len(items))
	}
	if items, total := selectUnmapped(all, "", 500, 50); len(items) != 0 || total != 159 {
		t.Fatalf("offset past the end: %d %d", len(items), total)
	}
	// Order: descending by event count, whatever the input order.
	shuffled := []directoryUnmapped{{Account: "a", Events: 1}, {Account: "b", Events: 9}, {Account: "c", Events: 5}}
	if items, _ := selectUnmapped(shuffled, "", 0, 10); items[0].Account != "b" || items[2].Account != "a" {
		t.Fatalf("order: %v", items)
	}
}
