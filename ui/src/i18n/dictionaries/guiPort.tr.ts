// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// guiPort - Turkish part. System and Cluster -> Cluster -> GUI access (src/components/assurance/continuity/GuiPortPanel.tsx).

const guiPort = {
  guiPort: {
    title: 'GUI erişimi',
    hintShort: 'Web arayüzü portu; değişiklik bütün tam düğümlere sırayla uygulanır.',
    hint: 'Arayüzün (web) portu. Değişiklik kümedeki bütün tam düğümlere sırayla uygulanır; log alımı etkilenmez.',
    current: 'Arayüz portu',
    address: 'Adres',
    mixed: 'Düğümlerin portu farklı (yarım kalmış bir geçiş): aynı portu yeniden uygulayın.',
    change: 'Portu değiştir',
    newPort: 'Yeni port',
    newPortHint: 'Örn. 443 (tarayıcıda adres portsuz yazılır). Ürünün kendi portları kabul edilmez.',
    check: 'Denetle',
    checking: 'Düğümler denetleniyor…',
    nodeCol: 'Düğüm',
    stateCol: 'Durum',
    vipHolder: 'sanal IP burada',
    allFree: 'Port bütün düğümlerde boş; geçiş yapılabilir.',
    notFree: 'Port bazı düğümlerde kullanılamıyor; geçiş yapılamaz.',
    already: 'Arayüz zaten bu portta.',
    stepsTitle: 'Ne olacak',
    step1: 'Sanal IP\'yi taşımayan düğümler önce: ön kapı yeni portla yeniden başlar, yanıt verdiği doğrulanır.',
    step2: 'Sanal IP\'yi taşıyan düğüm en son: ön kapı yeni porta geçer; sanal IP yer değiştirmez.',
    step3: 'Yeni port bir düğümde yanıt vermezse bütün düğümler eski porta döner.',
    step4: 'Arayüz birkaç saniye kesilir; bu sayfa yeni adrese kendiliğinden geçer. Log alımı (syslog, Kafka, Guardium) durmaz.',
    settingsTitle: 'Eski portu içeren ayarlar (geçişten sonra güncelleyin)',
    cloudTitle: 'Bulut kurulumu',
    cloudAck: 'Bulut yük dengeleyicisini ve güvenlik kurallarını yeni porta açtım',
    apply: 'Portu değiştir',
    running: 'Port değiştiriliyor…',
    jobTitle: 'Son port değişikliği',
    showSteps: 'Adımları göster ({n})',
    hideSteps: 'Adımları gizle',
    succeeded: 'Tamamlandı',
    failed: 'Başarısız',
    runningState: 'Sürüyor',
    moving: 'Arayüz yeni porta geçti. Yeni adres açılıyor: {url}',
    openNew: 'Yeni adresi aç',
    newAddress: 'Yeni adres',
    pendingTitle: 'Bekleyen keepalived ayarı',
    pendingText: '{nodes} düğümünde keepalived yeni portu izliyor (kontrol betiği yerinde güncellendi), ama kalıcı ayarı "Şimdi uygula" ile yazılır: sanal IP yer değiştirmesin diye şimdi yeniden başlatılmadı. O zamana kadar konteyner yeniden başlarsa arayüz izlemesi eski porta bakar; log girişi izlemesi etkilenmez.',
    pendingApply: 'Şimdi uygula',
    pendingWarn: 'Sanal IP birkaç saniyeliğine diğer düğüme geçer: TCP log kaynakları yeniden bağlanır; o anda yoldaki satırlar kaybolabilir (düz TCP syslog\'un onayı yoktur). Yoğun olmayan bir saatte yapın.',
    pendingPwHint: 'Kendi giriş parolanız (yeniden doğrulama). keepalived\'in ayrı bir parolası sorulmaz.',
    pendingDone: 'Keepalived kalıcı ayarı uygulandı.',
    devNote: 'Bu sayfa ön kapıdan açılmadığı için kendiliğinden yeni adrese geçmez.',
  },
};

export default guiPort;
