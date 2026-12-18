// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import "strings"

// Engine catalogue of the Filebeat page (2.0.116): every engine whose audit log reaches QubeSight through Filebeat/Winlogbeat, with its delivery
// methods, 2-4 step lists, and the ready config blocks. The blocks are NOT written a second time: they are cut out of the commented self-managed
// inputs (filebeatSelfManagedInputs) and the MongoDB/Couchbase inputs, so the generated full file and the per-engine panel cannot drift apart.
// The engine list is the set the worker's Filebeat parsers support (worker/filebeat.go: PostgreSQL, MySQL/MariaDB/Percona, SQL Server, Oracle,
// SAP HANA, ClickHouse, MongoDB, Couchbase).

type filebeatEngineVariant struct {
	ID    string `json:"id"`
	Label Loc    `json:"label"`
	// Block: the input block (or, for Winlogbeat, the whole file) as shown; YML: a complete, ready file for this variant (inputs + shared Kafka output).
	Block string `json:"block"`
	YML   string `json:"yml"`
}

type filebeatEngineMethod struct {
	// ID: "file" (database writes a log file, Filebeat ships it), "export" (export job writes a file, Filebeat ships it), "winlogbeat" (SQL Server on Windows).
	ID       string                  `json:"id"`
	Steps    []Loc                   `json:"steps"`
	Variants []filebeatEngineVariant `json:"variants"`
}

type filebeatEngine struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Guide: path below https://qubesight.io/docs/ (the page of the engine; a convenience, the panel is complete without it).
	Guide string `json:"guide"`
	// ExportEngine: the engine directory of GET /api/v1/audit-export whose files belong here (empty = no export job).
	ExportEngine string                 `json:"export_engine,omitempty"`
	Methods      []filebeatEngineMethod `json:"methods"`
}

// selfManagedBlock returns the commented input with the given id from filebeatSelfManagedInputs, uncommented ("  # " -> "  ") and without the
// explanatory comment lines that precede it; ok=false when the id does not exist (a test pins every id used below).
func selfManagedBlock(id string) string {
	lines := strings.Split(filebeatSelfManagedInputs, "\n")
	var out []string
	in := false
	for i := 0; i < len(lines); i++ {
		l := lines[i]
		if !in {
			if l == "  # - type: filestream" && i+1 < len(lines) && strings.TrimSpace(lines[i+1]) == "#   id: "+id {
				in = true
			} else {
				continue
			}
		} else if !strings.HasPrefix(l, "  #   ") {
			break
		}
		out = append(out, "  "+strings.TrimPrefix(l, "  # "))
	}
	return strings.Join(out, "\n") + "\n"
}

// oracleBlock: the Oracle input without the trailing "QS_ORA_MODE=traditional ..." comment (the panel offers the two modes as variants);
// traditional=true ships the file of QS_ORA_MODE=traditional.
func oracleBlock(traditional bool) string {
	b := selfManagedBlock("oracle-audit-export")
	if i := strings.Index(b, "   # QS_ORA_MODE"); i >= 0 {
		b = b[:i] + b[strings.Index(b[i:], "\n")+i:]
	}
	if traditional {
		b = strings.Replace(b, "oracle-audit.jsonl", "oracle-audit-traditional.jsonl", 1)
	}
	return b
}

func filebeatEngines(hosts []string, kafkaAuth filebeatKafkaAuth, tls, cloudLB bool) []filebeatEngine {
	tail := filebeatOutputTail(hosts, kafkaAuth, tls)
	full := func(block string) string { return withCloudLBNote("filebeat.inputs:\n"+block+"\n"+tail, cloudLB) }
	v := func(id string, label Loc, block string) filebeatEngineVariant {
		return filebeatEngineVariant{ID: id, Label: label, Block: block, YML: full(block)}
	}
	same := func(s string) Loc { return L(s, s) }
	save := L("Filebeat'i kurun ve aşağıdaki dosyayı /etc/filebeat/filebeat.yml olarak kaydedin. Bunu denetim günlüğünün bulunduğu sunucuda yapın; bağlantı bilgileri yukarıdaki kutudadır.",
		"Install Filebeat and save the file below as /etc/filebeat/filebeat.yml. Do this on the server that holds the audit log; the connection details are in the box above.")
	start := same("systemctl enable --now filebeat")
	check := L("Birkaç dakika içinde sunucu, aşağıdaki \"Tespit edilen kaynaklar\" listesinde kendiliğinden görünür.",
		"Within a few minutes the server appears in the \"Detected sources\" list below.")
	exportRun := L("İndirilen işi veritabanı sunucusuna kopyalayıp her dakika çalıştırın. İşi chmod 755 yapın, yalnız okuma yetkili hesabın parolasını 600 izinli bir dosyaya yazın ve işi cron ile zamanlayın (ayrıntı kılavuzda).",
		"Copy the downloaded job to the database host and run it every minute. Make it chmod 755, put the password of the read-only account in a file with mode 600 and schedule the job with cron (details in the guide).")
	verifyHash := L("İndirmeyi aşağıda gösterilen SHA-256 ile doğrulayın.", "Verify the download against the SHA-256 shown below.")
	exportFile := L("İşin yazdığı dosyayı gönderen Filebeat yapılandırmasını kaydedin.", "Save the Filebeat configuration that ships the file the job writes.")

	pgSteps := []Loc{
		L("PostgreSQL'de pgaudit'i ve sunucu günlüğünü açın. Kılavuzdaki 1. adımdır; log_line_prefix zaman damgasıyla başlamalı.", "Turn on pgaudit and the server log in PostgreSQL. This is step 1 of the guide; log_line_prefix must start with the time stamp."),
		save, start, check,
	}
	return []filebeatEngine{
		{ID: "postgresql", Name: "PostgreSQL", Guide: "integrations/postgresql-self-managed/", Methods: []filebeatEngineMethod{
			{ID: "file", Steps: pgSteps, Variants: []filebeatEngineVariant{v("postgresql-log", L("Sunucu günlüğü (pgaudit)", "Server log (pgaudit)"), selfManagedBlock("postgresql-log"))}},
		}},
		{ID: "mysql", Name: "MySQL / MariaDB / Percona", Guide: "integrations/mysql-self-managed/", Methods: []filebeatEngineMethod{
			{ID: "file", Steps: []Loc{
				L("Sürümünüze göre denetimi açın. MariaDB server_audit, Percona 8.0 audit_log ya da Percona 8.4 / MySQL Enterprise audit_log_filter (kılavuzdaki 1. adım).", "Turn auditing on for your version. MariaDB server_audit, Percona 8.0 audit_log or Percona 8.4 / MySQL Enterprise audit_log_filter (step 1 of the guide)."),
				save, start, check,
			}, Variants: []filebeatEngineVariant{
				v("mariadb-server-audit", same("MariaDB server_audit"), selfManagedBlock("mariadb-server-audit")),
				v("percona-audit-log", same("Percona 8.0 audit_log"), selfManagedBlock("percona-audit-log")),
				v("mysql-audit-log-filter", same("Percona 8.4 / MySQL audit_log_filter"), selfManagedBlock("mysql-audit-log-filter")),
			}},
		}},
		{ID: "mssql", Name: "Microsoft SQL Server", Guide: "integrations/mssql-self-managed/", ExportEngine: "mssql", Methods: []filebeatEngineMethod{
			{ID: "export", Steps: []Loc{
				L("SQL Server'da sunucu denetimini ve yalnız okuma hesabını oluşturun. Kılavuzdaki 1. adımdır; aşağıdan Linux (.sh) ya da Windows (.ps1) işini indirin.", "Create the server audit and the read-only account in SQL Server. This is step 1 of the guide; download the Linux (.sh) or Windows (.ps1) job below."),
				verifyHash, exportRun, exportFile, start,
			}, Variants: []filebeatEngineVariant{
				v("mssql-audit-export", L("Dışa aktarım işi (Linux)", "Export job (Linux)"), selfManagedBlock("mssql-audit-export")),
				{ID: "mssql-audit-export-windows", Label: L("Dışa aktarım işi (Windows)", "Export job (Windows)"),
					Block: filebeatWindowsNote(tls), YML: strings.TrimRight(filebeatWindowsNote(tls), "\n") + "\n"},
			}},
			{ID: "winlogbeat", Steps: []Loc{
				L("Yalnız Windows'ta, dışa aktarım işinin yerine: denetimi Uygulama günlüğü hedefiyle oluşturun. İkisi birlikte kullanılmaz; Uygulama günlüğünü de büyütün (kılavuz).", "Windows only, instead of the export job: create the audit with the Application-log target. Never use both; also enlarge the Application log (guide)."),
				L("Winlogbeat'i kurun ve aşağıdaki winlogbeat.yml dosyasını kaydedin (olay 33205).", "Install Winlogbeat and save the winlogbeat.yml below (event 33205)."),
				same("Start-Service winlogbeat"),
			}, Variants: []filebeatEngineVariant{
				{ID: "winlogbeat", Label: L("Winlogbeat (Uygulama günlüğü)", "Winlogbeat (Application log)"), Block: generateWinlogbeatYML(hosts, kafkaAuth, tls), YML: generateWinlogbeatYML(hosts, kafkaAuth, tls)},
			}},
		}},
		{ID: "oracle", Name: "Oracle", Guide: "integrations/oracle-self-managed/", ExportEngine: "oracle", Methods: []filebeatEngineMethod{
			{ID: "export", Steps: []Loc{
				L("Oracle'da birleşik ya da geleneksel denetimi açın. QS_ORA_MODE'u buna göre seçin (kılavuz); aşağıdan işi indirin.", "Turn on unified or traditional auditing in Oracle. Choose QS_ORA_MODE accordingly (guide) and download the job below."),
				verifyHash, exportRun, exportFile,
			}, Variants: []filebeatEngineVariant{
				v("oracle-audit-export", L("Birleşik denetim (Oracle 18c ve üstü)", "Unified auditing (Oracle 18c and newer)"), oracleBlock(false)),
				v("oracle-audit-export-traditional", L("Geleneksel denetim (QS_ORA_MODE=traditional)", "Traditional auditing (QS_ORA_MODE=traditional)"),
					oracleBlock(true)),
			}},
		}},
		{ID: "hana", Name: "SAP HANA", Guide: "integrations/hana-self-managed/", ExportEngine: "hana", Methods: []filebeatEngineMethod{
			{ID: "export", Steps: []Loc{
				L("HANA'da denetimi açın (iz türü CSTABLE). Yalnız AUDIT OPERATOR yetkili hesabı oluşturun (kılavuz) ve aşağıdan işi indirin.", "Turn on auditing in HANA (trail type CSTABLE). Create the account that holds only AUDIT OPERATOR (guide) and download the job below."),
				verifyHash, exportRun, exportFile,
			}, Variants: []filebeatEngineVariant{v("hana-audit-export", L("Dışa aktarım işi (SQL erişimi yeter)", "Export job (SQL access is enough)"), selfManagedBlock("hana-audit-export"))}},
			{ID: "file", Steps: []Loc{
				L("İşletim sistemi erişimi gerekir: denetim iz türünü CSVTEXTFILE yapın (bir veritabanının tek iz türü olur).", "Needs OS access: set the audit trail type to CSVTEXTFILE (a database has one trail type)."),
				L("Aşağıdaki girişteki yolu kendi <SID>, <NN> ve sunucu adınıza göre düzeltin ve dosyayı kaydedin.", "Correct the path in the input below for your <SID>, <NN> and host name, and save the file."),
				start, check,
			}, Variants: []filebeatEngineVariant{v("sap-hana-audit", L("CSV dosyası (CSVTEXTFILE)", "CSV file (CSVTEXTFILE)"), selfManagedBlock("sap-hana-audit"))}},
		}},
		{ID: "clickhouse", Name: "ClickHouse", Guide: "integrations/clickhouse-self-managed/", ExportEngine: "clickhouse", Methods: []filebeatEngineMethod{
			{ID: "export", Steps: []Loc{
				L("ClickHouse'ta query_log ve session_log'u açın. Yalnız okuma hesabını oluşturun (kılavuzdaki 1-2. adımlar) ve aşağıdan işi indirin.", "Turn on query_log and session_log in ClickHouse. Create the read-only account (steps 1-2 of the guide) and download the job below."),
				verifyHash, exportRun, exportFile,
			}, Variants: []filebeatEngineVariant{v("clickhouse-audit-export", L("Dışa aktarım işi", "Export job"), selfManagedBlock("clickhouse-audit-export"))}},
		}},
		{ID: "mongodb", Name: "MongoDB", Guide: "integrations/filebeat-kafka/", Methods: []filebeatEngineMethod{
			{ID: "file", Steps: nativeEngineSteps("mongodb", save, start, check, cloudLB), Variants: []filebeatEngineVariant{v("mongodb-audit", L("Denetim günlüğü (JSON)", "Audit log (JSON)"), filebeatMongoInput())}},
		}},
		{ID: "couchbase", Name: "Couchbase", Guide: "integrations/filebeat-kafka/", Methods: []filebeatEngineMethod{
			{ID: "file", Steps: nativeEngineSteps("couchbase", save, start, check, cloudLB), Variants: []filebeatEngineVariant{v("couchbase-audit", L("Denetim günlüğü", "Audit log"), filebeatCouchbaseInput())}},
		}},
	}
}

// nativeEngineSteps: MongoDB / Couchbase: turn auditing on, save the file, (AWS NLB note), start, check.
func nativeEngineSteps(dbType string, save, start, check Loc, cloudLB bool) []Loc {
	steps := append(auditPrereqSteps(dbType), save)
	if cloudLB {
		steps = append(steps, filebeatCloudLBStep())
	}
	return append(steps, start, check)
}
