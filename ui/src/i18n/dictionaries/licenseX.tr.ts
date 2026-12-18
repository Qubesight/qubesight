// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// licenseX - Turkish part (hardcoded strings in src/components/settings/LicenseView.tsx not covered by the core license.*
// section).

const licenseX = {
  licenseX: {
    sub: { overview: 'Lisans durumu ve yükleme' },
    // Offline aktivasyon
    offlineRequired: 'Lütfen bir .lic lisans dosyası seçin veya geçerli bir lisans belirteci girin.',
    offlineValidateFail: 'Lisans doğrulama başarısız oldu',
    offlineUnexpectedError: 'Lisans yüklenirken beklenmeyen bir hata oluştu.',

    // Marketplace aktivasyon
    marketRequired: 'Abonelik No (Subscription ID) ve Plan Kodu (Plan ID) alanları zorunludur.',
    marketValidateFail: 'Marketplace abonelik doğrulama başarısız oldu',
    marketUnexpectedError: 'Marketplace aboneliği doğrulanırken beklenmeyen bir hata oluştu.',

    // Metering (usage reporting)
    meteringFlushFail: 'Kullanım senkronizasyonu başarısız',
    meteringFlushUnexpected: 'Kullanım senkronizasyonunda hata oluştu.',
    meteringSyncedShort: 'Gönderildi',
    meteringQueued: '{n} kuyrukta',

    // Time/grace banners
    graceBannerBody: 'Lisans süreniz doldu, ancak sistem tolerans süresi içinde çalışmaya devam ediyor. Kesintisiz izleme için lütfen yeni bir lisans yükleyin ({n} gün kaldı).',
    expiredBannerBody: 'Mevcut lisansınızın ve tolerans süresinin tamamı dolmuştur. Kurumsal yetkiler kısıtlanmış olabilir.',

    // Status card details
    daysUnit: '{n} gün',
    endsOn: 'Bitiş: {d}',
    offerLabel: 'Teklif',
    uploadAcceptedOver: 'Lisans etkinleştirildi, ancak {m} veritabanını kapsıyor; şu an {c} veritabanı izleniyor. Log alımı sürüyor, veri kaybı yok; aşım uyarısı daha büyük bir lisans yüklenene kadar kalır.',
    statusLoading: 'Lisans durumu yükleniyor…',
    statusLoadFailed: 'Lisans durumu alınamadı. Yenile ile tekrar deneyin.',
    trialOffer: '30 günlük lisans',
    limitOf: '/ {n} limit',
    usagePercentLabel: 'Kullanım oranı',
    unconstrainedDesc: 'Bu kurulumda izlenen veritabanı sunucusu sayısı için sınır yok (Community Edition, kullanım bazlı ya da sınırsız kurumsal sözleşme).',
    nodeBindingsFree: 'Düğüm ve pod ölçekleme serbesttir (küme genelinde geçerli)',
    noEntitlements: 'Yetki kaydı bulunamadı.',
    defaultMessage: 'QubeSight lisanslama etkin.',

    // Permission / role warning
    readonlyRoleNotice: 'Lisansı yalnız yönetici değiştirebilir; rolünüz ({role}) salt okunur.',

    // File upload area
    selectedFile: 'Seçilen dosya:',
    clickToChange: 'Değiştirmek için tıklayın',
    licFormatHint: 'Dijital imzalı .lic dosyası',

    // Audit tablosu
    auditCount: '{n} kayıt',
    systemActor: 'sistem',

    // Definition of the monitored database count (Go: license.MonitoredWindowDays, metadata.CountMonitoredDatabases)
    monitoredHint: 'Loglarda son {n} günde etkinliği görülen veritabanı sunucuları (motor + adres + port); lisans sınırı bu sayıya uygulanır.',

    // Counterparts of Go's status messages (message_code)
    badgeCommunity: 'Community Edition',
    detail: {
      restActivated: 'REST API üzerinden etkinleştirildi',
      validationFailed: 'Doğrulama başarısız: {error}',
      overLimit: 'Etkin veritabanı sayısı ({count}) lisans sınırını ({limit}) aşıyor',
      activatedEdition: '{edition} sürümü etkinleştirildi, müşteri: {customer} (sınır: {limit} veritabanı)',
      marketplaceFailed: 'Pazaryeri aboneliği doğrulanamadı ({provider}): {error}',
      overPlanLimit: 'Etkin veritabanı sayısı ({count}) pazaryeri planı sınırını ({limit}) aşıyor',
      activatedSubscription: '{provider} aboneliği {id} etkinleştirildi (plan: {plan}, teklif: {offer})',
    },
    msg: {
      over_entitlement: 'Lisans kapsamı aşıldı: {c} izlenen veritabanı, lisans {m} veritabanını kapsıyor. Log alımı sürüyor, veri kaybı yok; uyarı yeni lisans yüklenene kadar kalır. Daha büyük lisans için sağlayıcınıza başvurun.',
      trial: 'Enterprise lisans süresi sürüyor: {d} gün kaldı. Bitince Event Hub, Kinesis ve CloudWatch Logs alımı kayıpsız duraklar (olaylar kaynakta bekler); lisans yüklenince kaldığı yerden sürer.',
      community: 'Ticari lisans yüklü değil; Community Edition kipinde çalışıyor.',
      active: 'Lisans etkin ve geçerli.',
      grace: 'Lisans süresi doldu; {n} günlük tolerans süresi içinde çalışıyor.',
      expired: 'Lisans süresi doldu; Community Edition kipinde çalışıyor. Geçmiş loglar erişilebilir. Enterprise bulut alımı (Event Hub, Kinesis, CloudWatch Logs) kayıpsız duraklar (olaylar kaynakta bekler) ve lisans yüklenince sürer; syslog, Kafka, Filebeat ve Guardium alımı devam eder.',
      marketplace_unverified: '{p} yetkisi uzun süredir doğrulanamadı; bir sonraki başarılı denetime kadar Enterprise özellikleri devre dışı. Enterprise bulut alımı (Event Hub, Kinesis, CloudWatch Logs) kayıpsız duraklar (olaylar kaynakta bekler) ve lisans yüklenince sürer; syslog, Kafka, Filebeat ve Guardium alımı devam eder.',
      trial_ended: 'Enterprise lisans süresi {e} tarihinde bitti; Community Edition kipinde çalışıyor. Enterprise bulut alımı (Event Hub, Kinesis, CloudWatch Logs) kayıpsız duraklar (olaylar kaynakta bekler) ve lisans yüklenince sürer; syslog, Kafka, Filebeat ve Guardium alımı devam eder.',
      aws_pending: 'AWS Marketplace yetkisi henüz doğrulanmadı; doğrulanana kadar Enterprise özellikleri devre dışı. Enterprise bulut alımı (Event Hub, Kinesis, CloudWatch Logs) kayıpsız duraklar (olaylar kaynakta bekler) ve lisans yüklenince sürer; syslog, Kafka, Filebeat ve Guardium alımı devam eder.',
      aws_denied: 'Bu ürün için etkin bir AWS Marketplace yetkisi yok; Community Edition kipinde çalışıyor. Enterprise bulut alımı (Event Hub, Kinesis, CloudWatch Logs) kayıpsız duraklar (olaylar kaynakta bekler) ve lisans yüklenince sürer; syslog, Kafka, Filebeat ve Guardium alımı devam eder.',
      azure_pending: 'Bu VM\'in Azure Marketplace planı henüz doğrulanmadı (örnek meta verisi); doğrulanana kadar Enterprise özellikleri devre dışı. Enterprise bulut alımı (Event Hub, Kinesis, CloudWatch Logs) kayıpsız duraklar (olaylar kaynakta bekler) ve lisans yüklenince sürer; syslog, Kafka, Filebeat ve Guardium alımı devam eder.',
      azure_community_plan: 'Bu VM, Enterprise içermeyen bir Azure Marketplace planından (ör. community) kuruldu; Community Edition kipinde çalışıyor. Enterprise bulut alımı (Event Hub, Kinesis, CloudWatch Logs) kayıpsız duraklar (olaylar kaynakta bekler) ve lisans yüklenince sürer; syslog, Kafka, Filebeat ve Guardium alımı devam eder. Enterprise için lisans yükleyin ya da Enterprise planla yeniden kurup yedekten dönün.',
      marketplace_ended: '{p} yetkisi sona erdi; Enterprise özellikleri devre dışı. Enterprise bulut alımı (Event Hub, Kinesis, CloudWatch Logs) kayıpsız duraklar (olaylar kaynakta bekler) ve lisans yüklenince sürer; syslog, Kafka, Filebeat ve Guardium alımı devam eder. Kayıtlı veri etkilenmez.',
    },

    // AWS Marketplace yetki denetimi (License Manager)
    // Enterprise ingest sources that pause when there is no license (Event Hub, Kinesis, CloudWatch Logs screens)
    pausedSrc: {
      title: 'Duraklatıldı — Enterprise özelliği',
      body: 'Bu kaynaklar silinmedi ve bozuk değil: okuma kayıpsız durdu, konum ilerlemiyor; olaylar {where} saklama süresi boyunca bekliyor. Bunlar Enterprise özelliğidir: FK Labs Enterprise aboneliğinin lisans anahtarı Ayarlar > Lisans\'a girilince okuma kaldığı yerden kendiliğinden sürer; bu arada yapılandırma salt okunurdur.',
      where: { eventhub: "Event Hub'da", kinesis: 'Kinesis akışında', cloudwatch: 'CloudWatch günlük grubunda' },
      since: 'duraklama başlangıcı: {t}',
      readers: '{n} okuyucu',
      noRecord: 'okuma devre dışıydı ya da duraklama kaydı henüz gelmedi',
      cta: 'Lisans yükle',
    },
    banner: {
      trialTitle: 'Enterprise lisans süresi {n} gün içinde bitiyor',
      trialBody: 'Bittiğinde Event Hub, Kinesis ve CloudWatch Logs alımı duraklar (veri kaybolmaz, olaylar kaynakta bekler); syslog, Filebeat ve Guardium alımı sürer. Lisans için:',
      pausedTitle: 'Enterprise özelliği: {n} alım kaynağı duraklatıldı',
      pausedBody: 'Olaylar kaynakta bekliyor ve kaybolmuyor; Enterprise lisans anahtarı Ayarlar > Lisans\'a girilince okuma kaldığı yerden sürer. Lisans için:',
      cta: 'Lisans',
      overTitle: 'Lisans kapsamı aşıldı: {c}/{m} izlenen veritabanı',
      overBody: 'Log alımı sürüyor, veri kaybı yok. Bu uyarı daha büyük bir lisans yüklenene kadar kalır.',
      overAzure: 'Mevcut Azure VM\'inin planı değiştirilemez: yükseltme lisans dosyasıyla (özel teklif) ya da daha büyük planla yeniden kurulum ve yedekten dönüşle olur.',
      overUpgrade: 'Yükseltme lisansı için:',
      overSimulated: '(test sınırı)',
      more: '+{n} daha',
    },
    mp: {
      title: 'AWS Marketplace yetkisi',
      verified: 'Doğrulandı',
      denied: 'Etkin yetki yok',
      unreachable: 'Denetlenemedi',
      pending: 'Henüz denetlenmedi',
      checkNow: 'Şimdi denetle',
      checking: 'Denetleniyor…',
      checkFail: 'Yetki denetimi başarısız',
      entitled: 'Satın alınan veritabanı',
      monitored: 'İzlenen veritabanı',
      lastCheck: 'Son başarılı denetim',
      enterpriseUntil: 'Enterprise özellikleri etkin kalacağı son an',
      over: '{m} veritabanı izleniyor, {n} satın alındı. İzleme sürüyor; sözleşmeyi AWS Marketplace\'te genişletin.',
      errorPrefix: 'Son hata:',
      failSafe: 'AWS License Manager üzerinden saatte bir denetlenir. Sonuç yalnız Enterprise özelliklerini açıp kapatır: Community alımı, saklama ve kayıtlı veri asla durmaz; Enterprise devre dışıyken Event Hub, Kinesis ve CloudWatch Logs alımı kayıpsız duraklar. AWS\'ye ulaşılamazsa Enterprise son başarılı denetimden sonra 14 gün etkin kalır; etkin sözleşme yoksa 72 saat sonra kapanır.',
      cloudGeneric: 'pazaryeri',
      azTitle: 'Azure Marketplace planı',
      azDenied: 'Enterprise planı değil',
      azOver: '{m} veritabanı izleniyor, plan {n} veritabanını kapsıyor. İzleme sürüyor; mevcut VM\'in planı değiştirilemez: lisans dosyasıyla (özel teklif) yükseltin ya da büyük planla yeniden kurup yedekten dönün.',
      azFailSafe: 'Bu VM\'in Azure örnek meta verisinden (kurulum planı) saatte bir okunur. Sonuç yalnız Enterprise özelliklerini açıp kapatır: Community alımı ve kayıtlı veri asla durmaz; Enterprise devre dışıyken Event Hub, Kinesis ve CloudWatch Logs alımı kayıpsız duraklar. Meta veri okunamazsa Enterprise son başarılı okumadan sonra 14 gün etkin kalır.',
    },

    // License entitlements (Go: license.LicenseClaims.Entitlements, Community defaults in license/manager.go); an unknown id is shown raw
    ent: {
      all: 'Bütün kurumsal özellikler',
      core_ingest: 'Temel log alımı',
      clickhouse_query: 'Log sorgulama ve raporlama',
      guardium_sync: 'Guardium senkronizasyonu',
      sso: 'Tek oturum açma (SSO)',
      restore_analysis: 'Arşiv geri yükleme analizi',
      compliance_reporting: 'Uyum raporlama',
    },

    // Audit record actions
    action: {
      activate: 'Etkinleştirme',
      reject: 'Reddedildi',
    },
  },
};

export default licenseX;
