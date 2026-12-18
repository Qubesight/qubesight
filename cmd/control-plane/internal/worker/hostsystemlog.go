// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
)

// Operating-system / agent noise on the syslog channel and rsyslog's repeated-message wrapper (2.0.116).

// hostSystemLogDrop: built-in drop id (counted, not stored) of a well-formed syslog line from an operating-system or agent program.
const hostSystemLogDrop = "host_system_log"

// hostSystemPrograms is THE list: the program tags (syslog APP-NAME / TAG, compared in lower case, without a path or pid) whose lines are never database
// audit events. Exact names; a name ending in "/" is a prefix (postfix/smtpd, postfix/qmgr...). Anything not here stays in the Unrecognised queue.
// Database engines (postgres, mysqld, oracle, hdb*, mariadbd...) must never be added. A user's taught rule runs before this and still wins.
var hostSystemPrograms = []string{
	"systemd", "systemd-logind", "systemd-journald", "systemd-udevd", "systemd-resolved", "systemd-timesyncd", "kernel", "cron", "crond", "crontab", "sshd", "sudo",
	"su", "rsyslogd", "auditd", "audispd", "dbus-daemon", "networkmanager", "chronyd", "ntpd", "dhclient", "snapd", "polkitd", "filebeat", "winlogbeat",
	"postfix/",
}

var (
	hostSys5424 = regexp.MustCompile(`(?s)^<\d{1,3}>[1-9]\d? \S+ \S+ (\S+) \S+ \S+ (?:-|(?:\[[^\]]*\])+) ?(.*)$`)
	hostSys3164 = regexp.MustCompile(`(?s)^<\d{1,3}>(?:[A-Z][a-z]{2} [ 0-9]\d \d\d:\d\d:\d\d|\d{4}-\d\d-\d\dT\S+) \S+ ([^\s:\[\]]+)(?:\[\d+\])?: ?(.*)$`)
)

// isHostSystemLog: a syslog line (RFC 5424 or 3164 header) whose program tag is on hostSystemPrograms and that carries a message.
func isHostSystemLog(line string) bool {
	line = strings.TrimSpace(line)
	var app, msg string
	if m := hostSys5424.FindStringSubmatch(line); m != nil {
		app, msg = m[1], m[2]
	} else if m := hostSys3164.FindStringSubmatch(line); m != nil {
		app, msg = m[1], m[2]
	} else {
		return false
	}
	if strings.TrimSpace(msg) == "" {
		return false
	}
	app = strings.ToLower(app)
	if strings.HasPrefix(app, "/") { // a path ("/usr/sbin/cron")
		app = app[strings.LastIndexByte(app, '/')+1:]
	}
	for _, p := range hostSystemPrograms {
		if strings.HasSuffix(p, "/") {
			if strings.HasPrefix(app, p) && len(app) > len(p) {
				return true
			}
		} else if app == p {
			return true
		}
	}
	return false
}

// rsyslogRepeated: the exact wrapper rsyslog writes with RepeatedMsgReduction: "message repeated N times: [ <original message>]" at the start of the message.
var rsyslogRepeated = regexp.MustCompile(`(?s)^(<\d{1,3}>(?:[^\[\]]*?)) ?message repeated ([1-9]\d{0,8}) times: \[ ?(.*)\]$`)

// unwrapRsyslogRepeated: the line as the original message would have arrived (same header, original text) and the repeat count. The header part must be a
// plain syslog header (no brackets other than structured data is not supported), the wrapper must close the line.
func unwrapRsyslogRepeated(line string) (string, int, bool) {
	line = strings.TrimRight(line, "\r\n")
	m := rsyslogRepeated.FindStringSubmatch(line)
	if m == nil || strings.Contains(m[3], "message repeated") && rsyslogRepeated.MatchString(m[3]) {
		return "", 0, false
	}
	n, err := strconv.Atoi(m[2])
	if err != nil || strings.TrimSpace(m[3]) == "" {
		return "", 0, false
	}
	return m[1] + " " + strings.TrimRight(m[3], " "), n, true
}

// tagRepeated marks an event that stands for N identical repeated messages (qs_repeated) and keeps the wrapper line as the raw payload.
func tagRepeated(ev *RawLog, n int, orig string) {
	if n <= 0 {
		return
	}
	ev.RawPayload = orig
	info := map[string]string{}
	if ev.AdditionalInfo != "" {
		_ = json.Unmarshal([]byte(ev.AdditionalInfo), &info)
	}
	info["qs_repeated"] = strconv.Itoa(n)
	if b, err := json.Marshal(info); err == nil {
		ev.AdditionalInfo = string(b)
	}
}

// isWrappedEmptyRecord: a queue row that holds Vector's own wrapper of an empty record (queued by versions before empty_record existed, the row text is the
// whole JSON value): a JSON object with is_parsed=false and an empty raw_payload, nothing else carrying text.
func isWrappedEmptyRecord(s string) bool {
	if !strings.HasPrefix(s, `{"`) || !strings.Contains(s, `"is_parsed":false`) {
		return false
	}
	var m map[string]any
	if json.Unmarshal([]byte(s), &m) != nil || m["is_parsed"] != false {
		return false
	}
	if p, ok := m["raw_payload"].(string); !ok || strings.TrimSpace(p) != "" {
		return false
	}
	for _, k := range []string{"sql_query", "sql_statement", "message"} {
		if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
			return false
		}
	}
	return true
}
