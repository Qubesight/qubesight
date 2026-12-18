// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"encoding/json"

	"testing"
	"time"
)

// End to end: raw payloads COMING from Event Hub, Kinesis and Filebeat sources go through the real decoders and the ClickHouse write path;
// then the sensitive object alarms, the audit-disable alarm and source health work on this data; the notifications reach e-mail and
// syslog. This is the real answer to the question "are INSERT/DELETE on a sensitive table in incoming logs alarmed? Would it be noticed if auditing is turned off in MongoDB?"
// for the three ingest paths other than Guardium.

type srcPayloads struct {
	t       *testing.T
	nowMs   int64         // ClickHouse saati
	ago     time.Duration // ingest time this far before now (ordinary traffic is ingested in the past since the summary tables wait for the last 20 s)
	counter int
}

func (p *srcPayloads) ts() time.Time { return time.UnixMilli(p.nowMs).UTC().Add(-p.ago - time.Minute) }

func (p *srcPayloads) recv() string {
	return time.UnixMilli(p.nowMs).UTC().Add(-p.ago).Format("2006-01-02T15:04:05.000Z")
}

// Azure SQL diagnostic record (Event Hub "records" envelope): verb BATCH COMPLETED, the real SQL in "statement"; no object field.
func (p *srcPayloads) eventHub(user, statement string) []byte {
	rec := map[string]any{
		"time": p.ts().Format(time.RFC3339), "category": "SQLSecurityAuditEvents", "server_type": "MSSQL",
		"properties": map[string]any{"statement": statement, "database_name": "crm", "server_principal_name": user, "client_ip": "10.9.9.9", "server_ip": "10.0.0.1", "action_name": "BATCH COMPLETED", "session_id": "70"},
	}
	b, err := json.Marshal(map[string]any{"records": []any{rec}})
	if err != nil {
		p.t.Fatal(err)
	}
	return b
}

// CloudWatch Logs subscription envelope (Kinesis): the inner message is RawLog JSON; no request_type and objects (this is how Aurora auditing arrives).
func (p *srcPayloads) kinesis(user, verb, statement string) []byte {
	inner, _ := json.Marshal(map[string]any{"db_user": user, "sql_query": statement, "verb": verb, "server_type": "MYSQL", "server_ip": "10.0.0.2", "server_hostname": "aurora-crm",
		"client_ip": "10.9.9.8", "db_name": "crm", "sql_timestamp": p.ts().Format("2006-01-02 15:04:05.000"), "succeeded": "TRUE"})
	b, _ := json.Marshal(map[string]any{"messageType": "DATA_MESSAGE", "logGroup": "/aws/rds/cluster/crm/audit", "logEvents": []any{map[string]any{"message": string(inner)}}})
	return b
}

// A MongoDB audit line inside a Filebeat envelope (authCheck): the command is in param.command, the local address is 127.0.0.1.
func (p *srcPayloads) mongo(host, user, command, ns string, args map[string]any) []byte {
	param := map[string]any{"command": command, "args": args}
	if ns != "" {
		param["ns"] = ns
	}
	line, _ := json.Marshal(map[string]any{"atype": "authCheck", "ts": map[string]any{"$date": p.ts().Format("2006-01-02T15:04:05.000-07:00")},
		"local": map[string]any{"ip": "127.0.0.1", "port": 27017}, "remote": map[string]any{"ip": "10.0.0.5", "port": 34020},
		"users": []any{map[string]any{"user": user, "db": "admin"}}, "param": param, "result": 0})
	b, _ := json.Marshal(map[string]any{"@timestamp": p.ts().Format(time.RFC3339), "@metadata": map[string]any{"beat": "filebeat"}, "input": map[string]any{"type": "filestream"},
		"agent": map[string]any{"type": "filebeat", "name": host}, "host": map[string]any{"name": host, "hostname": host},
		"log": map[string]any{"file": map[string]any{"path": "/var/log/mongodb/audit.json"}}, "message": string(line)})
	return b
}

func fingerprints(m map[string]Alert) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

func assetNames(list []AssetHealth) []string {
	var out []string
	for _, a := range list {
		out = append(out, a.Asset+"/"+a.Engine+"/"+a.Status)
	}
	return out
}
