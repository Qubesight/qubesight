// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import "strings"

// Rule-based explanation per health FINDING (2.0.140, lab round 12 R12-2). The family template is chosen by the rule kind (explainTemplates), but one
// rule kind can emit findings that are not about the family's subject: the memory rule (health_host_memory) also emits host_monitor ("memory and
// CPU are not watched") and ch_mem_limit ("ClickHouse ceiling far below the host", and since 2.0.140 also "ceiling above the container limit"), and the explanation of those ended with "memory ran out".
// A finding is identified by the fingerprint of its alert: first two literal segments when the table has them, else the first segment.
//
// Every fingerprint key an evaluator can emit must be declared in exactly one of the two tables below (TestEveryHealthFindingKeyHasAnExplanationDecision
// reads the evaluator sources): either it has a text of its own (explainFindingTemplates) or the author declared that the family template of the rule
// kind is correct for it (explainFindingFamily). A new key therefore cannot silently fall into a family text that describes something else.

// explainFindingTemplates: findings whose family template would be wrong. The remedy lines match the finding's own "what to do" text.
var explainFindingTemplates = map[string]explainTpl{
	"host_monitor": {
		"Bu düğümde bellek ve işlemci izlenmiyor; bellek dolsa ya da işlemci uzun süre dolu kalsa bile alarm üretilmez. Disk izleme sürer.",
		"Memory and CPU are not watched on this node, so no alert is raised even if memory fills up or the CPU stays busy. Disk monitoring continues.",
		[]string{"Alarm kanıtında hangi düğümde worker'ın sunucu /proc bağlamasının eksik olduğunu okuyun.", "Alarm metnindeki komutu uygulayın: tek sunucuda kurulum dizininde ./install.sh --recreate, kümede Sistem ve Küme → Küme → Düğüm dosyalarını yeniden üret önizlemesindeki komutlar.", "Worker yeniden oluşunca alarmın kendiliğinden kapandığını ve Sunucu kaynakları kartında bellek ile işlemcinin göründüğünü doğrulayın."},
		[]string{"Read in the alert evidence which node's worker has no mount of the server's /proc.", "Apply the command in the alert text: ./install.sh --recreate in the install directory on a single server, or the commands of the Re-render node files preview (System & Cluster → Cluster) in a cluster.", "Confirm the alert closes by itself once the worker is recreated and the Server resources card shows memory and CPU."},
	},
	"ch_mem_limit": {
		"ClickHouse'un bellek sınırı yanlış. İki durumdan biri olabilir: sınır sunucunun belleğinden çok küçüktür (büyük sorgular, ör. bir yıllık metin araması, sınıra takılır ve dakikalarca sürebilir ya da hata verir); ya da ClickHouse kendi konteyner sınırını görmez ve ondan fazlasını kullanabileceğini sanır (ağır bir sorgu konteyner sınırını aşınca sorgu hata vermez, sunucu ClickHouse'u kapatır ve birkaç saniye içinde yeniden başlar; veri kaybolmaz). İki durumda da sunucuda bellek tükenmiş değildir.",
		"ClickHouse's memory limit is wrong. It is one of two cases: the limit is far below the server's memory (big queries, for example a one-year text search, hit it and can take minutes or fail); or ClickHouse does not see its own container limit and believes it can use more than that (when a heavy query passes the container limit the query does not fail with an error, the server kills ClickHouse and it restarts within seconds; no data is lost). In both cases the server itself is not out of memory.",
		[]string{"Alarm kanıtında düğümü, ClickHouse üst sınırını ve sunucu belleğini (ya da konteyner sınırını) okuyun.", "Bu düğümde 2.0.140 paketindeki ./install.sh --resize-clickhouse komutunu çalıştırın (yalnız ClickHouse yeniden oluşur, veri kalır; kümede düğümleri sırayla çalıştırın, diğer kopya sağlıklı değilse komut durur).", "Sınırı bilerek düşük tuttuysanız alarmı yok sayın; aksi halde komuttan sonra alarmın kapandığını doğrulayın."},
		[]string{"Read the node, the ClickHouse ceiling and the server memory (or the container limit) in the alert evidence.", "On this node run ./install.sh --resize-clickhouse from the 2.0.140 bundle (only ClickHouse is recreated, data stays; in a cluster run it node by node, it stops while another replica is not healthy).", "If you keep the limit low on purpose, ignore the alert; otherwise confirm it closes after the command."},
	},
	"cold_store|disk_full": tplColdArchiveDisk,
	"cold_store|disk_low":  tplColdArchiveDisk,
	"cold_store|cert_expiring": {
		"Arşiv sunucusunun sertifikası dolunca QubeSight kilitli depoya ulaşamaz; arşiv günleri okunamaz ve arşiv işleri durur (canlı veri etkilenmez).",
		"When the archive server's certificate expires QubeSight cannot reach the locked store; archive days cannot be read and archive jobs stop (live data is not affected).",
		[]string{"Alarm kanıtında düğümü, kalan günü ve bitiş tarihini okuyun.", "Arşiv sunucusunun sertifikasını yenileyin; bitmeden önce güvenilen CA/sertifika kaydını QubeSight'ta da güncelleyin.", "Yenilemeden sonra alarmın kapandığını ve depoya erişimin sürdüğünü doğrulayın."},
		[]string{"Read the node, the days left and the expiry date in the alert evidence.", "Renew the archive server's certificate; update the trusted CA/certificate entry in QubeSight before it expires.", "After renewal, confirm the alert closes and access to the store continues."},
	},
	"install_dir_silent":   tplInstallDirReport,
	"install_dir_noreport": tplInstallDirReport,
	"cwl_history|error": {
		"Geçmiş içe aktarma okunamayan günlük grupları yüzünden durdu; canlı okuma etkilenmez, eski olaylar sorun giderilene kadar gelmez.",
		"The history import stopped because some log groups cannot be read; live reading is not affected, but older events do not arrive until this is fixed.",
		[]string{"Alarm kanıtında okunamayan grupları ve hata iletisini okuyun.", "İzinleri (logs:FilterLogEvents) ve grubun hâlâ var olduğunu denetleyin.", "Geçmiş içe aktarma kartında Sürdür'e basın; kaldığı yerden devam ettiğini doğrulayın."},
		[]string{"Read the unreadable groups and the error message in the alert evidence.", "Check the permissions (logs:FilterLogEvents) and that the group still exists.", "Press Resume on the history import card and confirm it continues where it stopped."},
	},
	"component|vector-loss": {
		"Vector olayları Kafka'ya yazamayıp attı; bu kalıcı bir log kaybıdır ve atılan olaylar geri getirilemez.",
		"Vector discarded events it could not write to Kafka; this is permanent log loss and the discarded events cannot be brought back.",
		[]string{"Vector günlüğünde (docker logs ..._vector) kalıcı Kafka hatasını arayın: ileti boyutu, yetki, konu.", "Boru Hattı → Akış ekranında kaybın hangi saatlerde olduğunu okuyun.", "Hata giderildikten sonra kaybın durduğunu aynı ekranda doğrulayın; kaynağı olası yeniden gönderim için bilgilendirin."},
		[]string{"Look for the permanent Kafka error in the Vector log (docker logs ..._vector): message size, authorization, topic.", "Read on Pipeline → Flow in which hours the loss happened.", "After the fix, confirm on the same screen that the loss stopped; tell the source owner so events can be resent if possible."},
	},
	"component|redpanda-replication": {
		"Log konusunun kopya sayısı eksik; bir Redpanda düğümü giderse yeni olaylar kaybolabilir ya da yazma durabilir.",
		"The log topic does not have its full replica count; if one Redpanda node goes down, new events can be lost or writes can stop.",
		[]string{"Alarm metninde hangi konunun ve kaç kopyanın eksik olduğunu okuyun.", "Tüm Redpanda düğümlerinin kümede ve sağlıklı olduğunu Sistem sağlığı ekranında doğrulayın.", "Kopya sayısı tamamlanınca alarmın kapandığını doğrulayın."},
		[]string{"Read in the alert text which topic and how many replicas are missing.", "Confirm on the System health screen that all Redpanda nodes are in the cluster and healthy.", "Confirm the alert closes once the replica count is complete."},
	},
}

var (
	tplColdArchiveDisk = explainTpl{
		"Arşiv diski rezervin altına inince ya da dolunca yeni günlükler arşive aktarılmaz ve birleştirme durur; satırlar ClickHouse'ta bekler, okumalar sürer.",
		"When the archive disk drops below the reserve or fills up, new logs are not exported to the archive and merging stops; rows wait in ClickHouse and reads continue.",
		[]string{"Alarm kanıtında düğümü, boş alanı ve rezervi okuyun.", "Arşiv diskini büyütün ya da arşivin saklama süresini kısaltın.", "Yer açılınca dışa aktarımın kendiliğinden sürdüğünü ve alarmın kapandığını doğrulayın."},
		[]string{"Read the node, the free space and the reserve in the alert evidence.", "Enlarge the archive disk or shorten the archive retention.", "Confirm exports resume by themselves once space is free and the alert closes."},
	}
	tplInstallDirReport = explainTpl{
		"Düğümün kurulum dizini raporu gelmiyor; dizin kaybolsa bile fark edilmez. Bu bir arıza kanıtı değil, izleme boşluğudur.",
		"The node's install directory report is not arriving; a lost directory would go unnoticed. This is a monitoring gap, not proof of a fault.",
		[]string{"Alarm kanıtında düğümü ve son rapor zamanını okuyun.", "Düğümün açık ve ulaşılabilir olduğunu, küme SSH bağlantısını ve (varsa) güncelleme servisini denetleyin.", "Düğüm kalıcı olarak gittiyse kümeden çıkarın; aksi halde rapor gelince alarmın kapandığını doğrulayın."},
		[]string{"Read the node and the time of the last report in the alert evidence.", "Check that the node is up and reachable, the cluster SSH connection and the update service (if any).", "If the node is gone for good, remove it from the cluster; otherwise confirm the alert closes once the report arrives."},
	}
)

// explainFindingFamily: keys whose family template (the rule kind's entry in explainTemplates) was checked and is correct for the finding.
// The value is the rule kind whose template applies; "generic" means the platform/activity fallback is the declared text.
var explainFindingFamily = map[string]string{
	// assurance_health.go and friends
	"component": "health_component", "node": "health_component", "disk": "health_disk", "rollup": "health_rollup_lag",
	"restore|errors": "health_restore_failed", "restore|mismatch": "guardium_archive_gap",
	"notify|no_channel": "health_no_channel", "notify": "health_notification", "audit": "health_audit_write", "forward": "health_forwarding",
	"backup": "health_backup_overdue", "drill": "health_dr_drill", "logmine": "health_logmine_failed", "scan": "health_scan_failed",
	"silence": "source_silence", "masking": "health_masking", "lifecycle": "health_storage_lifecycle", "update": "health_update",
	"login_heartbeat": "health_login_heartbeat", "license-end": "health_license_end", "cwl_history|paused": "health_history_import", "install_dir": "health_install_dir",
	// health_host.go (2.0.139)
	"host_disk": "health_host_disk", "host_mem": "health_host_memory", "host_cpu": "health_host_cpu", "disk_forecast": "health_disk_forecast",
	// coldtier.go: lock/tamper/lag/unreachable findings are about the immutable archive itself
	"cold_violation": "cold_tier", "cold_lag": "cold_tier", "cold_store|tamper": "cold_tier", "cold_store|unreachable": "cold_tier",
	"cold_store|lock": "cold_tier", "cold_store|unsealed": "cold_tier",
}

// findingKeyOf: the table key of a fingerprint ("a|b|c" -> two-segment key if declared, else "a").
func findingKeyOf(fingerprint string, has func(string) bool) string {
	parts := strings.Split(fingerprint, "|")
	if len(parts) >= 2 {
		if k := parts[0] + "|" + parts[1]; has(k) {
			return k
		}
	}
	return parts[0]
}

// explainFindingTemplate returns the finding's own template, if it has one.
func explainFindingTemplate(fingerprint string) (explainTpl, bool) {
	if fingerprint == "" {
		return explainTpl{}, false
	}
	k := findingKeyOf(fingerprint, func(k string) bool { _, ok := explainFindingTemplates[k]; return ok })
	t, ok := explainFindingTemplates[k]
	return t, ok
}
