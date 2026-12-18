// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"strings"
	"testing"
)

// Real export-job output (2.0.115 lab): the same fixed workload on every engine and mode, exported with QS_START_FROM so the file holds only that window.
// Workload: one session (8 INSERT, 5 identical SELECT, 1 UPDATE with Turkish text and quotes, 1 DELETE), 3 wrong-password logons of APP, 1 logon of an unknown
// user, then a second session with a multi-line INSERT with Turkish text, quotes and double quotes.
// Scrubbed: host names -> db1.example.com (all other values are the engine's own).
type oraRealCase struct {
	file                         string
	lines, implicit              int
	logonOK, logonFail, logoff   int
	insert, selects, update, del int
	ver                          string
	traditional                  bool
}

var oraRealCases = []oraRealCase{
	{file: "testdata/oracle/export-21c-unified.jsonl", lines: 24, logonOK: 2, logonFail: 4, logoff: 2, insert: 9, selects: 5, update: 1, del: 1, ver: "XE 21.3 unified"},
	{file: "testdata/oracle/export-21c-traditional.jsonl", lines: 25, logonOK: 2, logonFail: 3, logoff: 2, insert: 9, selects: 7, update: 1, del: 1, ver: "XE 21.3 traditional", traditional: true},
	{file: "testdata/oracle/export-18c-traditional.jsonl", lines: 35, logonOK: 2, logonFail: 3, logoff: 2, insert: 9, selects: 17, update: 1, del: 1, ver: "XE 18.4 traditional", traditional: true},
	{file: "testdata/oracle/export-11g-traditional.jsonl", lines: 36, logonOK: 2, logonFail: 4, logoff: 2, insert: 9, selects: 17, update: 1, del: 1, ver: "XE 11.2.0.2 traditional (non-CDB; unknown-user failures are audited too)", traditional: true},
	{file: "testdata/oracle/export-23ai-unified.jsonl", lines: 26, implicit: 2, logonOK: 2, logonFail: 4, logoff: 2, insert: 9, selects: 5, update: 1, del: 1, ver: "Free 23.26.4 unified (UPDATE and DELETE also write an implicit SELECT row)"},
	{file: "testdata/oracle/export-18c-unified.jsonl", lines: 24, logonOK: 2, logonFail: 4, logoff: 2, insert: 9, selects: 5, update: 1, del: 1, ver: "XE 18.4 unified (no EVENT_TIMESTAMP_UTC / DB_UNIQUE_NAME columns)"},
}

func TestOracleExportRealFixturesPerVersionAndMode(t *testing.T) {
	for _, c := range oraRealCases {
		t.Run(c.ver, func(t *testing.T) {
			tl := tallyOracleExport(t, c.file)
			if tl.unknown != 0 || tl.skipped != c.implicit || tl.events != c.lines-c.implicit {
				t.Fatalf("events %d skipped %d unknown %d, want %d lines of which %d implicit", tl.events, tl.skipped, tl.unknown, c.lines, c.implicit)
			}
			nok, fail, ids := 0, 0, map[string]bool{}
			for _, r := range tl.logs {
				if r.RequestType == "SESSION_CONNECT" {
					if r.Succeeded == "TRUE" {
						nok++
					} else if r.Succeeded == "FALSE" {
						fail++
						if !strings.HasPrefix(r.Error, "ORA-01017") || r.QueryCategory != "AUTH" || r.Verb != "LOGON" {
							t.Errorf("failed logon: %+v", r)
						}
					}
				}
				if r.azureNative || r.awsRDSNative || r.Vendor != "Oracle" || r.ServerType != "ORACLE" || r.Product != "Oracle Database" || ignoredByBuiltin(&r) {
					t.Fatalf("labelled wrongly: %+v", r)
				}
				if r.ServerHostname != "db1.example.com" || r.LogSource != "filebeat:db1.example.com" || !strings.HasPrefix(r.SqlTimestamp, "2026-11-27 ") {
					t.Fatalf("identity/time: %q %q %q", r.ServerHostname, r.LogSource, r.SqlTimestamp)
				}
				if ids[r.SequenceOrOffset] || r.SequenceOrOffset == "" {
					t.Fatalf("event identity not unique: %q", r.SequenceOrOffset)
				}
				ids[r.SequenceOrOffset] = true
			}
			if nok != c.logonOK || fail != c.logonFail || tl.byType["SESSION_DISCONNECT"] != c.logoff {
				t.Fatalf("logons ok=%d fail=%d logoff=%d (types %v)", nok, fail, tl.byType["SESSION_DISCONNECT"], tl.byType)
			}
			if tl.byVerb["INSERT"] != c.insert || tl.byVerb["SELECT"] != c.selects || tl.byVerb["UPDATE"] != c.update || tl.byVerb["DELETE"] != c.del {
				t.Fatalf("verbs %v", tl.byVerb)
			}
			// fields of one event of each kind
			if r, ok := findMSSQLEvent(tl.logs, func(r RawLog) bool { return r.Verb == "UPDATE" }); !ok || r.DbUser != "APP" || r.Objects != "APP.ORDERS" ||
				!strings.Contains(r.SqlQuery, "Şişli ''q''") || r.ClientIp != "" && r.ClientIp != "127.0.0.1" {
				t.Fatalf("update: %+v", r)
			}
			r, ok := findMSSQLEvent(tl.logs, func(r RawLog) bool { return r.Verb == "INSERT" && strings.Contains(r.SqlQuery, "satir1\nsatir2") })
			if !ok || !strings.Contains(r.SqlQuery, `İstanbul çğıöşü ''q'' "x"`) {
				t.Fatalf("multi-line Turkish insert: %+v", r)
			}
			// five identical SELECT statements stay five events
			sel := map[string]int{}
			for _, r := range tl.logs {
				if r.Verb == "SELECT" && strings.Contains(r.SqlQuery, "T115-F-ident") {
					sel[r.SqlQuery]++
				}
			}
			if len(sel) != 1 {
				t.Fatalf("identical selects: %v", sel)
			}
			for _, n := range sel {
				if n != 5 {
					t.Fatalf("identical selects = %d, want 5", n)
				}
			}
			lg, _ := findMSSQLEvent(tl.logs, func(r RawLog) bool { return r.RequestType == "SESSION_CONNECT" && r.Succeeded == "TRUE" })
			if lg.ClientIp != "127.0.0.1" || lg.ClientPort == "" || lg.DbUser != "APP" {
				t.Fatalf("logon client address: %+v", lg)
			}
			if c.traditional && !strings.Contains(lg.AdditionalInfo, `"audit_trail":"traditional"`) {
				t.Fatalf("traditional tag: %s", lg.AdditionalInfo)
			}
		})
	}
}
