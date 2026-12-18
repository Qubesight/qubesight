// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"regexp"
	"strings"
	"sync"
)

// English of the alarm texts. The Turkish name/description of the built-in rules is in the alert_rules table (the real text the user
// sees); the English is added from here by the rule id (API: name_en / description_en). The name of rules the user
// created stays as written. Generated alarms carry the title and summary in two languages (alerts.title_en,
// summary_en; migration 047); for old rows where these columns are empty the English title is derived from known patterns, and if it cannot be derived
// the UI falls back to Turkish.

// builtinRuleEN is the English name and description of the built-in rules (id -> {name, description}). Every built-in rule must have an entry
// here (TestBuiltinRulesHaveEnglish).
var builtinRuleEN = map[string][2]string{
	"sensitive-delete": {"DELETE / TRUNCATE on a sensitive table",
		"Raises an alert when a DELETE or TRUNCATE statement runs against a table classified as sensitive."},
	"sensitive-update": {"UPDATE on a sensitive table",
		"Raises an alert when data in a sensitive table is modified (UPDATE/MERGE)."},
	"sensitive-insert": {"INSERT into a sensitive table",
		"Raises an alert when new rows are inserted into a sensitive table."},
	"sensitive-ddl": {"Schema change (DDL) on a sensitive table",
		"Raises an alert when a schema change such as CREATE/ALTER/DROP is made on a sensitive table."},
	"sensitive-mass-read": {"Mass read of sensitive data",
		"Raises an alert when a user reads a large number of sensitive objects in a short time (possible data exfiltration)."},
	"sensitive-read": {"Sensitive data read (person)",
		"Raises an alert when an account mapped to a real person in the account directory (not an application/service account) reads a sensitive object of medium level or above at least 3 times within 60 minutes. At most one alert per person + object per day and at most 50 new alerts per rule per day; accounts marked as application accounts and accounts ignored in Guardium raise nothing. Off by default."},
	"sensitive-off-hours": {"Off-hours access to sensitive data",
		"Raises an alert when sensitive objects are accessed outside business hours (default 08:00-19:00, weekdays)."},
	"priv-change": {"Privilege / account change (GRANT, REVOKE, CREATE USER)",
		"Raises an alert when a statement grants or revokes privileges or creates an account in a database."},
	"audit-disabled": {"Attempt to disable auditing / logging",
		"Raises an alert when a statement that disables or reduces auditing is seen on any database (Oracle, SQL Server, PostgreSQL, MySQL, MongoDB, Couchbase)."},
	"sqli-exploitation": {"SQL injection: exploitation",
		"Raises an alert on every SQL statement with a tautology (OR 1=1), authentication-bypass or stacked-query pattern (same definition as Security dashboard → SQL Injection - Exploitation)."},
	"sqli-command": {"SQL injection: command execution",
		"Raises an alert when operating-system command execution or file writes through SQL (xp_cmdshell, INTO OUTFILE …) are seen."},
	"sqli-data": {"SQL injection: data access",
		"Raises an alert on the typical injection UNION SELECT form, version/user disclosure, LOAD_FILE or OPENROWSET."},
	"sqli-probing": {"SQL injection: probing",
		"Raises an alert when the same user and client produce at least 5 injection probes (failing metadata queries, quote breaking) within 10 minutes."},
	"sqli-side-channel": {"SQL injection: timing side channel",
		"Raises an alert when the same user and client run at least 3 SLEEP / BENCHMARK / WAITFOR DELAY / pg_sleep patterns within 10 minutes."},
	"sqli-then-tampering": {"SQL injection followed by data/schema tampering",
		"Raises an alert when a user and client run an unconditional UPDATE/DELETE, TRUNCATE or permanent DROP within 10 minutes after an SQL injection detection (the next step of the attack chain)."},
	"login-burst": {"Failed login burst (brute force)",
		"Raises an alert when there are many failed database logins from the same user and client in a short time."},
	"guardium-policy-alert": {"Guardium policy alert",
		"Forwards the alerts raised by Guardium's own policy rules (severity > 0)."},
	"source-silence": {"Log source silent (auditing may be disabled)",
		"Raises an alert when the expected log flow from a database server stops (judged against its own historical rhythm); catches auditing being turned off or the collector disconnecting. For self-managed audit sources (PostgreSQL, the MySQL family...) the server's own records (for example Percona Ping) count too: a source observed for at least 24 hours that sends no record at all for 6 times its own rhythm (at least 15 minutes) raises \"Audit log stopped\"."},
	"health-component": {"Platform component unreachable",
		"Raises an alert when ClickHouse, PostgreSQL, Redpanda or the Worker fails consecutive health probes."},
	"health-disk": {"Server disk full",
		"Raises a warning (medium) when a data or backup disk of a server QubeSight runs on (every node of a cluster) passes 80% and a critical alert (high) above 90%; the alert names the free space, the fill-up forecast and what to do for this deployment. Without the server directory mounts the ClickHouse data disk is measured."},
	"health-host-memory": {"Server memory full",
		"Raises an alert when the memory of a server QubeSight runs on (every node of a cluster) has been above 90% for 10 minutes. Evaluated only with the server's own measurement (not a container limit). The same rule also warns when ClickHouse's memory limit is far below what the server allows."},
	"health-host-cpu": {"Server CPU busy",
		"Raises an alert when the 15-minute CPU average of a server QubeSight runs on (every node of a cluster) is above 90%. Evaluated only with the server's own measurement."},
	"health-disk-forecast": {"Disk filling up soon (forecast)",
		"Raises an alert when at today's growth rate the data disk will reach the disk guard threshold (95% when the guard is off) in fewer than 14 days; not raised when the retention period fits on the disk. Needs at least 3 days of measurements (Data and Backup → Retention)."},
	"health-rollup-lag": {"Dashboard pre-aggregation layer lagging",
		"Raises an alert when the pre-aggregation (checkpoint) layer falls behind by more than the configured time or reports an error."},
	"masking-drift": {"Database mask removed or changed",
		"Raises an alert when a masking rule applied by QubeSight (SQL Server DDM, Oracle Data Redaction, PostgreSQL Anonymizer, masked view) is no longer in the database catalog; stays open until the rule is restored or rolled back from QubeSight."},
	"masking-exemption-granted": {"Unmasked access granted",
		"Raises an alert when a new user or role gets unmasked access (UNMASK, EXEMPT REDACTION POLICY, an unlabelled role in anon, direct SELECT on the table) on a database with masking."},
	"masking-live-change": {"Masking-changing statement ran",
		"Raises an alert when the activity logs show a statement that removes or changes a mask (DROP MASKED, DBMS_REDACT.DROP/ALTER_POLICY, SECURITY LABEL FOR anon) or grants unmasked access (GRANT UNMASK, EXEMPT REDACTION POLICY), without waiting for the periodic catalog check."},
	"guardium-restore-mismatch": {"Guardium archive restored incompletely or incorrectly",
		"Raises an alert when the check that runs after a Guardium archive file is restored finds that the archive's own row counter is higher than the rows read, that an error/violation/Full SQL record of the mirror is missing from the report, or that a field filled in the archive (client IP/port, server type, application user) stayed empty in the report. Details: Guardium → Archive import → file → Verification."},
	"health-restore-failed": {"Restore errors",
		"Raises an alert when Guardium archive restores have failed in the last 24 hours."},
	"health-notification": {"Notification channel failing",
		"Raises an alert when delivery to a notification channel fails (dead letter) or the channel test fails."},
	"health-audit-write": {"Self-audit records cannot be written",
		"Raises an alert when QubeSight cannot write its own audit records (the audit trail has gaps)."},
	"health-no-channel": {"No enabled notification channel",
		"Raises an alert when no e-mail/syslog/webhook channel is enabled: alerts reach no one."},
	"cold-violation": {"Log data differs from the locked copy",
		"Raises an alert when comparing the activity logs in ClickHouse with the copy in the immutable archive (locked store) finds deleted, modified or later-added rows. The locked copy is the record of truth; differences are shown with both the original and the current version under Audit & Integrity → Immutable archive."},
	"cold-export-lag": {"Export to the locked store delayed",
		"Raises an alert when activity logs cannot be exported to the locked store for longer than the configured time (default 60 minutes) or the export fails: data from that period is not yet immutable and is not removed from the hot tier."},
	"cold-store-unreachable": {"Locked store unreachable",
		"Raises an alert when the immutable archive's store (MinIO/S3) cannot be reached or the bucket's object lock is found disabled or weakened."},
	"cold-store-tamper": {"Tampering with the locked store",
		"Raises an alert when a file in the locked store is hidden behind a delete marker, overwritten by a new version, or a 10-minute file no longer matches the digest taken at export. Because the original version stays locked, the product restores it; review the accounts that have access to the store credentials."},
	"health-login-heartbeat": {"Audit path (login heartbeat)",
		"Raises an alert, for a source with the login heartbeat on, when the database answered QubeSight's deliberately failing login but its record did not arrive within 2 intervals + 10 minutes (the audit path is broken), when the database cannot be reached in 3 attempts in a row, or when the qubesightheartbeat login is accepted (Source Health → Heartbeat)."},
	"source-cluster-failover": {"Cluster failover",
		"Raises an informational low-severity event when the active member of a source cluster changes (the previous member was not active in 2 evaluations in a row); it closes by itself after 24 hours. Notifications are off by default (rule parameter)."},
	entChangeRuleID: {"High-severity entitlement change",
		"Raises one alert per data source when a new entitlement inventory run finds high-severity changes against the previous one (new privileged principal, superuser gained, locked account opened, membership of a privileged role, grant that is privileged or on a sensitive object) (Assurance Center → Entitlements)."},
	"health-history-import": {"CloudWatch history import stopped",
		"Raises an alert when a CloudWatch Logs history import has been paused for more than 2 minutes because the disk went above 70% (it continues by itself once space is free), or has been in error for more than 10 minutes because a group cannot be read (Stream Sources → AWS CloudWatch Logs)."},
	"health-install-dir": {"Install directory incomplete",
		"Raises one alert per node when the install directory of a running node (docker-compose.yml, .env, secrets/) or the configuration paths bind-mounted into its containers have vanished; the containers may keep running, but the next restart or update cannot start the node. What to do: restore the directory from a backup or from the install package (System & Cluster, Update / docs/INSTALL.md)."},
	"health-storage-lifecycle": {"Disk guard active",
		"Raises an alert when incoming events are not being written because the disk is full (critical) or when the disk guard deleted the oldest data in the last 24 hours (Data and Backup → Retention)."},
	"health-backup-overdue": {"Backup overdue or disabled",
		"Raises an alert when automatic backup is disabled or the last successful backup is older than the RPO (default 26 hours)."},
	"health-license-end": {"Licence ending: cloud ingest sources will pause",
		"Reports the configured Event Hub / Kinesis / CloudWatch Logs sources, their retention and the moment data loss starts 7 days and 1 day before an Enterprise licence or timed period ends and when it ends; resolves when a licence arrives (Settings → License)."},
	"health-update": {"Automatic update problem or waiting version",
		"Raises an alert when an automatic update failed and the system rolled back, when the update channel has been unreachable for days (default 3) or its signed manifest is invalid/expired, and when a new version is waiting while the policy is 'notify'/'download' (System & Cluster → Update)."},
	"health-backup-failed": {"Backup run failed",
		"Raises an alert when the latest run of a backup type (PostgreSQL / ClickHouse) failed; the next successful run resolves the alert automatically."},
	"health-dr-drill": {"Restore drill failed or overdue",
		"Raises an alert when the last restore drill failed or is older than twice the drill interval (a backup exists, but it has not been proven restorable)."},
	"health-scan-failed": {"Sensitive data scan failed",
		"Raises an alert when the sensitive data scan of a database server fails several times in a row (default 3), e.g. the scan account is rejected or the server is unreachable; the next successful scan resolves the alert automatically."},
	"health-logmine-failed": {"Sensitive data discovery from logs failed",
		"Raises an alert when sensitive data discovery from logs fails several times in a row (default 3), e.g. ClickHouse is unreachable or the query times out: log-based sensitivity evidence cannot be refreshed; the next successful analysis resolves the alert automatically."},
	"health-forwarding": {"Self-audit syslog/SIEM forwarding lagging",
		"Raises an alert when records pile up in the channel that forwards administrator actions to the SIEM."},
	"guardium-unit-down": {"Guardium appliance offline",
		"Raises an alert when the Central Manager or a managed Guardium unit (collector, aggregator, application node) is offline or the CM cannot be reached; resolves automatically when the appliance is back."},
	"guardium-unit-tls": {"Guardium appliance certificate not trusted",
		"Raises an alert when a Guardium unit (CM, collector, aggregator) is running but QubeSight cannot read its S-TAP status and events because it does not trust the unit's certificate (e.g. the unit renewed it). The alert shows the certificate fingerprint and how to trust it; it resolves itself once trusted."},
	"guardium-agent-down": {"Guardium S-TAP / agent inactive",
		"Raises an alert when an S-TAP or Universal Connector is inactive, some of its audit engines have stopped, or it looks active but does not respond to the collector: activity on the related database may not be audited."},
	"guardium-gim-fault": {"GIM client faulty",
		"Raises an alert when a GIM client has a failed or long-pending module operation (install, update)."},
	"guardium-stap-events": {"Guardium S-TAP / GIM warning event",
		"Raises an alert when error or warning events appear in Guardium's S-TAP Events and GIM Events reports within the last hour; resolves automatically when the events stop."},
	"guardium-data-stale": {"Guardium health data not updating",
		"Raises an alert when the Guardium health collection (Managed Units, S-TAP, GIM reports) fails or has not refreshed for the configured time; the statuses on screen cannot be trusted."},
	"change-unapproved": {"Unapproved database change",
		"Raises an alert when change reconciliation (Assurance Center → Change reconciliation) cannot match a DDL/DCL change to an approved ServiceNow / Jira / REST / CSV change ticket; events are grouped into one alert per user and server. Does nothing until a change ticket source is configured (Enterprise)."},
	"noise-burst": {"Sudden log burst (noise management)",
		"Raises an alert when an activity tuple (DB user + client IP + source program) writes far more SQL events than the threshold and its own baseline within a few minutes. Depending on the setting, either a proposal is opened and the notification carries \"ignore in Guardium / summarize in QubeSight\" buttons, or QubeSight summarizing turns on automatically for a limited time and turns off when the burst ends (Guardium is never touched). Thresholds and triggering: Pipeline → Noise management → Settings."},
	"guardium-excessive-activity": {"Guardium: excessive activity (ignore proposal)",
		"Finds activity tuples (DB user + client + source program) that did not fill the disk before but started writing excessive records to Guardium in the last few hours or days, and asks in the notification \"shall we ignore this activity?\"; if approved, the tuple is written to the tuple group and the policy is reinstalled. Disabled by default: run the pre-check under Pipeline → Noise management first, then enable the settings."},
	"guardium-live-not-in-archive": {"Live record missing from the archive",
		"Raises an alert when, after a Guardium archive has been restored, live (SNMP) records from that unit remain without a match in the archive. These records are not deleted; the Guardium archive should contain every event of the live path, so a leftover record means something is missing in the matching or in the archive."},
	"guardium-archive-missing": {"Guardium archive not received",
		"Raises an alert when a Guardium unit's live (SNMP) records are older than the configured time (default 36 hours) but have not been compared with any archive restore: that day's archive was not produced, could not be downloaded, or the restore failed. Live records are kept."},
	"guardium-resource": {"Guardium appliance resource critical",
		"Raises an alert when a Guardium unit's root or /var disk exceeds the threshold (default 90%) or the free sniffer buffer in Buff Usage Monitor drops below the threshold (default 20%)."},
}

// builtinRuleByID gives the built-in rule definitions by id (built once).
var builtinRuleByID = sync.OnceValue(func() map[string]AlertRule {
	out := map[string]AlertRule{}
	for _, r := range builtinRules() {
		out[r.ID] = r
	}
	return out
})

// localizeRule adds the English name/description to a built-in rule. Rules created by the user and ids with no English
// stay as they are (the UI shows the Turkish text).
func localizeRule(r *AlertRule) {
	if !r.BuiltIn {
		return
	}
	if en, ok := builtinRuleEN[r.ID]; ok {
		r.NameEN, r.DescriptionEN = en[0], en[1]
	}
}

// ruleNameEN is the English of the rule name; if there is none the Turkish name is returned (used in notification/summary texts).
func ruleNameEN(r AlertRule) string {
	if r.NameEN != "" {
		return r.NameEN
	}
	if r.BuiltIn {
		if en, ok := builtinRuleEN[r.ID]; ok {
			return en[0]
		}
	}
	return r.Name
}

// localizeAlert adds the counterpart of the alarm's rule name and its English title (empty in old rows).
func localizeAlert(a *Alert) {
	if en, ok := builtinRuleEN[a.RuleID]; ok { // custom rule ids are of the form "rule-...", they do not clash with the built-in ones
		a.RuleNameEN = en[0]
	}
	if a.TitleEN == "" {
		a.TitleEN = alertTitleENFallback(a.RuleID, a.Title)
	}
}

// Translating old alarm titles (from before the title_en column) to English. The patterns match the detectors' Turkish forms
// exactly; the variable parts (user, address, object...) are carried as they are. A title that does not match returns empty.

// guardiumRoleEN is the English of the Guardium role labels (healthRoleLabel).
var guardiumRoleEN = map[string]string{
	"Central Manager": "Central Manager", "Kolektör": "Collector", "Kollektör": "Collector", "Aggregator": "Aggregator", "Uygulama düğümü": "Application node",
	"Universal Connector": "Universal Connector", "S-TAP": "S-TAP", "GIM istemcisi": "GIM client", "Guardium birimi": "Guardium unit",
}

// guardiumResourceEN is the English of the Guardium resource measurement names.
var guardiumResourceEN = map[string]string{
	"kök disk (/) doluluğu": "root disk (/) usage", "/var disk doluluğu": "/var disk usage", "boş sniffer tamponu": "free sniffer buffer",
}

type titleRule struct {
	re *regexp.Regexp
	en func(m []string) string
}

const guardiumRoleRE = `(Central Manager|Kolektör|Kollektör|Aggregator|Uygulama düğümü|Universal Connector|S-TAP|GIM istemcisi|Guardium birimi)`

func prefixTitle(tr, en string) titleRule {
	return titleRule{re: regexp.MustCompile(`^` + regexp.QuoteMeta(tr) + `(.*)$`), en: func(m []string) string { return en + m[1] }}
}

var legacyTitleRules = sync.OnceValue(func() []titleRule {
	role := func(s string) string {
		if v, ok := guardiumRoleEN[s]; ok {
			return v
		}
		return s
	}
	return []titleRule{
		{regexp.MustCompile(`^Hassas nesnede (\S+): (.*)$`), func(m []string) string { return m[1] + " on sensitive object: " + m[2] }},
		prefixTitle("Yetki/hesap değişikliği: ", "Privilege/account change: "),
		prefixTitle("Denetim kapatma girişimi: ", "Attempt to disable auditing: "),
		prefixTitle("Başarısız giriş yoğunluğu: ", "Failed login burst: "),
		prefixTitle("Guardium politika alarmı: ", "Guardium policy alert: "),
		prefixTitle("Hassas verilerde toplu okuma: ", "Mass read of sensitive data: "),
		prefixTitle("Mesai dışı hassas erişim: ", "Off-hours sensitive access: "),
		prefixTitle("Bileşen erişilemiyor: ", "Component unreachable: "),
		{regexp.MustCompile(`^Disk dolu: ClickHouse diski (".*") %(\d+)$`), func(m []string) string { return "Disk full: ClickHouse disk " + m[1] + " at " + m[2] + "%" }},
		{regexp.MustCompile(`^Disk dolu: gelen olaylar bekletiliyor \(%(\d+)\)$`), func(m []string) string { return "Disk full: incoming events on hold (" + m[1] + "%)" }},
		{regexp.MustCompile(`^Disk dolu: gelen olaylar düşürülüyor \(%(\d+)\)$`), func(m []string) string { return "Disk full: incoming events are being dropped (" + m[1] + "%)" }},
		{regexp.MustCompile(`^Restore hataları: son (\d+) saatte (\d+) dosya$`), func(m []string) string { return "Restore errors: " + m[2] + " files in the last " + m[1] + " hours" }},
		prefixTitle("Bildirim kanalı sorunlu: ", "Notification channel failing: "),
		prefixTitle("Denetim kaydı syslog/SIEM akışı geride: ", "Self-audit syslog/SIEM forwarding lagging: "),
		prefixTitle("Self-audit syslog/SIEM akışı geride: ", "Self-audit syslog/SIEM forwarding lagging: "), // title of alerts stored by earlier versions
		prefixTitle("Yedek gecikmiş: ", "Backup overdue: "),
		prefixTitle("Onaysız değişiklik: ", "Unapproved change: "),
		prefixTitle("Yedek koşusu başarısız: ", "Backup run failed: "),
		prefixTitle("Hassas veri taraması başarısız: ", "Sensitive data scan failed: "),
		prefixTitle("Log kaynağı sessiz: ", "Log source silent: "),
		prefixTitle("Denetim kaydı durdu: ", "Audit log stopped: "),
		prefixTitle("Log verisi kilitli kopyadan farklı: ", "Log data differs from the locked copy: "),
		prefixTitle("Guardium: aşırı aktivite — ", "Guardium: excessive activity — "),
		prefixTitle("Arşivde karşılığı olmayan canlı kayıt: ", "Live records with no match in the archive: "),
		prefixTitle("Guardium arşivi gelmedi: ", "Guardium archive not received: "),
		prefixTitle("GIM istemcisinde başarısız modül: ", "Failed module on GIM client: "),
		prefixTitle("GIM istemcisinde bekleyen modül işlemi: ", "Pending module operation on GIM client: "),
		prefixTitle("GIM istemcisi sorunlu: ", "GIM client faulty: "),
		prefixTitle("Guardium sağlık verisi güncellenmiyor: ", "Guardium health data not updating: "),
		{regexp.MustCompile(`^Guardium ` + guardiumRoleRE + ` motorlarının bir kısmı pasif: (.*)$`), func(m []string) string { return "Some Guardium " + role(m[1]) + " engines inactive: " + m[2] }},
		{regexp.MustCompile(`^Guardium ` + guardiumRoleRE + ` erişilemiyor: (.*)$`), func(m []string) string { return "Guardium " + role(m[1]) + " unreachable: " + m[2] }},
		{regexp.MustCompile(`^Guardium ` + guardiumRoleRE + ` çevrimdışı: (.*)$`), func(m []string) string { return "Guardium " + role(m[1]) + " offline: " + m[2] }},
		{regexp.MustCompile(`^Guardium ` + guardiumRoleRE + ` pasif: (.*)$`), func(m []string) string { return "Guardium " + role(m[1]) + " inactive: " + m[2] }},
		{regexp.MustCompile(`^Guardium ` + guardiumRoleRE + ` yanıt vermiyor: (.*)$`), func(m []string) string { return "Guardium " + role(m[1]) + " not responding: " + m[2] }},
		{regexp.MustCompile(`^Guardium ` + guardiumRoleRE + ` sorunlu: (.*)$`), func(m []string) string { return "Guardium " + role(m[1]) + " faulty: " + m[2] }},
		{regexp.MustCompile(`^Guardium (S-TAP|GIM) olayı: (.*)$`), func(m []string) string { return "Guardium " + m[1] + " event: " + m[2] }},
		{regexp.MustCompile(`^Guardium ` + guardiumRoleRE + `: (.*) (kök disk \(/\) doluluğu|/var disk doluluğu|boş sniffer tamponu)$`), func(m []string) string {
			return "Guardium " + role(m[1]) + ": " + m[2] + " " + guardiumResourceEN[m[3]]
		}},
	}
})

// fixedTitleEN is the English of the Turkish alarm titles that have no variable part (those that differ from the rule name).
var fixedTitleEN = map[string]string{
	"Dashboard ön-hesap katmanı geride":       "Dashboard pre-aggregation layer lagging",
	"Denetim kayıtları yazılamıyor":           "Self-audit records cannot be written",
	"Self-audit kayıtları yazılamıyor":        "Self-audit records cannot be written", // title of alerts stored by earlier versions
	"Etkin bildirim kanalı yok":               "No enabled notification channel",
	"Otomatik yedekleme devre dışı":           "Automatic backup disabled",
	"Otomatik yedekleme kapalı":               "Automatic backup disabled", // title saved before 2.0.139
	"Geri yükleme provası başarısız":          "Restore drill failed",
	"Geri yükleme provası gecikmiş":           "Restore drill overdue",
	"Loglardan hassas veri keşfi başarısız":   "Sensitive data discovery from logs failed",
	"Kilitli depoya aktarım hata veriyor":     "Export to the locked store failing",
	"Kilitli depoya aktarım geride":           "Export to the locked store lagging",
	"Kilitli depoda dosya gizlenmiş":          "File hidden in the locked store",
	"Kilitli depoda dosyanın üstüne yazılmış": "File overwritten in the locked store",
	"Kilitli depoda blok dosyası değişmiş":    "Block file changed in the locked store",
	"Kilitli depoda müdahale":                 "Tampering in the locked store",
	// Vault integrity check findings (2.0.141, coldtier_vaultcheck_ee.go)
	"Kilitli depoda kayıtlı dosya yok":                        "Recorded file is missing from the locked store",
	"Kilitli depoda dosya kilidi kayıttan zayıf":              "File lock in the locked store is weaker than recorded",
	"Kilitli depoda ürünün yazmadığı silme işareti":           "Delete marker in the locked store that the product did not write",
	"Kilitli depo bucket'ının nesne kilidi eksik ya da zayıf": "Object lock of the locked store's bucket is missing or weaker",
	"Kilitli depo bucket'ında sürümleme kapalı":               "Versioning is off on the locked store's bucket",
	"Kilitli depoya ulaşılamıyor":                             "Locked store unreachable",
	"Kilitli deponun kilidi beklenenden zayıf":                "Locked store's lock is weaker than expected",
	"Günlük dosyaların uzun kilidi kurulamadı":                "Long-term lock could not be set on daily files",
	"Disk koruması en eski veriyi sildi":                      "Disk guard deleted the oldest data",
}

var stormTitleRE = regexp.MustCompile(`^(.*): (\d+) ek eşleşme bastırıldı$`)

// alertTitleENFallback translates the title of an (old) alarm with no English title from known patterns; returns empty if it cannot translate.
func alertTitleENFallback(ruleID, title string) string {
	if title == "" {
		return ""
	}
	if rest, ok := strings.CutPrefix(title, "[TEST] "); ok {
		if en := alertTitleENFallback(ruleID, rest); en != "" {
			return "[TEST] " + en
		}
		return ""
	}
	if en, ok := fixedTitleEN[title]; ok {
		return en
	}
	if def, ok := builtinRuleByID()[ruleID]; ok && def.Name == title {
		return builtinRuleEN[ruleID][0]
	}
	if m := stormTitleRE.FindStringSubmatch(title); m != nil {
		name := m[1]
		if def, ok := builtinRuleByID()[ruleID]; ok && def.Name == name {
			name = builtinRuleEN[ruleID][0]
		}
		return name + ": " + m[2] + " additional matches suppressed"
	}
	for _, r := range legacyTitleRules() {
		if m := r.re.FindStringSubmatch(title); m != nil {
			return r.en(m)
		}
	}
	return ""
}

// componentDetailEN is the English of the component probe detail; for a raw error text (no DetailLoc) Detail returns as it is.
func componentDetailEN(st ComponentStatus) string {
	if st.DetailLoc != nil && st.DetailLoc.EN != "" {
		return st.DetailLoc.EN
	}
	return st.Detail
}
