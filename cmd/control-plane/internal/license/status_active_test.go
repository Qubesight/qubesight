// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package license

import (
	"context"
	"testing"
	"time"
)

// The status of the stored license tells its real state: Active within its term, not Active but Valid in the grace period (grace), and when the grace period is also over
// both are false (expired). Previously Active was always true and the UI showed an expired license as "Active".
func TestStoredLicenseStatusFollowsExpiry(t *testing.T) {
	ctx := context.Background()
	now := time.Now().Unix()
	for _, tc := range []struct {
		name           string
		expires        int64
		active, valid  bool
		grace, expired bool
		code           string
	}{
		{"süresi içinde", now + 30*86400, true, true, false, false, MessageActive},
		{"ek sürede", now - 2*86400, false, true, true, true, MessageGrace},
		{"ek süre bitmiş", now - 30*86400, false, false, false, true, MessageExpired},
	} {
		c := &LicenseClaims{LicenseID: "l1", Edition: "enterprise", ExpiresAt: tc.expires, GracePeriodDays: 14}
		st, err := managerWithCount(t, c, 1).GetStatus(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if st.Active != tc.active || st.Valid != tc.valid || st.InGracePeriod != tc.grace || st.IsExpired != tc.expired || st.MessageCode != tc.code {
			t.Errorf("%s: active=%v valid=%v grace=%v expired=%v code=%s", tc.name, st.Active, st.Valid, st.InGracePeriod, st.IsExpired, st.MessageCode)
		}
	}
}
