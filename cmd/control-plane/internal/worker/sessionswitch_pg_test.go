// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/qubesight/control-plane/internal/testutil"
)

// A SESSION_GATE + mask rule loaded from PostgreSQL works; the state of a session that switches identity is written to PostgreSQL and read back when the worker
// restarts (memory is emptied): the session's events after the switch continue to be recorded.
func TestSessionGateLoadsFromPostgresAndSurvivesRestart(t *testing.T) {
	pg := testutil.Postgres(t)
	ch := testutil.ClickHouse(t)
	prevDB := configDB.Load()
	prevSnap := ingestPolicyPtr.Load()
	prevTrack := sessTrack
	SetConfigDB(func() *sql.DB { return pg })
	sessTrack = &sessionTracker{m: map[string]*sessionState{}}
	t.Cleanup(func() { configDB.Store(prevDB); ingestPolicyPtr.Store(prevSnap); sessTrack = prevTrack })
	ctx := context.Background()
	for _, q := range []string{
		`INSERT INTO qubesight_groups (group_id, description, type) VALUES (900000101, 'App Accounts', 'USERS')`,
		`INSERT INTO qubesight_group_members (group_id, member) VALUES (900000101, 'QS_APP_SVC')`,
		`INSERT INTO ingest_policies (id, name, enabled) VALUES ('sg1', 'Oturum', TRUE)`,
		`INSERT INTO ingest_policy_rules (policy_id, rule_order, description, action, criteria, mask, params) VALUES
			('sg1', 1, 'rol değişirse kaydet', 'SESSION_GATE', '[{"field":"db_user","operator":"in_group","group":"app accounts"}]', TRUE, '{}')`,
	} {
		if _, err := pg.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	refreshIngestPolicy(ctx, ch)
	if snap := ingestPolicyPtr.Load(); snap == nil || len(snap.Rules) != 1 || !snap.Rules[0].Mask {
		t.Fatalf("politika yüklenmedi: %+v", snap)
	}
	batch := []RawLog{
		pgEvent("QS_APP_SVC", "77", "select * from cust where tc='11111111111'"),
		pgEvent("QS_APP_SVC", "77", "set role qs_ali"),
		pgEvent("QS_APP_SVC", "77", "update cust set phone='5551234567' where id=3"),
	}
	kept := runPolicy(batch)
	persistSessionSwitches(ctx, pg)
	if got := strings.Join(sqlsOf(batch, kept), " | "); got != "set role qs_ali | update cust set phone='?' where id=?" {
		t.Fatalf("yazılanlar: %s", got)
	}
	var role string
	if err := pg.QueryRowContext(ctx, `SELECT effective_role FROM ingest_session_switches WHERE session_key = '10.0.0.5|77'`).Scan(&role); err != nil || role != "qs_ali" {
		t.Fatalf("oturum durumu yazılmadı: %q %v", role, err)
	}

	// The worker restarted: memory is empty, the state is read from PostgreSQL.
	sessTrack = &sessionTracker{m: map[string]*sessionState{}}
	refreshSessionSwitches(ctx, pg)
	next := []RawLog{pgEvent("QS_APP_SVC", "77", "delete from cust where id=3"), pgEvent("QS_APP_SVC", "78", "select 1")}
	kept = runPolicy(next)
	if got := strings.Join(sqlsOf(next, kept), " | "); got != "delete from cust where id=?" {
		t.Fatalf("yeniden başlamadan sonra: %s", got)
	}
	if next[0].CurrentDbUser != "qs_ali" {
		t.Fatalf("etkin kullanıcı geri okunmadı: %q", next[0].CurrentDbUser)
	}

	// A session not seen for 24 hours is deleted.
	if _, err := pg.ExecContext(ctx, `UPDATE ingest_session_switches SET last_seen = $1`, time.Now().Add(-25*time.Hour)); err != nil {
		t.Fatal(err)
	}
	sessTrack = &sessionTracker{m: map[string]*sessionState{}}
	refreshSessionSwitches(ctx, pg)
	var n int
	_ = pg.QueryRowContext(ctx, `SELECT count(*) FROM ingest_session_switches`).Scan(&n)
	if n != 0 {
		t.Fatalf("eski oturum durumu silinmedi: %d", n)
	}
}
