// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// dimModal - DimensionDetailModal Turkish fragment (key-parallel with .en.ts).
const dimModal = {
  dimModal: {
    users: {
      title: 'Aktif Veritabanı Kullanıcıları',
      subtitle: 'Kullanıcı Bazlı Sorgu Dağılımı ve Aktivite',
      colName: 'DB Kullanıcı Adı',
    },
    dbs: {
      title: 'Aktif Veritabanları',
      subtitle: 'Veritabanı Bazlı Trafik ve Erişim İstatistikleri',
      colName: 'Veritabanı Adı (DB Name)',
    },
    sources: {
      title: 'Aktif Cihazlar ve Kaynaklar',
      subtitle: 'Kolektör, CM, Live ve Geri Yükleme Kaynakları',
      colName: 'Cihaz / Kaynak Adı',
    },
    clients: {
      title: 'Aktif İstemciler (Client IP)',
      subtitle: 'Kaynak İstemci IP Adresleri ve Bağlantı Hacimleri',
      colName: 'İstemci IP Adresi',
    },
    metaRange: 'Aralık',
    metaRecords: 'Kayıt',
    metaVolume: 'Penceredeki olay',
    queries: 'olay (tüm türler)',
    closeTooltip: 'Kapat (ESC)',
    searchPlaceholder: 'Listede ada veya türe göre ara...',
    perPage: 'Sayfa Başına:',
    refreshTitle: 'Yeniden Sorgula',
    refresh: 'Yenile',
    errorPrefix: 'Veriler alınırken hata oluştu: {msg}',
    retry: 'Tekrar Dene',
    loading: 'Veriler yükleniyor...',
    emptySearch: 'Arama kriterine uygun kayıt bulunamadı',
    emptyRange: 'Bu zaman aralığında kayıt bulunmuyor',
    clearSearch: 'Aramayı Temizle',
    colKind: 'Kaynak Türü',
    colQueryVolume: 'Olay sayısı',
    colShare: 'Dağılım Payı',
    relatedUser: 'Kullanıcı',
    relatedDb: 'Veritabanı',
    relatedUserMany: 'Kullanıcı',
    relatedDbMany: 'Veritabanı',
    colRelated: 'İlişkili {label}',
    approxLong: 'Bir yıldan uzun aralık: sayılar özet tablolarından gelir (yaklaşık ±%0,5); ilişkili sayılar bu aralıkta tutulmaz.',
    colLastActivity: 'Son Aktivite',
    colActions: 'İşlem',
    unknown: 'Bilinmeyen',
    system: 'Sistem',
    shareLabel: 'Pay:',
    copyName: 'İsmi Kopyala',
    pageInfoTotal: 'Toplam',
    pageInfoOf: 'kayıttan',
    pageInfoOfOne: 'kayıttan',
    pageInfoRange: 'arası gösteriliyor',
    prev: 'Önceki',
    next: 'Sonraki',
    pageInfo: 'Sayfa {page} / {total}',
    errorLoadFailed: 'Veri yüklenemedi',
    errorConnection: 'Sunucuya bağlanırken hata oluştu',
  },
};

export default dimModal;
