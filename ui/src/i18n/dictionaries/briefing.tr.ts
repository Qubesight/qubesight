// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// briefing - Turkish part. Daily briefing (src/components/assistant/Briefing*.tsx): the empty chat of the Assistant page, the "Earlier briefings"
// dialog, Settings -> Assistant -> Morning briefing.

const briefing = {
  briefing: {
    title: 'Günün özeti',
    subtitle: 'Sistemin son 24 saati ({date})',
    subtitleNone: 'Sistemin son 24 saati',
    notToday: 'Son özet (bugünkü henüz yok)',
    todo: 'Bugün bakılacaklar',
    openNewTab: 'Yeni sekmede açılır',
    nothingToDo: 'Bugün özel olarak bakılması gereken bir konu yok.',
    more: '+{n} madde daha (önemi daha düşük)',
    asOf: 'Güncellik',
    showMore: 'Tamamı',
    showAllItems: 'Tümünü göster ({n})',
    showLess: 'Kısalt',
    writtenByLabel: 'Yazan',
    sourceTemplate: 'kural tabanlı şablon',
    sourceLocal: 'yerel model',
    pickDay: 'Gün seç',
    generating: 'Özet hazırlanıyor…',
    regenerating: 'Yeni özet hazırlanıyor; bitince burada görünecek.',
    noneYet: 'Henüz özet yok. Özet her gün {time}\'da hazırlanır.',
    disabled: 'Günaydın özeti devre dışı (Ayarlar → Asistan).',
    lastError: 'Son üretim hatası: {err}',
    nextAt: 'Sonraki özet: {at}',
    generateNow: 'Şimdi oluştur',
    sev: {
      critical: 'Kritik',
      high: 'Yüksek',
      medium: 'Orta',
      info: 'Bilgi',
    },
    settings: {
      title: 'Günaydın özeti',
      intro: 'Her gün belirlenen saatte sistemin son 24 saatine bakılır (log alımı, güvenlik tespitleri, alarmlar, Guardium ajanları, küme, yedek, disk, lisans) ve kısa bir özet hazırlanır; Karar Merkezi\'nde görünür. Büyük model etkinse o yazar; yoksa yerel model ya da kural tabanlı şablon.',
      on: 'Etkin',
      off: 'Devre dışı',
      last: 'Son özet',
      source: 'Yazan',
      model: 'Model',
      enabled: 'Her gün özet hazırla',
      time: 'Saat',
      timeHint: 'SS:DD, görüntüleme saat diliminde',
      saved: 'Kaydedildi.',
      started: 'Özet hazırlanıyor; büyük modelle yarım dakika, yerel modelle birkaç dakika sürebilir.',
      fallback: 'Model kullanılamadı, şablon yazdı: {why}',
    },
  },
};

export default briefing;
