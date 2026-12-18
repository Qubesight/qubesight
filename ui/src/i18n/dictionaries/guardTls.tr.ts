// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// guardTls - Guardium certificate trust card (GuardiumTLSCard.tsx). The setting lives in PostgreSQL and comes back with the backup.

const guardTls = {
  guardTls: {
    title: 'Guardium sertifika doğrulaması',
    current: {
      verify: 'Tam doğrulama: Guardium sertifikası sistemin güvendiği bir CA tarafından imzalanmış ve adresi içeriyor olmalı.',
      ca: 'Güvenilen sertifikalarla doğrulama: cihaz sertifikası aşağıdaki listede olmalı ya da listedeki bir CA\'ya bağlanmalı (adres eşleşmesi aranmaz).',
      insecure: 'Guardium sertifikalarını kabul et: cihazın kendinden imzalı sertifikası doğrulanmadan kabul edilir (varsayılan). Araya giren biri CM kimlik bilgilerini görebilir; daha sıkısı için güvenilen sertifikalarla doğrulayın.',
    },
    fromInstall: '(Eski kurulumun .env ayarından taşındı.)',
    mode: {
      verify: 'Tam doğrulama',
      ca: 'Güvenilen sertifikalarla doğrula',
      insecure: 'Guardium sertifikalarını kabul et',
    },
    modeDesc: {
      verify: 'sertifika adresi (IP) içermiyorsa bağlantı kurulmaz',
      ca: 'CA ya da cihaz sertifikası; Guardium sertifikalarında IP bulunmadığından önerilen yol',
      insecure: 'varsayılan; Guardium kendinden imzalı, IP içermeyen sertifika kullanır',
    },
    caLabel: 'Güvenilen sertifikalar (PEM: CA ya da cihaz sertifikası)',
    fetchPeers: 'Guardium cihazlarının sertifikalarını getir',
    role: {
      central_manager: 'Central Manager',
      managed_unit: 'yönetilen birim',
    },
    peerError: 'Bağlanılamadı: {reason}',
    trusted: 'Güveniliyor',
    peerAccepted: 'Şu anki ayar bu sertifikayı kabul ediyor.',
    peerRefused: 'Şu anki ayar bu sertifikayı reddediyor: {reason}',
    issuer: 'Veren',
    selfSigned: 'Kendinden imzalı',
    isCA: 'CA sertifikası',
    leaf: 'Cihaz sertifikası',
    useCert: 'Buna güven',
    compareHint: 'Güvenmeden önce SHA-256 parmak izini Guardium\'daki sertifikayla karşılaştırın.',
    compareInfo: 'Cihaz CA\'sını göndermiyorsa cihaz sertifikasının kendisine güvenin (pinning): her cihaz için bir tane ekleyin; sertifika yenilenince yeniden ekleyin.',
    insecureWarn: 'Doğrulama devre dışıyken ağdaki biri Guardium gibi davranıp CM kimlik bilgilerini ve REST anahtarını ele geçirebilir.',
    untrustedTitle: '{n} Guardium cihazının sertifikasına güvenilmiyor',
    untrustedHint: "Bu cihazların S-TAP durumu okunamıyor. Aşağıda \"Guardium cihazlarının sertifikalarını getir\" ile sertifikaları alın, SHA-256 parmak izini Guardium'dakiyle karşılaştırıp \"Buna güven\" deyin ve kaydedin.",
    saved: 'Sertifika doğrulama ayarı kaydedildi (worker\'larda en geç 30 sn içinde geçerli olur).',
  },
};

export default guardTls;
