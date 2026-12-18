// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import "testing"

// reportBuilderColumnFixtures: every column the report builder offers (key + the TR and EN labels in the UI; ui/src REPORT_CATEGORIES,
// KEY_TO_LABEL_MAP, reportsUi.inline.col.*). Keys the server does not know are wantKnown=false (the server drops them when running).
var reportBuilderColumnFixtures = []struct {
	key    string
	labels []string
}{
	{"access_id", []string{"Access ID"}},
	{"additional_info", []string{"[QS] Additional Info"}},
	{"affected_columns", []string{"[QS] Affected Columns", "[QS] Etkilenen Kolonlar"}},
	{"affected_tables", []string{"[QS] Affected Tables", "[QS] Etkilenen Tablolar"}},
	{"analyzed_client_ip", []string{"Analiz Edilen İstemci IP", "Analyzed Client IP"}},
	{"app_event_type", []string{"Application Event Type", "Uygulama Olay Tipi"}},
	{"app_user_name", []string{"Application User", "Uygulama Kullanıcısı"}},
	{"authorization_code", []string{"Authorization Code", "Yetkilendirme Kodu"}},
	{"bind_var_val", []string{"Bind Değişkenleri", "Bind Variables", "Bind Variables Values"}},
	{"category", []string{"Category", "Güvenlik Kategorisi", "Security Category"}},
	{"cics_user", []string{"CICS Kullanıcısı", "CICS User"}},
	{"classification", []string{"Classification", "Sınıflandırma"}},
	{"client_acctng", []string{"Client Accounting"}},
	{"client_applname", []string{"Client Application Name"}},
	{"client_hostname", []string{"Client Host Name", "Client Hostname", "İstemci Hostname"}},
	{"client_ip", []string{"Client IP", "İstemci IP (Client IP)"}},
	{"client_mac", []string{"Client MAC Address", "İstemci MAC Adresi"}},
	{"client_port", []string{"Client Port", "İstemci Port"}},
	{"client_wrkstn", []string{"Client Workstation"}},
	{"collector_id", []string{"Collector ID"}},
	{"command_class", []string{"Command Class", "Komut Sınıfı"}},
	{"compressed_uid_chain", []string{"Compressed UID Chain", "Sıkıştırılmış UID Chain"}},
	{"construct_id", []string{"Construct ID"}},
	{"current_db_user", []string{"Aktif DB Kullanıcısı", "Current DB User"}},
	{"db_name", []string{"Database Name", "Veritabanı Adı"}},
	{"db_protocol", []string{"DB Protocol", "Database Protocol", "Veritabanı Protokolü"}},
	{"db_protocol_version", []string{"DB Protocol Version", "Database Protocol Version", "Veritabanı Protokol Sürümü"}},
	{"db_user", []string{"DB Kullanıcısı (DB User)", "DB User Name", "DB user"}},
	{"end_user", []string{"End User", "Son Kullanıcı (End User)"}},
	{"error", []string{"Error Message", "Hata Mesajı"}},
	{"event_count", []string{"Event Count", "Olay Sayısı (Event Count)"}},
	{"event_date", []string{"Event Date", "Olay Tarihi"}},
	{"event_value_num", []string{"Event Numeric Value", "Olay Sayısal Değeri"}},
	{"event_value_str", []string{"Event Text Value", "Olay Metin Değeri"}},
	{"guardium_gid", []string{"Guardium GID", "Guardium GID (Kaynak Ünite)", "Guardium GID (Source Unit)"}},
	{"ims_part_area", []string{"IMS Partition Area"}},
	{"log_id", []string{"[QS] Log ID", "[QS] Log ID (UUID)"}},
	{"log_source", []string{"[QS] Log Source"}},
	{"network_protocol", []string{"Ağ Protokolü", "Network Protocol"}},
	{"object_type", []string{"Object Type", "Object Type (Nesne Tipi)"}},
	{"objects", []string{"Object", "Object (Tablo Adı)", "Object Name"}},
	{"original_timezone", []string{"Original Time Zone", "Orijinal Saat Dilimi"}},
	{"os_user", []string{"OS Kullanıcısı", "OS User"}},
	{"policy_name", []string{"Policy Name", "Politika Adı"}},
	{"process_id", []string{"Process ID (PID)"}},
	{"product", []string{"[QS] Product"}},
	{"program", []string{"Program Adı", "Program Name"}},
	{"query_category", []string{"[QS] Query Category", "[QS] Sorgu Kategorisi"}},
	{"raw_payload", []string{"[QS] Raw Payload"}},
	{"received_at", []string{"[QS] Alınma Zamanı (Received At)", "[QS] Received At"}},
	{"records_affected", []string{"Etkilenen Satır", "Records Affected"}},
	{"request_type", []string{"Request Type", "İstek Tipi"}},
	{"response_length", []string{"Response Length (Bytes)", "Yanıt Uzunluğu (Bayt)"}},
	{"response_time", []string{"Response Time (ms)", "Yanıt Süresi (ms)"}},
	{"returned_data_count", []string{"Dönen Veri Adedi", "Returned Data Count"}},
	{"risk_score", []string{"[QS] Risk Score", "[QS] Risk Skoru"}},
	{"rule_description", []string{"Access Rule Description", "Güvenlik Kuralı", "Security Rule"}},
	{"rule_id", []string{"Kural Kimliği (Rule ID)", "Rule ID"}},
	{"sender_ip", []string{"Collector IP", "Toplayıcı IP"}},
	{"server_hostname", []string{"Server Host Name", "Server Hostname", "Sunucu Hostname"}},
	{"server_ip", []string{"Server IP", "Sunucu IP (Server IP)"}},
	{"server_port", []string{"Server Port", "Sunucu Port"}},
	{"server_type", []string{"Database Type", "Server Type", "Veritabanı Tipi"}},
	{"service_name", []string{"Service Name", "Service Name (SID)", "Servis Adı (SID)"}},
	{"session_end", []string{"Oturum Bitişi", "Session End"}},
	{"session_id", []string{"Session ID"}},
	{"session_ignored", []string{"Oturum Yok Sayıldı", "Session Ignored"}},
	{"session_start", []string{"Oturum Başlangıcı", "Session Start"}},
	{"session_start_mills", []string{"[QS] Session Start (ms)"}},
	{"severity", []string{"Severity", "Önem Derecesi"}},
	{"signature_hash", []string{"[QS] Record Signature (SHA-256)", "[QS] Signature Hash"}},
	{"source", []string{"[QS] Kaynak (Source)", "[QS] Source", "[QS] Source (Archive)"}},
	{"source_program", []string{"Client Program", "Source Program", "İstemci Uygulama"}},
	{"sql_hash", []string{"[QS] SQL Hash"}},
	{"sql_no_value", []string{"[QS] Masked SQL", "[QS] Maskelenmiş SQL"}},
	{"sql_query", []string{"Full SQL Query", "Full SQL Sorgusu", "Full Sql"}},
	{"sql_timestamp", []string{"SQL Timestamp"}},
	{"subject_tag", []string{"Subject Tag"}},
	{"succeeded", []string{"Başarılı mı?", "Succeeded"}},
	{"time", []string{"Time (local)", "Timestamp"}},
	{"time_mills", []string{"[QS] Time Mills"}},
	{"uid_chain", []string{"UID Chain", "Uid Chain"}},
	{"unit_of_work", []string{"Unit of Work", "Unit of Work (UOW)"}},
	{"vendor", []string{"[QS] Vendor"}},
	{"verb", []string{"SQL Verb", "SQL Verb (Komut)", "SQL verb"}},
	{"verdict", []string{"Karar (Verdict)", "Verdict"}},
	{"version", []string{"[QS] Version"}},
	{"violation_id", []string{"Violation ID", "İhlal Kimliği (Violation ID)"}},
}

func TestReportColumnKeyRoundTripAllBuilderColumns(t *testing.T) {
	for _, f := range reportBuilderColumnFixtures {
		// A key the server knows must resolve to itself, an unknown key (one that is only a result header) at least to its own key or to a known alias.
		want := f.key
		if k := sanitizeReportColumnKey(f.key); k != f.key {
			want = k // time -> sql_timestamp, time_mills -> sql_timestamp
		}
		inputs := append([]string{f.key}, f.labels...)
		for _, in := range inputs {
			for _, variant := range []string{in, "  " + in + " "} {
				def, err := normalizeReportDefinition(ReportDefinition{Name: "x", Columns: []string{variant}})
				if err != nil {
					t.Fatal(err)
				}
				if got := def.Columns[0]; got != want {
					t.Errorf("kayıt: %q -> %q, beklenen %q (anahtar %s)", variant, got, want, f.key)
				}
				// save -> load -> run: the second pass must give the same key (idempotent) and the server must recognise it when running.
				if again := resolveReportColumnKey(def.Columns[0]); again != want {
					t.Errorf("ikinci geçiş: %q -> %q, beklenen %q", def.Columns[0], again, want)
				}
			}
		}
		if _, known := qubesightColumnLabels[want]; !known {
			t.Logf("bilgi: %s sunucuda çalıştırılabilir kolon değil (sonuç başlığı olarak arayüzde var)", f.key)
		}
	}
}

// Keys that exist in the UI but that the server does not run are only result headers (not offered in the selector); no other column may be outside this list.
func TestReportBuilderColumnsExecutableOrKnownUIOnly(t *testing.T) {
	uiOnly := map[string]bool{"additional_info": true, "log_id": true, "log_source": true, "product": true, "program": true, "query_category": true,
		"raw_payload": true, "risk_score": true, "session_start_mills": true, "signature_hash": true, "sql_hash": true, "sql_no_value": true, "vendor": true, "version": true,
		"time": true, "time_mills": true}
	for _, f := range reportBuilderColumnFixtures {
		s := sanitizeReportColumnKey(f.key)
		if _, ok := qubesightColumnLabels[s]; !ok && !uiOnly[f.key] {
			t.Errorf("arayüz kolonu %s sunucuda çalıştırılamıyor ve bilinen yalnız-arayüz listesinde değil", f.key)
		}
	}
}

func TestReportColumnKeyDatabaseName(t *testing.T) {
	for _, in := range []string{"Database Name", "database name", "database_name", "Veritabanı Adı", "db_name", "DB_NAME"} {
		if got := resolveReportColumnKey(in); got != "db_name" {
			t.Errorf("%q -> %q, beklenen db_name", in, got)
		}
	}
	if got := resolveReportColumnKey("Totally Unknown"); got != "totally unknown" {
		t.Errorf("bilinmeyen ad değişti: %q", got)
	}
}

func TestHealReportColumnKeys(t *testing.T) {
	def := ReportDefinition{Columns: []string{"database name", "time", "db_user", "Veritabanı Adı", "unknown thing"}}
	healReportColumnKeys(&def)
	want := []string{"db_name", "time", "db_user", "db_name", "unknown thing"}
	for i := range want {
		if def.Columns[i] != want[i] {
			t.Errorf("%d: %q, beklenen %q", i, def.Columns[i], want[i])
		}
	}
}
