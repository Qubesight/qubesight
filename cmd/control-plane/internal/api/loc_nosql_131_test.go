// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"database/sql"
	"fmt"
	"github.com/qubesight/control-plane/internal/testutil"
	"strings"
	"testing"
)

// 2.0.131: raw database messages and Turkish-only messages do not leak into the English response.
func TestLocOfErrNoRowsAndColdTierLockedStore(t *testing.T) {
	l := locOfErr(fmt.Errorf("x: %w", sql.ErrNoRows))
	if strings.Contains(l.TR, "sql:") || strings.Contains(l.EN, "sql:") || !strings.Contains(l.EN, "not found") || !strings.Contains(l.TR, "bulunamadı") {
		t.Fatalf("no-rows: %+v", l)
	}
	pg := testutil.Postgres(t)
	a := &Assurance{GM: &GuardiumManager{}}
	a.GM.SetDB(pg)
	cs := NewColdTierService(a)
	_, err := cs.SaveConfig(t.Context(), ColdTierConfigInput{Mode: "external"}, "admin", false)
	if err == nil {
		t.Fatal("external must be refused without Enterprise")
	}
	e := locOfErr(err)
	if !strings.Contains(e.EN, "Enterprise feature") || !strings.Contains(e.TR, "Enterprise özelliğidir") || strings.Contains(e.EN+e.TR, "immutable_vault") {
		t.Fatalf("cold tier lock: %+v", e)
	}
}
