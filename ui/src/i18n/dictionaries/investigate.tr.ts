// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// investigate - Turkish part. Dashboards -> Security -> event -> Investigate (src/components/dashboards/InvestigatePanel.tsx).

const investigate = {
  inv: {
    button: 'İncele',
    title: 'İnceleme: {who}',
    collecting: 'Kanıt toplanıyor…',
    assessing: 'Dil modeli kanıtı değerlendiriyor…',
    verdict: { benign: 'Olağan', suspicious: 'Şüpheli', malicious: 'Kötü niyetli', needs_more_info: 'Bilgi yetersiz' },
    conf: { low: 'düşük', medium: 'orta', high: 'yüksek' },
    confidence: 'Güven: {c}',
    localModel: 'yerel model',
    ruleBased: 'kural tabanlı',
    nextSteps: 'Önerilen adımlar:',
    aiNote: 'Değerlendirme yalnız aşağıdaki kanıta dayanır; atıflara tıklayınca ilgili satır vurgulanır. Karar kişiye aittir.',
    failed: 'başarısız',
    sensitive: 'hassas',
    windowEvents: 'Pencerede {n} olay, {f} başarısız',
    subjectTitle: 'Konu',
    rate: 'saatte {w} olay (önceki {d} günün ortalaması {b})',
    newClient: 'yeni istemci',
    newProgram: 'yeni program',
    newDatabase: 'yeni veritabanı',
    newClasses: 'ilk kez: {c}',
    offHours: 'mesai dışı',
    col: { id: '', time: 'Zaman', user: 'Kullanıcı', client: 'İstemci', db: 'Veritabanı', op: 'İşlem', sql: 'SQL' },
    session: 'Aynı oturumun olayları ({n})',
    sensitiveObjects: 'Hassas nesneler:',
    changes: 'Değişiklik kaydı:',
    signals: 'Tehdit sinyalleri:',
    logins: '{f} başarısız / {s} başarılı giriş · en yoğun dakikada {p}',
    successAfterFailure: 'başarısızlardan sonra başarılı giriş',
    accountsTried: 'denenen hesaplar:',
    openReport: 'Raporda aç',
  },
};

export default investigate;
