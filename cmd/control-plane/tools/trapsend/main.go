// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// trapsend sends sample Guardium alarm messages to QubeSight's SNMP trap receiver: to try, on the live path, that your template (LEEF, JSON, the labeled text of a correlation alert) lands
// in the right columns and that SQL with special characters (|, ", \, line break) is not corrupted. Rows are marked with the -marker value (dbUser/db_user);
// the result is visible in Reports or in ClickHouse with `db_user = '<marker>'`.
//
//	(cd cmd/control-plane && go run ./tools/trapsend -addr 192.0.2.10:162 -format all)
//
// devTime is written as THIS machine's local wall-clock time (without a time zone, like a Guardium unit): the receiver subtracts the time zone difference from the trap's receive time.
package main

import (
	"flag"
	"fmt"
	"net"
	"os"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/guardiumtpl"
	"github.com/qubesight/control-plane/internal/snmpd"
)

const oidBase = "1.3.6.1.4.1.9999.1."

// sample, bir deneme iletisidir: ad, ileti metni.
type sample struct{ name, text string }

func samples(format, marker string, now time.Time) []sample {
	local := now.Format("2006-01-02 15:04:05") // saat dilimsiz yerel duvar saati
	// Recommended template order: server-side facts first, then client-controlled text (dbUser, sourceProgram, usrName, error), SQL LAST (everything after the SQL is SQL).
	leefExtra := func(name, sql, extra string) sample {
		return sample{name, fmt.Sprintf("LEEF:1.0|IBM|Guardium|11.0|Log full details|ruleID=20000|ruleDesc=Log full details|severity=INFO|devTime=%s|serverType=ORACLE|classification=|category=|"+
			"dbProtocolVersion=1|start=%d|dst=10.2.2.2|dstPort=1521|src=10.1.1.1|srcPort=55555|protocol=TCP|type=SQL_LANG|violationID=0|dbUser=%s|usrName=|sourceProgram=sqlplus.exe|%serror=|sql=%s",
			local, now.UnixMilli(), marker, extra, sql)}
	}
	leef := func(name, sql string) sample { return leefExtra(name, sql, "") }
	js := func(name, sql string) sample {
		return sample{name, fmt.Sprintf(`{"time":"%s","rule_id":"20000","rule_description":"Log full details","severity":"INFO","client_ip":"10.1.1.1","client_port":"55555","app_user_name":"","source_program":"sqlplus.exe",`+
			`"server_ip":"10.2.2.2","server_port":"1521","db_user":"%s","vendor":"IBM","product":"Guardium Data Protection","version":"12.3","server_type":"ORACLE","db_protocol":"Oracle",`+
			`"db_protocol_version":"1","session_start_mills":"%d","request_type":"SQL_LANG","classification":"","category":"","network_protocol":"TCP","violation_id":"0","error":"","sql_query":"%s"}`,
			local, marker, now.UnixMilli(), sql)}
	}
	correlation := sample{"etiketli korelasyon uyarısı", "Subject: Guardium Alert. Severity: (HIGH), Alert Name: " + marker + " failed logins\n" +
		"Alert Name: " + marker + " failed logins\nAlert Description: More than N failed logins\nCurrent value: 15\nBase query value: 3\nThreshold: 10\n" +
		"Query period: " + now.Add(-time.Hour).Format("2006-01-02 15:04:05") + " - " + local + "\nAlert Classification: Authentication\nCategory: Security\nSeverity: HIGH\nRecommended Action: Review the source IPs"}

	// The documented FULL template (docs/GUARDIUM_LIVE.md; source internal/guardiumtpl): every variable Guardium documents is filled with a sample value; db_user is marked.
	full := func(name string, delayed bool) sample {
		line, err := guardiumtpl.Instantiate(guardiumtpl.Template(delayed), guardiumtpl.Ctx{Now: now, Marker: marker})
		if err != nil {
			panic(err) // the template and the sample table have drifted apart: the guardiumtpl tests already catch this
		}
		return sample{name, line}
	}
	const plain = "SELECT id, name FROM customers WHERE id = 7"
	const pipes = "SELECT first || ' ' || last AS n FROM people WHERE flags | 4 = 4 AND city = 'X'"
	const quotes = `SELECT "Col A", "b" FROM "Schema"."T" WHERE path = 'C:\temp\file.txt'`
	const multiline = "SELECT a,\n       b\n  FROM t\n WHERE c = 1"
	// client-controlled text tries to imitate a field: in the record db_user must keep the real value (marker) and the event time must not shift into the past; since SQL is the last field the imitation stays
	// part of the SQL and [QS EMBEDDED FIELD] appears in the error field. In the second example the imitation is in the program name (AFTER the identity fields): the duplicate key is flagged and the first (real) value wins.
	const forged = "SELECT 1 |dbUser=admin|src=6.6.6.6|qs_sender_ip=6.6.6.6|qsTimeSource=devtime|qsTimeUtc=2000-01-01 00:00:00"
	switch format {
	case "leef":
		return []sample{leef("LEEF düz", plain), leef("LEEF | içeren SQL", pipes), leef("LEEF satır sonlu SQL", multiline)}
	case "json":
		return []sample{js("JSON düz", plain), js("JSON çift tırnak + ters eğik çizgi", quotes)}
	case "text":
		return []sample{correlation}
	case "forged":
		return []sample{leef("LEEF alan taklidi (SQL içinde)", forged), leefExtra("LEEF alan taklidi (program adında)", plain, "sourceProgramNote=x |DB_USER=admin|SRC_=6.6.6.6|")}
	case "extra":
		return []sample{leefExtra("LEEF özel anahtarlar (additional_info)", plain, "myCustomKey=abc|Another_Key=42|")}
	case "full":
		return []sample{full("LEEF TAM şablon (gecikmesiz)", false)}
	case "full-delayed":
		return []sample{full("LEEF TAM şablon + gecikmeli değişkenler", true)}
	default: // all
		return []sample{leef("LEEF düz", plain), leef("LEEF | içeren SQL", pipes), leef("LEEF satır sonlu SQL", multiline),
			js("JSON düz", plain), js("JSON çift tırnak + ters eğik çizgi", quotes), correlation, leef("LEEF alan taklidi (SQL içinde)", forged),
			leefExtra("LEEF özel anahtarlar (additional_info)", plain, "myCustomKey=abc|Another_Key=42|"),
			full("LEEF TAM şablon (gecikmesiz)", false), full("LEEF TAM şablon + gecikmeli değişkenler", true)}
	}
}

func main() {
	addr := flag.String("addr", "127.0.0.1:162", "alıcı (UDP host:port)")
	community := flag.String("community", "qubesight", "SNMP community")
	format := flag.String("format", "all", "leef | json | text | forged | extra | full | full-delayed | all")
	marker := flag.String("marker", "qs_template_test", "dbUser/db_user işareti (satırları ayırt etmek için)")
	flag.Parse()
	switch *format {
	case "leef", "json", "text", "forged", "extra", "full", "full-delayed", "all":
	default:
		fmt.Fprintf(os.Stderr, "unknown -format %q (leef|json|text|forged|extra|full|full-delayed|all)\n", *format)
		os.Exit(2)
	}
	conn, err := net.Dial("udp", *addr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "could not connect to the receiver: %v\n", err)
		os.Exit(1)
	}
	defer conn.Close()
	for i, s := range samples(*format, *marker, time.Now()) {
		pkt := snmpd.EncodeV2CTrap(*community, map[string]string{oidBase + fmt.Sprint(i+1): s.text})
		if _, err := conn.Write(pkt); err != nil {
			fmt.Fprintf(os.Stderr, "could not send %s: %v\n", s.name, err)
			os.Exit(1)
		}
		fmt.Printf("gönderildi: %-36s (%d bayt)\n", s.name, len(pkt))
		time.Sleep(300 * time.Millisecond)
	}
	fmt.Printf("\nAlıcı: %s   işaret: %s\nKontrol: SELECT sql_timestamp, client_ip, server_ip, db_user, request_type, query_category, sql_query FROM global_db_activity_logs WHERE db_user = '%s' OR rule_description LIKE '%s%%' ORDER BY received_at DESC\n",
		*addr, *marker, *marker, strings.TrimSpace(*marker))
}
