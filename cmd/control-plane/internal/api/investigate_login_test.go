// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/qubesight/control-plane/internal/capabilities"
	"github.com/qubesight/control-plane/internal/testutil"
)

// 2.0.95 lab finding: Investigate for a brute force event came with empty evidence (the timeline did not take SESSION_CONNECT rows); the model
// only repeated the fields. Login rows enter the timeline and the login pattern (L) is computed.
func TestInvestigateBruteForceLoginPattern(t *testing.T) {
	capabilities.SetLicenseCheck(func() bool { return true })
	t.Cleanup(func() { capabilities.SetLicenseCheck(nil) })
	gm, conn := testGM(t)
	pg := testutil.Postgres(t)
	gm.SetDB(pg)
	user := "BF_" + strings.ToUpper(uuid.NewString()[:6])
	ip := fmt.Sprintf("10.77.%d.%d", time.Now().UnixNano()%250, time.Now().UnixNano()/7%250)
	at := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Second)
	b, err := conn.PrepareBatch(context.Background(), `INSERT INTO global_db_activity_logs (log_id, received_at, sql_timestamp, source, log_source, server_type,
		server_hostname, server_ip, db_name, db_user, client_ip, sql_query, verb, objects, request_type, source_program, session_id, succeeded, product)`)
	if err != nil {
		t.Fatal(err)
	}
	add := func(u string, ts time.Time, ok bool, msg string) {
		succ, verb := "TRUE", "LOGIN"
		if !ok {
			succ, verb = "FALSE", "LOGIN FAILED"
		}
		if err := b.Append(uuid.New(), ts, ts, "eventhub:azure-db-audit", "azure", "SQLSERVER", "mi-1", "10.0.0.5", "", u, ip, msg, verb, "",
			"SESSION_CONNECT", "sqlcmd", "0", succ, "SQLSERVER"); err != nil {
			t.Fatal(err)
		}
	}
	// 12 failed attempts (3 accounts), followed by a successful login with the target account.
	for i := 0; i < 12; i++ {
		u := []string{user, "SA", "ADMIN"}[i%3]
		add(u, at.Add(time.Duration(i)*5*time.Second), false, "Login failed for user '"+u+"'. Reason: Password did not match.")
	}
	add(user, at.Add(2*time.Minute), true, "")
	if err := b.Send(); err != nil {
		t.Fatal(err)
	}
	a := &Assurance{GM: gm, Audit: NewAuditService(func() *sql.DB { return pg })}
	a.Assistant = &AssistantService{a: a}
	ev, err := a.collectEvidence(context.Background(), investigateSubject{Key: "brute_force", Time: at.Format(time.RFC3339), User: user, IP: ip, Window: 60})
	if err != nil {
		t.Fatal(err)
	}
	if len(ev.Timeline) < 10 || ev.Focal == nil {
		t.Fatalf("timeline must hold the login rows: %d focal=%v", len(ev.Timeline), ev.Focal)
	}
	if ev.Stats.WindowEvents == 0 || ev.Stats.WindowFailed == 0 {
		t.Fatalf("stats = %+v", ev.Stats)
	}
	lg := ev.Logins
	if lg == nil || lg.Failed != 12 || lg.Succeeded != 1 || !lg.SuccessAfterFailure || lg.PeakPerMinute < 5 || len(lg.Reasons) == 0 || len(lg.AccountsTried) != 3 {
		t.Fatalf("logins = %+v", lg)
	}
	// L is in the evidence that goes to the model; in masked mode the value in the error text is hidden.
	p := evidencePrompt(ev, true, 30000)
	if !strings.Contains(p, `"L":`) || !strings.Contains(p, `"success_after_failure":true`) || strings.Contains(p, "Login failed for user '"+user+"'") {
		t.Fatalf("prompt = %s", p)
	}
	if !strings.Contains(evidencePrompt(ev, false, 30000), "Login failed for user '"+user+"'") {
		t.Fatal("unmasked prompt must keep the message")
	}
}
