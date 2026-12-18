// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import "testing"

// On an unlicensed Community installation the summary does not say "licence invalid"; it does if the Enterprise licence is invalid or in the grace period.
func TestBriefingLicenseItemNotForCommunity(t *testing.T) {
	has := func(l *briefLicense) bool {
		f := fullFacts()
		f.License = l
		for _, it := range buildBriefingItems(f) {
			if it.ID == "license" {
				return true
			}
		}
		return false
	}
	if has(&briefLicense{Valid: false, Edition: "community"}) {
		t.Fatal("Community: lisans maddesi olmamalı")
	}
	if !has(&briefLicense{Valid: false, Edition: "enterprise"}) || !has(&briefLicense{Valid: true, Edition: "enterprise", Grace: true}) {
		t.Fatal("geçersiz ya da ek süredeki Enterprise lisansı maddesi olmalı")
	}
}
