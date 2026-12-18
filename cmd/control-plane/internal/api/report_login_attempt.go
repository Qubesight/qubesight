// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"strings"
	"time"
)

// reportLoginAttemptCond: the login attempt condition of the ready session reports (report filter login_attempt).
//
//   - failed: a failed login attempt, the same definition as the dashboards (login_failed.go): a failed session-open row or a Guardium login
//     failure exception with no partner (e.g. LOGIN_FAILED: TNS-12505; the session was never opened). A paired exception (the second record of the same attempt) is not counted.
//   - success: a successful login: a successful session-open row, or the FIRST SQL record of a session that has no session-open row and ran SQL.
//   - all: all sessions and attempts: session-open rows, the first SQL record of sessions with no session-open row, and failed attempts.
//
// The live Guardium stream (Kafka) writes no session-open row; it carries the session information (session id, start, client, program) in every SQL row
// (2.0.74 lab: no SESSION_CONNECT in the last 30 days, 68 live sessions). Before, these reports looked only for SESSION_CONNECT and so came out empty on
// live data. The window (from/to) is embedded in the subqueries as text; only a validated time format is accepted.
func reportLoginAttemptCond(kind, fromStr, toStr string) string {
	from, err1 := time.Parse("2006-01-02 15:04:05", strings.TrimSpace(fromStr))
	to, err2 := time.Parse("2006-01-02 15:04:05", strings.TrimSpace(toStr))
	if err1 != nil || err2 != nil {
		return ""
	}
	window := "sql_timestamp >= toDateTime64('" + from.Format("2006-01-02 15:04:05") + "', 3) AND sql_timestamp <= toDateTime64('" + to.Format("2006-01-02 15:04:05") + "', 3)"
	// The first SQL record of the session: only sessions with real SQL activity. Ids carrying a login failure exception are not counted as sessions (in Guardium data coming from the
	// archive failed attempts also get a session id; 2.0.75 lab: 114 rows with "?" in "Başarılı Oturum Açmalar").
	firstOfSession := `log_id IN (SELECT argMin(log_id, sql_timestamp) FROM global_db_activity_logs
		WHERE ` + window + ` AND session_id NOT IN ('', '0') AND request_type IN ('DB_SQL', 'DB_ACCESS')
		AND session_id NOT IN (SELECT session_id FROM global_db_activity_logs WHERE ` + window + ` AND session_id != ''
			AND (request_type = 'SESSION_CONNECT' OR ` + loginFailedExc + `))
		GROUP BY session_id)`
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "failed":
		return loginFailedRaw(window)
	case "success":
		return "((request_type = 'SESSION_CONNECT' AND succeeded IN ('1','TRUE','true')) OR " + firstOfSession + ")"
	case "all":
		// Successful sessions and failed login attempts (including attempts where no session was ever opened).
		// A failed session-open row is already SESSION_CONNECT: that branch of loginFailedRaw is redundant (A union (A intersect B) = A); only the exception with no partner remains.
		return "(request_type = 'SESSION_CONNECT' OR " + firstOfSession + " OR " + loginFailedUnpairedExc(window) + ")"
	}
	return ""
}

// reportOutcomeCond: the report filter outcome. failed: succeeded FALSE/PARTIAL or error text filled. Empty for an unknown value.
func reportOutcomeCond(kind string) (string, []any) {
	if strings.ToLower(strings.TrimSpace(kind)) == "failed" {
		return "(match(toString(succeeded), ?) OR notEmpty(trimBoth(toString(error))))", []any{failedSucceededRE}
	}
	return "", nil
}
