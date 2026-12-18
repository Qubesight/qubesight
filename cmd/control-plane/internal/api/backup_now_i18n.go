// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import "strings"

// The stage reason/error and the job error of the "Back up now" job are produced in Turkish and stored with the job record; the API fills the *_en fields from here
// when it reads (old records are translated too). If the error message of a backup run coming from an external system is not recognised *_en stays empty and the UI shows the Turkish.

var backupNowTextTable = &enTable{
	exact: map[string]string{
		"iş durduruldu":           "job stopped",
		"yarıda kaldı":            "interrupted",
		"iş yarıda kaldı":         "job interrupted",
		"bilinmeyen aşama":        "unknown stage",
		"iç hata":                 "internal error",
		"kaynak tablo sayılamadı": "the source table could not be counted",
		// Verification summary "method" texts (assurance_backup_ch.go, assurance_backup_ch_fullverify.go)
		"RESTORE (yalnız veri) → yedekteki tanımla kurulan geçici tablo":                          "RESTORE (data only) into a temporary table created from the definition in the backup",
		"tam geri yükleme (geçici veritabanı)":                                                    "full restore (temporary database)",
		"PostgreSQL bağlantısı yok":                                                               "no PostgreSQL connection",
		"ClickHouse yedeği devre dışı (Yedek ayarları → ClickHouse yedeği)":                       "ClickHouse backup is disabled (Backup settings → ClickHouse backup)",
		"ClickHouse yedeği kapalı (Yedek ayarları → ClickHouse yedeği)":                           "ClickHouse backup is disabled (Backup settings → ClickHouse backup)", // a record from before 2.0.139
		"control-plane durduruldu; iş yarıda kaldı":                                               "control-plane stopped; the job was interrupted",
		"sonucu dönülen ayar yedeğinde yok: yedek bu aşama bitmeden alındı":                       "the result is not in the restored settings backup: the backup was taken before this stage finished",
		"aşama başlatılmadı: iş kaydı başka bir işe geçti ya da iş yarıda kaldı olarak kapatıldı": "stage not started: the job record passed to another job, or the job was closed as interrupted",
		"başka bir yedek koşusu sürüyor":                                                          "another backup run is in progress",
		"başka bir süreç yedek alıyor":                                                            "another process is taking a backup",
		"iş kaydı başka bir işin ya da bu iş kapatıldı":                                           "the job record belongs to another job, or this job was closed",
		"iş kilidi kayboldu ve şu an başka bir süreçte":                                           "the job lock was lost and is now held by another process",
		// Log copy (backup_offsite.go) skip reasons
		"log kopyası yalnız yedek yeri SFTP iken yapılır (kilitli depoda loglar zaten oradadır)":                 "log copies are made only when the backup location is SFTP (with the locked store the logs are already there)",
		"otomatik yedekleme devre dışı: log kopyası da çalışmaz":                                                 "automatic backup is disabled: the log copy does not run either",
		"otomatik yedekleme kapalı: log kopyası da çalışmaz":                                                     "automatic backup is disabled: the log copy does not run either", // a record from before 2.0.139
		"felaketten dönüş sürüyor: log kopyası bitince sürer":                                                    "disaster recovery in progress: the log copy continues when it finishes",
		"log kopyası şu an başka bir sunucuda ya da arka planda çalışıyor; birkaç dakika sonra durumu yenileyin": "the log copy is running on another server or in the background; refresh the status in a few minutes",
	},
	patterns: []enPattern{
		enPat(`^iç hata: (?P<rest>.*)$`, "internal error: ${rest}"),
		// The check after a ClickHouse backup (assurance_backup_ch.go verifyCH) and the restore it runs (recovery/restore.go): the vendor part
		// of the message (S3 / TLS / ClickHouse text) stays as it is, the frame around it is translated.
		enPat(`^ClickHouse yedek doğrulaması başarısız: (?P<rest>.*)$`, "ClickHouse backup verification failed: ${rest}"),
		enPat(`^yedekte (\S+) tanımı bulunamadı: (?P<rest>.*)$`, "the definition of ${1} was not found in the backup: ${rest}"),
		enPat(`^geri yükleme durumu "(.*)", (\d+) satır$`, "restore status \"${1}\", ${2} rows"),
		enPat(`^S3 hedefi etkin değil$`, "the S3 target is not enabled"),
		enPat(`^bulut kimliği \(örnek rolü\) alınamadı: (?P<rest>.*)$`, "the cloud identity (instance role) could not be obtained: ${rest}"),
		enPat(`^S3 gizli anahtarı çözülemedi: (?P<rest>.*)$`, "the S3 secret key could not be decrypted: ${rest}"),
		enPat(`^aşama başlatılmadı: (?P<rest>.*)$`, "stage not started: ${rest}"),
		enPat(`^kilit oturumu kurulamadı: (?P<rest>.*)$`, "the lock session could not be opened: ${rest}"),
		enPat(`^aktivite logları kopyalanmadı: (?P<rest>.*)$`, "activity logs were not copied: ${rest}"),
		enPat(`^(postgres|clickhouse|offsite_logs): (?P<rest>.*)$`, "${1}: ${rest}"),
		enPat(`^İş yarıda kaldı: yürüten control-plane \((.*)\) durdu, yeniden başladı ya da ulaşılamaz oldu\. Yarım kalan aşama yedek oluşturmadı; yeniden başlatın\.$`,
			"Job interrupted: the control-plane running it (${1}) stopped, restarted or became unreachable. The unfinished stage did not create a backup; start it again."),
	},
}

// backupNowTextEN is the English of the "Back up now" text; "" if unknown.
func backupNowTextEN(tr string) string { return backupNowTextTable.translate(tr) }

// localizeBackupNowJob fills the English fields of the job and its stages (the record does not change; a copy returns for the response).
func localizeBackupNowJob(j *BackupNowJob) *BackupNowJob {
	if j == nil {
		return nil
	}
	out := *j
	out.ErrorEN = backupNowTextEN(j.Error)
	out.Stages = make([]BackupNowStage, len(j.Stages))
	for i, st := range j.Stages {
		st.ErrorEN, st.ReasonEN = backupNowTextEN(st.Error), backupNowTextEN(st.Reason)
		out.Stages[i] = st
	}
	return &out
}

// backupRunTextEN is the English of a stored backup run error or verification problem; "" when it is not known (the screen then shows the original).
// The run table above is tried first, then the general table; a result that still reads Turkish is not offered.
func backupRunTextEN(tr string) string {
	if strings.TrimSpace(tr) == "" {
		return ""
	}
	for _, en := range []string{backupNowTextEN(tr), textEN(tr)} {
		if en != "" && en != tr && !textLooksTurkish(en) {
			return en
		}
	}
	return ""
}
