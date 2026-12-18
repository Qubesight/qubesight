// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"regexp"
	"strings"
)

// English display texts of the ready reports. The report name is the identity in PostgreSQL (name_key) and deliveries, saved filters and
// deletion marks depend on this Turkish name; so the name and description are not changed. The catalog response carries only additional fields
// (name_en, description_en, category_en), the UI shows these in the English language. The user's own reports and the ready templates whose
// description they changed stay as they are.

// reportCatalogItem: a row of the catalog response; the GuardiumReportItem fields are written flat (embedded), the English texts are optional.
type reportCatalogItem struct {
	GuardiumReportItem
	NameEN        string `json:"name_en,omitempty"`
	DescriptionEN string `json:"description_en,omitempty"`
	CategoryEN    string `json:"category_en,omitempty"`
}

type reportTextEN struct {
	Name        string
	Description string
}

// builtinReportEN: ready report name (Turkish identity) -> English name and description. Every built-in report and ready template must
// be here (TestBuiltinReportsHaveEnglishText).
var builtinReportEN = map[string]reportTextEN{
	// --- Built-in Qubesight reports (coreReportItems) ---
	"Qubesight Birleşik Rapor (Sessions + Full SQL)": {
		Name:        "Qubesight Unified Report (Sessions + Full SQL)",
		Description: "Comprehensive audit report that joins Full SQL statements with their session connections on Session ID.",
	},
	"Qubesight Guardium Logins": {
		Name:        "Qubesight Guardium Logins",
		Description: "Database sign-ins, login/logout and authentication activity.",
	},
	"Qubesight Sessions": {
		Name:        "Qubesight Sessions",
		Description: "Audit report of all session connections with client/server details and session duration.",
	},
	"Qubesight Full Sql": {
		Name:        "Qubesight Full Sql",
		Description: "Audit report of Qubesight full SQL activity: commands, objects, users and clients.",
	},

	// --- Old default reports (getDefaultReports) ---
	"Guardium Activity Audit (Tüm Veritabanı Aktiviteleri)": {
		Name:        "Guardium Activity Audit (All Database Activity)",
		Description: "Audit report of sessions, users and executed SQL activity collected through Guardium.",
	},
	"Guardium DB User Activity (Kullanıcı Dağılımı)": {
		Name:        "Guardium DB User Activity (User Breakdown)",
		Description: "Total query volume and distribution by database user.",
	},
	"Guardium Client IP Metrics (İstemci IP Dağılımı)": {
		Name:        "Guardium Client IP Metrics (Client IP Breakdown)",
		Description: "Activity by source client IP and connection volume.",
	},
	"Guardium SQL Verb Breakdown (Komut Türü Dağılımı)": {
		Name:        "Guardium SQL Verb Breakdown (Command Type Breakdown)",
		Description: "Distribution and volume of SELECT, INSERT, UPDATE, DELETE, EXEC and other commands.",
	},

	// --- Starter templates (starterReportTemplates) ---
	"Tüm Aktivite (Özet)": {
		Name:        "All Activity (Overview)",
		Description: "All database events in the selected period: SQL commands (who ran which command, from where, against which object) and session open/close records (CONNECT, DISCONNECT…). The Command Class column shows whether a row is SQL or a session event.",
	},
	"SQL Detayı": {
		Name:        "SQL Detail",
		Description: "Executed SQL statements (SQL records that carry a statement text; session events and access records without text are excluded), with affected rows, response time and error details.",
	},
	"Oturum ve Bağlantılar": {
		Name:        "Sessions and Connections",
		Description: "Which user connected to which server, from which client and with which program: session records only (successful and failed logins; SQL rows are excluded).",
	},
	"Nesne Erişimi": {
		Name:        "Object Access",
		Description: "Records that name an object (table etc.): access to tables and other objects. Edit the Object filter to see a specific table.",
	},
	"Hatalar ve Başarısız İşlemler": {
		Name:        "Errors and Failed Operations",
		Description: "Records that failed (or partially failed) or carry an error message, newest first (sorted by time).",
	},

	// --- Audit templates: authentication and access ---
	"Başarısız Oturum Açma Denemeleri": {
		Name:        "Failed Login Attempts",
		Description: "Failed database logins. PCI DSS 10.2.1.4 (invalid logical access attempts) · HIPAA 164.312(b) · ISO 27001 A.8.15 · GDPR Art. 32.",
	},
	"Giriş Hataları (LOGIN_FAILED)": {
		Name:        "Login Errors (LOGIN_FAILED)",
		Description: "Login errors recorded by Guardium (LOGIN_FAILED / LOGIN_MISSED). PCI DSS 10.2.1.4 · ISO 27001 A.8.16.",
	},
	"Başarılı Oturum Açmalar": {
		Name:        "Successful Logins",
		Description: "Successful database logins: who connected, from where, with which program and for how long. PCI DSS 10.2.1.1 · GDPR Art. 30 · SOX access management.",
	},
	"Tüm Oturumlar (Kaynak ve Süre)": {
		Name:        "All Sessions (Source and Duration)",
		Description: "One row per session: open, close, duration, user, client, server, database, application and result (failed logins are their own rows; open sessions show \"open\" and a running duration). For the details of a single session, use the Session Timeline report with a Session ID filter.",
	},
	"Ayrıcalıklı Kullanıcı Aktivitesi (DBA / Yönetici)": {
		Name:        "Privileged User Activity (DBA / Administrator)",
		Description: "SQL executed by privileged accounts such as SYS, SYSTEM, sa, root, postgres, administrator, dba and admin. PCI DSS 10.2.1.2 · SOX ITGC · ISO 27001 A.8.2. Edit the account list in the DB User filter.",
	},

	// --- Audit templates: SQL activity ---
	"SQL Aktivitesi (Tümü)": {
		Name:        "SQL Activity (All)",
		Description: "All executed SQL and batched executions (Event Count column: executions without a Full SQL record are aggregated into a single row), with affected rows, response time and error details. For records that carry a statement text only, type ~\\S in the SQL filter.",
	},
	"Veri Okuma (SELECT)": {
		Name:        "Data Reads (SELECT)",
		Description: "SELECT / WITH / SHOW queries: who read which data. PCI DSS 10.2.1.1 (access to cardholder data) · GDPR Art. 30/32 (access to personal data) · HIPAA 164.312(b).",
	},
	"Veri Değişikliği (DML: INSERT / UPDATE / DELETE)": {
		Name:        "Data Changes (DML: INSERT / UPDATE / DELETE)",
		Description: "Commands that modify data. SOX ITGC (change management) · PCI DSS 10.2.1.1 · GDPR Art. 32 · HIPAA 164.312(b).",
	},
	"Şema Değişiklikleri (DDL: CREATE / ALTER / DROP)": {
		Name:        "Schema Changes (DDL: CREATE / ALTER / DROP)",
		Description: "Object creation, modification, deletion and TRUNCATE. PCI DSS 10.2.1.7 (creation/deletion of system-level objects) · SOX ITGC change management · ISO 27001 A.8.32.",
	},
	"Yetki Değişiklikleri (DCL: GRANT / REVOKE)": {
		Name:        "Privilege Changes (DCL: GRANT / REVOKE)",
		Description: "Commands that grant or revoke privileges. PCI DSS 10.2.1.5 (changes to identification and authorization) · SOX ITGC access management · ISO 27001 A.8.2.",
	},
	"Saklı Yordam ve Komut Çalıştırma (EXEC / CALL)": {
		Name:        "Stored Procedure and Command Execution (EXEC / CALL)",
		Description: "EXEC, EXECUTE, CALL and sp_ procedures: commands that run logic inside the database.",
	},
	"Başarısız SQL Komutları": {
		Name:        "Failed SQL Commands",
		Description: "SQL statements that ended in an error (failed or partially failed). PCI DSS 10.2.1.4 · ISO 27001 A.8.16.",
	},
	"Hassas Veri Erişimi (Hassas Veri Grupları)": {
		Name:        "Sensitive Data Access (Sensitive Data Groups)",
		Description: "SQL activity on tables that belong to a sensitive-data group (Assurance Center → Groups: Sensitive – All sensitive data, medium and above). The group is resolved at run time from the sensitive-data scan results; there is no name-pattern guessing. PCI DSS 10.2.1.1 · GDPR Art. 30 · HIPAA 164.312(b) · KVKK Art. 12.",
	},
	"Hassas Veri Erişimi (Eski Örnek Desen)": {
		Name:        "Sensitive Data Access (Legacy Sample Pattern)",
		Description: "LEGACY EXAMPLE: access to objects whose names contain words such as card, personal data, password, salary or patient (a name-fragment guess; it does not use the sensitive-data scan and wrongly matches names such as \"company\"). The compliance report now uses the 'Sensitive Data Access (Sensitive Data Groups)' report.",
	},

	// --- Audit templates: alarms and errors ---
	"Politika İhlalleri (Alarmlar)": {
		Name:        "Policy Violations (Alerts)",
		Description: "Alerts raised by Guardium policy rules: which rule, which policy, who and which SQL. PCI DSS 10.4 (log review) · GDPR Art. 33 (breach detection) · HIPAA 164.308(a)(1)(ii)(D).",
	},
	"Alarm Özeti (Kural Bazında)": {
		Name:        "Alert Summary (by Rule)",
		Description: "How many alerts each rule raised and how many users/sessions were affected.",
	},
	"Veritabanı ve Sistem Hataları (Exception)": {
		Name:        "Database and System Errors (Exception)",
		Description: "SQL errors, login errors and system exceptions (SQL_ERROR, LOGIN_FAILED, GUARD_API_EXCEPTION…).",
	},
	"Hata Özeti (Hata Türü Bazında)": {
		Name:        "Error Summary (by Error Type)",
		Description: "How many times each error type occurred and how many users/IPs were affected.",
	},

	// --- Audit templates: summaries and per-person detail ---
	"Kullanıcı Aktivite Özeti": {
		Name:        "User Activity Summary",
		Description: "Per user: sessions, successful/failed logins, SQL count (SELECT/DML/DDL/DCL), errors and alerts, first/last seen. The auditor's first stop for \"what did this person do\".",
	},
	"Oturum Özeti": {
		Name:        "Session Summary",
		Description: "Per session: who connected, from where and when, how many SQL statements ran, and how many errors and alerts were raised.",
	},
	"Kullanıcı Zaman Çizelgesi (Kişi Bazlı Detay)": {
		Name:        "User Timeline (Per-User Detail)",
		Description: "All events of one person in chronological order: connections, SQL, errors and alerts. Enter the user name in the DB User filter.",
	},
	"Oturum Zaman Çizelgesi (Tek Oturum)": {
		Name:        "Session Timeline (Single Session)",
		Description: "All events of one session in chronological order. Enter the ID in the Session ID filter; you can copy it from the Session Summary report.",
	},

	// --- Audit templates: Guardium self-audit ---
	"Guardium Başarılı Girişleri": {
		Name:        "Guardium Successful Logins",
		Description: "Successful logins to the Guardium UI, CLI and API. PCI DSS 10.2.1.3 (access to audit logs) · ISO 27001 A.8.15.",
	},
	"Guardium Başarısız Girişleri": {
		Name:        "Guardium Failed Logins",
		Description: "Failed login attempts to Guardium. PCI DSS 10.2.1.3 / 10.2.1.4 · HIPAA 164.312(b).",
	},
	"Guardium Yönetici İşlemleri (CLI / API / Kural)": {
		Name:        "Guardium Administrator Actions (CLI / API / Rule)",
		Description: "Administrator actions performed in Guardium: CLI commands, API calls, rule and policy operations. PCI DSS 10.2.1.2 · SOX ITGC.",
	},
	"Guardium Yapılandırma Değişiklikleri": {
		Name:        "Guardium Configuration Changes",
		Description: "Guardium configuration operations such as create, delete, update, import and restore (sample pattern). PCI DSS 10.2.1.5 / 10.2.1.6 · SOX ITGC change management.",
	},
	"Guardium Kullanıcı Özeti": {
		Name:        "Guardium User Summary",
		Description: "Logins, failed logins and administrator actions per Guardium user. PCI DSS 10.2.1.3.",
	},
}

// reportCategoryEN: ready template categories (Turkish) -> English title. Those already in English (e.g. "Security & Audit",
// "Guardium Self-Audit") are not here; if there is no category_en the UI shows category.
var reportCategoryEN = map[string]string{
	catAuth:    "Audit · Authentication and Access",
	catSQL:     "Audit · SQL Activity",
	catAlert:   "Audit · Alerts and Errors",
	catSummary: "Audit · Summaries and Per-User Detail",
}

// customReportDescRe: the default description given in the catalog to a user report with an empty description (guardium_reports.go).
var customReportDescRe = regexp.MustCompile(`^Kullanıcı tanımlı özel rapor \((\d+) seçili kolon\)\.$`)

var builtinReportENByKey = func() map[string]reportTextEN {
	out := make(map[string]reportTextEN, len(builtinReportEN))
	for name, text := range builtinReportEN {
		out[reportNameKey(name)] = text
	}
	return out
}()

// builtinReportDescriptions: ready report name key -> the product's Turkish description. The English description is given only if the stored description
// equals this; if the user changed the description what they wrote is shown.
func builtinReportDescriptions() map[string]string {
	out := map[string]string{}
	for _, item := range coreReportItems() {
		out[reportNameKey(item.ReportName)] = strings.TrimSpace(item.Description)
	}
	for _, def := range builtinReportDefinitions() {
		key := reportNameKey(def.Name)
		if _, ok := out[key]; !ok {
			out[key] = strings.TrimSpace(def.Description)
		}
	}
	return out
}

// localizeReportCatalogItem writes the English display texts of a ready report to the additional fields; it does not touch the identity fields.
func localizeReportCatalogItem(item GuardiumReportItem, builtinDesc map[string]string) reportCatalogItem {
	out := reportCatalogItem{GuardiumReportItem: item}
	if en, ok := reportCategoryEN[strings.TrimSpace(item.Category)]; ok {
		out.CategoryEN = en
	}
	key := reportNameKey(item.ReportName)
	text, ok := builtinReportENByKey[key]
	if !ok {
		if m := customReportDescRe.FindStringSubmatch(strings.TrimSpace(item.Description)); m != nil {
			out.DescriptionEN = "User-defined custom report (" + m[1] + " selected columns)."
		}
		return out
	}
	out.NameEN = text.Name
	if trDesc, known := builtinDesc[key]; known && trDesc == strings.TrimSpace(item.Description) {
		out.DescriptionEN = text.Description
	}
	return out
}

// builtinReportNameEN is the English name of a ready report; "" for a user report.
func builtinReportNameEN(name string) string {
	return builtinReportENByKey[reportNameKey(name)].Name
}

// addReportNamesEN adds name_en to the ready reports in the report list response (reports/list: {"reports":[{"report_name":...}]}). The MCP and
// chat tool list_reports gives this response to the model; in an English answer the model should not refer to the report by its Turkish identity (2.0.107). The identity
// (report_name) does not change: run_report expects it.
func addReportNamesEN(out map[string]any) map[string]any {
	list, _ := out["reports"].([]any)
	for _, it := range list {
		m, ok := it.(map[string]any)
		if !ok {
			continue
		}
		if name, _ := m["report_name"].(string); name != "" {
			if en := builtinReportNameEN(name); en != "" {
				m["name_en"] = en
			}
		}
	}
	return out
}
