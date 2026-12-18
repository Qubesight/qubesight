// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// miscUi - Turkish fragment (AppShell, CapabilityRouteGuard, Toast, DataTable). Key-parallel with miscUi.en.ts.
const miscUi = {
  miscUi: {
    appShell: {
      verifyingSession: 'Oturum durumu doğrulanıyor...',
    },
    capGuard: {
      errorTitle: 'Modül bilgileri alınamadı',
      errorFallback: 'Modül bilgisi alınamadığı için bu sayfa güvenlik gereği açılmadı.',
      bannerFallback: 'Modül bilgisi servisi geçerli yanıt vermedi.',
      limitedHint: 'Modüle bağlı sekmeler gizli; güncelleme ve lisans açık.',
      patchLink: 'Güncelleme ekranı',
      retry: 'Tekrar Dene',
      disabledTitle: 'Bu modül kullanılamıyor',
      disabledMessage: 'Bu modül bu kurulumda kapalı; doğrudan adres de engellendi.',
      enterpriseMessage: 'Bu sayfa Enterprise sürümünde açılır. Lisans anahtarı Ayarlar > Lisans\'a girilir.',
      licenseLink: 'Lisans',
      homeLink: 'Ana sayfa',
    },
    notFound: {
      title: 'Sayfa bulunamadı',
      message: 'Bu adres yok ya da taşınmış.',
    },
    pageError: {
      title: 'Bir şeyler ters gitti',
      message: 'Bu sayfa gösterilemedi. Tekrar deneyin; sürerse Ana sayfaya dönün.',
    },
    toast: {
      close: 'Kapat',
    },
    confirmModal: {
      confirm: 'Onayla',
      cancel: 'Vazgeç',
      ok: 'Tamam',
      typeToConfirm: 'Onaylamak için {text} yazın',
    },
    dataTable: {
      noRecords: 'Kayıt yok',
      selectAll: 'Tümünü seç',
      selectRow: 'Satır seç',
      prevPage: 'Önceki sayfa',
      nextPage: 'Sonraki sayfa',
      group: 'Grup',
      actions: 'İşlemler',
      expandGroup: '{n} tane daha göster',
      collapseGroup: '{n} tanesini gizle',
      groupCount: '×{n}',
    },
    tabs: {
      more: 'Diğer',
    },
    rowActions: {
      more: 'Diğer işlemler',
    },
    toolbar: {
      search: 'Ara',
    },
    // Control buttons of the React Flow maps (mindmap, cluster map, topology)
    flow: {
      controls: 'Harita denetimleri',
      zoomIn: 'Yakınlaştır',
      zoomOut: 'Uzaklaştır',
      fitView: 'Tümünü sığdır',
      interactive: 'Etkileşimi aç/kapat',
      minimap: 'Mini harita',
    },
  },
};

export default miscUi;
