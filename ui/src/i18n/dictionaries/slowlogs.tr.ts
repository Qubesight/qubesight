// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// slowlogs - Turkish part. Stream sources -> Slow-operation logs (src/components/streams/SlowLogsView.tsx) and Dashboards -> Slow queries
// (src/components/dashboards/SlowQueries.tsx), 2.0.101.

const slowlogs = {
  slowlogs: {
    lead: 'Yavaş işlem loglarını türe göre açın.',
    offByDefaultShort: 'Hepsi varsayılan olarak devre dışı.',
    settingsTitle: 'Alım ayarları',
    title: 'Yavaş sorgular',
    sub: 'Uzun süren komutları ve sürelerini toplar; performans ve olağandışı veri çekme tespiti için.',
    info: 'Denetim logları süreyi ve satır sayısını her yerde taşımaz. Yavaş işlem logunu da gönderirseniz QubeSight her ölçümü aynı oturumun SQL olayına bağlar ("türetilmiş" rozeti). Olay tablosuna yazılmaz.',
    offByDefault: 'Hepsi varsayılan devre dışı: kaynakta hacmi büyütür; devre dışıyken gelen satırlar yazılmaz.',
    written24h: 'Son 24 saatte yazılan',
    dropped24h: 'Yazılmayan',
    enabled: 'Etkin',
    disabled: 'Devre dışı',
    howTo: 'Nasıl açılır?',
    hideHowTo: 'Adımları gizle',
    save: 'Kaydet',
    saving: 'Kaydediliyor…',
    saved: 'Kaydedildi. İşçiler 30 saniye içinde uygular.',
    saveFailed: 'Kaydedilemedi: {error}',
    adminOnly: 'Değiştirmek için yönetici olmalısınız.',
    rate: 'Hız sınırı (tür başına, işçi başına, saniyede)',
    rateHint: '0 = varsayılan ({n}/sn). Aşılırsa fazlası yazılmaz, sayılır.',
    prefixTitle: 'PostgreSQL log_line_prefix (Azure esnek sunucu)',
    prefixHint:
      'Sunucuda önek değiştirdiyseniz buraya aynısını yazın; program (%a) ve istemci makine (%h) bilgisi de okunur. Boşsa varsayılan önek (%t-%c-) ve RDS öneki kullanılır. %a güvenlik için en sonda olmalı ve ardından ayraç gelmeli.',
    prefixUseRecommended: 'Önerilen öneki kullan',
    kinds: {
      pg_duration: 'PostgreSQL süre satırları',
      mysql_slow: 'MySQL / MariaDB yavaş sorgu logu',
      mongo_slow: 'MongoDB yavaş işlemler',
    },
    kindDesc: {
      pg_duration: 'log_min_duration_statement / log_duration satırları: ifadenin süresi.',
      mysql_slow: 'Query_time, Lock_time, Rows_sent, Rows_examined.',
      mongo_slow: 'durationMillis, nreturned, docsExamined, keysExamined, planSummary.',
    },
    platforms: { azure: 'Azure', rds: 'AWS RDS / Aurora', self: 'Kendi sunucunuz' },
    steps: {
      pg_duration: {
        azure: [
          'Sunucu parametreleri: log_min_duration_statement = 1000 (ms; daha düşük değer yalnız sorun giderirken).',
          'Tanılama ayarları: PostgreSQLLogs kategorisi zaten denetim için kullandığınız Event Hub\'a gidiyor; ek ayar gerekmez.',
          'İsterseniz log_line_prefix\'i aşağıdaki önerilen önekle değiştirip buraya da yazın (program ve makine adı için).',
        ],
        rds: [
          'Parametre grubu: log_min_duration_statement = 1000 (ms).',
          'Instance → Modify → Log exports: "PostgreSQL log" seçili olsun (CloudWatch).',
          'QubeSight\'ta ilgili CloudWatch / Kinesis kaynağı bu log grubunu zaten okuyor.',
        ],
        self: ['postgresql.conf: log_min_duration_statement = 1000 ve log_line_prefix\'i buraya da yazın; logu syslog ile gönderin.'],
      },
      mysql_slow: {
        azure: [
          'Sunucu parametreleri: slow_query_log = ON, long_query_time = 1.',
          'Tanılama ayarları: MySqlSlowLogs kategorisini denetim için kullandığınız Event Hub\'a ekleyin.',
        ],
        rds: [
          'Parametre grubu: slow_query_log = 1, long_query_time = 1, log_output = FILE.',
          'Instance → Modify → Log exports: "Slow query log" seçin (/aws/rds/instance/<ad>/slowquery).',
          'QubeSight CloudWatch kaynağına bu log grubunu ekleyin.',
        ],
        self: [
          'my.cnf: slow_query_log = 1, long_query_time = 1, slow_query_log_file = /var/log/mysql/slow.log.',
          'Filebeat\'e bu dosyayı ekleyin; çok satırlı birleştirme "# Time:" ya da "# User@Host:" satırıyla başlar.',
        ],
      },
      mongo_slow: {
        azure: ['Azure Cosmos DB for MongoDB: gerek yok, süre denetim kaydında geliyor.'],
        rds: ['Amazon DocumentDB / Atlas: akış olarak gönderilmiyor (kapsam dışı).'],
        self: [
          'Çalışırken: db.setProfilingLevel(0, { slowms: 100 }) — profil koleksiyonu dolmaz, 100 ms\'yi aşan işlemler mongod.log\'a "Slow query" olarak yazılır.',
          'Kalıcı: mongod.conf → operationProfiling: { mode: off, slowOpThresholdMs: 100 }.',
          'Filebeat\'e mongod.log\'u (denetim dosyasından ayrı) ekleyin.',
        ],
      },
    },
    dash: {
      title: 'Yavaş sorgular',
      intro: 'En yavaş SQL kalıpları; sabit değerler görünmez ("?" ile gösterilir).',
      introInfo: 'Yavaş işlem loglarından ve PostgreSQL süre satırlarından en yavaş SQL kalıpları. Değerler (TCKN, kart no…) görünmez: sabitler "?" ile gösterilir.',
      empty: 'Bu pencerede yavaş işlem ölçümü yok.',
      emptyHint: 'Akış Kaynakları → Yavaş işlem logları\'ndan açın ve veritabanınızda logu etkinleştirin.',
      openSettings: 'Ayarları aç',
      allKinds: 'Tümü',
      colPattern: 'SQL kalıbı',
      colKind: 'Tür',
      colCount: 'Sayı',
      colAvg: 'Ort.',
      colP95: 'p95',
      colMax: 'En çok',
      colExamined: 'Taranan satır (ort.)',
      colDb: 'Veritabanı',
      colUser: 'Kullanıcı',
      colServer: 'Sunucu',
      filterDb: 'Veritabanı',
      filterUser: 'Kullanıcı',
      filterMin: 'En uzun süre',
      any: 'Tümü',
      kindShort: { pg_duration: 'PostgreSQL', mysql_slow: 'MySQL', mongo_slow: 'MongoDB' },
      shown: '{n} / {total} kalıp',
      noMatch: 'Bu süzgeçlere uyan kalıp yok.',
      detailTitle: 'İfade ayrıntısı',
      close: 'Kapat',
      detailNote: 'İfade kalıp olarak gösterilir: sabit değerler hiçbir yerde tutulmaz.',
      colLast: 'Son',
    },
  },
};

export default slowlogs;
