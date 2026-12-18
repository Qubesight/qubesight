// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// asstPage - Turkish part. Assistant page (src/components/assistant/AssistantPage.tsx) and Settings -> Assistant -> Organization instructions
// (src/components/assistant/OrgInstructionsPanel.tsx).

const asstPage = {
  asstPage: {
    title: 'Asistan',
    subtitle: 'Sohbetleriniz',
    resize: 'Sohbet listesinin genişliğini sürükleyerek değiştirin (çift tık: varsayılan)',
    sessions: 'Sohbetler',
    newChat: 'Yeni sohbet',
    loading: 'Yükleniyor…',
    noSessions: 'Henüz sohbet yok. İlk sorunuzla bir sohbet başlar ve burada saklanır.',
    untitled: 'Adsız sohbet',
    bucket: {
      today: 'Bugün',
      yesterday: 'Dün',
      older: 'Daha eski',
    },
    delete: 'Sil',
    deleteConfirm: 'Bu sohbet kalıcı olarak silinsin mi?',
    deleted: 'Sohbet silindi.',
    privacy: 'Sohbetleri yalnız siz görürsünüz. Sorular denetim kaydına yazılır; sohbeti silmek kaydı silmez.',
    briefingMoved: 'Günün özeti Karar Merkezi\'nde',
    proposalStored: 'Bu öneri önceki bir oturumda yapıldı; onay süresi oturumla birlikte kapandı. Uygulamak için öneriyi yeniden isteyin.',
  },
  orgInstr: {
    title: 'Kurum talimatları',
    intro: 'Asistanın yerleşik talimatlarına eklenen kurum notları (ör. kritik sistemler, terimler, öncelikler). Yerleşik kuralların yerine geçmez: araçlar salt okunur kalır, hiçbir şey silinmez, değişiklikler yalnız önerilir, maskeleme etkin kalır. En çok {max} karakter; yerel modelde ilk {local} karakter kullanılır.',
    feature: {
      chat: 'Sohbet',
      briefing: 'Günün özeti',
      investigate: 'İncele',
      sensitive: 'Hassas veri analizi',
    },
    featureHint: {
      chat: 'Asistan sohbeti ve İncele sohbeti',
      briefing: 'Sabah özetinin metni',
      investigate: 'Güvenlik panosundaki İncele değerlendirmesi',
      sensitive: 'Hassas Veri → Asistan analizi: bulguların gözden geçirilmesi (Enterprise)',
    },
    placeholder: {
      chat: 'Ör. "PRODDB1 ve PRODDB2 üretim veritabanlarıdır; bunlarla ilgili sorularda önce onları ele al. Yanıtlarda \'DB Ekibi\' terimini kullan."',
      briefing: 'Ör. "Önce Guardium ve yedekleme konularını yaz; test kaynaklarındaki sessizliği önemseme."',
      investigate: 'Ör. "svc_monitor hesabının gece girişleri izleme işidir; diğer gece girişlerini şüpheli say."',
      sensitive: 'Ör. "HR_PROD şemasındaki tablolar çalışan verisidir; REF_ ile başlayan tablolar kod sözlüğüdür, kişisel veri değildir."',
    },
    try: 'Sına',
    reset: 'Varsayılana dön',
    saved: 'Kaydedildi.',
    testQuestion: 'Sınama sorusu: {q}',
    block: 'İsteme eklenen blok',
    blockLocal: 'Yerel modelde eklenen (kısaltılmış) blok:',
    noBlock: '(boş: yalnız yerleşik talimatlar kullanılır)',
    updated: 'Son değişiklik',
    updatedBy: 'Değiştiren',
  },
};

export default asstPage;
