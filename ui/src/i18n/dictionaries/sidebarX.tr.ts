// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// sidebarX - Turkish fragment. Side menu (src/components/Sidebar.tsx) control strings: pin, capability loading state, help menu,
// account row. Menu groups and page names live in hubs.tr.ts (hubs.groups/hubs.nav) and assurance.nav.*.

const sidebarX = {
  sidebarX: {


    brand: {
      homeTitle: 'QubeSight ana sayfa',
    },

    pin: {
      on: 'Menüyü sabitle',
      off: 'Sabitlemeyi kaldır',
    },

    collapse: {
      open: 'Menüyü aç',
      close: 'Menüyü daralt',
    },

    // Phone / small tablet (< lg): the side menu is a drawer opened from the top bar.
    mobile: {
      open: 'Menüyü aç',
      close: 'Menüyü kapat',
      navLabel: 'Ana gezinme',
    },

    caps: {
      loadingTitle: 'Modül menüleri yükleniyor',
      loading: 'Modül menüleri yükleniyor…',
      errorTitle: 'Modül menüleri alınamadı',
      errorRetryAria: 'Modül menülerini tekrar al',
      error: 'Modül menüleri alınamadı.',
      staleError: 'Modül durumu güncellenemedi; son başarılı bilgi gösteriliyor.',
    },


    user: {
      defaultRole: 'Kullanıcı',
      account: 'Hesabım',
      accountOf: 'Hesabım: {name}',
      logout: 'Çıkış yap',
    },

    theme: {
      toLight: 'Açık temaya geç',
      toDark: 'Koyu temaya geç',
      toggleAria: 'Temayı değiştir',
      light: 'Açık',
      dark: 'Koyu',
    },

    appearance: {
      title: 'Görünüm',
      info: 'Dil ve tema kişisel tercihlerdir; bu tarayıcıda hesabınız için saklanır. Burada ya da Hesabım altında değiştirmek aynı ayardır.',
      language: 'Dil',
      theme: 'Tema',
      textSize: 'Metin boyutu',
      textNormal: 'Normal',
      textLarge: 'Büyük',
      menu: 'Dil ve görünüm',
    },
    header: {
      alerts: '{n} açık alarm',
      alertsHigh: '{n} kritik veya yüksek',
      alertsMedium: '{n} orta',
    },

    dock: {
      api: 'API',
      docs: 'Doküman',
      apiFull: 'API belgesi',
      docsFull: 'Dokümantasyon',
      help: 'Yardım',
    },

  },
};

export default sidebarX;
