// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// guardIngest - Turkish part: auxiliary SNMP/SMTP texts of the Guardium -> Live Stream tab (src/components/guardium/LiveIngestView.tsx).
// The core ingest.* section stays in i18n/dictionaries/core.tr.ts.
export default {
  guardIngest: {
    // sending an SNMP test
    testSendFail: 'SNMP sınaması gönderilemedi',
    testSent: 'Örnek LEEF SNMP trap gönderildi.',
    testError: 'SNMP sınama hatası',

    // applying SNMP configuration
    settingsNotLoaded: 'SNMP ayarları yüklenmedi',
    applyRequestFail: 'SNMP uygulama isteği başarısız oldu',
    applyIncomplete: 'SNMP uygulaması tamamlanamadı',
    applySuccess: 'Guardium alerter SNMP + politika aksiyonları yapılandırıldı.',
    applyError: 'SNMP uygulama hatası',

    // Bilgi metinleri
    trapReceiver: 'Trap alıcısı, {v}',
    snmpGetNote:
      'Cihazların SNMP GET kullanıcı ve şifreleri Sağlık Kontrolü içinden, cihaz bazında yönetilir. Bu ekran yalnız Guardium canlı trap akışını gösterir.',

    // Incoming raw packets (diagnostics section)
    packetsTitle: 'Gelen paketler (tanılama)',
    packetsDesc: 'UDP 162\'ye düşen son ham paketler ve hex dökümü',

    // Receiver address (the host IP Guardium sends traps to)
    saveAddress: 'Kaydet',
    useAddress: 'Bu adresi kullan: {v}',
    receiverHint:
      "QubeSight'ın kurulu olduğu ana makinenin Guardium'dan erişilebilen IP'si; konteyner iç adresi (örn. 10.89.0.x, 172.17.x.x) olmamalı.",
    addressUnsaved: "Kaydedilmemiş değişiklik var: önce Kaydet, sonra Guardium'a uygula.",
    addressSaved: "Alıcı IP kaydedildi. Guardium'a uygulamak için \"Guardium'a Uygula (SNMP)\" düğmesine basın.",
    addressSaveFail: 'Alıcı IP kaydedilemedi',
    warn: {
      container_address:
        "Bu adres ({v}) QubeSight'ın konteyner ağında; LAN'daki Guardium bu adrese trap gönderemez. Ana makinenin Guardium'dan erişilebilen IP'sini girin (örn. {host}).",
      loopback: "{v} döngü adresidir; hiçbir Guardium cihazı buna erişemez. Ana makinenin Guardium'dan erişilebilen IP'sini girin (örn. {host}).",
      unspecified: "{v} geçerli bir hedef değildir. Ana makinenin Guardium'dan erişilebilen IP'sini girin (örn. {host}).",
    },
    forceApply: 'Yine de uygula',

    // Guardium -> QubeSight reachability
    fromGuardium: 'Guardium → QubeSight (son paket)',
    lastFromGuardium: '{src}, {at}, son yeniden başlatmadan beri {n} paket',
    noPacketFromGuardium: "Son yeniden başlatmadan beri ({at}) Guardium'dan paket gelmedi",
    noPacketFromGuardiumNoStart: "Dinleyici son başladığından beri Guardium'dan paket gelmedi",
    // Counters live in the listener's memory; they reset when the worker restarts.
    countersSince: 'Sayaçlar {at} tarihinden beri; yeniden başlatmada sıfırlanır.',
    countersSinceUnknown: 'Sayaçlar yeniden başlatmada sıfırlanır.',
    checklistTitle: "Guardium'dan paket gelmiyorsa:",
    check: {
      step1: 'Alıcı IP, Guardium\'dan erişilebilen ana makine adresi',
      info1: 'Konteyner iç adresi olmamalı (örn. 10.89.0.x, 172.17.x.x).',
      step2: '"Guardium\'a Uygula (SNMP)" düğmesine basıldı',
      info2: 'Guardium CM ve kolektörün alerter SNMP hedefi bu IP olmalı.',
      step3: 'UDP 162, Guardium\'dan bu ana makineye açık',
      info3: 'Ana makinenin güvenlik duvarını ve Guardium\'dan ana makineye ağ yolunu kontrol edin.',
      step4: 'Bir LOG FULL DETAILS kuralı gerçek etkinlikle eşleşti',
      info4: 'Alerter yalnızca kural eşleşince trap gönderir.',
    },
    tpl: {
      step1: 'Guardium\'da LEEF şablonunu açın (Message Templates)',
      info1: 'Guardium: Setup → Tools and Views → Global Profile → Message Templates, sonra LEEF şablonu.',
      step2: 'Aşağıdaki metinlerden birini olduğu gibi yapıştırın',
      step3: 'Alıcı sekmesinde "Guardium\'a Uygula (SNMP)" düğmesine basın',
      info3: 'Kurallara SNMP aksiyonunu bu şablon adıyla (LEEF) ekler; trap\'in içeriği bu şablondan gelir.',
    },
    testNote:
      "Sınama trap'i yalnızca QubeSight içindeki yolu sınar; Guardium'un QubeSight'a ulaşabildiğini kanıtlamaz. Bunu \"Guardium → QubeSight\" kutusu gösterir.",
    // Guardium LEEF message template
    tplTitle: "Guardium LEEF ileti şablonu",
    tplRuleOneLine: "Metin tek satırdır; satır sonu eklemeyin. Kopyala düğmesi tek satır kopyalar (ekranda yalnız okunsun diye kaydırılmıştır).",
    tplRuleSqlLast: "sql=%%SQLString en son alan kalmalıdır: ondan sonrası SQL sayılır. Alan çıkarabilirsiniz; sırayı değiştirmeyin.",
    tplStandard: "Önerilen: gecikmesiz (anlık)",
    tplDelayed: "Gecikmeli değişkenlerle (tam)",
    tplStandardNote: "Guardium'un belgelediği bütün uyarı değişkenlerini taşır, gecikmeli olanlar hariç. Trap olay anında gelir; bu alanları ertesi gün gelen arşiv zaten doldurur.",
    tplDelayWarning: "Dikkat: şablonda bu değişkenlerden biri bile varsa Guardium her trap'i yaklaşık 6–7 dakika geç gönderir; olay zamanı doğru yazılır ama canlı ekranlar ve alarmlar o kadar geriden gelir:",
    tplCopy: "Kopyala",
    tplCopied: "Kopyalandı",
    reachOk: '{n} paket',
    reachNone: 'Henüz paket yok',
    sinceShort: '{at} sonrası',
    countersLabel: 'Sayaç başlangıcı',
    countersUnknownShort: 'Son yeniden başlatma',
  },
};
