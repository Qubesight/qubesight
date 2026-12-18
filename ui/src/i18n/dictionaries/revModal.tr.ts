// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// revModal - RevisionHistoryModal Turkish part.
const revModal = {
  revModal: {
    title: 'Revizyon ve Snapshot Geçmişi',
    entityGroup: 'Grup',
    entityPolicy: 'Politika',
    errorFetch: 'Snapshot geçmişi alınamadı',
    errorLoad: 'Geçmiş yüklenirken hata oluştu',
    confirmRollbackTitle: 'Revizyon #{revision} sürümüne dönülsün mü?',
    confirmRollback:
      '{title}, Revizyon #{revision} sürümüne döner; bu işlem yeni bir revizyon kaydı oluşturur.',
    rollbackFailed: 'Geri alma işlemi başarısız oldu',
    rollbackSuccess: 'Başarıyla Revizyon #{revision} sürümüne dönüldü.',
    rollbackError: 'Geri alma sırasında hata oluştu',
    loading: 'Snapshot geçmişi yükleniyor...',
    empty: 'Henüz kayıtlı snapshot veya revizyon bulunmuyor.',
    emptyNote:
      'Değişiklik yapıldığında veya senkronizasyon tamamlandığında otomatik snapshot üretilir.',
    revisionLabel: 'Revizyon #{revision}',
    latestBadge: 'Mevcut Aktif',
    defaultDescription: 'Snapshot',
    system: 'Sistem',
    rollingBack: 'Geri Alınıyor...',
    rollbackBtn: 'Bu Sürüme Geri Al',
    close: 'Kapat',
  },
};

export default revModal;
