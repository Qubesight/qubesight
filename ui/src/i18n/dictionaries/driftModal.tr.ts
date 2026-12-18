// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// driftModal - DriftResolutionModal Turkish part.
const driftModal = {
  driftModal: {
    titlePolicy: 'Guardium CM ile karşılaştırma',
    idLabel: 'ID: {id}',
    entityLabel: 'Varlık:',
    loading: 'Guardium ve QubeSight verileri karşılaştırılıyor...',
    noData: 'Karşılaştırma verisi bulunamadı.',
    inSyncTitle: 'Tam Senkronize (Fark Yok)',
    inSyncMessage:
      'QubeSight yerel veritabanı ile Guardium Merkezi Yönetici (CM) arasındaki tanımlar birebir uyuşmaktadır.',
    driftTitle: 'Versiyon Farkı Tespit Edildi',
    driftMessage:
      'Guardium Merkezi Yönetici (CM) ile QubeSight yerel veritabanı arasında tutarsızlık var. Lütfen hangi versiyonun geçerli olacağını seçin.',
    qsRuleCount: 'QubeSight Kural Sayısı',
    cmRuleCount: 'Guardium CM Kural Sayısı',
    detailedDiffs: 'Tespit Edilen Detaylı Farklar ({n})',
    resolveErrorFallback: 'Senkronizasyon işlemi sırasında hata oluştu.',
    syncSectionTitle: 'Senkronizasyon İşlemi',
    syncFromGuardiumTitle: 'Guardium → QubeSight eşitleme',
    syncFromGuardiumDesc:
      'Guardium CM üzerindeki güncel ve yetkili kayıt okunarak QubeSight veritabanına aktarılır.',
    syncFromGuardiumNote:
      'Farklılıklar otomatik olarak düzeltilir ve QubeSight yerel önbelleği yenilenir.',
    syncingFromGuardium: "Guardium'dan Eşitleniyor...",
    syncFromGuardiumBtn: "Guardium'daki Güncel Sürümü Eşitle (DB'ye Yaz)",
    showDetails: 'Ayrıntılı fark',
    close: 'Kapat',
  },
};

export default driftModal;
