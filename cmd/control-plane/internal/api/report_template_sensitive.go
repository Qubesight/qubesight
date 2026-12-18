// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"encoding/json"
	"strings"
)

// 2.0.124: the sensitive data access evidence now depends on the sensitive data groups (the result of the sensitive data scan), not on an
// object-name-part guess. Once on existing installations: (1) a new "Hassas Veri Erişimi (Hassas Veri Grupları)" template is added; (2) the old "Örnek Desenle"
// template (if the user did not change it) is renamed "Eski Örnek Desen", scheduled deliveries and saved filters follow the new
// name. The name is the report identity (name_key): renaming therefore updates these two tables too.

const sensitiveTemplateKey2124 = "audit_sensitive_groups_v1"

const legacySensitiveOldDesc = "Nesne adı kart, kişisel veri, parola, maaş, hasta gibi hassas veri desenlerine uyan erişimler. Desen bir başlangıçtır: Nesne filtresinden kendi tablolarınıza göre düzenleyin. PCI DSS 10.2.1.1 · GDPR Md.30 · HIPAA 164.312(b)."

func (c *ReportCatalog) ensureSensitiveGroupTemplates(ctx context.Context) error {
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
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM report_catalog_migrations WHERE migration_key = $1)`, sensitiveTemplateKey2124).Scan(&applied); err != nil {
		return err
	}
	if applied {
		return tx.Commit()
	}
	// (2) rename the old template (only if the user did not change the filter)
	oldKey, newKey := reportNameKey(legacySensitiveReportOld), reportNameKey(legacySensitiveReportName)
	var raw []byte
	if err := tx.QueryRowContext(ctx, `SELECT definition FROM report_definitions WHERE name_key = $1`, oldKey).Scan(&raw); err == nil {
		var cur ReportDefinition
		var clash bool
		_ = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM report_definitions WHERE name_key = $1)`, newKey).Scan(&clash)
		if json.Unmarshal(raw, &cur) == nil && !clash && legacySensitiveUntouched(cur) {
			cur.Name = legacySensitiveReportName
			for _, d := range defaultAuditReportTemplates() {
				if d.Name == legacySensitiveReportName && (strings.TrimSpace(cur.Description) == legacySensitiveOldDesc || cur.Description == "") {
					cur.Description = d.Description
				}
			}
			data, err := json.Marshal(cur)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE report_definitions SET name = $1, name_key = $2, definition = $3, updated_at = NOW() WHERE name_key = $4`,
				legacySensitiveReportName, newKey, data, oldKey); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE guardium_report_saved_params SET report_name = $1 WHERE report_name = $2`, legacySensitiveReportName, legacySensitiveReportOld); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE report_deliveries SET report_name = $1 WHERE report_name = $2`, legacySensitiveReportName, legacySensitiveReportOld); err != nil {
				return err
			}
		}
	}
	// (1) the new template
	var order int
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(display_order), -1) + 1 FROM report_definitions`).Scan(&order); err != nil {
		return err
	}
	for _, def := range defaultAuditReportTemplates() {
		if def.Name != sensitiveGroupsReportName {
			continue
		}
		def, err := normalizeReportDefinition(def)
		if err != nil {
			return err
		}
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM report_definitions WHERE name_key = $1)`, reportNameKey(def.Name)).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			// Remove the deleted marker: the compliance report depends on this template; if the user deletes it later it is not added again.
			if _, err := tx.ExecContext(ctx, `DELETE FROM report_deleted_names WHERE name_key = $1`, reportNameKey(def.Name)); err != nil {
				return err
			}
			if err := insertReportDefinition(ctx, tx, def, order); err != nil {
				return err
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO report_catalog_migrations (migration_key) VALUES ($1) ON CONFLICT DO NOTHING`, sensitiveTemplateKey2124); err != nil {
		return err
	}
	return tx.Commit()
}

// legacySensitiveUntouched: whether the old template's object filter is still the default sample pattern (if the user did not turn it into their own report, rename it).
func legacySensitiveUntouched(d ReportDefinition) bool {
	for _, sp := range d.SavedParams {
		if sp.Key == "objects" {
			return sp.Value == sensitiveRE
		}
	}
	return false
}
