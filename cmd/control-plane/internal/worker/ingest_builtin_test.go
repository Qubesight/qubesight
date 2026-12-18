// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package worker

import (
	"testing"
)

func setBuiltinEnabled(t *testing.T, ids ...string) {
	t.Helper()
	prev := builtinEnabled.Load()
	en := map[string]bool{}
	for _, id := range ids {
		en[id] = true
	}
	builtinEnabled.Store(&en)
	t.Cleanup(func() { builtinEnabled.Store(prev) })
}

func TestBuiltinRDSAdminMatchesOnlyAWSManagedLocalActivity(t *testing.T) {
	base := RawLog{DbUser: "rdsadmin", ClientHostname: "[local]", Succeeded: "TRUE", awsRDSNative: true}
	ok := func(mod func(*RawLog)) bool {
		r := base
		mod(&r)
		return isAWSRDSAdminActivity(&r)
	}
	if !ok(func(*RawLog) {}) {
		t.Fatal("DAS [local] rdsadmin must match")
	}
	for name, mod := range map[string]func(*RawLog){
		"mysql localhost":  func(r *RawLog) { r.ClientHostname = "localhost" },
		"loopback ip":      func(r *RawLog) { r.ClientHostname, r.ClientIp = "", "127.0.0.1" },
		"no peer":          func(r *RawLog) { r.ClientHostname = "" },
		"disconnect empty": func(r *RawLog) { r.Succeeded = "" },
	} {
		if !ok(mod) {
			t.Fatalf("%s must match", name)
		}
	}
	for name, mod := range map[string]func(*RawLog){
		"not RDS parser":    func(r *RawLog) { r.awsRDSNative = false },
		"contains rdsadmin": func(r *RawLog) { r.DbUser = "rdsadmin_app" },
		"prefix":            func(r *RawLog) { r.DbUser = "my_rdsadmin" },
		"case":              func(r *RawLog) { r.DbUser = "RDSADMIN" },
		"remote ip":         func(r *RawLog) { r.ClientIp, r.ClientHostname = "10.0.0.5", "" },
		"remote host":       func(r *RawLog) { r.ClientHostname = "attacker.example.com" },
		"failed":            func(r *RawLog) { r.Succeeded = "FALSE" },
		"error":             func(r *RawLog) { r.Error = "42P01: x" },
		"other user":        func(r *RawLog) { r.DbUser = "app" },
		"remote ip + local": func(r *RawLog) { r.ClientIp = "172.31.4.4" },
	} {
		if ok(mod) {
			t.Fatalf("%s must NOT match", name)
		}
	}
}

func TestBuiltinRulesOffByDefaultAndCountWhenOn(t *testing.T) {
	prev := builtinEnabled.Load()
	builtinEnabled.Store(nil)
	t.Cleanup(func() { builtinEnabled.Store(prev) })
	mk := func() []RawLog {
		return []RawLog{
			{DbUser: "rdsadmin", ClientHostname: "[local]", Succeeded: "TRUE", awsRDSNative: true},
			{DbUser: "app", ClientIp: "10.0.0.1", Succeeded: "TRUE", awsRDSNative: true},
			{DbUser: "rdsadmin", ClientHostname: "[local]", Succeeded: "TRUE"}, // from the JSON payload: does not match
		}
	}
	b := mk()
	applyBuiltinIngestRules(b)
	for i, r := range b {
		if r.Ignored {
			t.Fatalf("row %d ignored while no rule is on (default off)", i)
		}
	}
	c := builtinCounterFor(BuiltinRuleAWSRDSAdmin)
	before, pend := c.total.Load(), c.pending.Load()
	setBuiltinEnabled(t, BuiltinRuleAWSRDSAdmin)
	b = mk()
	applyBuiltinIngestRules(b)
	applyBuiltinIngestRules(b) // a retry of the same batch does not count again
	if !b[0].Ignored || b[1].Ignored || b[2].Ignored {
		t.Fatalf("ignored flags: %v %v %v", b[0].Ignored, b[1].Ignored, b[2].Ignored)
	}
	if c.total.Load()-before != 1 || c.pending.Load()-pend != 1 {
		t.Fatalf("counter: total +%d pending +%d", c.total.Load()-before, c.pending.Load()-pend)
	}
	if st := BuiltinIngestStats()[BuiltinRuleAWSRDSAdmin].(map[string]any); st["enabled"] != true {
		t.Fatalf("stats: %v", st)
	}
}

// Events taken from real RDS for Oracle SE2 19c and RDS for SQL Server Web 2022 Database Activity Streams streams in the AWS test (10 November 2026)
// (tools/kinesisdump; only the addresses are the test VPC's).
const (
	realOracleRDSSecEvent = `{"class":"Standard","clientApplication":"RDS Activity Streams","command":"EXECUTE","commandText":"BEGIN DBMS_AUDIT_MGMT.CLEAN_AUDIT_TRAIL(DBMS_AUDIT_MGMT.AUDIT_TRAIL_UNIFIED, true, DBMS_AUDIT_MGMT.CONTAINER_ALL); END;","databaseName":"ORCL","dbProtocol":null,"dbUserName":"RDSSEC","exitCode":0,"logTime":"2026-11-10 13:34:02.032962+00","netProtocol":"tcp","objectName":"DBMS_AUDIT_MGMT","objectType":"AUDSYS","paramList":[],"pid":81685,"remoteHost":"127.0.0.1","remotePort":"22468","serverHost":"172.31.83.221","serverType":"ORACLE","serverVersion":"19.0.0.0.ru-2026-07.mrp-2026-09.r2.SE2.3","serviceName":"oracle-se2","sessionId":4063453334,"statementId":294,"type":"record"}`
	realOracleAppEvent    = `{"class":"Standard","clientApplication":"/usr/local/bin/python","command":"SELECT","commandText":"SELECT 1 FROM DUAL","databaseName":"ORCL","dbUserName":"QSAPP","exitCode":0,"logTime":"2026-11-10 13:34:03.000000+00","netProtocol":"tcp","remoteHost":"172.31.71.77","remotePort":"40000","serverHost":"172.31.83.221","serverType":"ORACLE","serviceName":"oracle-se2","sessionId":1,"type":"record"}`
	realSQLServerAudit    = `{"class":"SERVER AUDIT","clientApplication":"RdsAdminService","command":"ALTER","commandText":"ALTER SERVER AUDIT [RDS_DAS_AUDIT] WITH (STATE = ON)\r\n","databaseName":"master","dbProtocol":"SQLSERVER","dbUserName":"NT AUTHORITY\\SYSTEM","exitCode":1,"logTime":"2026-11-10 13:32:06.162593+00","objectName":"RDS_DAS_AUDIT","objectType":"SERVER AUDIT","remoteHost":"local machine","rowCount":0,"serverHost":"172.31.42.161","serverType":"SQLSERVER","serverVersion":"16.00.4305.5.v1.R1","serviceName":"sqlserver-web","sessionId":75,"substatementId":1,"transactionId":"66733","type":"record"}`
)

// 2.0.139 consistency: the card's "default" label comes from this value (default_enabled). The login heartbeat rule comes on, the others off;
// the card used to show "default: off" for all of them.
func TestBuiltinIngestRuleDefaults(t *testing.T) {
	if !BuiltinIngestRuleDefault(BuiltinRuleLoginHeartbeat) {
		t.Fatal("login heartbeat rule must default to on")
	}
	for _, id := range []string{BuiltinRuleAWSRDSAdmin, BuiltinRuleAWSOracleRDSSec, BuiltinRuleAWSSQLServerSystem, BuiltinRuleAzurePostgresAzuresu, BuiltinRuleAzureSQLMIConnectivity} {
		if BuiltinIngestRuleDefault(id) {
			t.Fatalf("%s must default to off", id)
		}
	}
	if BuiltinIngestRuleDefault("no-such-rule") {
		t.Fatal("unknown rule must report off")
	}
}
