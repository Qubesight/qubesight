// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// aiJob - Turkish part. Local model notice and job state.

const aiJob = {
  aiJob: {
    notice: 'Yerel model çalışıyor. İşlemcide (CPU) yavaş olabilir; pencereyi kapatabilirsiniz, sonuç hazır olunca burada görünür.',
    hint: 'Yerel model sunucunuzun işlemcisinde çalışır; cevap bazen birkaç dakika sürer. İş sunucuda sürer: pencereyi kapatıp dönebilirsiniz. Varsayılan olarak sınır konmaz (yönetici Ayarlar → Asistan\'dan sınır koyabilir). Büyük bir model bağlarsanız cevaplar saniyeler sürer.',
    queued: 'Sırada: {pos}. sıra',
    waking: 'Model uyandırılıyor (boşta kalmıştı)',
    warming: 'Model ısınıyor (geçişten ya da yeniden başlatmadan sonra birkaç dakika sürebilir) · {time}',
    ruleBased: 'Kural tabanlı sonuç hazırlanıyor · {time}',
    running: 'Çalışıyor · {time}',
    cancel: 'Vazgeç',
    ruleNow: 'Kural tabanlı sonucu şimdi göster',
    cancelling: 'vazgeçiliyor… (model boşalıyor)',
    cancelled: 'Vazgeçildi.',
    resumed: 'Önceki işiniz hâlâ sürüyor; sonuç hazır olunca burada görünür.',
    settings: {
      title: 'Yerel model bekleme sınırı',
      hint: 'Yerel modelde bir cevap için en çok ne kadar beklensin. Varsayılan sınırsızdır: model çalıştığı sürece beklenir. Sınır dolarsa akış kural tabanlı sonucu kullanır.',
      unlimited: 'Sınırsız',
      minutes: '{n} dk',
      saved: 'Kaydedildi.',
    },
  },
};

export default aiJob;
