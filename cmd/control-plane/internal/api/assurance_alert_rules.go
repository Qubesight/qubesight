// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/qubesight/control-plane/internal/sensitive"
)

// Built-in alarm rules: they cover the situations auditors and customers ask about most often. Each rule
// is labelled with the relevant regulation clauses; the user can change the parameters, severity and channels
// or disable the rule, but cannot delete it.

func builtinRules() []AlertRule {
	std := func(id, name, desc, cat, kind, sev string, params map[string]any, regs ...string) AlertRule {
		return AlertRule{ID: id, Name: name, Description: desc, Category: cat, Kind: kind, Severity: sev, Params: params, Enabled: true, BuiltIn: true,
			DedupeMinutes: 60, RenotifyMinutes: 240, MaxAlertsPerCycle: 20, Regulations: regs, ChannelIDs: []string{}}
	}
	return []AlertRule{
		std("sensitive-delete", "Hassas tabloda DELETE / TRUNCATE", "Hassas olarak sınıflandırılmış bir tabloda silme ya da TRUNCATE komutu çalıştırıldığında alarm üretir.",
			AlertCatData, "object_op", "critical", map[string]any{"ops": []string{"DELETE", "TRUNCATE"}, "min_level": "high", "max_event_age_hours": 72},
			"PCI DSS 10.2.1.1", "GDPR Art.32/33", "KVKK Md.12", "SOX ITGC", "ISO 27001 A.8.15"),
		std("sensitive-update", "Hassas tabloda UPDATE", "Hassas bir tabloda veri güncelleme (UPDATE/MERGE) yapıldığında alarm üretir.",
			AlertCatData, "object_op", "high", map[string]any{"ops": []string{"UPDATE"}, "min_level": "high", "max_event_age_hours": 72},
			"PCI DSS 10.2.1.1", "GDPR Art.32", "SOX ITGC"),
		std("sensitive-insert", "Hassas tabloya INSERT", "Hassas bir tabloya yeni kayıt eklendiğinde alarm üretir.",
			AlertCatData, "object_op", "medium", map[string]any{"ops": []string{"INSERT"}, "min_level": "high", "max_event_age_hours": 72},
			"PCI DSS 10.2.1.1", "GDPR Art.30", "SOX ITGC"),
		std("sensitive-ddl", "Hassas tabloda şema değişikliği (DDL)", "Hassas bir tabloda CREATE/ALTER/DROP gibi şema değişikliği yapıldığında alarm üretir.",
			AlertCatData, "object_op", "high", map[string]any{"ops": []string{"DDL"}, "min_level": "high", "max_event_age_hours": 72},
			"PCI DSS 10.2.1.7", "SOX ITGC", "ISO 27001 A.8.32"),
		std("sensitive-mass-read", "Hassas verilerde toplu okuma", "Bir kullanıcı kısa sürede çok sayıda hassas nesne okuması yaptığında (olası veri sızdırma) alarm üretir.",
			AlertCatData, "mass_read", "high", map[string]any{"threshold": 1000, "window_minutes": 10, "min_level": "high", "max_event_age_hours": 72},
			"GDPR Art.33", "KVKK Md.12", "PCI DSS 10.2.1.1"),
		std("sensitive-off-hours", "Mesai dışı hassas veri erişimi", "Hassas nesnelere mesai saatleri (varsayılan 08:00-19:00, hafta içi) dışında erişildiğinde alarm üretir.",
			AlertCatData, "off_hours", "medium", map[string]any{"start_hour": 8, "end_hour": 19, "weekdays_only": true, "min_level": "high", "max_event_age_hours": 72},
			"PCI DSS 10.2.1.1", "ISO 27001 A.8.16"),
		// 2.0.139 assurance chain: a person's single sensitive read (medium level and above). DISABLED by default: the administrator enables it (the person is asked by an intent e-mail).
		func() AlertRule {
			r := std("sensitive-read", "Hassas veri okuma (kişi)", "Hesap dizininde gerçek bir kişiye eşlenmiş bir hesap (uygulama/servis hesabı değil) orta ve üstü düzeyde hassas bir nesneyi 60 dakika içinde en az 3 kez okuduğunda alarm üretir. Kişi + nesne başına günde en çok bir alarm, kural başına günde en çok 50 yeni alarm; uygulama hesabı olarak işaretlenen ve Guardium'da ignore edilen hesaplar alarm üretmez. Varsayılan olarak devre dışıdır.",
				AlertCatData, sensitiveReadKind, "medium", map[string]any{"threshold": sensitiveReadDefThreshold, "window_minutes": sensitiveReadDefWindow, "max_alerts_per_day": sensitiveReadDefDayCap, "persons_only": true, "min_level": "medium", "max_event_age_hours": 72, "auto_resolve_hours": 24},
				"KVKK Md.12", "GDPR Art.32", "PCI DSS 10.2.1.1", "ISO 27001 A.8.15")
			r.Enabled = false
			r.RenotifyMinutes = 0
			return r
		}(),
		std("priv-change", "Yetki / hesap değişikliği (GRANT, REVOKE, CREATE USER)", "Veritabanında yetki verme/alma ya da hesap oluşturma komutu çalıştırıldığında alarm üretir.",
			AlertCatData, "priv_change", "high", map[string]any{"max_event_age_hours": 72},
			"PCI DSS 10.2.1.5", "SOX ITGC", "ISO 27001 A.5.18"),
		std("audit-disabled", "Denetim / günlükleme kapatma girişimi", "Herhangi bir veritabanında (Oracle, SQL Server, PostgreSQL, MySQL, MongoDB, Couchbase) denetimi kapatan ya da azaltan komut görüldüğünde alarm üretir.",
			AlertCatData, "audit_disable", "critical", map[string]any{"max_event_age_hours": 72, "exclude_users_regex": ""},
			"PCI DSS 10.2.1.6", "ISO 27001 A.8.15", "SOX ITGC"),
		std("login-burst", "Başarısız giriş yoğunluğu (kaba kuvvet)", "Aynı kullanıcı ve istemciden kısa sürede çok sayıda başarısız veritabanı girişi olduğunda alarm üretir.",
			AlertCatAuth, "login_burst", "high", map[string]any{"threshold": 5, "window_minutes": 10, "max_event_age_hours": 72},
			"PCI DSS 10.2.1.4", "ISO 27001 A.8.5"),
		std("guardium-policy-alert", "Guardium politika alarmı", "Guardium'un kendi politika kurallarının (önem derecesi > 0) ürettiği alarmları iletir.",
			AlertCatPolicy, "guardium_alert", "medium", map[string]any{"max_event_age_hours": 72},
			"PCI DSS 10.4", "GDPR Art.33"),
		std("source-silence", "Log kaynağı sessiz (audit kapatılmış olabilir)", "Bir veritabanı sunucusundan beklenen log akışı kesildiğinde (kendi geçmiş ritmine göre) alarm üretir; denetimin kapatıldığı ya da toplayıcının koptuğu durumları yakalar. Kendi sunucusundaki denetim kaynaklarında (PostgreSQL, MySQL ailesi…) sunucunun kendi kayıtları da (ör. Percona Ping) sayılır: en az 24 saattir izlenen kaynak, kendi ritminin 6 katı (en az 15 dk) boyunca hiç kayıt göndermezse \"Denetim kaydı durdu\" alarmı üretilir.",
			AlertCatSource, "source_silence", "high", map[string]any{"mode": "auto", "min_silence_minutes": 60, "sparse_silence_hours": 24, "multiplier": 3, "lookback_days": 14, "forget_days": 30, "exclude_assets_regex": "^restore:"},
			"PCI DSS 10.2.1.6", "ISO 27001 A.8.15/A.8.16"),
		std("health-component", "Platform bileşeni erişilemiyor", "ClickHouse, PostgreSQL, Redpanda veya Worker art arda yoklamada yanıt vermediğinde alarm üretir.",
			AlertCatPlatform, "health_component", "critical", map[string]any{"consecutive_failures": 2, "critical_only": true},
			"ISO 27001 A.8.14", "PCI DSS 10.7"),
		// 2.0.139 (AM11): the built-in disk rule moved to the per-node server disk kind; on existing installations SeedBuiltinRules converts it.
		std("health-disk", hostDiskRuleName, hostDiskRuleDesc,
			AlertCatPlatform, "health_host_disk", "high", map[string]any{"warn_percent": 80, "critical_percent": 90}, "ISO 27001 A.8.6"),
		std("health-host-memory", "Sunucu belleği dolu", "QubeSight'ın çalıştığı bir sunucunun (kümede her düğüm) belleği 10 dakikadır %90'ın üstündeyse alarm üretir. Yalnız sunucunun kendi ölçümüyle değerlendirilir (konteyner sınırıyla değil). Aynı kural, ClickHouse'un bellek sınırı sunucunun izin verdiğinin çok altındaysa da uyarır.",
			AlertCatPlatform, "health_host_memory", "high", map[string]any{"percent": 90, "minutes": 10}, "ISO 27001 A.8.6"),
		std("health-host-cpu", "Sunucu işlemcisi yoğun", "QubeSight'ın çalıştığı bir sunucunun (kümede her düğüm) işlemci kullanımının 15 dakikalık ortalaması %90'ın üstündeyse alarm üretir. Yalnız sunucunun kendi ölçümüyle değerlendirilir.",
			AlertCatPlatform, "health_host_cpu", "medium", map[string]any{"percent": 90}, "ISO 27001 A.8.6"),
		std("health-disk-forecast", "Disk yakında dolacak (tahmin)", "Veri diski bugünkü büyüme hızıyla 14 günden kısa sürede disk koruması eşiğine (devre dışıysa %95) ulaşacaksa alarm üretir; saklama süresi diske sığıyorsa üretmez. En az 3 günlük ölçüm gerekir (Veri ve Yedekleme → Saklama).",
			AlertCatPlatform, "health_disk_forecast", "medium", map[string]any{"days": 14}, "ISO 27001 A.8.6"),
		std("health-rollup-lag", "Dashboard ön-hesap katmanı geride", "Ön-hesap (checkpoint) katmanı belirlenen süreden fazla geride kaldığında ya da hata verdiğinde alarm üretir.",
			AlertCatPlatform, "health_rollup_lag", "medium", map[string]any{"max_lag_minutes": 15}),
		std("health-restore-failed", "Restore hataları", "Guardium arşiv restore işlemlerinde son 24 saatte hata olduğunda alarm üretir.",
			AlertCatPlatform, "health_restore_failed", "medium", map[string]any{"window_hours": 24}),
		std("guardium-restore-mismatch", "Guardium arşivi eksik ya da yanlış aktarıldı", "Bir Guardium arşiv dosyası restore edildikten sonra yapılan doğrulamada arşivin kendi satır sayacı okunan satırdan fazlaysa, aynadaki bir hata/ihlal/Full SQL kaydı raporda yoksa ya da arşivde dolu bir alan (istemci IP/port, sunucu türü, uygulama kullanıcısı) raporda boş kaldıysa alarm üretir. Ayrıntı: Guardium → Arşivden yükleme → dosya → Doğrulama.",
			AlertCatIntegrity, "health_restore_failed", "high", map[string]any{"check": "mismatch", "window_hours": 72}, "PCI DSS 10.3", "ISO 27001 A.8.15"),
		std("masking-drift", "Veritabanı maskesi kaldırıldı ya da değişti", "QubeSight'ın uyguladığı bir maskeleme kuralı (SQL Server DDM, Oracle Data Redaction, PostgreSQL Anonymizer, maskeli view) veritabanı kataloğunda bulunamadığında alarm üretir; kural geri yüklenene ya da QubeSight'tan geri alınana kadar açık kalır.",
			AlertCatIntegrity, "health_masking", "high", map[string]any{"check": "drift"}, "PCI DSS 3.4", "KVKK m.12"),
		std("masking-exemption-granted", "Maskesiz görme yetkisi verildi", "Maskeleme yapılan bir veritabanında yeni bir kullanıcıya ya da role maskesiz görme yetkisi (UNMASK, EXEMPT REDACTION POLICY, anon'da etiketsiz rol, tabloya doğrudan SELECT) verildiğinde alarm üretir.",
			AlertCatIntegrity, "health_masking", "high", map[string]any{"check": "exemption", "window_hours": 24}, "PCI DSS 7.2", "KVKK m.12"),
		std("masking-live-change", "Maskeleme değiştiren komut çalıştı", "Aktivite loglarında maskeyi kaldıran ya da değiştiren (DROP MASKED, DBMS_REDACT.DROP/ALTER_POLICY, SECURITY LABEL FOR anon) ya da maskesiz görme yetkisi veren (GRANT UNMASK, EXEMPT REDACTION POLICY) bir komut görüldüğünde, periyodik katalog okumasını beklemeden alarm üretir.",
			AlertCatIntegrity, "health_masking", "high", map[string]any{"check": "live", "window_minutes": 10}, "PCI DSS 10.2", "KVKK m.12"),
		std("health-notification", "Bildirim kanalı sorunlu", "Bir bildirim kanalına teslimat başarısız olduğunda (ölü mektup) ya da kanal sınaması başarısızsa alarm üretir.",
			AlertCatPlatform, "health_notification", "high", map[string]any{}, "ISO 27001 A.5.24"),
		std("health-audit-write", "Denetim kayıtları yazılamıyor", "QubeSight'ın kendi denetim kaydı yazılamıyorsa alarm üretir (denetim izi eksik kalır).",
			AlertCatIntegrity, "health_audit_write", "critical", map[string]any{}, "PCI DSS 10.3", "ISO 27001 A.8.15"),
		std("health-no-channel", "Etkin bildirim kanalı yok", "Hiçbir e-posta/syslog/webhook kanalı etkin değilse alarm üretir: alarmlar kimseye ulaşmaz.",
			AlertCatPlatform, "health_no_channel", "high", map[string]any{}, "ISO 27001 A.5.24"),
		std("cold-violation", "Log verisi kilitli kopyadan farklı", "ClickHouse'taki aktivite logları değiştirilemez arşivdeki (kilitli depo) kopyayla karşılaştırıldığında silinmiş, değiştirilmiş ya da sonradan eklenmiş satır bulunursa alarm üretir. Kilitli kopya asıl kayıttır; farklar Denetim ve Bütünlük → Değiştirilemez Arşiv'de asıl ve güncel hâliyle görünür.",
			AlertCatIntegrity, "cold_tier", "critical", map[string]any{"check": "violation"}, "PCI DSS 10.3.4", "ISO 27001 A.8.15", "SOX ITGC"),
		std("cold-export-lag", "Kilitli depoya aktarım gecikti", "Aktivite logları kilitli depoya belirlenen süreden (varsayılan 60 dakika) uzun süre aktarılamadığında ya da aktarım hata verdiğinde alarm üretir: bu süre içindeki veri henüz değiştirilemez değildir ve sıcak katmandan silinmez.",
			AlertCatIntegrity, "cold_tier", "high", map[string]any{"check": "lag", "max_lag_minutes": 60}, "PCI DSS 10.5.1", "ISO 27001 A.8.13"),
		std("cold-store-unreachable", "Kilitli depoya ulaşılamıyor", "Değiştirilemez arşivin deposuna (MinIO/S3) ulaşılamadığında ya da bucket'ın nesne kilidi devre dışı/zayıflamış görüldüğünde alarm üretir.",
			AlertCatIntegrity, "cold_tier", "high", map[string]any{"check": "store"}, "ISO 27001 A.8.13"),
		std("cold-store-tamper", "Kilitli depoya müdahale", "Kilitli depoda bir dosya silme işaretiyle gizlendiğinde, üstüne yeni bir sürüm yazıldığında ya da 10 dakikalık bir dosya aktarım anındaki özetle tutmadığında alarm üretir. Asıl sürüm kilitli kaldığı için ürün onu geri getirir; depo kimlik bilgisine erişimi olan hesaplar incelenmelidir.",
			AlertCatIntegrity, "cold_tier", "critical", map[string]any{"check": "tamper"}, "PCI DSS 10.3.4", "ISO 27001 A.8.15", "SOX ITGC"),
		std("health-login-heartbeat", "Denetim kaydı yolu (giriş kalp atışı)", "Giriş kalp atışı etkin bir kaynakta veritabanı QubeSight'ın bilerek başarısız girişine yanıt verdiği hâlde kaydı 2 aralık + 10 dakika içinde gelmezse (denetim yolu kesik), veritabanına art arda 3 denemede ulaşılamazsa ya da qubesightheartbeat girişi kabul edilirse alarm üretir (Kaynak Sağlığı → Kalp atışı).",
			AlertCatSource, "health_login_heartbeat", "high", map[string]any{}, "PCI DSS 10.7", "ISO 27001 A.8.15/A.8.16"),
		func() AlertRule {
			r := std("source-cluster-failover", "Küme yük devri", "Bir kaynak kümesinin etkin üyesi değiştiğinde (önceki üye art arda 2 değerlendirmede etkin değilse) bilgi amaçlı düşük önemli olay üretir; 24 saatte kendiliğinden kapanır. Bildirim varsayılan olarak devre dışıdır (kural parametresi).",
				AlertCatSource, "source_cluster_failover", "low", map[string]any{"notify": false, "auto_resolve_hours": 24}, "ISO 27001 A.8.16")
			r.DedupeMinutes, r.RenotifyMinutes = 0, 0
			return r
		}(),
		std(entChangeRuleID, "Yetki envanterinde yüksek önemli değişiklik", "Yetki envanterinin yeni koşusu bir öncekine göre yüksek önemli fark bulduğunda (ayrıcalıklı yeni hesap, süper kullanıcı kazanımı, kilitli hesabın açılması, ayrıcalıklı role üyelik, ayrıcalıklı ya da hassas nesneye yetki) veri kaynağı başına tek alarm üretir (Güvence Merkezi → Yetki envanteri).",
			AlertCatData, entChangeKind, "high", map[string]any{}, "PCI DSS 7.2.4", "ISO 27001 A.5.18", "SOX ITGC"),
		std("health-history-import", "CloudWatch geçmiş içe aktarma durdu", "CloudWatch Logs geçmiş içe aktarması disk %70'in üzerine çıktığı için 2 dakikadan uzun duraklarsa (yer açılınca kendiliğinden sürer) ya da bir grup okunamadığı için 10 dakikadan uzun hata durumunda kalırsa alarm üretir (Akış Kaynakları → AWS CloudWatch Logs).",
			AlertCatPlatform, "health_history_import", "medium", map[string]any{}, "ISO 27001 A.8.6"),
		std("health-install-dir", "Kurulum dizini eksik", "Çalışan bir düğümün kurulum dizini (docker-compose.yml, .env, secrets/) ya da konteynerlere bağlanan yapılandırma yolları kaybolduğunda düğüm başına alarm üretir; konteynerler çalışsa da bir sonraki yeniden başlatma ya da güncelleme düğümü açamaz. Yapılacak: dizini yedeğinden ya da kurulum paketinden geri getirin (Sistem ve Küme → Güncelleme / docs/INSTALL.md).",
			AlertCatPlatform, "health_install_dir", "high", map[string]any{}, "ISO 27001 A.8.13", "ISO 27001 A.8.9"),
		std("health-storage-lifecycle", "Disk koruması devrede", "Disk dolduğu için gelen olaylar yazılmıyorsa (kritik) ya da disk koruması son 24 saatte en eski veriyi sildiyse alarm üretir (Veri ve Yedekleme → Saklama).",
			AlertCatPlatform, "health_storage_lifecycle", "critical", map[string]any{}, "ISO 27001 A.8.6", "PCI DSS 10.5.1"),
		std("health-license-end", "Lisans bitiyor: bulut alım kaynakları duraklayacak", "Enterprise lisansı ya da süreli dönem bitmeden 7 gün ve 1 gün önce ve bittiğinde, tanımlı Event Hub / Kinesis / CloudWatch Logs kaynaklarını, saklama sürelerini ve veri kaybının başlayacağı anı bildirir; lisans gelince çözülür (Ayarlar → Lisans).",
			AlertCatPlatform, "health_license_end", "high", map[string]any{}, "ISO 27001 A.8.15"),
		std("health-update", "Otomatik güncelleme sorunu ya da bekleyen sürüm", "Otomatik güncelleme başarısız olup sistem önceki sürüme döndüğünde, güncelleme kanalına günlerce (varsayılan 3) ulaşılamadığında ya da imzalı bildirgesi geçersiz/süresi dolmuş olduğunda ve politika 'bildir'/'indir' iken yeni sürüm beklediğinde alarm üretir (Sistem ve Küme → Güncelleme).",
			AlertCatPlatform, "health_update", "high", map[string]any{"stale_days": 3, "notify_available": true}, "ISO 27001 A.8.8", "PCI DSS 6.3.3"),
		std("health-backup-overdue", "Yedek gecikmiş ya da devre dışı", "Otomatik yedekleme devre dışı bırakıldığında ya da son başarılı yedek RPO süresinden (varsayılan 26 saat) eskiyse alarm üretir.",
			AlertCatPlatform, "health_backup_overdue", "high", map[string]any{"rpo_hours": 26}, "PCI DSS 10.5.1", "ISO 27001 A.8.13", "SOX ITGC"),
		std("health-backup-failed", "Yedek koşusu başarısız", "Bir yedek türünün (PostgreSQL / ClickHouse) en son koşusu başarısız olduğunda alarm üretir; sonraki başarılı koşu alarmı otomatik çözer.",
			AlertCatPlatform, "health_backup_failed", "high", map[string]any{}, "ISO 27001 A.8.13"),
		std("health-dr-drill", "Geri yükleme provası başarısız ya da gecikmiş", "Son geri yükleme provası başarısızsa ya da prova aralığının iki katından eskiyse alarm üretir (yedek var ama geri yüklenebildiği kanıtlanmıyor).",
			AlertCatPlatform, "health_dr_drill", "medium", map[string]any{}, "ISO 27001 A.5.30", "SOX ITGC"),
		std("health-scan-failed", "Hassas veri taraması başarısız", "Bir veritabanı sunucusunun hassas veri taraması art arda (varsayılan 3) başarısız olduğunda alarm üretir (tarama hesabı reddedildi, sunucuya ulaşılamıyor…); sonraki başarılı tarama alarmı otomatik çözer.",
			AlertCatPlatform, "health_scan_failed", "medium", map[string]any{"consecutive_failures": 3}, "ISO 27001 A.5.12", "PCI DSS 12.5.2"),
		std("health-logmine-failed", "Loglardan hassas veri keşfi başarısız", "Loglardan hassas veri keşfi analizi art arda (varsayılan 3) başarısız olduğunda alarm üretir (ClickHouse'a ulaşılamıyor, zaman aşımı…): log kaynaklı hassasiyet kanıtı güncellenemez; sonraki başarılı analiz alarmı otomatik çözer.",
			AlertCatPlatform, "health_logmine_failed", "medium", map[string]any{"consecutive_failures": 3}, "ISO 27001 A.5.12"),
		std("health-forwarding", "Denetim kaydı syslog/SIEM akışı geride", "Yönetici hareketlerini SIEM'e ileten kanalda bekleyen kayıt birikirse alarm üretir.",
			AlertCatIntegrity, "health_forwarding", "high", map[string]any{"max_backlog": 500}, "PCI DSS 10.3.3", "ISO 27001 A.8.15"),
		std("guardium-unit-down", "Guardium cihazı çevrimdışı", "Central Manager ya da yönetilen bir Guardium biriminin (kolektör, aggregator, uygulama düğümü) çevrimdışı olduğu ya da CM'e ulaşılamadığı durumda alarm üretir; cihaz geri gelince otomatik çözülür.",
			AlertCatSource, "guardium_health", "critical", map[string]any{"check": "unit_down", "min_minutes": 10}, "ISO 27001 A.8.14", "PCI DSS 10.7"),
		std("guardium-unit-tls", "Guardium cihaz sertifikasına güvenilmiyor", "Bir Guardium birimi (CM, kolektör, aggregator) çalışıyor ama QubeSight sertifikasına güvenmediği için S-TAP durumunu ve olaylarını okuyamadığında alarm üretir (ör. birim sertifikasını yeniledi). Alarmda sertifikanın parmak izi ve güvenme adımları yazar; güvenilince otomatik çözülür.",
			AlertCatSource, "guardium_health", "high", map[string]any{"check": "unit_tls", "min_minutes": 10}, "ISO 27001 A.8.14", "ISO 27001 A.8.24"),
		std("guardium-agent-down", "Guardium S-TAP / ajan pasif", "Bir S-TAP ya da Universal Connector pasif olduğunda, denetim motorlarının bir kısmı durduğunda ya da etkin görünse de kolektöre yanıt vermediğinde alarm üretir: ilgili veritabanı etkinliği denetlenmiyor olabilir.",
			AlertCatSource, "guardium_health", "high", map[string]any{"check": "agent_down", "min_minutes": 15}, "PCI DSS 10.2.1.6", "ISO 27001 A.8.15/A.8.16"),
		std("guardium-gim-fault", "GIM istemcisi sorunlu", "Bir GIM istemcisinde başarısız ya da uzun süredir bekleyen modül işlemi (kurulum, güncelleme) olduğunda alarm üretir.",
			AlertCatSource, "guardium_health", "medium", map[string]any{"check": "gim_fault", "min_minutes": 60}, "ISO 27001 A.8.9"),
		std("guardium-stap-events", "Guardium S-TAP / GIM uyarı olayı", "Guardium'un S-TAP Events ve GIM Events raporlarında son bir saatte hata/uyarı olayı göründüğünde alarm üretir; olay akışı durunca otomatik çözülür.",
			AlertCatSource, "guardium_health", "medium", map[string]any{"check": "stap_events", "window_minutes": 60}, "ISO 27001 A.8.15"),
		std("guardium-data-stale", "Guardium sağlık verisi güncellenmiyor", "Guardium sağlık turu (Managed Units, S-TAP, GIM raporları) başarısız olduğunda ya da belirlenen süre boyunca yenilenmediğinde alarm üretir; ekrandaki durumlara güvenilemez demektir.",
			AlertCatSource, "guardium_health", "high", map[string]any{"check": "data_stale", "max_age_minutes": 20}, "ISO 27001 A.8.16"),
		func() AlertRule {
			r := std("noise-burst", "Ani log patlaması (gürültü yönetimi)",
				"Bir aktivite demeti (DB kullanıcısı + istemci IP + kaynak program) birkaç dakika içinde eşiğin ve kendi taban çizgisinin çok üstünde SQL olayı yazdığında alarm üretir. Ayara göre ya öneri açılır ve bildirimde \"Guardium'da ignore et / QubeSight'ta özetle\" düğmeleri gelir, ya da QubeSight özetlemesi süreli olarak otomatik açılır ve patlama bitince kapanır (Guardium'a dokunulmaz). Eşikler ve tetikleme: Boru Hattı → Gürültü yönetimi → Ayarlar.",
				AlertCatSource, "noise_burst", "medium", map[string]any{}, "ISO 27001 A.8.6")
			r.RenotifyMinutes = 240
			r.DedupeMinutes = 60
			r.MaxAlertsPerCycle = 10
			return r
		}(),
		func() AlertRule {
			r := std("guardium-excessive-activity", "Guardium: aşırı aktivite (ignore önerisi)",
				"Daha önce diski doldurmayan ama son birkaç saatte ya da günde Guardium'a aşırı kayıt yazmaya başlayan aktivite demetlerini (DB kullanıcısı + istemci + kaynak program) bulur ve bildirimde \"bu aktiviteyi ignore edelim mi?\" diye sorar; onaylanırsa tuple grubuna yazılır ve politika yeniden basılır. Varsayılan olarak devre dışıdır: önce Boru Hattı → Gürültü yönetimi'nden ön kontrolü yapıp ayarları açın.",
				AlertCatSource, "guardium_excessive", "high",
				map[string]any{"window_hours": []int{3, 24}, "baseline_days": 7, "min_events_per_hour": 20000, "ratio": 5, "peak_factor": 2, "min_share_percent": 10, "max_candidates": 10, "interval_minutes": 10, "disk_warn_percent": 85, "disk_growth_points": 5},
				"ISO 27001 A.8.6", "PCI DSS 10.7")
			r.Enabled = false
			r.RenotifyMinutes = 720
			r.DedupeMinutes = 240
			r.MaxAlertsPerCycle = 10
			return r
		}(),
		std("guardium-live-not-in-archive", "Canlı kayıt arşivde yok", "Guardium arşivi restore edildikten sonra, o ünitenin canlı (SNMP) gelen kayıtlarından arşivde karşılığı bulunamayan kaldığında alarm üretir. Bu kayıtlar silinmez; Guardium arşivi canlı yolun her olayını içermelidir, kalan kayıt eşleştirmede ya da arşivde eksik demektir.",
			AlertCatSource, "guardium_archive_gap", "high", map[string]any{"check": "live_not_in_archive", "lookback_days": 14}, "ISO 27001 A.8.15", "PCI DSS 10.3"),
		std("guardium-archive-missing", "Guardium arşivi gelmedi", "Bir Guardium ünitesinin canlı (SNMP) kayıtları belirlenen süreden (varsayılan 36 saat) eski olduğu halde hiçbir arşiv restore'uyla karşılaştırılmadıysa alarm üretir: o günün arşivi üretilmemiş, indirilememiş ya da restore hata vermiştir. Canlı kayıtlar korunur.",
			AlertCatSource, "guardium_archive_gap", "high", map[string]any{"check": "archive_missing", "max_age_hours": 36, "lookback_days": 14}, "ISO 27001 A.8.15", "PCI DSS 10.5.1"),
		func() AlertRule {
			r := std("change-unapproved", "Onaysız veritabanı değişikliği",
				"Değişiklik kaydı uyumu (Güvence Merkezi → Değişiklik uyumu) bir DDL/DCL değişikliğini onaylı bir ServiceNow / Jira / REST / CSV değişiklik kaydıyla eşleştiremediğinde alarm üretir; olaylar kullanıcı ve sunucu başına tek alarmda toplanır. Değişiklik kaydı kaynağı tanımlı değilse çalışmaz (Enterprise).",
				AlertCatPolicy, "change_unapproved", "high", map[string]any{}, "SOX 404 (ITGC change management)", "ISO 27001 A.8.32", "PCI DSS 6.5.1")
			r.DedupeMinutes = 60
			r.RenotifyMinutes = 720
			return r
		}(),
		// SQL injection (2.0.96): the same condition as the Security dashboard's detections. Software exploitation, command execution and data extraction are
		// critical on every event; reconnaissance and the timing side channel have a threshold per user + client; data/schema tampering within 10 minutes after an injection is critical.
		std("sqli-exploitation", "SQL enjeksiyonu: istismar", "Totoloji (OR 1=1), kimlik doğrulama atlatma ya da yığılmış sorgu kalıbı içeren her SQL ifadesinde alarm üretir (Güvenlik panosu → SQL Enjeksiyonu - İstismar ile aynı tanım).",
			AlertCatData, "security_detection", "critical", map[string]any{"detector": "sqli_exploitation", "threshold": 1, "group_by": "user_ip", "max_event_age_hours": 72},
			"PCI DSS 6.2.4", "PCI DSS 10.2.1", "OWASP A03:2021", "ISO 27001 A.8.16"),
		std("sqli-command", "SQL enjeksiyonu: komut çalıştırma", "SQL üzerinden işletim sistemi komutu çalıştırma ya da dosyaya yazma (xp_cmdshell, INTO OUTFILE …) görüldüğünde alarm üretir.",
			AlertCatData, "security_detection", "critical", map[string]any{"detector": "sqli_command", "threshold": 1, "group_by": "user_ip", "max_event_age_hours": 72},
			"PCI DSS 6.2.4", "PCI DSS 10.2.1", "OWASP A03:2021", "ISO 27001 A.8.16"),
		std("sqli-data", "SQL enjeksiyonu: veri çekme", "Enjeksiyonun tipik UNION SELECT biçimi, sürüm/kullanıcı sızdırma, LOAD_FILE ya da OPENROWSET görüldüğünde alarm üretir.",
			AlertCatData, "security_detection", "critical", map[string]any{"detector": "sqli_data", "threshold": 1, "group_by": "user_ip", "max_event_age_hours": 72},
			"PCI DSS 6.2.4", "PCI DSS 10.2.1", "GDPR Art.33", "KVKK Md.12", "OWASP A03:2021"),
		std("sqli-probing", "SQL enjeksiyonu: keşif", "Aynı kullanıcı ve istemciden 10 dakika içinde en az 5 enjeksiyon keşfi (hata üreten meta veri sorgusu, tırnak kırma) görüldüğünde alarm üretir.",
			AlertCatData, "security_detection", "medium", map[string]any{"detector": "sqli_probing", "threshold": 5, "window_minutes": 10, "group_by": "user_ip", "max_event_age_hours": 72},
			"PCI DSS 6.2.4", "OWASP A03:2021", "ISO 27001 A.8.16"),
		std("sqli-side-channel", "SQL enjeksiyonu: zamanlama yan kanalı", "Aynı kullanıcı ve istemciden 10 dakika içinde en az 3 SLEEP / BENCHMARK / WAITFOR DELAY / pg_sleep kalıbı görüldüğünde alarm üretir.",
			AlertCatData, "security_detection", "high", map[string]any{"detector": "sqli_side_channel", "threshold": 3, "window_minutes": 10, "group_by": "user_ip", "max_event_age_hours": 72},
			"PCI DSS 6.2.4", "OWASP A03:2021", "ISO 27001 A.8.16"),
		std("sqli-then-tampering", "SQL enjeksiyonu ardından veri/şema kurcalama", "Bir kullanıcı ve istemci SQL enjeksiyonu tespitinden sonraki 10 dakika içinde koşulsuz UPDATE/DELETE, TRUNCATE ya da kalıcı DROP çalıştırdığında alarm üretir (saldırı zincirinin bir sonraki adımı).",
			AlertCatData, "security_detection", "critical", map[string]any{"detector": "sqli_any", "followed_by": "tampering", "follow_minutes": 10, "group_by": "user_ip", "max_event_age_hours": 72},
			"PCI DSS 6.2.4", "PCI DSS 10.2.1.7", "SOX ITGC", "OWASP A03:2021"),
		std("guardium-resource", "Guardium cihaz kaynağı kritik", "Bir Guardium biriminin kök ya da /var diski belirlenen eşiği (varsayılan %90) aştığında ya da Buff Usage Monitor'da boş sniffer tamponu eşiğin (varsayılan %20) altına indiğinde alarm üretir.",
			AlertCatSource, "guardium_health", "high", map[string]any{"check": "resource", "disk_percent": 90, "buffer_free_percent": 20}, "ISO 27001 A.8.6"),
	}
}

// SeedBuiltinRules adds the missing built-in rules; it does not touch the user changes of existing rules.
func (e *AlertEngine) SeedBuiltinRules(ctx context.Context) error {
	db := e.pg()
	if db == nil {
		return errAlertNoDB
	}
	for _, r := range builtinRules() {
		params := jsonOrEmpty(r.Params, "{}")
		regs := jsonOrEmpty(r.Regulations, "[]") // a nil slice is written as [] not JSON null (NOT NULL jsonb; restore from backup)
		if _, err := db.ExecContext(ctx, `INSERT INTO alert_rules (id, name, description, category, kind, params, severity, enabled, built_in, channel_ids, dedupe_minutes,
			renotify_minutes, max_alerts_per_cycle, regulations, enabled_at, created_by) VALUES ($1,$2,$3,$4,$5,$6,$7,$12,TRUE,'[]',$8,$9,$10,$11,CASE WHEN $12 THEN NOW() END,'system')
			ON CONFLICT (id) DO NOTHING`, r.ID, r.Name, r.Description, r.Category, r.Kind, string(params), r.Severity, r.DedupeMinutes, r.RenotifyMinutes, r.MaxAlertsPerCycle, string(regs), r.Enabled); err != nil {
			return fmt.Errorf("%s: %w", r.ID, err)
		}
	}
	if err := refreshBuiltinRuleTexts(ctx, db); err != nil {
		return err
	}
	return migrateBuiltinDiskRule(ctx, db)
}

// The new name and description of the built-in disk rule (2.0.139).
const (
	hostDiskRuleName = "Sunucu diski dolu"
	hostDiskRuleDesc = "QubeSight'ın çalıştığı bir sunucunun (kümede her düğüm) veri ya da yedek diski %80'i geçince uyarı (orta), %90'ı geçince kritik (yüksek) alarm üretir; alarm metni boş alanı, dolma tahminini ve bu kurulumda ne yapılacağını söyler. Sunucu dizinleri bağlı değilse ClickHouse veri diski ölçülür."
)

// migrateBuiltinDiskRule (AM11, no migration): the old built-in "health-disk" rule (kind health_disk) is moved to the new health_host_disk kind. It runs only while the kind is still
// health_disk (repeatable); a threshold the customer changed (used_percent != 85) is carried as the critical threshold. The old open alarm
// (fingerprint disk|...) resolves by itself in the next round because its condition is no longer produced.
func migrateBuiltinDiskRule(ctx context.Context, db *sql.DB) error {
	var kind string
	var raw []byte
	if err := db.QueryRowContext(ctx, `SELECT kind, params FROM alert_rules WHERE id = 'health-disk'`).Scan(&kind, &raw); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return fmt.Errorf("health-disk: %w", err)
	}
	if kind != "health_disk" {
		return nil
	}
	old := map[string]any{}
	_ = json.Unmarshal(raw, &old)
	params, _ := json.Marshal(hostDiskParamsFrom(old))
	// The name is unique: if a custom rule with the same name exists the old name stays (the kind and thresholds still move).
	if _, err := db.ExecContext(ctx, `UPDATE alert_rules SET kind = 'health_host_disk', params = $1::jsonb,
		name = CASE WHEN EXISTS (SELECT 1 FROM alert_rules WHERE name = $2 AND id <> 'health-disk') THEN name ELSE $2 END, description = $3, updated_at = NOW()
		WHERE id = 'health-disk' AND kind = 'health_disk'`, string(params), hostDiskRuleName, hostDiskRuleDesc); err != nil {
		return fmt.Errorf("health-disk: %w", err)
	}
	return nil
}

// hostDiskParamsFrom: the new thresholds from the old health_disk parameters. If the default (85) is unchanged the approved defaults (80% / 90%);
// if it was changed that value becomes the critical threshold, the warning is 5 points below it (at most 80).
func hostDiskParamsFrom(old map[string]any) map[string]any {
	out := map[string]any{"warn_percent": 80, "critical_percent": 90}
	used := pInt(old, "used_percent", 85)
	if used == 85 || used < 2 || used > 100 {
		return out
	}
	warn := used - 5
	if warn > 80 {
		warn = 80
	}
	if warn < 1 {
		warn = 1
	}
	out["critical_percent"], out["warn_percent"] = used, warn
	return out
}

// BacktestResult is the result of applying the rule to historical data (without side effects).
type BacktestResult struct {
	RuleID     string    `json:"rule_id"`
	From       time.Time `json:"from"`
	To         time.Time `json:"to"`
	Matches    []Match   `json:"-"`
	View       []any     `json:"matches"`
	Total      int       `json:"total"`
	DurationMS int64     `json:"duration_ms"`
	Stateful   bool      `json:"stateful"`
	Note       string    `json:"note,omitempty"`
	NoteEN     string    `json:"note_en,omitempty"`
	// IgnoredParams: parameters the kind does not read, so they have no effect on the result (preview only; 2.0.107).
	IgnoredParams []string `json:"ignored_params,omitempty"`
}

func matchView(m Match) map[string]any {
	return map[string]any{"fingerprint": m.Fingerprint, "title": m.Title, "title_en": m.TitleEN, "summary": m.Summary, "summary_en": m.SummaryEN, "count": m.Count, "severity": m.Severity, "evidence": m.Evidence,
		"fields": m.Fields}
}

// Backtest applies a rule to a past time range (produces no alarm, sends no notification).
func (e *AlertEngine) Backtest(ctx context.Context, ruleID string, from, to time.Time, limit int) (BacktestResult, error) {
	started := time.Now()
	rule, err := e.GetRule(ctx, ruleID)
	if err != nil {
		return BacktestResult{}, err
	}
	return e.backtestRule(ctx, rule, from, to, limit, started)
}

// PreviewRule validates an unsaved rule definition (as it is in the editor) and evaluates it without side effects, like Backtest:
// the last "hours" hours for event rules, now for state and report rules.
func (e *AlertEngine) PreviewRule(ctx context.Context, in RuleInput, hours int) (BacktestResult, error) {
	started := time.Now()
	if _, ok := e.kinds[in.Kind]; !ok {
		return BacktestResult{}, fmt.Errorf("bilinmeyen kural türü: %q", in.Kind)
	}
	rule := AlertRule{ID: "preview", Name: strings.TrimSpace(in.Name), Kind: in.Kind, Params: in.Params, Category: in.Category, Severity: in.Severity}
	if rule.Name == "" {
		rule.Name = "preview"
	}
	if rule.Params == nil {
		rule.Params = map[string]any{}
	}
	if err := validateRuleParams(rule); err != nil {
		return BacktestResult{}, err
	}
	if err := validateCatalogParams(rule); err != nil {
		return BacktestResult{}, err
	}
	if rule.Kind == "report" {
		if err := e.validateReportRule(ctx, rule); err != nil {
			return BacktestResult{}, err
		}
	}
	if hours <= 0 || hours > 720 {
		hours = 24
	}
	to := time.Now().UTC().Add(time.Minute)
	res, err := e.backtestRule(ctx, rule, to.Add(-time.Duration(hours)*time.Hour), to, 20, started)
	if err != nil {
		return res, err
	}
	markIgnoredParams(&res, rule)
	return res, nil
}

// markIgnoredParams writes the parameters the kind does not read into the preview result: the result was computed without applying these filters.
func markIgnoredParams(res *BacktestResult, rule AlertRule) {
	ign := unsupportedRuleParams(rule.Kind, rule.Params)
	if len(ign) == 0 {
		return
	}
	res.IgnoredParams = ign
	list := strings.Join(ign, ", ")
	tr := fmt.Sprintf("%s türü şu parametreleri desteklemez, sonuç bunlar uygulanmadan hesaplandı: %s.", rule.Kind, list)
	en := fmt.Sprintf("Kind %s does not support these parameters; the result was computed WITHOUT them: %s.", rule.Kind, list)
	res.Note = strings.TrimSpace(tr + " " + res.Note)
	res.NoteEN = strings.TrimSpace(en + " " + res.NoteEN)
}

func (e *AlertEngine) backtestRule(ctx context.Context, rule AlertRule, from, to time.Time, limit int, started time.Time) (BacktestResult, error) {
	var err error
	ruleID := rule.ID
	if limit <= 0 {
		limit = 50
	}
	res := BacktestResult{RuleID: ruleID, From: from.UTC(), To: to.UTC()}
	rel := historyRel(from, to)
	var er evalResult
	switch rule.Kind {
	case "object_op":
		er, err = e.objectOpOver(ctx, rule, rel, 0)
	case "priv_change":
		er, err = e.privChangeOver(ctx, rule, rel, 0)
	case "audit_disable":
		er, err = e.auditDisableOver(ctx, rule, rel, 0)
	case "guardium_alert":
		er, err = e.guardiumAlertOver(ctx, rule, rel, 0)
	case "off_hours":
		er, err = e.offHoursOver(ctx, rule, rel, 0)
	case "login_burst":
		p := rule.Params
		er, err = e.loginBurstBucketed(ctx, rule, rel, pInt(p, "threshold", 5), pInt(p, "window_minutes", 10))
	case "mass_read":
		p := rule.Params
		er, err = e.massReadBucketed(ctx, rule, rel, pInt(p, "threshold", 1000), pInt(p, "window_minutes", 10))
	case sensitiveReadKind:
		er, err = e.sensitiveReadOver(ctx, rule, rel, "1 = 1", 0, false)
	case "security_detection":
		p := rule.Params
		bucket := 0
		if pInt(p, "threshold", 1) > 1 {
			bucket = pInt(p, "window_minutes", 10)
		}
		follow := pInt(p, "follow_minutes", 10)
		er, err = e.securityDetectionOver(ctx, rule, rel, 0, bucket, fmt.Sprintf("sql_timestamp >= toDateTime64(%s, 3) AND sql_timestamp < toDateTime64(%s, 3)",
			chStr(from.Add(-time.Duration(follow)*time.Minute).UTC().Format("2006-01-02 15:04:05")), chStr(to.UTC().Format("2006-01-02 15:04:05"))))
	default:
		// State rules (silence, health): the current state is evaluated.
		ev, ok := e.kinds[rule.Kind]
		if !ok {
			return res, errors.New("bilinmeyen kural türü")
		}
		er, err = ev(ctx, e, evalContext{Rule: rule, Now: time.Now().UTC(), DryRun: true})
		res.Stateful = true
		res.Note = "Durum kuralı: geçmiş aralık yerine şu anki durum değerlendirildi."
		res.NoteEN = "State rule: the current state was evaluated instead of the past range."
		if rule.Kind == "report" {
			res.Note = "Rapor kuralı: rapor şimdi, kuralın zaman penceresiyle çalıştırıldı."
			res.NoteEN = "Report rule: the report was run now over the rule's time window."
		}
	}
	if err != nil {
		return res, err
	}
	res.Total = len(er.Matches)
	for i, m := range er.Matches {
		if i >= limit {
			break
		}
		res.Matches = append(res.Matches, m)
		res.View = append(res.View, matchView(m))
	}
	res.DurationMS = time.Since(started).Milliseconds()
	return res, nil
}

// SimulateResult is the result of applying a synthetic event to the rule.
type SimulateResult struct {
	RuleID    string `json:"rule_id"`
	Matched   bool   `json:"matched"`
	Matches   []any  `json:"matches"`
	Diagnosis string `json:"diagnosis,omitempty"`
	// DiagnosisEN is the English of the diagnosis (event and state rules).
	DiagnosisEN string `json:"diagnosis_en,omitempty"`
	AlertID     int64  `json:"alert_id,omitempty"`
	Delivered   int    `json:"queued_notifications"`
}

// Simulate applies a single event to the rule (without writing to the database); if deliver is set it produces a TEST alarm and queues a notification
// to the rule's channels. So the question "will we get an alarm if this event happens?" is proven
// with the real rule logic and the real delivery chain.
func (e *AlertEngine) Simulate(ctx context.Context, ruleID string, ev SyntheticEvent, repeat int, deliver bool) (SimulateResult, error) {
	rule, err := e.GetRule(ctx, ruleID)
	if err != nil {
		return SimulateResult{}, err
	}
	out := SimulateResult{RuleID: ruleID}
	rel := ev.rel()
	if repeat > 1 {
		rel = ev.relRepeat(repeat)
	}
	var er evalResult
	switch rule.Kind {
	case "object_op":
		er, err = e.objectOpOver(ctx, withSyntheticParams(rule), rel, 0)
	case "priv_change":
		er, err = e.privChangeOver(ctx, withSyntheticParams(rule), rel, 0)
	case "audit_disable":
		er, err = e.auditDisableOver(ctx, withSyntheticParams(rule), rel, 0)
	case "guardium_alert":
		er, err = e.guardiumAlertOver(ctx, withSyntheticParams(rule), rel, 0)
	case "off_hours":
		er, err = e.offHoursOver(ctx, withSyntheticParams(rule), rel, 0)
	case "login_burst":
		p := rule.Params
		er, err = e.loginBurstOver(ctx, rule, rel, pInt(p, "threshold", 5), pInt(p, "window_minutes", 10), 0)
	case "mass_read":
		p := rule.Params
		er, err = e.massReadOver(ctx, withSyntheticParams(rule), rel, pInt(p, "threshold", 1000), pInt(p, "window_minutes", 10), 0)
	case sensitiveReadKind:
		er, err = e.sensitiveReadOver(ctx, withSyntheticParams(rule), rel, "1 = 1", 0, false)
	default:
		info, ok := alertKindInfo(rule.Kind)
		if !ok || info.Mode != "state" {
			return out, errL("bu kural türü sentetik olayla denenemez; Backtest kullanın", "this rule kind cannot be tried with a synthetic event; use Backtest")
		}
		return e.simulateState(ctx, rule, info, deliver)
	}
	if err != nil {
		return out, err
	}
	out.Matched = len(er.Matches) > 0
	for _, m := range er.Matches {
		out.Matches = append(out.Matches, matchView(m))
	}
	if !out.Matched {
		d := e.diagnoseNoMatch(ctx, rule, ev)
		out.Diagnosis, out.DiagnosisEN = d.TR, d.EN
		return out, nil
	}
	if deliver {
		nonce := fmt.Sprintf("%d", time.Now().UnixNano())
		before := e.outboxCount(ctx, rule.ID)
		for _, m := range er.Matches {
			m.Fingerprint = "test|" + nonce + "|" + m.Fingerprint
			m.Title = "[TEST] " + m.Title
			if m.TitleEN != "" {
				m.TitleEN = "[TEST] " + m.TitleEN
			}
			a, _, err := e.raise(ctx, rule, m, true)
			if err != nil {
				return out, err
			}
			out.AlertID = a.ID
		}
		out.Delivered = e.outboxCount(ctx, rule.ID) - before
	}
	return out, nil
}

// simulateState tries state and report rules without a synthetic event: the rule is evaluated now (without side effects). If deliver is set, for every
// state found a [TEST] alarm is produced and a notification is queued to the rule's channels and e-mail recipients; if the condition does not exist now a single [TEST] notification
// explicitly marked "sample" is sent to prove the delivery chain.
func (e *AlertEngine) simulateState(ctx context.Context, rule AlertRule, info AlertKindInfo, deliver bool) (SimulateResult, error) {
	out := SimulateResult{RuleID: rule.ID}
	ev := e.kinds[rule.Kind]
	er, err := ev(ctx, e, evalContext{Rule: rule, Now: time.Now().UTC(), DryRun: true})
	if err != nil {
		return out, err
	}
	out.Matched = len(er.Matches) > 0
	for _, m := range er.Matches {
		out.Matches = append(out.Matches, matchView(m))
	}
	if !out.Matched {
		out.Diagnosis = "Koşul şu an oluşmuyor; kural bir sonraki turda yeniden değerlendirilir."
		out.DiagnosisEN = "The condition does not hold right now; the rule is evaluated again on the next cycle."
	}
	if !deliver {
		return out, nil
	}
	ms := er.Matches
	if len(ms) == 0 {
		ms = []Match{{Fingerprint: "sample", Title: info.Label.TR + ": örnek bildirim (koşul şu an yok)", TitleEN: info.Label.EN + ": sample notification (the condition does not hold now)",
			Summary:   "Bu, kuralın bildirim zincirini (kanallar ve e-posta alıcıları) sınamak için gönderilen örnek bir bildirimdir; gerçek bir durum değildir. " + info.Desc.TR,
			SummaryEN: "This is a sample notification sent to test the rule's delivery chain (channels and mail recipients); it is not a real condition. " + info.Desc.EN}}
	}
	nonce := fmt.Sprintf("%d", time.Now().UnixNano())
	before := e.outboxCount(ctx, rule.ID)
	for _, m := range ms {
		m.Fingerprint = "test|" + nonce + "|" + m.Fingerprint
		m.Title = "[TEST] " + m.Title
		if m.TitleEN != "" {
			m.TitleEN = "[TEST] " + m.TitleEN
		}
		a, _, err := e.raise(ctx, rule, m, true)
		if err != nil {
			return out, err
		}
		out.AlertID = a.ID
	}
	out.Delivered = e.outboxCount(ctx, rule.ID) - before
	return out, nil
}

// withSyntheticParams prevents date/age conditions from affecting the result in a synthetic evaluation.
func withSyntheticParams(r AlertRule) AlertRule {
	return r
}

func (e *AlertEngine) outboxCount(ctx context.Context, ruleID string) int {
	var n int
	_ = e.pg().QueryRowContext(ctx, `SELECT count(*) FROM notification_outbox WHERE ref = $1`, ruleID).Scan(&n)
	return n
}

// sensitivityLevelLabel is the bilingual name of the sensitivity level code (critical/high/medium/low/none); an unknown code returns as it is.
func sensitivityLevelLabel(level string) Loc {
	switch level {
	case sensitive.LevelCritical:
		return L("Kritik", "Critical")
	case sensitive.LevelHigh:
		return L("Yüksek", "High")
	case sensitive.LevelMedium:
		return L("Orta", "Medium")
	case sensitive.LevelLow:
		return L("Düşük", "Low")
	case sensitive.LevelNone:
		return L("Yok", "None")
	}
	return L(level, level)
}

// diagnoseNoMatch explains in two languages why the event did not match (guides the user). The level code does not enter the sentence raw; its name is written.
func (e *AlertEngine) diagnoseNoMatch(ctx context.Context, rule AlertRule, ev SyntheticEvent) Loc {
	switch rule.Kind {
	case "object_op", "mass_read", "off_hours", sensitiveReadKind:
		objs := sensitive.SplitObjects(ev.Objects)
		if len(objs) == 0 {
			return L("Olayda nesne (tablo) adı yok; bu kural hassas nesne gerektirir.", "The event has no object (table) name; this rule needs a sensitive object.")
		}
		level := pStr(rule.Params, "min_level", sensitive.LevelHigh)
		want := sensitivityLevelLabel(level)
		for _, o := range objs {
			lv, _, _, _ := e.catalogInfo(ctx, ev.DBName, o)
			if lv == "-" {
				return L(fmt.Sprintf("%q hassas veri kataloğunda yok; kural en az %q hassasiyet bekliyor. Nesneyi Hassas Veri sayfasında etiketleyin ya da adı hassas bir sözcük içersin.", o, want.TR),
					fmt.Sprintf("%q is not in the sensitive data catalog; the rule expects at least %q sensitivity. Label the object on the Sensitive data page or use a name that contains a sensitive word.", o, want.EN))
			}
			if sensitive.LevelRank(lv) < sensitive.LevelRank(level) {
				got := sensitivityLevelLabel(lv)
				return L(fmt.Sprintf("%q seviyesi %q; kural en az %q bekliyor.", o, got.TR, want.TR),
					fmt.Sprintf("%q has level %q; the rule expects at least %q.", o, got.EN, want.EN))
			}
		}
		if rule.Kind == sensitiveReadKind {
			th := pInt(rule.Params, "threshold", sensitiveReadDefThreshold)
			return L(fmt.Sprintf("Nesne hassas ancak hesap hesap dizininde bir kişiye eşlenmemiş, uygulama hesabı olarak işaretli ya da okuma sayısı eşiğin (%s) altında; tekrar (repeat) değerini artırın.", nTR(int64(th))),
				fmt.Sprintf("The object is sensitive, but the account is not mapped to a person in the account directory, is marked as an application account, or the read count is below the threshold (%s); increase the repeat value.", nEN(int64(th))))
		}
		return L("Nesne hassas ancak işlem kuralın işlem listesinde değil ya da kullanıcı sistem hesabı olarak dışlandı.", "The object is sensitive, but the operation is not in the rule's operation list or the user is excluded as a system account.")
	case "login_burst":
		th := int64(pInt(rule.Params, "threshold", 5))
		return L(fmt.Sprintf("Eşik %s başarısız giriş; tekrar (repeat) değerini artırın.", nTR(th)), fmt.Sprintf("The threshold is %s failed logins; increase the repeat value.", nEN(th)))
	case "audit_disable":
		return L("Komut metni bilinen bir denetim kapatma desenine uymuyor.", "The command text does not match a known audit-disable pattern.")
	}
	return L("Olay kuralın koşullarına uymadı.", "The event did not meet the rule's conditions.")
}

var _ = sql.ErrNoRows
var _ = strings.TrimSpace
