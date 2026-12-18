// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

// Default report templates for audit (compliance). Added to the catalog on first installation (and once
// on existing installations); the user can delete/change them, they are not added back again.
//
// Basis (the evidence auditors typically ask for):
//   - PCI DSS v4.0 Requirement 10.2.1: 10.2.1.1 individual access to cardholder data, 10.2.1.2 administrator
//     actions, 10.2.1.3 access to audit logs, 10.2.1.4 invalid logical access attempts,
//     10.2.1.5 identity/privilege changes, 10.2.1.6 starting/stopping of the audit log,
//     10.2.1.7 creation/deletion of system-level objects; 10.4 review of logs.
//   - GDPR Art. 30 (records of processing), Art. 32 (security), Art. 33 (breach detection and notification within 72 hours):
//     who accessed personal data and when.
//   - HIPAA 164.312(b) audit controls and 164.308(a)(1)(ii)(D) regular review of records.
//   - SOX ITGC: access management and change management (data/schema/privilege changes).
//   - ISO/IEC 27001:2022 A.8.15 (logging), A.8.16 (monitoring).
const (
	// Names of the surviving (survivor) reports after the merge (2.0.140, report_dedupe.go).
	sessionsReportName = "Tüm Oturumlar (Kaynak ve Süre)"
	sqlAllReportName   = "SQL Aktivitesi (Tümü)"
	allActivityName    = "Tüm Aktivite (Özet)"
	userSummaryName    = "Kullanıcı Aktivite Özeti"

	catAuth      = "Denetim · Kimlik Doğrulama ve Erişim"
	catSQL       = "Denetim · SQL Aktivitesi"
	catAlert     = "Denetim · Alarm ve Hatalar"
	catSummary   = "Denetim · Özetler ve Kişi Bazlı Detay"
	catSelfAudit = "Guardium Self-Audit"

	sqlOnly = "~^(DB_SQL|DB_ACCESS)$"
	// failedSucceededRE: the states counted as failed (the Başarısız SQL Komutları report and the question-answer's "failed" filter are the same definition).
	failedSucceededRE = "^(FALSE|PARTIAL)$"
	privUsersRE       = `~(?i)(^|[\\/])(sys|system|sa|root|postgres|administrator|dba|admin|sysdba|oracle|mysql)$`
	sensitiveRE       = `~(?i)(card|kart|pan|ssn|tckn|iban|passw|sifre|salary|maas|patient|hasta|customer|musteri|personal|kisisel)`
	guardiumCfgRE     = `~(?i)(create_|delete_|update_|modify|remove_|install|import|restore|set_|grant|revoke|add product|delete all)`
)

const (
	// Sensitive data groups report (2.0.124): tied to the results of the sensitive data scan; the sensitive access evidence of the compliance report.
	sensitiveGroupsReportName = "Hassas Veri Erişimi (Hassas Veri Grupları)"
	sensitiveAllGroupKey      = "sens.all"
	// Old name "Hassas Veri Erişimi (Örnek Desenle)": an object-name-part guess; on a new installation it is added as an OLD SAMPLE, on existing ones it is renamed.
	legacySensitiveReportOld  = "Hassas Veri Erişimi (Örnek Desenle)"
	legacySensitiveReportName = "Hassas Veri Erişimi (Eski Örnek Desen)"
)

func p(k, v string) GuardiumReportParamItem { return GuardiumReportParamItem{Key: k, Value: v} }

func defaultAuditReportTemplates() []ReportDefinition {
	sqlCols := []string{"sql_timestamp", "db_user", "os_user", "client_ip", "source_program", "db_name", "verb", "objects", "succeeded", "event_count", "sql_query", "session_id"}
	// 2.0.140: "SQL Detayı" was merged into this report; affected rows, response time and error were added to its columns (sqlColsAll2139 is the old list).
	sqlAllCols := []string{"sql_timestamp", "db_user", "os_user", "client_ip", "source_program", "db_name", "verb", "objects", "succeeded", "error", "event_count", "records_affected", "response_time", "sql_query", "session_id"}
	// Failed SQL: the error text says the reason; this column did not exist up to 2.0.138 (shippedAuditSQLCols2138).
	failedSQLCols := []string{"sql_timestamp", "db_user", "os_user", "client_ip", "source_program", "db_name", "verb", "objects", "succeeded", "error", "event_count", "sql_query", "session_id"}
	sessCols := []string{"sql_timestamp", "db_user", "os_user", "client_ip", "client_hostname", "source_program", "server_ip", "db_name", "service_name", "session_start", "session_end", "succeeded", "session_id"}
	// In a failed login the error text says the reason (LOGIN_FAILED: TNS-12505, ORA-28001 ...); in the live Guardium stream the attempt is mostly recorded only with
	// this exception.
	sessFailedCols := []string{"sql_timestamp", "db_user", "client_ip", "client_hostname", "source_program", "server_ip", "db_name", "service_name", "succeeded", "error", "session_id"}
	timeline := []string{"sql_timestamp", "request_type", "session_id", "db_user", "client_ip", "verb", "objects", "succeeded", "rule_description", "error", "event_count", "sql_query"}
	desc := func(s string) string { return s }
	desc7 := ReportSort{Column: "sql_timestamp", Order: "DESC"}
	return []ReportDefinition{
		// --- Authentication and access ---
		{Name: "Başarısız Oturum Açma Denemeleri", Category: catAuth,
			Description: desc("Başarısız veritabanı girişleri. PCI DSS 10.2.1.4 (geçersiz mantıksal erişim) · HIPAA 164.312(b) · ISO 27001 A.8.15 · GDPR Md.32."),
			Columns:     sessFailedCols, Sort: desc7, TimeRange: "7d", Limit: 250,
			SavedParams: []GuardiumReportParamItem{p("login_attempt", "=failed")}},
		{Name: "Giriş Hataları (LOGIN_FAILED)", Category: catAuth,
			Description: desc("Guardium'un kaydettiği giriş hataları (LOGIN_FAILED / LOGIN_MISSED). PCI DSS 10.2.1.4 · ISO 27001 A.8.16."),
			Columns:     []string{"sql_timestamp", "rule_description", "db_user", "client_ip", "server_ip", "error", "sql_query"}, Sort: desc7, TimeRange: "7d", Limit: 250,
			SavedParams: []GuardiumReportParamItem{p("request_type", "=EXCEPTION"), p("rule_description", "~^LOGIN_")}},
		{Name: "Başarılı Oturum Açmalar", Category: catAuth,
			Description: desc("Başarılı veritabanı girişleri: kim, nereden, hangi programla, ne kadar süre bağlı kaldı. PCI DSS 10.2.1.1 · GDPR Md.30 · SOX erişim yönetimi."),
			Columns:     sessCols, Sort: desc7, TimeRange: "7d", Limit: 250,
			SavedParams: []GuardiumReportParamItem{p("login_attempt", "=success")}},
		{Name: sessionsReportName, Category: catAuth, Summary: sessionsSummaryKind,
			Description: desc("Oturum başına tek satır: açılış, kapanış, süre, kullanıcı, istemci, sunucu, veritabanı, uygulama ve sonuç (başarısız girişler ayrı satırdır; açık oturumlar \"açık\" ve koşan süreyle görünür). Bir oturumun ayrıntısı için Oturum ID filtresiyle Oturum Zaman Çizelgesi raporunu kullanın."),
			Columns:     []string{"session_id"}, Sort: desc7, TimeRange: "7d", Limit: 250},
		{Name: "Ayrıcalıklı Kullanıcı Aktivitesi (DBA / Yönetici)", Category: catAuth,
			Description: desc("SYS, SYSTEM, sa, root, postgres, administrator, dba, admin gibi ayrıcalıklı hesapların yürüttüğü SQL'ler. PCI DSS 10.2.1.2 · SOX ITGC · ISO 27001 A.8.2. Hesap listesini DB Kullanıcı filtresinden düzenleyin."),
			Columns:     sqlCols, Sort: desc7, TimeRange: "7d", Limit: 250,
			SavedParams: []GuardiumReportParamItem{p("request_type", sqlOnly), p("db_user", privUsersRE)}},

		// --- SQL aktivitesi ---
		{Name: sqlAllReportName, Category: catSQL,
			Description: desc("Tüm yürütülen SQL'ler ve toplu yürütmeler (Olay Sayısı kolonu: Full SQL kaydı olmayan yürütmeler tek satırda toplanır); etkilenen satır, yanıt süresi ve hata bilgisiyle. Yalnız SQL metni olan kayıtlar için SQL filtresine ~\\S yazın."),
			Columns:     sqlAllCols, Sort: desc7, TimeRange: "7d", Limit: 250,
			SavedParams: []GuardiumReportParamItem{p("request_type", sqlOnly)}},
		{Name: "Veri Okuma (SELECT)", Category: catSQL,
			Description: desc("SELECT / WITH / SHOW sorguları: kim hangi veriyi okudu. PCI DSS 10.2.1.1 (kart verisine erişim) · GDPR Md.30/32 (kişisel veriye erişim) · HIPAA 164.312(b)."),
			Columns:     sqlCols, Sort: desc7, TimeRange: "7d", Limit: 250,
			SavedParams: []GuardiumReportParamItem{p("request_type", sqlOnly), p("command_class", "=SELECT")}},
		{Name: "Veri Değişikliği (DML: INSERT / UPDATE / DELETE)", Category: catSQL,
			Description: desc("Veriyi değiştiren komutlar. SOX ITGC (değişiklik yönetimi) · PCI DSS 10.2.1.1 · GDPR Md.32 · HIPAA 164.312(b)."),
			Columns:     sqlCols, Sort: desc7, TimeRange: "7d", Limit: 250,
			SavedParams: []GuardiumReportParamItem{p("request_type", sqlOnly), p("command_class", "=DML")}},
		{Name: "Şema Değişiklikleri (DDL: CREATE / ALTER / DROP)", Category: catSQL,
			Description: desc("Nesne oluşturma, değiştirme, silme ve TRUNCATE. PCI DSS 10.2.1.7 (sistem düzeyi nesne oluşturma/silme) · SOX ITGC değişiklik yönetimi · ISO 27001 A.8.32."),
			Columns:     sqlCols, Sort: desc7, TimeRange: "7d", Limit: 250,
			SavedParams: []GuardiumReportParamItem{p("request_type", sqlOnly), p("command_class", "=DDL")}},
		{Name: "Yetki Değişiklikleri (DCL: GRANT / REVOKE)", Category: catSQL,
			Description: desc("Yetki verme/alma komutları. PCI DSS 10.2.1.5 (kimlik ve yetki değişiklikleri) · SOX ITGC erişim yönetimi · ISO 27001 A.8.2."),
			Columns:     sqlCols, Sort: desc7, TimeRange: "7d", Limit: 250,
			SavedParams: []GuardiumReportParamItem{p("request_type", sqlOnly), p("command_class", "=DCL")}},
		{Name: "Saklı Yordam ve Komut Çalıştırma (EXEC / CALL)", Category: catSQL,
			Description: desc("EXEC, EXECUTE, CALL ve sp_ yordamları: veritabanı içinde mantık çalıştıran komutlar."),
			Columns:     sqlCols, Sort: desc7, TimeRange: "7d", Limit: 250,
			SavedParams: []GuardiumReportParamItem{p("request_type", sqlOnly), p("command_class", "=EXEC")}},
		{Name: "Başarısız SQL Komutları", Category: catSQL,
			Description: desc("Hatayla biten (başarısız veya kısmen başarısız) SQL'ler. PCI DSS 10.2.1.4 · ISO 27001 A.8.16."),
			Columns:     failedSQLCols, Sort: desc7, TimeRange: "7d", Limit: 250,
			SavedParams: []GuardiumReportParamItem{p("request_type", sqlOnly), p("succeeded", "~"+failedSucceededRE)}},
		{Name: sensitiveGroupsReportName, Category: catSQL,
			Description: desc("SQL etkinliği, nesnesi hassas veri grubundaki (Güvence Merkezi → Gruplar: Hassas – Tüm hassas veriler, orta ve üstü) bir tabloya dokunan satırlar. Grup, hassas veri taramasının sonucuna göre çalışma anında çözülür; desen tahmini yoktur. PCI DSS 10.2.1.1 · GDPR Md.30 · HIPAA 164.312(b) · KVKK Md.12."),
			Columns:     sqlCols, Sort: desc7, TimeRange: "7d", Limit: 250,
			SavedParams: []GuardiumReportParamItem{p("request_type", sqlOnly), p("objects", "group:@"+sensitiveAllGroupKey)}},

		// --- Alarm ve hatalar ---
		{Name: "Politika İhlalleri (Alarmlar)", Category: catAlert,
			Description: desc("Guardium politika kurallarının ürettiği alarmlar: hangi kural, hangi politika, kim, hangi SQL. PCI DSS 10.4 (günlük inceleme) · GDPR Md.33 (ihlal tespiti) · HIPAA 164.308(a)(1)(ii)(D)."),
			Columns:     []string{"sql_timestamp", "policy_name", "rule_description", "rule_id", "severity", "verdict", "db_user", "client_ip", "db_name", "verb", "objects", "sql_query", "session_id"}, Sort: desc7, TimeRange: "7d", Limit: 250,
			SavedParams: []GuardiumReportParamItem{p("request_type", "=POLICY_VIOLATION")}},
		{Name: "Alarm Özeti (Kural Bazında)", Category: catAlert, Summary: "rule",
			Description: desc("Hangi kural kaç alarm üretti, kaç kullanıcı/oturum etkilendi."),
			Columns:     []string{"policy_name"}, Sort: ReportSort{Column: "sql_timestamp", Order: "DESC"}, TimeRange: "7d", Limit: 250},
		{Name: "Veritabanı ve Sistem Hataları (Exception)", Category: catAlert,
			Description: desc("SQL hataları, giriş hataları ve sistem istisnaları (SQL_ERROR, LOGIN_FAILED, GUARD_API_EXCEPTION…)."),
			Columns:     []string{"sql_timestamp", "rule_description", "db_user", "client_ip", "server_ip", "error", "sql_query", "event_count"}, Sort: desc7, TimeRange: "7d", Limit: 250,
			SavedParams: []GuardiumReportParamItem{p("request_type", "=EXCEPTION")}},
		{Name: "Hata Özeti (Hata Türü Bazında)", Category: catAlert, Summary: "exception",
			Description: desc("Hata türü başına kaç kez oluştu, kaç kullanıcı/IP etkilendi."),
			Columns:     []string{"rule_description"}, Sort: ReportSort{Column: "sql_timestamp", Order: "DESC"}, TimeRange: "7d", Limit: 250},

		// --- Summaries and per-person detail ---
		{Name: "Kullanıcı Aktivite Özeti", Category: catSummary, Summary: "user",
			Description: desc("Kullanıcı başına: kaç oturum, başarılı/başarısız giriş, kaç SQL (SELECT/DML/DDL/DCL), kaç hata ve alarm, ilk/son görülme. Denetçinin 'bu kişi ne yaptı' sorusunun ilk durağı."),
			Columns:     []string{"db_user"}, Sort: ReportSort{Column: "sql_timestamp", Order: "DESC"}, TimeRange: "7d", Limit: 250},
		{Name: "Oturum Özeti", Category: catSummary, Summary: "session",
			Description: desc("Oturum başına: kim, nereden, ne zaman bağlandı, kaç SQL çalıştırdı, kaç hata ve alarm üretti."),
			Columns:     []string{"session_id"}, Sort: ReportSort{Column: "sql_timestamp", Order: "DESC"}, TimeRange: "7d", Limit: 250},
		{Name: "Kullanıcı Zaman Çizelgesi (Kişi Bazlı Detay)", Category: catSummary,
			Description: desc("Bir kişinin tüm olayları zaman sırasıyla: bağlantı, SQL, hata, alarm. DB Kullanıcı filtresine kullanıcı adını yazın."),
			Columns:     timeline, Sort: ReportSort{Column: "sql_timestamp", Order: "ASC"}, TimeRange: "7d", Limit: 250},
		{Name: "Oturum Zaman Çizelgesi (Tek Oturum)", Category: catSummary,
			Description: desc("Bir oturumun tüm olayları zaman sırasıyla. Oturum ID filtresine ID'yi yazın; Oturum Özeti raporundan kopyalayabilirsiniz."),
			Columns:     timeline, Sort: ReportSort{Column: "sql_timestamp", Order: "ASC"}, TimeRange: "7d", Limit: 250},

		// --- Guardium self-audit ---
		{Name: "Guardium Başarılı Girişleri", Category: catSelfAudit,
			Description: desc("Guardium arayüzüne, CLI'ye ve API'ye başarılı girişler. PCI DSS 10.2.1.3 (denetim kayıtlarına erişim) · ISO 27001 A.8.15."),
			Columns:     []string{"sql_timestamp", "db_user", "client_ip", "server_hostname", "session_start", "session_end", "succeeded"}, Sort: desc7, TimeRange: "7d", Limit: 250,
			SavedParams: []GuardiumReportParamItem{p("request_type", "=GUARDIUM_LOGIN"), p("succeeded", "=TRUE")}},
		{Name: "Guardium Başarısız Girişleri", Category: catSelfAudit,
			Description: desc("Guardium'a başarısız giriş denemeleri. PCI DSS 10.2.1.3 / 10.2.1.4 · HIPAA 164.312(b)."),
			Columns:     []string{"sql_timestamp", "db_user", "client_ip", "server_hostname", "session_start", "succeeded"}, Sort: desc7, TimeRange: "7d", Limit: 250,
			SavedParams: []GuardiumReportParamItem{p("request_type", "=GUARDIUM_LOGIN"), p("succeeded", "=FALSE")}},
		{Name: "Guardium Yönetici İşlemleri (CLI / API / Kural)", Category: catSelfAudit,
			Description: desc("Guardium'da yapılan yönetici işlemleri: CLI komutları, API çağrıları, kural ve politika işlemleri. PCI DSS 10.2.1.2 · SOX ITGC."),
			Columns:     []string{"sql_timestamp", "db_user", "client_ip", "server_hostname", "object_type", "objects", "sql_query", "event_value_str"}, Sort: desc7, TimeRange: "7d", Limit: 250,
			SavedParams: []GuardiumReportParamItem{p("request_type", "=GUARDIUM_ACTIVITY")}},
		{Name: "Guardium Yapılandırma Değişiklikleri", Category: catSelfAudit,
			Description: desc("Oluşturma, silme, güncelleme, içe aktarma, geri yükleme gibi Guardium yapılandırma işlemleri (örnek desen). PCI DSS 10.2.1.5 / 10.2.1.6 · SOX ITGC değişiklik yönetimi."),
			Columns:     []string{"sql_timestamp", "db_user", "client_ip", "server_hostname", "object_type", "objects", "sql_query"}, Sort: desc7, TimeRange: "7d", Limit: 250,
			SavedParams: []GuardiumReportParamItem{p("request_type", "=GUARDIUM_ACTIVITY"), p("sql_query", guardiumCfgRE)}},
		{Name: "Guardium Kullanıcı Özeti", Category: catSelfAudit, Summary: "guardium_user",
			Description: desc("Guardium kullanıcısı başına giriş, başarısız giriş ve yönetici işlemi sayıları. PCI DSS 10.2.1.3."),
			Columns:     []string{"db_user"}, Sort: ReportSort{Column: "sql_timestamp", Order: "DESC"}, TimeRange: "7d", Limit: 250},
	}
}

// shippedAuditSQLCols2138: the columns of "Başarısız SQL Komutları" up to 2.0.138 (there was no error column). FROZEN; the 2.0.139 upgrade compares the stored definition
// (with these columns).
var shippedAuditSQLCols2138 = []string{"sql_timestamp", "db_user", "os_user", "client_ip", "source_program", "db_name", "verb", "objects", "succeeded", "event_count", "sql_query", "session_id"}

// reportsWithoutFilterByDesign: ready reports that are deliberately unfiltered (there is no "all events" marker in the report definition; this list is the marker, TestDefaultReportsHaveFilterOrMarker
// checks it). Summary reports are already grouped; timelines expect a DB User / Session ID filter from the user; "Tüm Aktivite" is the target of the dashboards' and
// the ticket evidence's "all events" links.
var reportsWithoutFilterByDesign = map[string]string{
	"Tüm Aktivite (Özet)": "all events (session + SQL); dashboards and ticket evidence link here",
	sessionsReportName:    "summary kind 'sessions': one row per session, the report defines its own scope (report_sessions.go)",
	"Guardium Client IP Metrics (İstemci IP Dağılımı)": "legacy aggregated report", "Guardium SQL Verb Breakdown (Komut Türü Dağılımı)": "legacy aggregated report",
	"Alarm Özeti (Kural Bazında)": "summary report", "Hata Özeti (Hata Türü Bazında)": "summary report", "Kullanıcı Aktivite Özeti": "summary report",
	"Oturum Özeti": "summary report", "Guardium Kullanıcı Özeti": "summary report",
	"Kullanıcı Zaman Çizelgesi (Kişi Bazlı Detay)": "timeline: the user types the DB User filter",
	"Oturum Zaman Çizelgesi (Tek Oturum)":          "timeline: the user types the Session ID filter",
}
