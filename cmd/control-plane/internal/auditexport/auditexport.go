// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Package auditexport embeds the database audit export jobs (tools/audit-export/**: SQL Server, Oracle, ClickHouse, SAP HANA) so that the control plane always
// serves the exact version it was built with. The source of truth is tools/audit-export; files/ is its go:embed copy (scripts/sync-audit-export.sh;
// the package test fails when the two differ).
package auditexport

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"sort"
	"strings"
)

//go:embed files
var content embed.FS

// File describes one downloadable job file.
type File struct {
	Engine string `json:"engine"` // mssql | oracle | clickhouse | hana
	Name   string `json:"name"`
	// Description is the English text (kept for older clients); DescriptionTR / DescriptionEN carry both languages.
	Description   string `json:"description"`
	DescriptionTR string `json:"description_tr"`
	DescriptionEN string `json:"description_en"`
	Size          int    `json:"size"`
	SHA256        string `json:"sha256"`
	Platform      string `json:"platform"` // linux | windows
}

var describe = map[string]struct{ tr, en, platform string }{
	"mssql/qs-mssql-audit-export.sh": {"SQL Server denetim dışa aktarım işi (bash, Linux). Yeni denetim satırlarını Filebeat için JSON satırı olarak ekler.",
		"SQL Server audit export job (bash, Linux): appends new audit rows as JSON lines for Filebeat", "linux"},
	"mssql/qs-mssql-audit-export.ps1": {"SQL Server denetim dışa aktarım işi (PowerShell, Windows). Yeni denetim satırlarını Filebeat/Winlogbeat için JSON satırı olarak ekler.",
		"SQL Server audit export job (PowerShell, Windows): appends new audit rows as JSON lines for Filebeat/Winlogbeat", "windows"},
	"oracle/qs-oracle-audit-export.sh": {"Oracle birleşik denetim dışa aktarım işi (bash). Yeni denetim satırlarını Filebeat için JSON satırı olarak ekler.",
		"Oracle unified audit export job (bash): appends new audit rows as JSON lines for Filebeat", "linux"},
	"oracle/qs-oracle-audit-purge.sh": {"Oracle birleşik denetim izi temizleme işi (bash). Aktarılmış satırları saklama süresi dolunca siler.",
		"Oracle unified audit trail purge job (bash): removes exported rows after the retention period", "linux"},
	"hana/qs-hana-audit-export.sh": {"SAP HANA denetim dışa aktarım işi (bash + hdbsql, yalnız SQL, RISE with SAP'ta da çalışır). Yeni SYS.AUDIT_LOG satırlarını Filebeat için JSON satırı olarak ekler.",
		"SAP HANA audit export job (bash + hdbsql, SQL only, works for RISE with SAP): appends new SYS.AUDIT_LOG rows as JSON lines for Filebeat", "linux"},
	"clickhouse/qs-clickhouse-audit-export.sh": {"ClickHouse denetim dışa aktarım işi (bash). system.query_log / session_log satırlarını Filebeat için JSON satırı olarak ekler.",
		"ClickHouse audit export job (bash): appends system.query_log / session_log rows as JSON lines for Filebeat", "linux"},
}

// List returns every embedded job file, ordered by engine and name.
func List() []File {
	var out []File
	for p := range describe {
		if b, err := content.ReadFile("files/" + p); err == nil {
			out = append(out, fileInfo(p, b))
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Engine != out[j].Engine {
			return out[i].Engine < out[j].Engine
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func fileInfo(p string, b []byte) File {
	sum := sha256.Sum256(b)
	engine, name, _ := strings.Cut(p, "/")
	d := describe[p]
	platform := d.platform
	if platform == "" {
		platform = "linux"
	}
	return File{Engine: engine, Name: name, Description: d.en, DescriptionTR: d.tr, DescriptionEN: d.en, Size: len(b), SHA256: hex.EncodeToString(sum[:]), Platform: platform}
}

// Get returns one file. engine and name must be plain names (no path separators); anything else is not found.
func Get(engine, name string) ([]byte, File, bool) {
	if engine == "" || name == "" || strings.ContainsAny(engine+name, `/\`) || strings.Contains(engine+name, "..") {
		return nil, File{}, false
	}
	p := engine + "/" + name
	if _, ok := describe[p]; !ok {
		return nil, File{}, false
	}
	b, err := content.ReadFile("files/" + p)
	if err != nil {
		return nil, File{}, false
	}
	return b, fileInfo(p, b), true
}
