// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"log"
	"reflect"
	"strings"
)

// Later fixes of the ready report templates (existing installations). Templates are added once and the user can change them; so a
// field is converted to the new default only if its stored value is the same as the OLD default (the user did not change it). Each fix runs once.
//
// 2.0.75:
//   - The default range of all ready reports is the last 7 days (before, it was a mix of 24 hours / 7 days / 30 days by report).
//   - Failed Login Attempts / Successful Logins / All Sessions: login_attempt instead of the SESSION_CONNECT filter (reports came out empty because the live
//     Guardium stream writes no session-open row; report_login_attempt.go). The error column in failed logins.
//   - All Activity (Summary): "In the selected period" instead of "Last 24 hours" in the description.

const templateFixKey2075 = "report_template_fixes_2_0_75"

// templateOldRanges2075: the default ranges up to 2.0.74 (only a stored range equal to these is changed).
var templateOldRanges2075 = map[string]string{
	"Tüm Aktivite (Özet)": "24h", "SQL Detayı": "24h", "Oturum ve Bağlantılar": "24h", "Nesne Erişimi": "7d", "Hatalar ve Başarısız İşlemler": "7d",
	"Başarısız Oturum Açma Denemeleri": "30d", "Giriş Hataları (LOGIN_FAILED)": "30d", "Başarılı Oturum Açmalar": "7d", "Tüm Oturumlar (Kaynak ve Süre)": "7d",
	"Ayrıcalıklı Kullanıcı Aktivitesi (DBA / Yönetici)": "7d", "SQL Aktivitesi (Tümü)": "24h", "Veri Okuma (SELECT)": "24h",
	"Veri Değişikliği (DML: INSERT / UPDATE / DELETE)": "7d", "Şema Değişiklikleri (DDL: CREATE / ALTER / DROP)": "30d",
	"Yetki Değişiklikleri (DCL: GRANT / REVOKE)": "30d", "Saklı Yordam ve Komut Çalıştırma (EXEC / CALL)": "7d", "Başarısız SQL Komutları": "7d",
	"Hassas Veri Erişimi (Örnek Desenle)": "7d", "Politika İhlalleri (Alarmlar)": "7d", "Alarm Özeti (Kural Bazında)": "30d",
	"Veritabanı ve Sistem Hataları (Exception)": "7d", "Hata Özeti (Hata Türü Bazında)": "30d", "Kullanıcı Aktivite Özeti": "30d", "Oturum Özeti": "7d",
	"Kullanıcı Zaman Çizelgesi (Kişi Bazlı Detay)": "24h", "Oturum Zaman Çizelgesi (Tek Oturum)": "30d", "Guardium Başarılı Girişleri": "7d",
	"Guardium Başarısız Girişleri": "30d", "Guardium Yönetici İşlemleri (CLI / API / Kural)": "7d", "Guardium Yapılandırma Değişiklikleri": "30d",
	"Guardium Kullanıcı Özeti": "30d",
}

// templateOldParams2075: the old filters and columns of the session reports.
var templateOldParams2075 = map[string][]GuardiumReportParamItem{
	"Başarısız Oturum Açma Denemeleri": {p("request_type", "=SESSION_CONNECT"), p("succeeded", "=FALSE")},
	"Başarılı Oturum Açmalar":          {p("request_type", "=SESSION_CONNECT"), p("succeeded", "=TRUE")},
	"Tüm Oturumlar (Kaynak ve Süre)":   {p("request_type", "=SESSION_CONNECT")},
}

var templateOldSessCols2075 = []string{"sql_timestamp", "db_user", "os_user", "client_ip", "client_hostname", "source_program", "server_ip", "db_name", "service_name", "session_start", "session_end", "succeeded", "session_id"}

const templateOldAllActivityDesc2075 = "Son 24 saatteki tüm veritabanı aktiviteleri: kim, nereden, hangi komutu, hangi nesneye çalıştırdı."

// fixTemplate2075: corrects the stored template (cur) according to the new default (def); whether it changed.
func fixTemplate2075(cur *ReportDefinition, def ReportDefinition) bool {
	changed := false
	if old, ok := templateOldRanges2075[def.Name]; ok && cur.TimeRange == old && def.TimeRange != old {
		cur.TimeRange, changed = def.TimeRange, true
	}
	if old, ok := templateOldParams2075[def.Name]; ok && reflect.DeepEqual(cur.SavedParams, old) {
		cur.SavedParams, changed = def.SavedParams, true
		if reflect.DeepEqual(cur.Columns, templateOldSessCols2075) && !reflect.DeepEqual(def.Columns, cur.Columns) {
			cur.Columns = def.Columns
		}
	}
	if def.Name == "Tüm Aktivite (Özet)" && cur.Description == templateOldAllActivityDesc2075 {
		cur.Description, changed = def.Description, true
	}
	return changed
}

// EnsureTemplateFixes applies the ready template fixes (above) once; returns the number of templates changed.
func (c *ReportCatalog) EnsureTemplateFixes(ctx context.Context) (int, error) {
	db, err := c.db()
	if err != nil {
		return 0, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if err := lockReportCatalog(ctx, tx); err != nil {
		return 0, err
	}
	var applied bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM report_catalog_migrations WHERE migration_key = $1)`, templateFixKey2075).Scan(&applied); err != nil {
		return 0, err
	}
	if applied {
		return 0, tx.Commit()
	}
	n := 0
	for _, def := range append(shippedStarterTemplates2138(), defaultAuditReportTemplates()...) {
		var raw []byte
		err := tx.QueryRowContext(ctx, `SELECT definition FROM report_definitions WHERE name_key = $1`, reportNameKey(def.Name)).Scan(&raw)
		if err != nil {
			continue // deleted or never added
		}
		var cur ReportDefinition
		if json.Unmarshal(raw, &cur) != nil || !fixTemplate2075(&cur, def) {
			continue
		}
		data, err := json.Marshal(cur)
		if err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE report_definitions SET definition = $1, updated_at = NOW() WHERE name_key = $2`, data, reportNameKey(def.Name)); err != nil {
			return 0, err
		}
		n++
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO report_catalog_migrations (migration_key) VALUES ($1) ON CONFLICT DO NOTHING`, templateFixKey2075); err != nil {
		return 0, err
	}
	return n, tx.Commit()
}

// 2.0.127: CloudWatch Logs sources have no server IP (the server is determined by name: instance id / RDS DB id). "Tüm Aktivite (Özet)" and
// "Oturum ve Bağlantılar" now also bring the Server Name (server_hostname) column. On existing installations only if the stored column list is the same as the OLD default
// (the user did not change it) it is converted to the new list.
const templateFixKey2127 = "report_template_fixes_2_0_128"

var templateOldServerCols2127 = map[string][]string{
	"Tüm Aktivite (Özet)":   {"time", "db_user", "client_ip", "db_name", "verb", "objects", "succeeded", "sql_query"},
	"Oturum ve Bağlantılar": {"time", "session_id", "db_user", "os_user", "client_ip", "client_hostname", "server_ip", "source_program", "db_name", "service_name"},
}

// normTimeCols2127: in saved lists the time column may stand as "time" or "sql_timestamp" (normalizeReportDefinition converts it to the latter).
func normTimeCols2127(cols []string) []string {
	out := make([]string, len(cols))
	for i, c := range cols {
		if c == "time" {
			c = "sql_timestamp"
		}
		out[i] = c
	}
	return out
}

func fixTemplate2127(cur *ReportDefinition, def ReportDefinition) bool {
	old, ok := templateOldServerCols2127[def.Name]
	if !ok || !reflect.DeepEqual(normTimeCols2127(cur.Columns), normTimeCols2127(old)) || reflect.DeepEqual(normTimeCols2127(def.Columns), normTimeCols2127(old)) {
		return false
	}
	cur.Columns = normTimeCols2127(def.Columns)
	return true
}

// EnsureTemplateFixes2127 applies the 2.0.127 fix above once; returns the number of templates changed.
func (c *ReportCatalog) EnsureTemplateFixes2127(ctx context.Context) (int, error) {
	db, err := c.db()
	if err != nil {
		return 0, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if err := lockReportCatalog(ctx, tx); err != nil {
		return 0, err
	}
	var applied bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM report_catalog_migrations WHERE migration_key = $1)`, templateFixKey2127).Scan(&applied); err != nil {
		return 0, err
	}
	if applied {
		return 0, tx.Commit()
	}
	n := 0
	for _, def := range shippedStarterTemplates2138() {
		var raw []byte
		if err := tx.QueryRowContext(ctx, `SELECT definition FROM report_definitions WHERE name_key = $1`, reportNameKey(def.Name)).Scan(&raw); err != nil {
			continue // deleted or never added
		}
		var cur ReportDefinition
		if json.Unmarshal(raw, &cur) != nil || !fixTemplate2127(&cur, def) {
			continue
		}
		data, err := json.Marshal(cur)
		if err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE report_definitions SET definition = $1, updated_at = NOW() WHERE name_key = $2`, data, reportNameKey(def.Name)); err != nil {
			return 0, err
		}
		n++
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO report_catalog_migrations (migration_key) VALUES ($1) ON CONFLICT DO NOTHING`, templateFixKey2127); err != nil {
		return 0, err
	}
	return n, tx.Commit()
}

// 2.0.139: the filters of the ready reports. The five starter templates differed only in their columns (their names and descriptions required filters); "Başarısız SQL
// Komutları" did not bring the error column. If the stored definition is COMPLETELY the same as the shipped OLD version (name, description, columns, sort, range, limit, filters;
// only the identity and the spelling of the time column are ignored) it is replaced with the new one. If the user changed any field the report is not touched; a deleted report
// is not added back. Scheduled deliveries and report alarms read the report's saved filters at run time (reportSavedSpec): those linked to an
// upgraded report now see fewer rows (intended); none is broken, no column or filter key was removed.
const templateFixKey2139 = "report_template_fixes_2_0_139_filters"

// templateUpgrades2139: report name to upgrade -> (shipped old definition, new definition).
func templateUpgrades2139() map[string][2]ReportDefinition {
	out := map[string][2]ReportDefinition{}
	old := map[string]ReportDefinition{}
	for _, d := range shippedStarterTemplates2138() {
		old[d.Name] = d
	}
	for _, d := range starterReportTemplates() {
		out[d.Name] = [2]ReportDefinition{old[d.Name], d}
	}
	for _, d := range defaultAuditReportTemplates() {
		if d.Name == "Başarısız SQL Komutları" {
			o := d
			o.Columns = shippedAuditSQLCols2138
			out[d.Name] = [2]ReportDefinition{o, d}
		}
	}
	return out
}

// canonReportDef: the form of the definition stripped of identity and spelling differences, for comparison.
func canonReportDef(d ReportDefinition) ReportDefinition {
	d.ID = ""
	d.Columns = normTimeCols2127(d.Columns)
	if len(d.Columns) == 0 {
		d.Columns = nil
	}
	if d.Sort.Column == "time" {
		d.Sort.Column = "sql_timestamp"
	}
	if len(d.SavedParams) == 0 {
		d.SavedParams = nil
	}
	if len(d.Aggregations) == 0 {
		d.Aggregations = nil
	}
	if len(d.GroupBy) == 0 {
		d.GroupBy = nil
	}
	d.Description = strings.TrimSpace(d.Description)
	return d
}

func sameReportDef(a, b ReportDefinition) bool {
	return reflect.DeepEqual(canonReportDef(a), canonReportDef(b))
}

// Template2139Result: the upgrade result; Upgraded the names of upgraded reports, Deliveries/Alerts the number of scheduled deliveries / report alarms linked by report name.
type Template2139Result struct {
	Upgraded   []string
	Deliveries map[string]int
	Alerts     map[string]int
}

// EnsureTemplateFixes2139 applies the upgrade above once. If a report was upgraded it drops the in-process report caches (list, result, count).
func (c *ReportCatalog) EnsureTemplateFixes2139(ctx context.Context) (Template2139Result, error) {
	res := Template2139Result{Deliveries: map[string]int{}, Alerts: map[string]int{}}
	db, err := c.db()
	if err != nil {
		return res, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return res, err
	}
	defer tx.Rollback()
	if err := lockReportCatalog(ctx, tx); err != nil {
		return res, err
	}
	var applied bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM report_catalog_migrations WHERE migration_key = $1)`, templateFixKey2139).Scan(&applied); err != nil {
		return res, err
	}
	if applied {
		return res, tx.Commit()
	}
	for name, pair := range templateUpgrades2139() {
		var raw []byte
		if err := tx.QueryRowContext(ctx, `SELECT definition FROM report_definitions WHERE name_key = $1`, reportNameKey(name)).Scan(&raw); err != nil {
			continue // deleted or never added
		}
		var cur ReportDefinition
		if json.Unmarshal(raw, &cur) != nil || !sameReportDef(cur, pair[0]) {
			continue // the user changed it (or another version): do not touch
		}
		next := pair[1]
		next.ID = cur.ID // the identity stays fixed (deliveries/links are tied by name)
		next, err = normalizeReportDefinition(next)
		if err != nil {
			return res, err
		}
		data, err := json.Marshal(next)
		if err != nil {
			return res, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE report_definitions SET definition = $1, updated_at = NOW() WHERE name_key = $2`, data, reportNameKey(name)); err != nil {
			return res, err
		}
		res.Upgraded = append(res.Upgraded, name)
	}
	for _, name := range res.Upgraded {
		var nd, na int
		_ = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM report_deliveries WHERE lower(report_name) = $1`, reportNameKey(name)).Scan(&nd)
		_ = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM report_alerts WHERE lower(report_name) = $1`, reportNameKey(name)).Scan(&na)
		if nd > 0 {
			res.Deliveries[name] = nd
		}
		if na > 0 {
			res.Alerts[name] = na
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO report_catalog_migrations (migration_key) VALUES ($1) ON CONFLICT DO NOTHING`, templateFixKey2139); err != nil {
		return res, err
	}
	if err := tx.Commit(); err != nil {
		return res, err
	}
	if len(res.Upgraded) > 0 {
		invalidateReportsCache()
		InvalidateReportExecCache() // the new filter produces a new count key; old exact counts/results are dropped anyway
		for n, k := range res.Deliveries {
			log.Printf("[reports] %q upgraded: %d scheduled deliveries now run with the new filter", n, k)
		}
		for n, k := range res.Alerts {
			log.Printf("[reports] %q upgraded: %d report alerts are now evaluated with the new filter", n, k)
		}
	}
	return res, nil
}
