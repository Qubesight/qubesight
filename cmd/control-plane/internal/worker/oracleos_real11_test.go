// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"os"
	"strings"
	"testing"
)

// Real 11g XE, audit_trail=OS + audit_syslog_level (2.0.115 live run): the 11 records that the first live run left unrecognised
// (LOGOFF with its LOGOFF$* counters, GRANT/REVOKE object, SYSTEM GRANT, SYSTEM AUDIT/NOAUDIT with AUTH$GRANTEE / SYS$OPTIONS / OBJ$PRIVILEGES).
func TestOracleOSAuditRealLogoffAndGrantLines(t *testing.T) {
	oracleReset(t)
	data, err := os.ReadFile("testdata/oracle/ora-11g-os-grant-logoff-real.txt")
	if err != nil {
		t.Fatal(err)
	}
	var n, logoff, grants int
	for _, l := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		ev, k := parseOracleSyslog(l, "")
		if k != oracleEvent {
			t.Fatalf("not recognised: %s", l)
		}
		n++
		if ev.Verb == "LOGOFF" || ev.RequestType == "SESSION_DISCONNECT" {
			logoff++
			if ev.RequestType != "SESSION_DISCONNECT" {
				t.Fatalf("logoff request type: %+v", ev)
			}
		}
		if strings.Contains(ev.AdditionalInfo, `"auth_grantee"`) {
			grants++
		}
		if ev.DbUser == "" || ev.ServerHostname != "db1.example.com" {
			t.Fatalf("identity: %+v", ev)
		}
	}
	if n != 11 || logoff != 6 || grants != 5 {
		t.Fatalf("n=%d logoff=%d grants=%d", n, logoff, grants)
	}
}
