// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import "testing"

// Azure SQL / MI session close (LGO, with DATABASE_LOGOUT_GROUP enabled): SESSION_DISCONNECT, session_end = event time; if duration_milliseconds
// is filled it is the session duration -> session_start, response_time stays empty. Login (LGIS) and statements are unchanged.
func TestAzureSQLLogoutIsSessionDisconnect(t *testing.T) {
	rec := func(action, name, dur string) map[string]any {
		return map[string]any{"category": "SQLSecurityAuditEvents", "properties": map[string]any{
			"action_id": action, "action_name": name, "event_time": "2026-11-17T10:00:05.500Z", "server_principal_name": "app",
			"database_name": "sales", "session_id": "55", "client_ip": "10.0.0.5", "duration_milliseconds": dur, "succeeded": "true",
		}}
	}
	lgo, ok := recordToRawLog(rec("LGO", "LOGOUT", "65500"))
	if !ok || lgo.RequestType != "SESSION_DISCONNECT" || lgo.Verb != "DISCONNECT" || lgo.QueryCategory != "AUTH" || lgo.Succeeded != "" ||
		lgo.SessionEnd != "2026-11-17 10:00:05.500" || lgo.SessionStart != "2026-11-17 09:59:00.000" || lgo.ResponseTime != "" || lgo.SessionId != "55" {
		t.Fatalf("LGO: %+v", lgo)
	}
	noDur, _ := recordToRawLog(rec("LGO", "LOGOUT", "0"))
	if noDur.RequestType != "SESSION_DISCONNECT" || noDur.SessionStart != "" || noDur.SessionEnd == "" {
		t.Fatalf("süresiz LGO: %+v", noDur)
	}
	lgis, _ := recordToRawLog(rec("LGIS", "LOGIN SUCCEEDED", "0"))
	if lgis.RequestType != "SESSION_CONNECT" || lgis.Succeeded != "TRUE" || lgis.SessionEnd != "" {
		t.Fatalf("LGIS değişmemeli: %+v", lgis)
	}
	stmt, _ := recordToRawLog(rec("SL", "SELECT", "12"))
	if stmt.RequestType == "SESSION_DISCONNECT" || stmt.ResponseTime != "12" || stmt.SessionEnd != "" {
		t.Fatalf("ifade değişmemeli: %+v", stmt)
	}
}
