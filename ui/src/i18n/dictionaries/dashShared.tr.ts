// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// dashShared - Turkish part: shared component texts of the Security / Optimization / Audit dashboards
// (window selector, loading/error, empty states, heat grid).
export default {
  dashShared: {
    customFrom: 'Başlangıç',
    customTo: 'Bitiş',
    zoneHint: 'Saatler {zone} saat dilimindedir (Ayarlar).',
    pageInfo: 'Seçili dönem için veritabanı etkinlik grafikleri. Bir sayıya ya da çubuğa tıklayarak arkasındaki olayları açın.',
    rollupBuilding: 'Veriler hazırlanıyor; sonuçlar eksik olabilir',
    rollupAsOf: 'Veri {t} itibarıyla',
    retry: 'Yeniden dene',
    nothingInWindow: 'Bu pencerede veri yok:',
    close: 'Kapat',
    computing: 'Pano hesaplanıyor...',
    dataError: 'Pano verisi alınamadı',
    noDataWindow: 'Bu aralıkta veri yok',
    events: 'olay',
    uDay: 'g',
    uHour: 'sa',
    uMin: 'dk',
    dowMon: 'Pzt',
    dowTue: 'Sal',
    dowWed: 'Çar',
    dowThu: 'Per',
    dowFri: 'Cum',
    dowSat: 'Cmt',
    dowSun: 'Paz',
    heatTip: '{day} {hour}:00: {n} olay',
    // Fixed labels produced by the server (class names, empty values)
    lbl: {
      other: 'Diğer',
      none: '(yok)',
      unknown: 'Bilinmeyen',
      otherNative: 'Diğer / sınıflanamayan',
      dql: 'DQL (sorgu/okuma)',
      dml: 'DML (veri yazma)',
      ddl: 'DDL (şema)',
      dcl: 'DCL (yetki)',
      tcl: 'TCL (işlem)',
      exec: 'EXEC (yordam)',
      session: 'SESSION (oturum/ortam)',
      proc: 'PROC (akış/blok)',
      admin: 'ADMIN (yönetim/izleme)',
      noStatement: 'Erişim (komut metni yok)',
      sessionConnect: 'Oturum bağlantısı',
      exception: 'Hata / istisna',
      policyViolation: 'Politika ihlali',
    },
  },
};
