// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"fmt"
	"strings"
)

// Windows (2.0.115): SQL Server on Windows. Two supported ways to ship its audit:
//  1. Winlogbeat reads Windows event 33205 (SERVER AUDIT ... TO APPLICATION_LOG / SECURITY_LOG): generateWinlogbeatYML.
//  2. The export job (tools/audit-export/mssql/qs-mssql-audit-export.ps1) writes a JSON-lines file that Filebeat for Windows ships: the same
//     filestream input as on Linux with Windows paths (filebeatWindowsNote).
// The generated text is English like the Linux filebeat.yml (a configuration file; commands and keys do not depend on the language).

const (
	winCAPath         = `C:\ProgramData\QubeSight\qubesight-ca.crt`
	winExportJSONL    = `C:\ProgramData\QubeSight\mssql-audit.jsonl`
	winFilebeatConfig = `C:\Program Files\Elastic\Filebeat\filebeat.yml`
)

// generateWinlogbeatYML: winlogbeat.yml for a SQL Server host on Windows, with the same Kafka output (hosts, topic, SASL user/password placeholder, TLS)
// as the generated filebeat.yml.
func generateWinlogbeatYML(hosts []string, kafkaAuth filebeatKafkaAuth, tls bool) string {
	quoted := make([]string, 0, len(hosts))
	for _, h := range hosts {
		quoted = append(quoted, fmt.Sprintf("%q", h))
	}
	auth := ""
	if kafkaAuth.enabled() {
		auth = fmt.Sprintf(`  # Authentication (SASL/SCRAM): this user may only write to the %s topic. Replace the password placeholder with the password on the
  # QubeSight Filebeat page.
  username: %q
  password: %q
  sasl.mechanism: %s
`, filebeatTopic, kafkaAuth.Username, filebeatPasswordPlaceholder, kafkaAuth.Mechanism)
	}
	if tls {
		auth += fmt.Sprintf(`  # TLS: the server certificate must chain to the installation's root certificate. Save it on this host first (PowerShell):
  #   curl.exe -k -o "%s" https://<QubeSight address>:3000%s
  # The broker certificates list every address the brokers advertise, so full verification is requested; Beats' Kafka output checks the chain
  # only and does not compare the host name (do not rely on the name check).
  ssl.enabled: true
  ssl.verification_mode: full
  ssl.certificate_authorities: ['%s']
`, winCAPath, GUICAPath, winCAPath)
	}
	return fmt.Sprintf(`# winlogbeat.yml for SQL Server on Windows (SERVER AUDIT ... TO APPLICATION_LOG or SECURITY_LOG). SQL Server writes each audit row as Windows event 33205.
# Install Winlogbeat as a service (C:\Program Files\Elastic\Winlogbeat, powershell -ExecutionPolicy Bypass -File .\install-service-winlogbeat.ps1), save this
# file as winlogbeat.yml (restrict its ACL: it holds the Kafka credentials), then: Start-Service winlogbeat.
# The Application log is 20 MB and circular by default and wraps within minutes under load: enlarge it BEFORE enabling the audit,
#   wevtutil sl Application /ms:1073741824      (1 GB; size it as events per second x 3 KB x the longest shipper outage you accept)
# Ship ONE path per server: this file OR the export job (Filebeat); both together store every event twice. Windows event rows carry no
# action_name (QubeSight maps action_id); a statement over 4000 characters arrives as several events and only the first is stored (marked
# truncated). For full statements use the export job. Keep the SQL Server host clock in sync (NTP): it is the event time.
winlogbeat.event_logs:
  - name: Application
    event_id: 33205
    provider: [MSSQLSERVER]        # a named instance logs as MSSQL$<INSTANCE>, for example [MSSQL$PROD]
  # Audit written TO SECURITY_LOG instead (needs the "Audit object access" policy and the service account right): replace the block above with
  # - name: Security
  #   event_id: 33205
  #   provider: [MSSQLSERVER]

output.kafka:
  hosts: [%s]
  topic: "%s"
%s  required_acks: -1
  compression: gzip

queue.mem:
  flush.min_events: 1
  flush.timeout: 1s

processors:
  - add_host_metadata: ~
  - add_locale: ~
`, strings.Join(quoted, ", "), filebeatTopic, auth)
}

// filebeatWindowsNote: how the Linux filebeat.yml maps to Filebeat for Windows (paths and service); the inputs are otherwise identical.
func filebeatWindowsNote(tls bool) string {
	s := fmt.Sprintf(`# Filebeat for Windows (SQL Server export job): use the same filebeat.yml as on Linux with these Windows paths.
#   config file ..... %s   (Restart-Service filebeat after a change)
#   export file ..... %s   (written by qs-mssql-audit-export.ps1; schedule it with Task Scheduler)
#   the input ....... - type: filestream
#                       id: mssql-audit-export
#                       paths: ['C:\ProgramData\QubeSight\mssql-audit.jsonl']
#                       close.on_state_change.inactive: %s
#   Do NOT use the ndjson parser: the line is read as message and QubeSight recognises it by its keys.
#   Other engines' inputs (Linux paths) do not apply on a Windows host: delete them (the generated MongoDB / Couchbase inputs included).
#   Service: extract the zip to C:\Program Files\Elastic\Filebeat, then powershell -ExecutionPolicy Bypass -File .\install-service-filebeat.ps1
#   and Start-Service filebeat. The file holds the Kafka password: icacls <file> /inheritance:r /grant:r 'SYSTEM:(R)' 'BUILTIN\Administrators:(F)'.
#   Ship ONE path per server: this export file OR Winlogbeat on the Application log, not both (every event would be stored twice).
`, winFilebeatConfig, winExportJSONL, filebeatCloseInactive)
	if tls {
		s += fmt.Sprintf("#   TLS: set ssl.certificate_authorities: ['%s'] (path of the root certificate saved on this host).\n", winCAPath)
	}
	return s
}
