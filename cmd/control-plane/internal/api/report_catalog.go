// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ReportCatalog is the PostgreSQL source of truth for editable report
// definitions and deleted-name markers. The legacy file is read once during
// migration and is never written by runtime report operations.
type ReportCatalog struct {
	provider   DBProvider
	legacyPath string
}

func NewReportCatalog(provider DBProvider, legacyPath string) *ReportCatalog {
	return &ReportCatalog{provider: provider, legacyPath: legacyPath}
}

func (c *ReportCatalog) db() (*sql.DB, error) {
	if c == nil || c.provider == nil || c.provider.DB() == nil {
		return nil, errors.New("PostgreSQL rapor kataloğu kullanılamıyor")
	}
	return c.provider.DB(), nil
}

func reportNameKey(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}

func normalizeReportDefinition(def ReportDefinition) (ReportDefinition, error) {
	def.Name = strings.TrimSpace(def.Name)
	if def.Name == "" {
		return def, errors.New("rapor adı boş olamaz")
	}
	if strings.TrimSpace(def.ID) == "" {
		hash := sha256.Sum256([]byte(reportNameKey(def.Name)))
		def.ID = "report_" + hex.EncodeToString(hash[:12])
	}
	for i, col := range def.Columns {
		def.Columns[i] = resolveReportColumnKey(col)
	}
	return def, nil
}

func lockReportCatalog(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO report_catalog_migrations (migration_key)
		VALUES ('catalog_lock') ON CONFLICT DO NOTHING`); err != nil {
		return err
	}
	var key string
	return tx.QueryRowContext(ctx, `SELECT migration_key FROM report_catalog_migrations
		WHERE migration_key = 'catalog_lock' FOR UPDATE`).Scan(&key)
}

func insertReportDefinition(ctx context.Context, tx *sql.Tx, def ReportDefinition, order int) error {
	data, err := json.Marshal(def)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO report_definitions
		(report_id, name, name_key, definition, display_order, updated_at)
		VALUES ($1, $2, $3, $4, $5, NOW())`, def.ID, def.Name, reportNameKey(def.Name), data, order)
	return err
}

// ImportLegacy performs an idempotent, transactional import. A missing legacy
// file gets the original built-in defaults. Once the marker commits, future
// startups never read legacy files or restore deleted reports from them.
func (c *ReportCatalog) ImportLegacy(ctx context.Context) error {
	db, err := c.db()
	if err != nil {
		return err
	}
	var alreadyImported bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM report_catalog_migrations
		WHERE migration_key = 'legacy_reports_v1')`).Scan(&alreadyImported); err != nil {
		return err
	}
	if alreadyImported {
		return nil
	}
	var reports []ReportDefinition
	var deleted []string
	data, err := os.ReadFile(c.legacyPath)
	switch {
	case err == nil:
		if len(strings.TrimSpace(string(data))) > 0 {
			if err := json.Unmarshal(data, &reports); err != nil {
				return fmt.Errorf("eski rapor tanımları okunamadı: %w", err)
			}
		}
	case os.IsNotExist(err):
		reports = getDefaultReports()
	default:
		return fmt.Errorf("eski rapor dosyası okunamadı: %w", err)
	}
	deletedPath := filepath.Join(filepath.Dir(c.legacyPath), "deleted_reports.json")
	if data, err := os.ReadFile(deletedPath); err == nil {
		if len(strings.TrimSpace(string(data))) > 0 {
			if err := json.Unmarshal(data, &deleted); err != nil {
				return fmt.Errorf("eski silinmiş rapor işaretleri okunamadı: %w", err)
			}
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("eski silinmiş rapor dosyası okunamadı: %w", err)
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := lockReportCatalog(ctx, tx); err != nil {
		return err
	}
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM report_catalog_migrations
		WHERE migration_key = 'legacy_reports_v1')`).Scan(&alreadyImported); err != nil {
		return err
	}
	if alreadyImported {
		return tx.Commit()
	}
	deletedSet := make(map[string]bool, len(deleted))
	for _, name := range deleted {
		key := reportNameKey(name)
		if key == "" {
			continue
		}
		deletedSet[key] = true
		if _, err := tx.ExecContext(ctx, `INSERT INTO report_deleted_names (name_key)
			VALUES ($1) ON CONFLICT DO NOTHING`, key); err != nil {
			return err
		}
	}
	for i, report := range reports {
		def, err := normalizeReportDefinition(report)
		if err != nil {
			return fmt.Errorf("eski rapor %d: %w", i, err)
		}
		if deletedSet[reportNameKey(def.Name)] {
			continue
		}
		data, err := json.Marshal(def)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO report_definitions
			(report_id, name, name_key, definition, display_order)
			VALUES ($1, $2, $3, $4, $5) ON CONFLICT DO NOTHING`,
			def.ID, def.Name, reportNameKey(def.Name), data, i); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO report_catalog_migrations (migration_key)
		VALUES ('legacy_reports_v1')`); err != nil {
		return err
	}
	return tx.Commit()
}

func (c *ReportCatalog) List(ctx context.Context) ([]ReportDefinition, error) {
	db, err := c.db()
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `SELECT definition FROM report_definitions ORDER BY display_order, name_key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	reports := make([]ReportDefinition, 0)
	for rows.Next() {
		var data []byte
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		var def ReportDefinition
		if err := json.Unmarshal(data, &def); err != nil {
			return nil, err
		}
		healReportColumnKeys(&def)
		reports = append(reports, def)
	}
	return reports, rows.Err()
}

func (c *ReportCatalog) Find(ctx context.Context, name string) (*ReportDefinition, error) {
	// A report alarm works with its own snapshot: even if the report is edited or deleted the alarm uses the definition at the time "Alarm it" was pressed (report_alert.go).
	if def, ok := reportDefOverrideFrom(ctx, name); ok {
		return def, nil
	}
	db, err := c.db()
	if err != nil {
		return nil, err
	}
	var data []byte
	err = db.QueryRowContext(ctx, `SELECT definition FROM report_definitions WHERE name_key = $1`, reportNameKey(name)).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		// 2.0.140: the old name of a removed (merged into a survivor) report finds the surviving report (or the customer's copy).
		if target, ok := c.ResolveAlias(ctx, name); ok && reportNameKey(target) != reportNameKey(name) {
			return c.Find(ctx, target)
		}
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var def ReportDefinition
	if err := json.Unmarshal(data, &def); err != nil {
		return nil, err
	}
	healReportColumnKeys(&def)
	return &def, nil
}

func (c *ReportCatalog) Deleted(ctx context.Context) (map[string]bool, error) {
	db, err := c.db()
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `SELECT name_key FROM report_deleted_names`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	deleted := make(map[string]bool)
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		deleted[name] = true
	}
	return deleted, rows.Err()
}

// Replace preserves the existing full-list POST contract in one transaction.
func (c *ReportCatalog) Replace(ctx context.Context, reports []ReportDefinition) error {
	db, err := c.db()
	if err != nil {
		return err
	}
	normalized := make([]ReportDefinition, 0, len(reports))
	seenIDs := map[string]bool{}
	seenNames := map[string]bool{}
	for _, report := range reports {
		def, err := normalizeReportDefinition(report)
		if err != nil {
			return err
		}
		key := reportNameKey(def.Name)
		if seenIDs[def.ID] || seenNames[key] {
			return fmt.Errorf("yinelenen rapor adı veya kimliği: %s", def.Name)
		}
		seenIDs[def.ID], seenNames[key] = true, true
		normalized = append(normalized, def)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := lockReportCatalog(ctx, tx); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM report_definitions`); err != nil {
		return err
	}
	for i, def := range normalized {
		if err := insertReportDefinition(ctx, tx, def, i); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM report_deleted_names WHERE name_key = $1`, reportNameKey(def.Name)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (c *ReportCatalog) Delete(ctx context.Context, name, id string) (string, error) {
	db, err := c.db()
	if err != nil {
		return "", err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	if err := lockReportCatalog(ctx, tx); err != nil {
		return "", err
	}
	targetName := strings.TrimSpace(name)
	var storedName, storedID string
	err = tx.QueryRowContext(ctx, `SELECT name, report_id FROM report_definitions
		WHERE ($1 <> '' AND name_key = $1) OR ($2 <> '' AND report_id = $2)
		LIMIT 1`, reportNameKey(name), strings.TrimSpace(id)).Scan(&storedName, &storedID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if err == nil {
		targetName = storedName
		if _, err := tx.ExecContext(ctx, `DELETE FROM report_definitions WHERE report_id = $1`, storedID); err != nil {
			return "", err
		}
	}
	if targetName != "" {
		if _, err := tx.ExecContext(ctx, `INSERT INTO report_deleted_names (name_key)
			VALUES ($1) ON CONFLICT (name_key) DO UPDATE SET deleted_at = NOW()`, reportNameKey(targetName)); err != nil {
			return "", err
		}
	}
	return targetName, tx.Commit()
}

// builtinReportDefinitions: the product's ready templates that have a definition row (old defaults, starter and audit templates). Ready templates
// belong to the user (editable, deletable); a deleted name is written to report_deleted_names and is not added again on its own.
func builtinReportDefinitions() []ReportDefinition {
	out := append([]ReportDefinition{}, getDefaultReports()...)
	out = append(out, starterReportTemplates()...)
	return append(out, defaultAuditReportTemplates()...)
}

// RestoreBuiltins adds back deleted or missing ready templates and removes the deletion marks; it also removes the mark of the built-in (definition-less) reports.
// It does not touch templates standing under the same name (a ready template the user changed or their own template with the same name) nor the user's
// own custom templates that the user deleted. Returns the names that came back.
func (c *ReportCatalog) RestoreBuiltins(ctx context.Context) ([]string, error) {
	db, err := c.db()
	if err != nil {
		return nil, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := lockReportCatalog(ctx, tx); err != nil {
		return nil, err
	}
	restored := []string{}
	for _, item := range coreReportItems() {
		if retiredCoreReport(item.ReportName) {
			continue // 2.0.140: a duplicate doing the same job; merged with the surviving report, not brought back
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM report_deleted_names WHERE name_key = $1`, reportNameKey(item.ReportName))
		if err != nil {
			return nil, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			restored = append(restored, item.ReportName)
		}
	}
	var order int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(display_order), -1) + 1 FROM report_definitions`).Scan(&order); err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, def := range builtinReportDefinitions() {
		def, err := normalizeReportDefinition(def)
		if err != nil {
			return nil, err
		}
		key := reportNameKey(def.Name)
		if seen[key] {
			continue
		}
		seen[key] = true
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM report_definitions WHERE name_key = $1 OR report_id = $2)`, key, def.ID).Scan(&exists); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM report_deleted_names WHERE name_key = $1`, key); err != nil {
			return nil, err
		}
		if exists {
			continue
		}
		if err := insertReportDefinition(ctx, tx, def, order); err != nil {
			return nil, err
		}
		order++
		restored = append(restored, def.Name)
	}
	return restored, tx.Commit()
}

// ReportViewSettings are the view settings a template stores in addition to
// filter and columns (the time range preset and the sort order).
type ReportViewSettings struct {
	TimeRange  string
	SortColumn string
	SortOrder  string
}

// validReportTimeRanges: the template's default time range. "all" (All) was removed in 2.0.98: the largest ready range is the last 1 year, for anything older a custom start-end is chosen in the report.
// Templates previously saved with "all" are treated as "1y" when read (normalizeReportTimeRange).
var validReportTimeRanges = map[string]bool{"1h": true, "24h": true, "7d": true, "30d": true, "1y": true}

// normalizeReportTimeRange: a stored old "all" value becomes "1y"; others stay as they are.
func normalizeReportTimeRange(s string) string {
	if s == "all" {
		return "1y"
	}
	return s
}

func (c *ReportCatalog) UpdateParams(ctx context.Context, name string, params []GuardiumReportParamItem, columns []string, view *ReportViewSettings) error {
	db, err := c.db()
	if err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := lockReportCatalog(ctx, tx); err != nil {
		return err
	}
	var data []byte
	err = tx.QueryRowContext(ctx, `SELECT definition FROM report_definitions WHERE name_key = $1 FOR UPDATE`, reportNameKey(name)).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		return tx.Commit()
	}
	if err != nil {
		return err
	}
	var def ReportDefinition
	if err := json.Unmarshal(data, &def); err != nil {
		return err
	}
	def.SavedParams = params
	if len(columns) > 0 {
		def.Columns = columns
	}
	if view != nil {
		if tr := normalizeReportTimeRange(view.TimeRange); validReportTimeRanges[tr] {
			def.TimeRange = tr
		}
		if col := strings.TrimSpace(view.SortColumn); col != "" {
			def.Sort.Column = col
			if strings.EqualFold(view.SortOrder, "ASC") {
				def.Sort.Order = "ASC"
			} else {
				def.Sort.Order = "DESC"
			}
		}
	}
	def, err = normalizeReportDefinition(def)
	if err != nil {
		return err
	}
	data, err = json.Marshal(def)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE report_definitions
		SET definition = $1, updated_at = NOW() WHERE name_key = $2`, data, reportNameKey(name)); err != nil {
		return err
	}
	return tx.Commit()
}

// starterReportTemplates are the ready templates added on first installation. The user
// can delete or change them; thanks to the migration marker they are not
// added back again.
//
// 2.0.139: what each template's name says is what its filter does (before, only the columns differed). The filters are the same as the definitions of the sibling audit reports:
// SQL row = request_type DB_SQL/DB_ACCESS (sqlOnly, "SQL Aktivitesi (Tümü)"), session = login_attempt=all ("Tüm Oturumlar"), failed =
// outcome=failed (succeeded FALSE/PARTIAL: the same definition as "Başarısız SQL Komutları"; in addition rows with an error text). All Activity is DELIBERATELY unfiltered
// (the "See in report" links of the dashboards and the ticket evidence count all events); the command class column makes a session row self-explanatory.
func starterReportTemplates() []ReportDefinition {
	return []ReportDefinition{
		{
			Name:        "Tüm Aktivite (Özet)",
			Description: "Seçili dönemdeki tüm veritabanı olayları: SQL komutları (kim, nereden, hangi komutu, hangi nesneye çalıştırdı) ve oturum açma/kapama kayıtları (CONNECT, DISCONNECT…). Komut Sınıfı kolonu satırın SQL mi oturum olayı mı olduğunu gösterir.",
			Columns:     []string{"time", "db_user", "client_ip", "server_hostname", "db_name", "verb", "command_class", "objects", "succeeded", "sql_query"},
			Sort:        ReportSort{Column: "time", Order: "DESC"}, TimeRange: "7d", Limit: 250,
		},
		{
			Name:        "Nesne Erişimi",
			Description: "Nesne (tablo vb.) adı olan kayıtlar: tablo ve nesnelere yapılan erişimler. Belirli bir tabloyu görmek için Nesne filtresini düzenleyin.",
			Columns:     []string{"time", "db_user", "client_ip", "verb", "objects", "object_type", "db_name", "succeeded"},
			Sort:        ReportSort{Column: "time", Order: "DESC"}, TimeRange: "7d", Limit: 250,
			SavedParams: []GuardiumReportParamItem{p("objects", "~.")},
		},
		{
			Name:        "Hatalar ve Başarısız İşlemler",
			Description: "Başarısız (veya kısmen başarısız) olan ya da hata mesajı taşıyan kayıtlar, en yeniden eskiye (zamana göre sıralı).",
			Columns:     []string{"time", "db_user", "client_ip", "db_name", "verb", "objects", "succeeded", "error", "sql_query"},
			Sort:        ReportSort{Column: "time", Order: "DESC"}, TimeRange: "7d", Limit: 250,
			SavedParams: []GuardiumReportParamItem{p("outcome", "=failed")},
		},
	}
}

// shippedStarterTemplates2138: the ready templates shipped up to 2.0.138 (unfiltered version). FROZEN: the old fixes (2.0.75, 2.0.127) and the
// 2.0.139 upgrade compare the stored definition with this; when starterReportTemplates changes this list does not.
func shippedStarterTemplates2138() []ReportDefinition {
	return []ReportDefinition{
		{
			Name:        "Tüm Aktivite (Özet)",
			Description: "Seçili dönemdeki tüm veritabanı aktiviteleri: kim, nereden, hangi komutu, hangi nesneye çalıştırdı.",
			Columns:     []string{"time", "db_user", "client_ip", "server_hostname", "db_name", "verb", "objects", "succeeded", "sql_query"},
			Sort:        ReportSort{Column: "time", Order: "DESC"}, TimeRange: "7d", Limit: 250,
		},
		{
			Name:        "SQL Detayı",
			Description: "Çalıştırılan SQL metinleri; etkilenen satır, yanıt süresi ve hata bilgisiyle.",
			Columns:     []string{"time", "db_user", "db_name", "verb", "objects", "sql_query", "records_affected", "response_time", "error"},
			Sort:        ReportSort{Column: "time", Order: "DESC"}, TimeRange: "7d", Limit: 250,
		},
		{
			Name:        "Oturum ve Bağlantılar",
			Description: "Hangi kullanıcı hangi istemciden, hangi programla, hangi sunucuya bağlandı.",
			Columns:     []string{"time", "session_id", "db_user", "os_user", "client_ip", "client_hostname", "server_ip", "server_hostname", "source_program", "db_name", "service_name"},
			Sort:        ReportSort{Column: "time", Order: "DESC"}, TimeRange: "7d", Limit: 250,
		},
		{
			Name:        "Nesne Erişimi",
			Description: "Tablo ve nesnelere yapılan erişimler. Belirli bir tabloyu görmek için Nesne filtresi ekleyin.",
			Columns:     []string{"time", "db_user", "client_ip", "verb", "objects", "object_type", "db_name", "succeeded"},
			Sort:        ReportSort{Column: "time", Order: "DESC"}, TimeRange: "7d", Limit: 250,
		},
		{
			Name:        "Hatalar ve Başarısız İşlemler",
			Description: "Hata mesajı olan kayıtlar en üstte listelenir (Hata kolonuna göre sıralı).",
			Columns:     []string{"time", "db_user", "client_ip", "db_name", "verb", "objects", "succeeded", "error", "sql_query"},
			Sort:        ReportSort{Column: "error", Order: "DESC"}, TimeRange: "7d", Limit: 250,
		},
	}
}

// EnsureStarterTemplates adds the ready templates only once per catalog.
// It does not touch existing templates with the same name or ones deleted by the user.
func (c *ReportCatalog) EnsureStarterTemplates(ctx context.Context) error {
	db, err := c.db()
	if err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := lockReportCatalog(ctx, tx); err != nil {
		return err
	}
	var applied bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM report_catalog_migrations
		WHERE migration_key = 'starter_templates_v1')`).Scan(&applied); err != nil {
		return err
	}
	if applied {
		return tx.Commit()
	}
	var order int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(display_order), -1) + 1 FROM report_definitions`).Scan(&order); err != nil {
		return err
	}
	for _, def := range starterReportTemplates() {
		def, err := normalizeReportDefinition(def)
		if err != nil {
			return err
		}
		key := reportNameKey(def.Name)
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM report_definitions WHERE name_key = $1)
			OR EXISTS(SELECT 1 FROM report_deleted_names WHERE name_key = $1)`, key).Scan(&exists); err != nil {
			return err
		}
		if exists {
			continue
		}
		if err := insertReportDefinition(ctx, tx, def, order); err != nil {
			return err
		}
		order++
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO report_catalog_migrations (migration_key)
		VALUES ('starter_templates_v1') ON CONFLICT DO NOTHING`); err != nil {
		return err
	}
	return tx.Commit()
}

// EnsureAuditTemplates adds the default reports for audit (PCI DSS, GDPR, HIPAA, SOX, ISO 27001)
// only once per catalog. It does not touch existing names or names deleted by the user.
func (c *ReportCatalog) EnsureAuditTemplates(ctx context.Context) error {
	db, err := c.db()
	if err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := lockReportCatalog(ctx, tx); err != nil {
		return err
	}
	var applied bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM report_catalog_migrations
		WHERE migration_key = 'audit_templates_v1')`).Scan(&applied); err != nil {
		return err
	}
	if applied {
		if err := tx.Commit(); err != nil {
			return err
		}
		return c.ensureSensitiveGroupTemplates(ctx)
	}
	var order int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(display_order), -1) + 1 FROM report_definitions`).Scan(&order); err != nil {
		return err
	}
	for _, def := range defaultAuditReportTemplates() {
		def, err := normalizeReportDefinition(def)
		if err != nil {
			return err
		}
		key := reportNameKey(def.Name)
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM report_definitions WHERE name_key = $1)
			OR EXISTS(SELECT 1 FROM report_deleted_names WHERE name_key = $1)`, key).Scan(&exists); err != nil {
			return err
		}
		if exists {
			continue
		}
		if err := insertReportDefinition(ctx, tx, def, order); err != nil {
			return err
		}
		order++
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO report_catalog_migrations (migration_key)
		VALUES ('audit_templates_v1') ON CONFLICT DO NOTHING`); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return c.ensureSensitiveGroupTemplates(ctx)
}
