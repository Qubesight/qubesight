// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"fmt"
)

// Description text corrections of the built-in rules (no migration). Since SeedBuiltinRules does not touch an existing row (ON CONFLICT DO NOTHING),
// the stored description of a built-in rule whose text changed is refreshed here: only if the stored text is THE SAME as the old built-in text (if the user
// changed the description it is not touched). Repeatable. The new text is read from builtinRules().
//
// 2.0.139 lab round 2: the Turkish term standard (docs/ux/TR_TERMS_2.0.139.md) wants "Etkin / Devre dışı" for the on-off state.
//
// Rule: EVERY built-in rule whose description in a published version differs from today's must be here. The test
// (TestBuiltinRuleOldTextsCoverReleasedTexts) checks this against testdata/builtin_rule_released_descriptions.json; when a new version is
// tagged that version's texts are added to that file (the test shows the difference itself if a tag exists locally).
var builtinRuleOldDescriptions = map[string][]string{
	"health-host-memory": {
		"QubeSight'ın çalıştığı bir sunucunun (kümede her düğüm) belleği 10 dakikadır %90'ın üstündeyse alarm üretir. Yalnız sunucunun kendi ölçümüyle değerlendirilir (konteyner sınırıyla değil).",
	},
	"change-unapproved": {
		"Değişiklik kaydı uyumu (Raporlar → Değişiklik uyumu) bir DDL/DCL değişikliğini onaylı bir ServiceNow / Jira / REST / CSV değişiklik kaydıyla eşleştiremediğinde alarm üretir; olaylar kullanıcı ve sunucu başına tek alarmda toplanır. Değişiklik kaydı kaynağı tanımlı değilse çalışmaz (Enterprise).",
	},
	"health-update": {
		"Otomatik güncelleme başarısız olup sistem önceki sürüme döndüğünde, güncelleme kanalına günlerce (varsayılan 3) ulaşılamadığında ya da imzalı bildirgesi geçersiz/süresi dolmuş olduğunda ve ilke 'bildir'/'indir' iken yeni sürüm beklediğinde alarm üretir (Sistem ve Küme → Güncelleme).",
	},
	"health-history-import": {
		"CloudWatch Logs geçmiş içe aktarması disk %70'in üzerine çıktığı için 2 dakikadan uzun duraklarsa (yer açılınca kendiliğinden sürer) ya da bir grup okunamadığı için 10 dakikadan uzun hata durumunda kalırsa alarm üretir (Akış Kaynakları → CloudWatch Logs).",
	},
	"guardium-restore-mismatch": {
		"Bir Guardium arşiv dosyası restore edildikten sonra yapılan doğrulamada arşivin kendi satır sayacı okunan satırdan fazlaysa, aynadaki bir hata/ihlal/Full SQL kaydı raporda yoksa ya da arşivde dolu bir alan (istemci IP/port, sunucu türü, uygulama kullanıcısı) raporda boş kaldıysa alarm üretir. Ayrıntı: Guardium → Arşiv Restore → dosya → Doğrulama.",
	},
	"health-disk-forecast": {
		"Veri diski bugünkü büyüme hızıyla 14 günden kısa sürede disk koruması eşiğine (kapalıysa %95) ulaşacaksa alarm üretir; saklama süresi diske sığıyorsa üretmez. En az 3 günlük ölçüm gerekir (Veri ve Yedekleme → Saklama).",
	},
	"health-login-heartbeat": {
		"Giriş kalp atışı açık bir kaynakta veritabanı QubeSight'ın bilerek başarısız girişine yanıt verdiği hâlde kaydı 2 aralık + 10 dakika içinde gelmezse (denetim yolu kesik), veritabanına art arda 3 denemede ulaşılamazsa ya da qubesightheartbeat girişi kabul edilirse alarm üretir (Kaynak Sağlığı → Kalp atışı).",
	},
	"source-cluster-failover": {
		"Bir kaynak kümesinin etkin üyesi değiştiğinde (önceki üye art arda 2 değerlendirmede etkin değilse) bilgi amaçlı düşük önemli olay üretir; 24 saatte kendiliğinden kapanır. Bildirim varsayılan olarak kapalıdır (kural parametresi).",
	},
	"health-backup-overdue": {
		"Otomatik yedekleme kapatıldığında ya da son başarılı yedek RPO süresinden (varsayılan 26 saat) eskiyse alarm üretir.",
	},
	// 2.0.139 lab round 3 (D-TR1): the other built-in rules whose text in the published versions (v2.0.3-v2.0.138) changed later.
	"guardium-excessive-activity": {
		"Daha önce diski doldurmayan ama son birkaç saatte ya da günde Guardium'a aşırı kayıt yazmaya başlayan aktivite demetlerini (DB kullanıcısı + istemci + kaynak program) bulur ve bildirimde \"bu aktiviteyi ignore edelim mi?\" diye sorar; onaylanırsa tuple grubuna yazılır ve politika yeniden basılır. Varsayılan olarak kapalıdır: önce Guardium → Gürültü yönetimi'nden ön kontrolü yapıp ayarları açın.",
		"Daha önce diski doldurmayan ama son birkaç saatte ya da günde Guardium'a aşırı kayıt yazmaya başlayan aktivite demetlerini (DB kullanıcısı + istemci + kaynak program) bulur ve bildirimde \"bu aktiviteyi ignore edelim mi?\" diye sorar; onaylanırsa tuple grubuna yazılır ve politika yeniden basılır. Varsayılan olarak kapalıdır: önce Boru Hattı → Gürültü yönetimi'nden ön kontrolü yapıp ayarları açın.",
	},
	"cold-store-unreachable": {
		"Değiştirilemez arşivin deposuna (MinIO/S3) ulaşılamadığında ya da bucket'ın nesne kilidi kapalı/zayıflamış görüldüğünde alarm üretir.",
	},
	"guardium-agent-down": {
		"Bir S-TAP ya da Universal Connector pasif olduğunda, denetim motorlarının bir kısmı durduğunda ya da etkin görünse de toplayıcıya yanıt vermediğinde alarm üretir: ilgili veritabanı etkinliği denetlenmiyor olabilir.",
	},
	"guardium-unit-down": {
		"Central Manager ya da yönetilen bir Guardium biriminin (kollektör, aggregator, uygulama düğümü) çevrimdışı olduğu ya da CM'e ulaşılamadığı durumda alarm üretir; cihaz geri gelince otomatik çözülür.",
	},
	"guardium-unit-tls": {
		"Bir Guardium birimi (CM, kollektör, aggregator) çalışıyor ama QubeSight sertifikasına güvenmediği için S-TAP durumunu ve olaylarını okuyamadığında alarm üretir (ör. birim sertifikasını yeniledi). Alarmda sertifikanın parmak izi ve güvenme adımları yazar; güvenilince otomatik çözülür.",
	},
	"health-notification": {
		"Bir bildirim kanalına teslimat başarısız olduğunda (ölü mektup) ya da kanal testi başarısızsa alarm üretir.",
	},
	"health-storage-lifecycle": {
		"Disk dolduğu için gelen olaylar yazılmıyorsa (kritik) ya da disk koruması son 24 saatte en eski veriyi sildiyse alarm üretir (Ayarlar → Veri Yaşam Döngüsü).",
	},
	"source-silence": {
		"Bir veritabanı sunucusundan beklenen log akışı kesildiğinde (kendi geçmiş ritmine göre) alarm üretir; denetimin kapatıldığı ya da toplayıcının koptuğu durumları yakalar.",
	},
	"health-disk": {
		"ClickHouse veri diski belirlenen doluluk eşiğini (varsayılan %85) aştığında alarm üretir.",
	},
}

// builtinRuleOldNames lists the names that released versions stored for built-in rules whose name changed since (the stored
// name is the Turkish one; the English name is not stored, it comes from builtinRuleEN). A stored name is renamed only while it
// still equals one of these exactly, so a name the customer edited is never touched. Every released name that differs from
// today's must be here (TestBuiltinRuleOldNamesCoverReleasedNames, testdata/builtin_rule_released_names.json). health-disk is
// renamed by migrateBuiltinDiskRule.
var builtinRuleOldNames = map[string][]string{
	"health-audit-write":    {"Self-audit kayıtları yazılamıyor"},
	"health-forwarding":     {"Self-audit syslog/SIEM akışı geride"},
	"health-backup-overdue": {"Yedek gecikmiş ya da kapalı"},
}

// refreshBuiltinRuleTexts turns unchanged old built-in descriptions into the new text.
func refreshBuiltinRuleTexts(ctx context.Context, db *sql.DB) error {
	for id, olds := range builtinRuleOldNames {
		cur, ok := builtinRuleByID()[id]
		if !ok {
			continue
		}
		for _, old := range olds {
			if old == cur.Name {
				continue
			}
			// Names are unique: if another rule already carries the new name, the old name stays.
			if _, err := db.ExecContext(ctx, `UPDATE alert_rules SET name = $2 WHERE id = $1 AND built_in AND name = $3
				AND NOT EXISTS (SELECT 1 FROM alert_rules o WHERE o.name = $2 AND o.id <> $1)`, id, cur.Name, old); err != nil {
				return fmt.Errorf("%s name: %w", id, err)
			}
		}
	}
	for id, olds := range builtinRuleOldDescriptions {
		cur, ok := builtinRuleByID()[id]
		if !ok {
			continue
		}
		for _, old := range olds {
			if old == cur.Description {
				continue
			}
			if _, err := db.ExecContext(ctx, `UPDATE alert_rules SET description = $2 WHERE id = $1 AND built_in AND description = $3`, id, cur.Description, old); err != nil {
				return fmt.Errorf("%s: %w", id, err)
			}
		}
	}
	return nil
}
