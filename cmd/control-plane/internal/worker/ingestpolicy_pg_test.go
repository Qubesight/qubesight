// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"context"
	"database/sql"
	"testing"

	"github.com/qubesight/control-plane/internal/testutil"
)

// The worker reads the active ingest policy, its rules and group members from PostgreSQL: a group created in the UI (in the QubeSight group catalog)
// appears in the policy (previously the worker read the old ClickHouse group tables and new groups were never reflected in the policy).
func TestIngestPolicyReadsPolicyAndGroupsFromPostgres(t *testing.T) {
	pg := testutil.Postgres(t)
	ch := testutil.ClickHouse(t)
	prevDB := configDB.Load()
	prevSnap := ingestPolicyPtr.Load()
	SetConfigDB(func() *sql.DB { return pg })
	t.Cleanup(func() { configDB.Store(prevDB); ingestPolicyPtr.Store(prevSnap) })
	ctx := context.Background()
	for _, q := range []string{
		`INSERT INTO qubesight_groups (group_id, description, type) VALUES (900000001, 'Yetkili Kullanıcılar', 'USERS')`,
		`INSERT INTO qubesight_group_members (group_id, member) VALUES (900000001, 'APP_USER'), (900000001, 'Batch')`,
		`INSERT INTO ingest_policies (id, name, enabled) VALUES ('p1', 'Test', TRUE)`,
		`INSERT INTO ingest_policy_rules (policy_id, rule_order, description, action, criteria) VALUES
			('p1', 1, 'yetkilileri yoksay', 'IGNORE', '[{"field":"db_user","operator":"in_group","group":"yetkili kullanıcılar"}]')`,
	} {
		if _, err := pg.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	refreshIngestPolicy(ctx, ch)
	snap := ingestPolicyPtr.Load()
	if snap == nil || snap.Name != "Test" || len(snap.Rules) != 1 {
		t.Fatalf("aktif politika PostgreSQL'den okunmalı: %+v", snap)
	}
	if a, _ := EvaluateIngestAction(&RawLog{DbUser: "batch"}); a != ActionIgnore {
		t.Fatalf("grup üyesi (büyük/küçük harf duyarsız) yoksayılmalı: %v", a)
	}
	if a, _ := EvaluateIngestAction(&RawLog{DbUser: "someone"}); a != ActionLog {
		t.Fatalf("grup dışı kullanıcı yazılmalı: %v", a)
	}
	// When the policy is switched off everything is written.
	if _, err := pg.ExecContext(ctx, `UPDATE ingest_policies SET enabled = FALSE`); err != nil {
		t.Fatal(err)
	}
	refreshIngestPolicy(ctx, ch)
	if a, _ := EvaluateIngestAction(&RawLog{DbUser: "batch"}); a != ActionLog {
		t.Fatalf("aktif politika yokken her şey yazılmalı: %v", a)
	}
}
