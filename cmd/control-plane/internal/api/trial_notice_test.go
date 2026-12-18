// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/license"
	"github.com/qubesight/control-plane/internal/testutil"
)

// Trial notices: 7/3/1 days left and at the end; no notice when a real licence exists or when there is no trial. Each threshold is sent once (only one in a cluster);
// on an installation that starts at a late threshold the farther threshold is not sent afterwards.
func TestTrialNoticeThresholdsOnce(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	tr := func(left time.Duration) *license.Trial {
		return &license.Trial{StartedAt: now.Add(-30 * 24 * time.Hour), EndsAt: now.Add(left), Days: 30, Source: "azure-marketplace"}
	}
	for _, c := range []struct {
		t          *license.Trial
		onTrial    bool
		enterprise bool
		want       string
	}{
		{nil, false, false, ""},
		{tr(20 * 24 * time.Hour), true, true, ""},
		{tr(7*24*time.Hour - time.Minute), true, true, "7"},
		{tr(3*24*time.Hour - time.Minute), true, true, "3"},
		{tr(12 * time.Hour), true, true, "1"},
		{tr(2 * 24 * time.Hour), false, true, ""}, // a real licence exists
		{tr(-time.Hour), false, false, "ended"},
		{tr(-time.Hour), false, true, ""}, // expired trial but a licence was acquired
	} {
		if got := trialNoticeKey(c.t, c.onTrial, c.enterprise, now); got != c.want {
			t.Fatalf("%+v → %q, beklenen %q", c, got, c.want)
		}
	}
	m := trialNoticeMessage("3", tr(3*24*time.Hour-time.Minute), now)
	if !strings.Contains(m.Summary, "support@fklabs.co") || !strings.Contains(m.Title, "3 gün") || !strings.Contains(m.SummaryEN, "pauses") {
		t.Fatalf("ileti: %+v", m)
	}
	db := testutil.Postgres(t)
	ctx := context.Background()
	if ok, err := claimTrialNotice(ctx, db, "3"); err != nil || !ok {
		t.Fatalf("ilk 3 günlük uyarı: %v %v", ok, err)
	}
	if ok, _ := claimTrialNotice(ctx, db, "3"); ok {
		t.Fatal("aynı eşik ikinci kez gönderilmemeli")
	}
	if ok, _ := claimTrialNotice(ctx, db, "7"); ok {
		t.Fatal("3 günden sonra 7 günlük uyarı gönderilmemeli")
	}
	if ok, _ := claimTrialNotice(ctx, db, "1"); !ok {
		t.Fatal("1 günlük uyarı gönderilmeli")
	}
	if ok, _ := claimTrialNotice(ctx, db, "ended"); !ok {
		t.Fatal("bitiş uyarısı gönderilmeli")
	}
}
