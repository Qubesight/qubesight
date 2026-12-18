// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// reportsPage - Turkish fragment. UI strings of the Report Query Console page
// (src/app/reports/page.tsx). Guardium column terms and backend-bound values
// (operator values, the custom-reports category, 'X - Copy' report names) are
// intentionally kept literal.

const reportsPage = {
  reportsPage: {
    pageInfo: 'Veritabanı etkinliği raporlarını çalıştırın, süzün, kaydedin; takvimle e-postayla gönderin.',
    loginAttempt: { failed: 'başarısız', success: 'başarılı', all: 'bütün oturumlar' },
    templates: {
      // The backend fills an empty description with this pattern; the UI translates it on match.
      customDesc: 'Kullanıcı tanımlı özel rapor ({n} seçili sütun).',
    },

    sidebar: {
      groupMine: 'Kendi raporlarım',
      groupGeneral: 'Temel raporlar',
      collapse: 'Rapor listesini daralt',
      expand: 'Rapor listesini aç',
      pin: 'Listeyi açık tut (rapor seçince daralmasın)',
      unpin: 'Liste açık tutuluyor: rapor seçince daralsın',
      switch: 'Rapor değiştir',
      switchSearch: 'Rapor ara',
      scheduled: 'Bu raporun zamanlanmış gönderimi var',
      title: 'Raporlar',
      newReportTitle: 'Yeni rapor oluştur',
      new: 'Yeni',
      searchPlaceholder: 'Rapor ara...',
      options: 'Seçenekler',
      noMatch: 'Eşleşen rapor bulunamadı.',
      resizeHint: 'Sürükleyerek genişliği ayarlayın',
      restoreBuiltins: 'Hazır şablonları geri yükle',
      restoreBuiltinsTip: 'Silinen hazır rapor şablonlarını geri getirir; değiştirdiğiniz ve kendi şablonlarınıza dokunmaz',
      restoredNotice: '{n} hazır şablon geri yüklendi.',
      restoredNone: 'Eksik hazır şablon yok.',
      restoreFailed: 'Hazır şablonlar geri yüklenemedi',
    },

    customDate: {
      title: 'Özel zaman aralığı',
    },

    catalog: {
      show: 'Göster',
      all: 'Tümü',
      builtin: 'Hazır',
      allCategories: 'Tüm kategoriler',
      colName: 'Rapor',
      colCategory: 'Kategori',
      colDescription: 'Açıklama',
      colDelivery: 'Gönderim',
      colAlerts: 'Alarm',
      scheduled: 'Zamanlandı',
      open: 'Aç',
      count: '{n} rapor',
      newReport: 'Yeni rapor',
      actionsFor: '{name}: işlemler',
    },

    source: {
      live: 'Canlı veri',
      liveShort: 'Canlı',
      searching: 'Canlı veriden gösteriliyor · arşiv aranıyor…',
      searchingShort: 'Arşiv aranıyor…',
      split: 'Canlı: {live} gün · Arşiv: {archive} gün',
      splitShort: 'Canlı {live} · Arşiv {archive}',
      hint: "Aralığın bir bölümü ClickHouse'ta eksiksiz bulunmadığı için arşivden okundu; arşiv okuması daha yavaştır.",
      hintFrom: 'Canlı veri şu tarihten itibaren tam: {date}.',
      emptyNone: 'Canlı veride ve arşivde eşleşme yok.',
    },

    archiveDown: {
      text: 'Arşive ulaşılamıyor ({place}): {n} gün okunamadı. Canlı veriden gelen sonuçlar gösteriliyor.',
      hint: 'Neden: {reason}. Bu isteği yanıtlayan düğüm: {node}. Şu zamandan beri: {since}. Arşivdeki günler bu sonuçta yok; depo yeniden görününce rapor eksiksiz çalışır.',
      reason: {
        timeout: 'yanıt gelmedi (zaman aşımı)',
        refused: 'bağlantı reddedildi (port kapalı)',
        dns: 'depo adı çözülemedi',
        tls: 'sertifika doğrulanamadı',
        http: 'depo hata döndürdü',
        other: 'bilinmeyen hata',
      },
    },

    kpi: {
      duration: 'Süre {d}',
      cold: 'Soğuk depo',
    },


    bar: {
      save: 'Kaydet',
      back: 'Tüm raporlar',
      more: 'Diğer işlemler',
      unsavedShort: 'Kaydedilmedi',
      openTickets: 'Kişilere ticket aç',
      noChanges: 'Kaydedilecek değişiklik yok',
      moreSave: 'Diğer kaydetme seçenekleri',
      schedule: 'Zamanla',
      scheduleTitle: 'Bu raporu bu filtrelerle düzenli olarak e-postayla gönder',
      unsaved: 'Kaydedilmemiş değişiklikler',
      noDescription: 'Açıklama yok',
      saveChangesDesc: '“{name}” raporunu güncel filtre, arama, zaman aralığı ve sıralamayla günceller (herkes için)',
      saveAsNew: 'Yeni rapor olarak kaydet…',
      saveAsNewDesc: 'Mevcut görünümü adlandırıp ayrı bir rapor olarak kaydeder',
      searchPlaceholder: 'Ara: SQL, kullanıcı, nesne, IP, oturum kimliği…',
      searchAs: {
        session: 'Oturum kimliği',
        log_id: 'Kayıt kimliği',
        ip: 'IP adresi',
        user: 'DB kullanıcısı',
        hint: '{kind} olarak aranıyor (tam eşleşme). SQL metninde aramak için tırnak içine alın ya da text: ile başlayın',
      },
      searchRules: 'Büyük ve küçük harf aynıdır (İstanbul, istanbul ve ISTANBUL birbirini bulur). Birkaç sözcük yazarsanız hepsi geçmeli, sırası önemsiz. Çift tırnak içindeki metin tam ifadedir: "drop table".',
      searchLabel: 'Rapor içinde ara',
      clearSearch: 'Aramayı temizle',
      timeRange: 'Zaman aralığı',
      quickFilters: 'Hızlı filtre',
      addFilter: 'Filtre ekle',
      editFilter: 'Filtreyi düzenle',
      enterValue: 'değer girin',
      lastRun: 'Son çalıştırma {time}',
      zoneHint: 'Saatler {zone} saat dilimindedir (Ayarlar).',
      coldSource: 'Soğuk depodan okundu (daha yavaş)',
      coldSourceTitle: 'Sonucun bir kısmı arşivden okundu; sorgu daha yavaş olabilir.',
    },

    controls: {
      applyAndRun: 'Uygula ve Çalıştır',
      saveAs: 'Farklı Kaydet',
      run: 'Çalıştır',
      running: 'Çalışıyor...',
      stopTitle: 'Çalışan rapor sorgusunu ve toplam sayımından vazgeç',
      stop: 'Durdur',
      runTitle: 'Raporu yeniden çalıştırır (zaman aralığı güncel saate göre yenilenir)',
    },


    panel: {
      hintDefault: "Varsayılan: içerir (büyük/küçük harf duyarsız) · birebir için “eşittir”",
      hintNumeric: "Sayısal alan: “en az (≥)”, “şundan az (<)” ya da “aralığında (a..b)”",
      groupBy: 'Sayım',
      groupByOff: 'Devre dışı (satırlar)',
      sessionsHint: 'Oturum başına tek satır. Bir oturum, açılış ya da kapanış kaydı seçilen dönemin içindeyse (ve süzgeçlere uyuyorsa) bir kez listelenir; açılışı dönem öncesi, kapanışı dönem içi olan oturum da iki zamanıyla tek satırdır. Dönem boyunca açık kalıp dönem içinde ne açılan ne kapanan oturum listelenmez. Başarısız girişler ayrı satırdır. Oturum kimliği olmayan kayıtlar eşleşemez, kendi satırıdır. Kapanışı olmayan oturum, kaynak kapanış yazıyorsa "Devam ediyor" ve koşan süreyle görünür. Aynı milisaniyedeki açılış ve kapanış kaydında açılış önce sayılır; bir açılışa ikinci bir kapanış gelirse oturum yine bir kez listelenir.',
      groupByTitle: 'Satırları seçilen alana göre grupla ve say (zaman sütunu yerine olay sayısı)',
      groupDims: { user: 'Kullanıcı', object: 'Nesne (tablo)', database: 'Veritabanı', server: 'Sunucu', client: 'İstemci IP', program: 'Program', operation: 'İşlem türü' },
      fullSqlTitle: 'Bu sonuçta yalnız SQL metni olan kayıtlar (tüm sorguya uygulanır)',
      fullSqlLocked: 'Raporda zaten "boş değil" filtresi var; kaldırmak için filtre çipini silin',
      fullSqlOnly: 'Yalnız tam SQL',
      resetAllTitle: 'Tüm filtreleri sıfırla',
      clear: 'Temizle',
    },

    quick: {
      dbUser: 'DB kullanıcısı',
      clientIp: 'İstemci IP',
      serverIp: 'Sunucu IP',
      sqlVerb: 'SQL komutu',
      object: 'Nesne',
      database: 'Veritabanı',
      program: 'Program',
    },

    op: {
      contains: 'içerir',
      eq: 'eşittir',
      neq: 'eşit değil',
      ingroup: 'grubunda',
      notin: 'grubunda değil',
      range: 'aralığında (a..b)',
      gte: 'en az (≥)',
      lt: 'şundan az (<)',
      notempty: "boş değil",
    },

    filterText: {
      outcomeFailed: "Sonuç: başarısız veya hatalı",
      notEmpty: "{col}: boş değil",
      sqlOnly: "İstek türü: yalnız SQL kayıtları",
      notEmptyHint: "boş olmayan kayıtlar",
    },

    filterRow: {
      numberPlaceholder: 'sayı, ör. 1000',
      eqHint: 'Eşittir: % joker karakterdir — app% = "app" ile başlayan, %app = biten, %app% = içinde "app" geçen. % yoksa değerin tamamı eşleşir, ama büyük ve küçük harf aynıdır.',
      opTitle: 'Filtre operatörü',
      groupsLoading: 'Gruplar yükleniyor…',
      groupPlaceholder: 'Grup seçin…',
      groupTypeFallback: 'grup',
      members: '{n} üye',
      valuePlaceholderSearch: 'Değer · içinde aramak için: %app%',
      valuePlaceholder: 'Değer',
      removeTitle: 'Bu filtreyi sil (rapor yeniden çalışır)',
      exactMatchTitle: 'Eşittir % olmadan birebir eşleşir. İçinde aramak için değeri % işaretleriyle sarın: {value}',
      exactMatchHint: 'birebir eşleşir · içinde aramak: %{value}%',
      valueWord: 'değer',
    },

    fieldCombobox: {
      inlineTitle: 'Filtre alanı: {field} — değiştirmek için tıkla',
      searchPlaceholder: 'Alan ara (örn. db user, verb, ip)…',
      matchCount: '{n} alan — tıkla veya ara, Enter = ilkini al',
      noMatch: '"{q}" ile eşleşen alan yok',
    },


    suggest: {
      placeholder: 'Değer yazın (örn: app veya %app%)',
      clearValueTitle: 'Değeri temizle',
      suggestedTitle: 'Önerilen Değerler (İlk 10)',
      recordCount: '{n} kayıt',
      scanning: 'Veritabanında taranıyor...',
      noMatch: 'Eşleşen kayıt bulunamadı',
      dateRangeHint: 'Öneriler seçili tarih aralığıyla sınırlı — aralığı genişletmeyi deneyin',
    },

    canvas: {
      loading: 'Rapor Sonuçları Çekiliyor... {n} sn',
      readyTitle: 'Rapor çalıştırılmaya hazır',
      readyHint: 'Sonuçlar için yukarıdaki Çalıştır düğmesini kullanın.',
    },

    empty: {
      selectTitle: 'Sol menüden bir rapor şablonu seçin',
      selectDesc: 'veya "Yeni" ile yeni bir tane oluşturun.',
    },

    usage: {
      title: 'Bu rapor kullanımda',
      alerts: 'Alarm: {names}',
      deliveries: 'Gönderim: {names}',
      more: '+{n} daha',
      hint: 'Düzenle: alarmlar ve gönderimler değişen raporu kullanır. Kopya oluştur: özgün rapor, alarmları ve gönderimleri olduğu gibi kalır.',
      edit: 'Düzenle',
      copy: 'Kopya oluştur',
      cancel: 'Vazgeç',
      copyWord: 'kopya',
      nameLocked: 'Ad değiştirilemez',
      nameLockedHint: 'Rapor alarm veya gönderimlerde kullanıldığı için adı değişmez (bağlantılar adla kurulur). Başka ad için kopya oluşturun.',
    },

    ctx: {
      edit: 'Düzenle',
      copy: 'Kopyala',
      delete: 'Rapor Şablonunu Sil',
    },

    inline: {
      savedNotice: '"{name}" rapor şablonu başarıyla {verb}.',
      verbUpdated: 'güncellendi',
      verbSaved: 'kaydedildi',
    },


    autoName: {
      banner: 'Rapor Kendi raporlarım\'a bu adla kaydedildi:',
      nameLabel: 'Rapor adı',
      rename: 'Adı kaydet',
      ok: 'Tamam',
      renamed: 'Rapor adı değiştirildi: {name}',
      nameTaken: '“{name}” adlı bir rapor zaten var. Başka bir ad seçin.',
      fallback: 'Asistan raporu – {name}',
      desc: 'Asistanın sorusundan oluşturuldu: {q}',
      failed: 'Rapor Kendi raporlarım\'a kaydedilemedi ({msg}); taslak olarak açıldı, "Yeni rapor olarak kaydet" ile kaydedebilirsiniz.',
    },

    draft: {
      banner: 'Yeni rapor taslağı: “{name}” temel alındı. Filtreleri, zaman aralığını ve sütunları ayarlayın, sonra yeni ad ile kaydedin.',
      cancel: 'Vazgeç',
    },

    newChooser: {
      title: 'Yeni rapor oluştur',
      fromExisting: 'Mevcut bir rapordan başla',
      recommended: 'Önerilen',
      fromExistingDesc: 'Raporu seçin, filtreleri, zaman aralığını ve sütunları ayarlayıp yeni bir adla kaydedin.',
      start: 'Başla',
      blank: 'Sütunları seçerek sıfırdan oluştur',
      blankDesc: 'Gelişmiş: sütun havuzundan raporun sütunlarını ve sırasını seçin.',
      semantic: 'Doğal dille anlatarak oluştur',
      semanticDesc: 'İstediğiniz raporu bir cümleyle anlatın; süzgeçler ve zaman aralığı otomatik kurulur.',
      semanticDialogBody: 'Soruyu yazın; anlaşılan süzgeçleri ve sonucu görün. "Raporda aç" raporu sorunun adıyla Kendi raporlarım\'a kaydedip açar; adını açılan şeritten değiştirebilirsiniz.',
    },
    saveAs: {
      summaryTitle: 'Kaydedilecekler',
      sumFilters: 'Filtreler',
      sumSearch: 'Arama',
      sumRange: 'Zaman aralığı',
      sumColumns: 'Sütun sayısı',
      none: 'yok',
      customRange: 'Özel aralık (rapor açılınca son 24 saat)',
      body: 'raporunun güncel filtreleri ({n}) yeni bir rapor olarak kaydedilecek.',
      nameLabel: 'Yeni Rapor Adı',
      namePlaceholder: 'örn. Tam SQL — Sadece DB Kullanıcı Grubu',
      descLabel: 'Açıklama (opsiyonel)',
      descPlaceholder: 'Bu rapor ne için?',
      cancel: 'Vazgeç',
      saving: 'Kaydediliyor...',
      saveButton: 'Yeni Rapor Olarak Kaydet',
    },

    deleteModal: {
      confirmPrefix: '',
      confirmSuffix: ' adlı rapor şablonunu silmek istediğinizden emin misiniz?',
      warning: 'Bu işlem rapor tanımını kalıcı olarak siler ve geri alınamaz.',
      deleting: 'Siliniyor...',
      confirmButton: 'Evet, Raporu Sil',
    },

    msg: {
      backendConnError: 'Backend bağlantı hatası',
      countFailed: 'Toplam kayıt sayısı hesaplanamadı.',
      runFailed: 'Rapor çalıştırılırken bir hata oluştu.',
      searchingMore: '{n} kayıt bulundu; arama sürüyor ({date} tarihine kadar tarandı)…',
      runCancelled: 'Rapor çalıştırmasından vazgeçildi.',
      noRecords: 'Belirtilen zaman aralığında ve filtrede kayıt bulunamadı.',
      saveFiltersFailed: 'Filtreler kaydedilemedi',
      savedNotice: '"{name}" raporu güncel filtreleriyle kaydedildi — rapor bir sonraki açılışında bu filtrelerle gelir.',
      reportSaveFailed: 'Rapor kaydedilemedi',
      filteredCopyDesc: '{name} — filtrelenmiş kopya',
      newDefSaveFailed: 'Yeni rapor tanımı kaydedilemedi: {msg}',
      saveAsSuccess: '"{name}" raporu güncel filtrelerle oluşturuldu ve seçildi.',
      saveAsFailed: 'Farklı Kaydet başarısız',
      deletedNotice: '"{name}" rapor şablonu silindi.',
      deleteFailed: 'Silme işlemi başarısız',
      deleteError: 'Rapor silinirken hata oluştu',
      copySuffix: '(Kopya)',
      copyDefaultDesc: 'Kullanıcı tanımlı özel rapor kopyası.',
    },
  },
};

export default reportsPage;
