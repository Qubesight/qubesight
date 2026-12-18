// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// guardWs - Turkish part (hardcoded strings in GuardiumWorkspace.tsx not covered by the core guardium.*
// section).

const guardWs = {
  guardWs: {
    col: {
      name: 'Ad',
      status: 'Durum',
      cmAddress: 'CM adresi',
      cliUser: 'CLI kullanıcısı',
      api: 'REST API',
      server: 'Sunucu',
      protocol: 'Protokol',
      directory: 'Dizin',
      secrets: 'Gizli anahtar',
      actionsFor: '{name} eylemleri',
    },
    // Directory discovery
    discoverFail: 'Keşif başarısız',
    discoverError: 'Dizin keşfi hatası',
    serverAndPassRequired: 'Sunucu ve şifre gereklidir',

    // Health data / Inspection Engine
    healthFetchFail: 'Guardium sağlık verisi alınamadı',
    engineApplyFail: 'Inspection Engine ayarı uygulanamadı',
    engineApplyPartial: 'Inspection Engine ayarı uygulandı; {n} kolektör yeniden başlatılamadı.',
    engineApplyOk: 'Inspection Engine ayarı uygulandı ve kolektörler sırayla yeniden başlatıldı.',
    engineFixConfirmTitle: 'Kolektörler yeniden başlatılsın mı?',
    engineFixConfirmBody: 'Inspection Engine ayarı {cm} yöneticisine bağlı şu kolektörlere uygulanır ve her biri sırayla yeniden başlatılır:\n{list}',
    engineFixConfirmAccept: 'Uygula ve yeniden başlat',

    // Default archive environment names (human-readable names saved to the backend)
    archiveEnvSuffix: ' Arşiv',
    localArchiveName: 'Yerel Arşiv',
    archiveHostNamed: 'Arşiv-{host}',

    // Sihirbaz / bootstrap bildirimleri
    wizDoneDetail: '{n} arşiv',
    streamStartFail: 'Yanıt akışı başlatılamadı',
    partialSetupNotice: 'Guardium bağlantısı kaydedildi; bazı isteğe bağlı kurulum adımları tamamlanmadı.',
    archiveSaveFail: 'Arşiv ortamı kaydedilemedi: {msg}',

    // Grup senkronizasyonu
    groupSyncTitle: 'Guardium grupları kopyalansın mı?',
    groupSyncConfirm: 'Grup adları, üyeleri ve tipleri birebir QubeSight\'a kopyalanır. Atlarsanız daha sonra Gruplar sekmesinden kopyalayabilirsiniz.',
    groupSyncAccept: 'Grupları kopyala',
    groupSyncSkip: 'Şimdilik atla',
    groupSyncFailed: 'Grup senkronizasyonu başlatılamadı',
    groupSyncAlreadyRunning: 'Grup senkronizasyonu zaten çalışıyor',
    groupSyncStarted: 'Guardium grupları arka planda birebir kopyalanıyor (isim/tip/üyeler)',
    groupSyncProgressHint: 'İlerlemeyi Gruplar sayfasından izleyebilirsiniz',

    // Silme onay/bildirimleri
    deleteIntegrationFail: '{ip} entegrasyonu silinemedi',
    deleteIntegrationOk: '{ip} entegrasyonu silindi',
    confirmDeleteEnvTitle: '"{name}" arşiv ortamı silinsin mi?',
    confirmDeleteEnv: 'Ortam ve dosya kayıtları silinir. Bu işlem geri alınamaz.',
    deleteEnvFail: '{name} arşiv ortamı silinemedi',
    deleteEnvOk: '{name} arşiv ortamı silindi',

    // Connected sources list
    fallbackArchiveName: 'Guardium Arşivi ({host})',
    secretCount: '{n} gizli anahtar',
    // The archive environment connection is not polled continuously: the badge only says it is defined.
    archiveConfigured: 'Tanımlı',
    archiveConfiguredHint: 'Kayıtlı; bağlantı tarama ve geri yükleme sırasında sınanır',

    // Health check section
    healthDetailsTitle: 'Ayrıntılı telemetri ve topoloji',
    healthDetailsDesc: 'Topoloji haritası, SNMP ve Buff Usage grafikleri, motor ayarları ve en iyi uygulama denetimi',
    healthCheckTitle: 'Sağlık kontrolü',
    sub: { overview: 'Özet', telemetry: 'Telemetri (SNMP, Buff)', topology: 'Topoloji', checks: 'Sağlık denetimi' },
    healthCheckDesc: 'En iyi uygulama denetimi {n} dakikada bir güncellenir.',
    healthRefreshTitle: 'Sağlık görünümünü yenile',
    refresh: 'Yenile',
    healthLoading: 'Sağlık verisi okunuyor…',
    healthWaiting: 'Sağlık verisi bekleniyor.',

    // CLI password prompt (engine restart)
    cliPassRequiredTitle: 'CLI parolası gerekli',
    cliPassRequiredDesc: '{ip} için kayıtlı CLI parolası yok. Yeniden başlatma işlemi kolektörlerde sırayla çalıştırılacak.',
    cliPassWarning: 'Parola yalnızca bu işlem sırasında kullanılır; kalıcı olarak kaydedilmez.',
    cliUserLabel: 'CLI kullanıcısı',
    cliPassLabel: 'CLI parolası',
    applyAndRestart: 'Ayarı uygula ve yeniden başlat',

    // Wizard source cards
    ehSourceDesc: 'Event Hubs (Kafka protokolü) üzerinden veritabanı olay akışı',
    kinesisSourceDesc: 'RDS/Aurora → CloudWatch Logs → Kinesis Data Streams üzerinden audit akışı',
    roadmapDamName: 'Diğer DAM platformları',
    roadmapVaultName: 'Veritabanı denetim kasaları',
    roadmapDamDesc: 'DAM ve WAF audit günlükleri',
    roadmapVaultDesc: 'Merkezi veritabanı denetim kasası',
    syslogAllowlistDesc: 'Ayrı kurulum gerekmez; gönderen adresler Veri Kaynakları → Erişim izni sayfasında izinlenir.',

    // SSH host key confirmation (Guardium CLI, archive server)
    sshHostKeyUnknownTitle: '{address} SSH anahtarını onaylayın',
    sshHostKeyChangedTitle: '{address} SSH anahtarı değişti',
    sshHostKeyAccept: 'Anahtarı onayla',
    sshHostKeyUnknown:
      '{address} SSH sunucusunun anahtarı henüz onaylanmadı; parola gönderilmedi.\n\nParmak izi ({type}):\n{fp}\n\nSunucu yöneticisinden doğrulayın (ssh-keyscan çıktısıyla karşılaştırabilirsiniz). Onaylarsanız anahtar sabitlenir ve bağlantı yeniden denenir.',
    sshHostKeyChanged:
      '{address} SSH sunucusunun anahtarı onaylanandan farklı; parola gönderilmedi. Sunucu yeniden kurulmadıysa bu bir saldırı olabilir.\n\nYeni parmak izi ({type}):\n{fp}\n\nYalnız sunucu yöneticisiyle doğruladıysanız onaylayın; yeni anahtar eskisinin yerine sabitlenir.',
    sshHostKeyRejected: 'SSH host anahtarı onaylanmadı; bağlantı kurulmadı.',
    subLabel: 'Sağlık görünümü',
  },
};

export default guardWs;
