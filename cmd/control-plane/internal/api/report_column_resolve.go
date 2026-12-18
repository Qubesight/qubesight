// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import "strings"

// Converts the column names sent by the report builder (the TR/EN labels and keys shown in the UI) to a single stored key.
// Old behaviour (it was in main too): sanitizeReportColumnKey knew only a handful of aliases and the underscore form; when a label such as "Database Name"
// was not in the label-to-key table the raw lowercase label ("database name") was stored and the column was silently dropped when the report ran.
// The label -> key table is generated from the UI's KEY_TO_LABEL_MAP, REPORT_CATEGORIES and reportsUi.inline.col.* dictionaries;
// the server's own labels (qubesightColumnLabels) are added at startup.
var reportColumnLabelKeys = func() map[string]string {
	m := make(map[string]string, 256)
	for k, l := range qubesightColumnLabels {
		m[strings.ToLower(l)] = k
	}
	for l, k := range reportColumnUILabels {
		m[strings.ToLower(l)] = k
	}
	return m
}()

var reportColumnUILabels = map[string]string{
	"[qs] additional info":             "additional_info",
	"[qs] affected columns":            "affected_columns",
	"[qs] affected tables":             "affected_tables",
	"[qs] alınma zamanı (received at)": "received_at",
	"[qs] etkilenen kolonlar":          "affected_columns",
	"[qs] etkilenen tablolar":          "affected_tables",
	"[qs] kaynak (source)":             "source",
	"[qs] log id":                      "log_id",
	"[qs] log id (uuid)":               "log_id",
	"[qs] log source":                  "log_source",
	"[qs] masked sql":                  "sql_no_value",
	"[qs] maskelenmiş sql":             "sql_no_value",
	"[qs] product":                     "product",
	"[qs] query category":              "query_category",
	"[qs] raw payload":                 "raw_payload",
	"[qs] received at":                 "received_at",
	"[qs] record signature (sha-256)":  "signature_hash",
	"[qs] risk score":                  "risk_score",
	"[qs] risk skoru":                  "risk_score",
	"[qs] session start (ms)":          "session_start_mills",
	"[qs] signature hash":              "signature_hash",
	"[qs] sorgu kategorisi":            "query_category",
	"[qs] source":                      "source",
	"[qs] source (archive)":            "source",
	"[qs] sql hash":                    "sql_hash",
	"[qs] time mills":                  "time_mills",
	"[qs] vendor":                      "vendor",
	"[qs] version":                     "version",
	"access id":                        "access_id",
	"access rule description":          "rule_description",
	"aktif db kullanıcısı":             "current_db_user",
	"analiz edilen istemci ip":         "analyzed_client_ip",
	"analyzed client ip":               "analyzed_client_ip",
	"application event type":           "app_event_type",
	"application user":                 "app_user_name",
	"authorization code":               "authorization_code",
	"ağ protokolü":                     "network_protocol",
	"başarılı mı?":                     "succeeded",
	"bind değişkenleri":                "bind_var_val",
	"bind variables":                   "bind_var_val",
	"bind variables values":            "bind_var_val",
	"category":                         "category",
	"cics kullanıcısı":                 "cics_user",
	"cics user":                        "cics_user",
	"classification":                   "classification",
	"client accounting":                "client_acctng",
	"client application name":          "client_applname",
	"client host name":                 "client_hostname",
	"client hostname":                  "client_hostname",
	"client ip":                        "client_ip",
	"client mac address":               "client_mac",
	"client port":                      "client_port",
	"client program":                   "source_program",
	"client workstation":               "client_wrkstn",
	"collector id":                     "collector_id",
	"collector ip":                     "sender_ip",
	"command class":                    "command_class",
	"compressed uid chain":             "compressed_uid_chain",
	"construct id":                     "construct_id",
	"current db user":                  "current_db_user",
	"database name":                    "db_name",
	"database protocol":                "db_protocol",
	"database protocol version":        "db_protocol_version",
	"database type":                    "server_type",
	"db kullanıcısı (db user)":         "db_user",
	"db protocol":                      "db_protocol",
	"db protocol version":              "db_protocol_version",
	"db user":                          "db_user",
	"db user name":                     "db_user",
	"dönen veri adedi":                 "returned_data_count",
	"end user":                         "end_user",
	"error message":                    "error",
	"etkilenen satır":                  "records_affected",
	"event count":                      "event_count",
	"event date":                       "event_date",
	"event numeric value":              "event_value_num",
	"event text value":                 "event_value_str",
	"full sql":                         "sql_query",
	"full sql query":                   "sql_query",
	"full sql sorgusu":                 "sql_query",
	"guardium gid":                     "guardium_gid",
	"guardium gid (kaynak ünite)":      "guardium_gid",
	"guardium gid (source unit)":       "guardium_gid",
	"güvenlik kategorisi":              "category",
	"güvenlik kuralı":                  "rule_description",
	"hata mesajı":                      "error",
	"ims partition area":               "ims_part_area",
	"ihlal kimliği (violation id)":     "violation_id",
	"istek tipi":                       "request_type",
	"istemci hostname":                 "client_hostname",
	"istemci ip (client ip)":           "client_ip",
	"istemci mac adresi":               "client_mac",
	"istemci port":                     "client_port",
	"istemci uygulama":                 "source_program",
	"karar (verdict)":                  "verdict",
	"komut sınıfı":                     "command_class",
	"kural kimliği (rule id)":          "rule_id",
	"network protocol":                 "network_protocol",
	"object":                           "objects",
	"object (tablo adı)":               "objects",
	"object name":                      "objects",
	"object type":                      "object_type",
	"object type (nesne tipi)":         "object_type",
	"olay metin değeri":                "event_value_str",
	"olay sayısal değeri":              "event_value_num",
	"olay sayısı (event count)":        "event_count",
	"olay tarihi":                      "event_date",
	"original time zone":               "original_timezone",
	"orijinal saat dilimi":             "original_timezone",
	"os kullanıcısı":                   "os_user",
	"os user":                          "os_user",
	"oturum başlangıcı":                "session_start",
	"oturum bitişi":                    "session_end",
	"oturum yok sayıldı":               "session_ignored",
	"policy name":                      "policy_name",
	"politika adı":                     "policy_name",
	"process id (pid)":                 "process_id",
	"program adı":                      "program",
	"program name":                     "program",
	"records affected":                 "records_affected",
	"request type":                     "request_type",
	"response length (bytes)":          "response_length",
	"response time (ms)":               "response_time",
	"returned data count":              "returned_data_count",
	"rule id":                          "rule_id",
	"security category":                "category",
	"security rule":                    "rule_description",
	"server host name":                 "server_hostname",
	"server hostname":                  "server_hostname",
	"server ip":                        "server_ip",
	"server port":                      "server_port",
	"server type":                      "server_type",
	"service name":                     "service_name",
	"service name (sid)":               "service_name",
	"servis adı (sid)":                 "service_name",
	"session end":                      "session_end",
	"session id":                       "session_id",
	"session ignored":                  "session_ignored",
	"session start":                    "session_start",
	"severity":                         "severity",
	"son kullanıcı (end user)":         "end_user",
	"source program":                   "source_program",
	"sql timestamp":                    "sql_timestamp",
	"sql verb":                         "verb",
	"sql verb (komut)":                 "verb",
	"subject tag":                      "subject_tag",
	"succeeded":                        "succeeded",
	"sunucu hostname":                  "server_hostname",
	"sunucu ip (server ip)":            "server_ip",
	"sunucu port":                      "server_port",
	"sıkıştırılmış uid chain":          "compressed_uid_chain",
	"sınıflandırma":                    "classification",
	"time (local)":                     "time",
	"timestamp":                        "time",
	"toplayıcı ip":                     "sender_ip",
	"uid chain":                        "uid_chain",
	"unit of work":                     "unit_of_work",
	"unit of work (uow)":               "unit_of_work",
	"uygulama kullanıcısı":             "app_user_name",
	"uygulama olay tipi":               "app_event_type",
	"verdict":                          "verdict",
	"veritabanı adı":                   "db_name",
	"veritabanı protokol sürümü":       "db_protocol_version",
	"veritabanı protokolü":             "db_protocol",
	"veritabanı tipi":                  "server_type",
	"violation id":                     "violation_id",
	"yanıt süresi (ms)":                "response_time",
	"yanıt uzunluğu (bayt)":            "response_length",
	"yetkilendirme kodu":               "authorization_code",
	"önem derecesi":                    "severity",
}

// resolveReportColumnKey converts a column name (key or label, in either language) to the stored column key. An unrecognised name
// stays in the form sanitizeReportColumnKey gives it.
func resolveReportColumnKey(col string) string {
	s := sanitizeReportColumnKey(col)
	if s == "" {
		return ""
	}
	if _, ok := qubesightColumnLabels[s]; ok {
		return s
	}
	clean := strings.TrimSpace(col)
	low := strings.ToLower(clean)
	for _, cand := range []string{low, strings.Join(strings.Fields(low), " "), strings.Join(strings.Fields(strings.NewReplacer("_", " ", "-", " ").Replace(low)), " ")} {
		if k, ok := reportColumnLabelKeys[cand]; ok {
			return sanitizeReportColumnKey(k)
		}
	}
	return s
}

// healReportColumnKeys: when reading, converts columns stored as labels ("database name") in old records to the key; the record is fixed at the next save.
func healReportColumnKeys(def *ReportDefinition) {
	for i, c := range def.Columns {
		// Only names that would be dropped at run time (that the server does not recognise) are repaired; valid records (e.g. "time") stay as they are.
		if _, ok := qubesightColumnLabels[sanitizeReportColumnKey(c)]; ok {
			continue
		}
		if k := resolveReportColumnKey(c); k != "" {
			if _, ok := qubesightColumnLabels[k]; ok {
				def.Columns[i] = k
			}
		}
	}
}
