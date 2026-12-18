// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import "testing"

func TestClassifyQueuedLine(t *testing.T) {
	oracleReset(t)
	byName := map[string]queueFixture{}
	for _, q := range loadQueueFixtures(t) {
		byName[q.Name] = q
	}
	for _, c := range []struct {
		name, source, kind, drop string
	}{
		{"ora21-unified-tag-insert", "filebeat:db2.example.com", QueueVerdictEvent, ""},            // RFC 5424 header with an offset: zone in the record
		{"pg-syslog-leading-space", "syslog:192.0.2.32", QueueVerdictEvent, ""},                    // syslog row
		{"hana-unquoted-semicolon-syslog", "syslog:192.0.2.32", QueueVerdictEvent, ""},             // syslog row
		{"repeated-pg-3164", "syslog:192.0.2.32", QueueVerdictEvent, ""},                           // wrapper unwrapped
		{"sys-sshd-5424", "syslog:192.0.2.32", QueueVerdictDrop, hostSystemLogDrop},                // host noise
		{"empty-record-probe", "syslog:192.0.2.32", QueueVerdictDrop, emptyRecordDrop},             // empty record
		{"custom-appaudit", "syslog:192.0.2.31", QueueVerdictUnrecognised, ""},                     // unsupported
		{"smoke-mariadb-doubled-quotes-file", "filebeat:db6.example.com", QueueVerdictSkipped, ""}, // zone-less file line
		{"percona84-lone-brace", "filebeat:db5.example.com", QueueVerdictSkipped, ""},
		{"hana-syslog-QS_DATA-SELECT", "other:thing", QueueVerdictSkipped, ""}, // not syslog / Filebeat
	} {
		q, ok := byName[c.name]
		if !ok {
			t.Fatalf("fixture %s missing", c.name)
		}
		v := ClassifyQueuedLine(c.source, q.Line)
		if v.Kind != c.kind || v.DropID != c.drop {
			t.Errorf("%s (%s): got %+v, want %s %s", c.name, c.source, v, c.kind, c.drop)
		}
	}
	if v := ClassifyQueuedLine("filebeat:h", "2026-11-26 22:34:00 CET:192.0.2.5(1):u@d:[1]:LOG:  AUDIT: SESSION,1,1,READ,SELECT,,,select 1;,<not logged>"); v.Kind != QueueVerdictEvent {
		t.Errorf("PostgreSQL file line with a known zone abbreviation: %+v", v)
	}
	if v := ClassifyQueuedLine("filebeat:h", "2026-11-26 22:34:00 XYZ:192.0.2.5(1):u@d:[1]:LOG:  AUDIT: SESSION,1,1,READ,SELECT,,,select 1;,<not logged>"); v.Kind != QueueVerdictSkipped {
		t.Errorf("unknown zone abbreviation must be skipped, never guessed: %+v", v)
	}
	// classification must not leave counters behind
	if d := takeDrops(); len(d) != 0 {
		t.Errorf("dry classification counted drops: %v", d)
	}
}
