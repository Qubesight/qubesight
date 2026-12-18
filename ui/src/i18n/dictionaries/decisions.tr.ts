// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// decisions - Turkish part. Decision Center: the one list of what waits for a person.

const decisions = {
  decisions: {
    nav: 'Karar Merkezi',
    title: 'Karar Merkezi',
    subtitle: "Bugün karar vermeniz ya da bakmanız gerekenler.",
    info: "Bugün karar vermeniz ya da bakmanız gerekenler ve sistemin günün özeti.",
    briefingHistory: 'Önceki özetler',
    briefingLoadError: 'Günün özeti yüklenemedi.',
    empty: "Bugün karar bekleyen bir iş yok.",
    summary: "Günün özeti",
    check: "Kontrol edilmesi gerekenler",
    now: "şimdi",
    col: { severity: "Önem", count: "Sayı", what: "Açıklama", date: "Tarih" },
    checkSummary: "{topics} konu · {waiting} bekleyen iş",
    asOf: "{time} itibarıyla",
    unknown: "Şu an okunamadı; bir sonraki yenilemede yeniden denenir",
    updating: "güncelleniyor",
    back: "Karar Merkezi",
    loadError: 'Karar Merkezi yüklenemedi.',
    retry: 'Yeniden dene',
    open: 'Aç',
    header: 'Karar bekleyen: {n}',
    menuBadge: '{n} karar bekleyen',
    row: {
      agent_proposals: { name: 'Ajan önerileri', todo: 'Bir ajanın değiştirmek istediği şeyi onaylayın ya da reddedin.' },
      automation_proposals: { name: 'Otomasyon önerileri', todo: 'Bir otomasyonun hazırladığını onaylayın ya da reddedin.' },
      change_proposals: { name: 'Asistan değişiklik önerileri', todo: 'Asistanın önerdiği değişiklikleri inceleyip uygulayın.' },
      sensitive_review: { name: 'Hassas veri incelemesi', todo: 'Yapay zekâ bulgularını onaylayın ya da geçin.' },
      masking: { name: 'Maskeleme önerileri', todo: 'Hangi sütunların maskeleneceğine karar verin.' },
      tickets: { name: 'İlgi bekleyen Ticket\'lar', todo: 'Yanıtları okuyun, kapatın ya da takip edin.' },
      needs_mapping: { name: 'Eşleştirme bekleyen hesaplar', todo: 'Her veritabanı hesabını bir kişiyle eşleştirin.' },
      open_alerts: { name: 'Açık alarmlar', todo: 'Alarmları inceleyip kapatın ya da yükseltin.' },
    },
  },
};

export default decisions;
