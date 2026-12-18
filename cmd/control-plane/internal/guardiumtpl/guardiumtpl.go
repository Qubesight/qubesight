// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package guardiumtpl is the SINGLE source of truth for the "full LEEF template" for the Guardium alarm message: the key in the template, the order,
// the column QubeSight writes and the sample value of every alert variable documented by Guardium live here. The template texts in docs/GUARDIUM_LIVE.md are produced from this package (guardiumtpl_test.go compares them with the document one to one);
// the trapsend sample event and the listener/Vector tests are fed from the same table; this way the document, the tool and the parser cannot drift apart.
//
// In production only the template texts are used: the Live Stream screen (GET /api/v1/guardium/smtp -> leef_templates) takes the two templates to be copied from here.
// The sample values (Sample, Instantiate, Expected) are for tools (tools/trapsend) and tests.
package guardiumtpl

import (
	"fmt"
	"regexp"
	"strings"
	"time"
)

// Header is the LEEF header (event name = rule description).
const Header = "LEEF:1.0|IBM|Guardium|11.0|%%ruleDescription|"

// Var is a Guardium variable in the full template.
type Var struct {
	// Name is the Guardium variable name (written as %%Name in the template).
	Name string
	// Key is the key used in the template. The short LEEF names in the user's existing template (src, dst, usrName, devTime, start, protocol, type, error, sql, ruleDesc) are kept;
	// the others use the Guardium variable name as it is. Case and underscore do not matter.
	Key string
	// Column is the Vector field the value is written to (a global_db_activity_logs column). If empty the value is not written directly to a column: see Special.
	Column string
	// Delayed marks the variables because of which Guardium delays messages containing this variable by a default of 5 minutes (store alerter delay) and which carry no value in the syslog notification.
	Delayed bool
	// Special explains where the value goes when Column is empty (for tests and the document).
	Special string
}

// Vars is the order in the template. The order MATTERS (the document's "field order matters" section): server-side facts first, text determined by the client after, SQL LAST.
// Since in a duplicate key the first value wins, client text cannot imitate the fields BEFORE it; for this reason the most important identity (dbUser) is the first of the client texts.
var Vars = []Var{
	// rule facts
	{Name: "ruleID", Key: "ruleID", Column: "rule_id"},
	{Name: "ruleDescription", Key: "ruleDesc", Column: "rule_description"},
	{Name: "severity", Key: "severity", Column: "severity"},
	{Name: "classification", Key: "classification", Column: "classification"},
	{Name: "category", Key: "category", Column: "category"},
	{Name: "violationID", Key: "violationID", Column: "violation_id"},
	// time (devTime is the FIRST time key: the listener derives the event time from it)
	{Name: "receiptTime", Key: "devTime", Special: "olay zamanı: dinleyici ünitenin yerel saatini UTC'ye çevirir → sql_timestamp/time"},
	{Name: "receiptTimeMills", Key: "receiptTimeMills", Special: "olay anının UTC epoch ms'si: olay tablosunda sütunu yok; additional_info.receipttimemills'e yazılır (olay zamanı sql_timestamp'ta UTC)"},
	{Name: "SQLTimestamp", Key: "sqlTimestamp", Special: "receiptTime yoksa olay zamanı yedeği; aynı anı (SQL paketinin zamanı) verir, ayrı sütun yok"},
	{Name: "sessionStartMills", Key: "start", Column: "session_start_mills"},
	{Name: "sessionStart", Key: "sessionStart", Column: "session_start"},
	// server / network facts
	{Name: "serverType", Key: "serverType", Column: "server_type"},
	{Name: "serverIP", Key: "dst", Column: "server_ip"},
	{Name: "serverPort", Key: "dstPort", Column: "server_port"},
	{Name: "clientIP", Key: "src", Column: "client_ip"},
	{Name: "clientPort", Key: "srcPort", Column: "client_port"},
	{Name: "analyzedClientIP", Key: "analyzedClientIP", Column: "analyzed_client_ip"},
	{Name: "SenderIP", Key: "senderIP", Special: "S-TAP ana makinesi: sender_ip sütunu trap'i gönderen ünitenin adresidir (dinleyici yazar); bu değer additional_info.senderip'e yazılır"},
	{Name: "netProtocol", Key: "protocol", Column: "network_protocol"},
	{Name: "DBProtocol", Key: "dbProtocol", Column: "db_protocol"},
	{Name: "DBProtocolVersion", Key: "dbProtocolVersion", Column: "db_protocol_version"},
	{Name: "requestType", Key: "type", Column: "request_type", Special: "SQL_LANG, DB_SQL olarak saklanır"},
	{Name: "SessionID", Key: "SessionID", Column: "session_id"},
	{Name: "ConstructID", Key: "ConstructID", Column: "construct_id"},
	{Name: "ReturnedDataCount", Key: "ReturnedDataCount", Column: "returned_data_count"},
	// delayed variables (optional block)
	{Name: "RecordsAffected", Key: "RecordsAffected", Column: "records_affected", Delayed: true},
	{Name: "ResponseLength", Key: "ResponseLength", Column: "response_length", Delayed: true},
	{Name: "succeeded", Key: "succeeded", Column: "succeeded", Delayed: true},
	{Name: "uid_chain", Key: "uid_chain", Column: "uid_chain", Delayed: true},
	{Name: "compressed_uid_chain", Key: "compressed_uid_chain", Column: "compressed_uid_chain", Delayed: true},
	// identity/text fields determined by the client (the most important identity first)
	{Name: "DBUser", Key: "dbUser", Column: "db_user"},
	{Name: "OSUser", Key: "OSUser", Column: "os_user"},
	{Name: "AppUserName", Key: "usrName", Column: "app_user_name"},
	{Name: "SourceProgram", Key: "sourceProgram", Column: "source_program"},
	{Name: "DBName", Key: "DBName", Column: "db_name"},
	{Name: "serviceName", Key: "serviceName", Column: "service_name"},
	{Name: "serverHostname", Key: "serverHostname", Column: "server_hostname"},
	{Name: "clientHostname", Key: "clientHostname", Column: "client_hostname"},
	{Name: "CurrentDBUser", Key: "CurrentDBUser", Column: "current_db_user"},
	{Name: "EndUser", Key: "EndUser", Column: "end_user"},
	{Name: "CICSUser", Key: "CICSUser", Column: "cics_user"},
	{Name: "ClientApplname", Key: "ClientApplname", Column: "client_applname"},
	{Name: "ClientWrkstn", Key: "ClientWrkstn", Column: "client_wrkstn"},
	{Name: "ClientAcctng", Key: "ClientAcctng", Column: "client_acctng"},
	{Name: "Program", Key: "Program", Column: "program"},
	{Name: "ProcessID", Key: "ProcessID", Column: "process_id"},
	{Name: "UnitOfWork", Key: "UnitOfWork", Column: "unit_of_work"},
	{Name: "IMSPartArea", Key: "IMSPartArea", Column: "ims_part_area"},
	{Name: "AuthorizationCode", Key: "AuthorizationCode", Column: "authorization_code"},
	{Name: "AppEventType", Key: "AppEventType", Column: "app_event_type"},
	{Name: "EventDate", Key: "EventDate", Column: "event_date"},
	{Name: "EventValueNum", Key: "EventValueNum", Column: "event_value_num"},
	{Name: "EventValueStr", Key: "EventValueStr", Column: "event_value_str"},
	{Name: "BindVarVal", Key: "BindVarVal", Column: "bind_var_val"},
	{Name: "Verb", Key: "Verb", Column: "verb"},
	{Name: "Object", Key: "Object", Column: "objects"},
	{Name: "objectType", Key: "objectType", Column: "object_type"},
	{Name: "lastError", Key: "error", Column: "error"},
	{Name: "SQLNoValue", Key: "sqlNoValue", Column: "sql_no_value"},
	// SQL is the LAST field: everything after `sql=` up to the end of the line is SQL
	{Name: "SQLString", Key: "sql", Column: "sql_query"},
}

// Omitted are the Guardium variables DELIBERATELY not in the full template.
var Omitted = map[string]string{
	"Subject": "yalnızca e-posta konu satırı içindir (%%Subject[ ]); SNMP/syslog iletisinde anlamı yok",
}

// Template is the full template text. While withDelayed is false the delayed variables (RecordsAffected, ResponseLength, succeeded, uid_chain, compressed_uid_chain) are NOT there:
// in Guardium these delay the message by a default of 5 minutes.
func Template(withDelayed bool) string {
	var b strings.Builder
	b.WriteString(Header)
	first := true
	for _, v := range Vars {
		if v.Delayed && !withDelayed {
			continue
		}
		if !first {
			b.WriteByte('|')
		}
		first = false
		fmt.Fprintf(&b, "%s=%%%%%s", v.Key, v.Name)
	}
	return b.String()
}

// Ctx is the context in which the sample values are produced.
type Ctx struct {
	Now    time.Time // event moment (the local wall clock becomes devTime)
	Marker string    // DBUser sample (to tell rows apart)
	SQL    string    // SQLString sample (default if empty)
}

// DefaultSQL is the default SQL sample: it contains the field delimiter characters (|, =).
const DefaultSQL = "SELECT first || ' ' || last AS n FROM people WHERE flags | 4 = 4 AND city = 'X'"

// Sample is the sample value of a variable. The values are deliberately plain text (no trailing space); the SQL has | and =.
func Sample(name string, c Ctx) string {
	local := c.Now.Format("2006-01-02 15:04:05")
	sql := c.SQL
	if sql == "" {
		sql = DefaultSQL
	}
	switch name {
	case "ruleID":
		return "20123"
	case "ruleDescription":
		return "Failed logins from outside"
	case "severity":
		return "HIGH"
	case "classification":
		return "Authentication"
	case "category":
		return "Security"
	case "violationID":
		return "4242"
	case "receiptTime", "SQLTimestamp":
		return local
	case "receiptTimeMills":
		return fmt.Sprint(c.Now.UnixMilli())
	case "sessionStartMills":
		return fmt.Sprint(c.Now.Add(-12 * time.Minute).UnixMilli())
	case "sessionStart":
		return c.Now.Add(-12 * time.Minute).Format("2006-01-02 15:04:05")
	case "serverType":
		return "ORACLE"
	case "serverIP":
		return "10.2.2.2"
	case "serverPort":
		return "1521"
	case "clientIP":
		return "10.1.1.1"
	case "clientPort":
		return "55555"
	case "analyzedClientIP":
		return "10.1.1.9"
	case "SenderIP":
		return "10.2.2.20"
	case "netProtocol":
		return "TCP"
	case "DBProtocol":
		return "ORACLE"
	case "DBProtocolVersion":
		return "19.0"
	case "requestType":
		return "SQL_LANG"
	case "SessionID":
		return "987654"
	case "ConstructID":
		return "13579"
	case "ReturnedDataCount":
		return "12"
	case "RecordsAffected":
		return "5"
	case "ResponseLength":
		return "1234"
	case "succeeded":
		return "1"
	case "uid_chain":
		return "root,oracle"
	case "compressed_uid_chain":
		return "root>oracle"
	case "DBUser":
		if c.Marker == "" {
			return "qs_template_test"
		}
		return c.Marker
	case "OSUser":
		return "oracle"
	case "AppUserName":
		return "appuser1"
	case "SourceProgram":
		return "sqlplus.exe"
	case "DBName":
		return "ORCLPDB1"
	case "serviceName":
		return "orclpdb1.example.com"
	case "serverHostname":
		return "dbhost01"
	case "clientHostname":
		return "clienthost07"
	case "CurrentDBUser":
		return "currdb"
	case "EndUser":
		return "enduser1"
	case "CICSUser":
		return "cics01"
	case "ClientApplname":
		return "applname1"
	case "ClientWrkstn":
		return "wrkstn1"
	case "ClientAcctng":
		return "acct1"
	case "Program":
		return "SCHEMA/PROG"
	case "ProcessID":
		return "34567"
	case "UnitOfWork":
		return "A1B2C3"
	case "IMSPartArea":
		return "AREA01"
	case "AuthorizationCode":
		return "AUTH01"
	case "AppEventType":
		return "LOGIN"
	case "EventDate":
		return c.Now.Format("2006-01-02")
	case "EventValueNum":
		return "7"
	case "EventValueStr":
		return "event-str"
	case "BindVarVal":
		return "1,2,3"
	case "Verb":
		return "SELECT"
	case "Object":
		return "CUSTOMERS,ORDERS"
	case "objectType":
		return "TABLE"
	case "lastError":
		return "ORA-00942: table or view does not exist"
	case "SQLNoValue":
		return "SELECT first || ? || last AS n FROM people WHERE flags | ? = ? AND city = ?"
	case "SQLString":
		return sql
	}
	return ""
}

var varRE = regexp.MustCompile(`%%([A-Za-z_]+)`)

// Instantiate replaces every %%Variable in the template with the sample value (as Guardium does). An unknown variable (not in the sample table) gives an error:
// the tests do not pass unless a new variable added to the template is also added to this table.
func Instantiate(template string, c Ctx) (string, error) {
	var bad []string
	out := varRE.ReplaceAllStringFunc(template, func(m string) string {
		name := m[2:]
		known := name == "ruleDescription"
		for _, v := range Vars {
			if v.Name == name {
				known = true
				break
			}
		}
		if !known {
			bad = append(bad, name)
			return m
		}
		return Sample(name, c)
	})
	if len(bad) == 1 {
		return "", fmt.Errorf("örnek değeri olmayan değişken: %s", bad[0])
	}
	if len(bad) > 1 {
		return "", fmt.Errorf("örnek değeri olmayan değişkenler: %s", strings.Join(bad, ", "))
	}
	return out, nil
}

// Expected gives the value expected from the Instantiate output for each column (only the variables that have a Column). For requestType Guardium's SQL_LANG value is stored as DB_SQL.
func Expected(c Ctx) map[string]string {
	want := map[string]string{}
	for _, v := range Vars {
		if v.Column == "" {
			continue
		}
		val := Sample(v.Name, c)
		if v.Column == "request_type" && strings.EqualFold(val, "SQL_LANG") {
			val = "DB_SQL"
		}
		want[v.Column] = val
	}
	return want
}
