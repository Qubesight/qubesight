// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// infraUpdate - Turkish part. "Update infrastructure" (src/components/settings/InfraUpdatePanel.tsx): Patch Management and System & Cluster -> Cluster -> Access;
// the standing notice (src/components/shell/InfraBehindBanner.tsx).

const infraUpdate = {
  infraUpdate: {
    title: 'Altyapıyı güncelle',
    hintShort: {
      single: 'QubeSight\'ın altındaki bileşenleri (log veritabanı, log alımı, mesaj aracısı, asistan) bu sürümün getirdiği sürümlere, güvenli bir sırayla taşır.',
      cluster: 'Kümedeki her düğümde QubeSight\'ın altındaki bileşenleri bu sürümün getirdiği sürümlere, adım adım ve güvenli bir sırayla taşır.',
    },
    hint: 'Bir sürüm, mevcut bir kurulumun çalıştırdığından daha yeni üretici bileşenleri getirebilir. QubeSight\'ı güncellemek bunları kendiliğinden yeni sürümlerle yeniden başlatmaz; bu işlem bunu açıkça yapar. Her bileşen kendi maliyetiyle ayrı bir adımdır: o sırada neyin kullanılamadığı, ne kadar sürdüğü ve geri alınıp alınamadığı. Adımlar gösterilen sırayla, birbiri ardına çalışır ve ilk hatada durur; sonrasında yeniden başlattığınızda hâlâ geride olanla devam eder. Bir adım sürerken olaylar kaynaklarında ya da disk tamponunda bekler, kaybolmaz. Önce yedek alın: geri alınamayan adımlar, yeni sürüm veriyi açtıktan sonra geri dönüş bırakmaz.',
    open: 'İncele ve güncelle',
    cost: {
      down: 'O sırada kullanılamayan',
      duration: 'Süre',
      reversible: {
        yes: 'Geri alınabilir: başarısız bir adım eski tanımı geri koyar',
        until_open: 'Aşağıda belirtilen noktaya kadar geri alınabilir',
        no: 'Yapıldıktan sonra geri alınamaz',
      },
    },
    unfinishedHint: 'Güncelleme yapıldı ama son denetim geçmedi. Denetimi yeniden çalıştırın: hiçbir şeyi değiştirmez, yalnızca denetimi tekrarlar ve kaydı kapatır.',
    whyHere: 'Bu sırada olmasının nedeni',
    rowState: {
      current: 'Güncel',
      behind: 'Geride',
      unfinished: 'Güncelleme yapıldı, son denetim bekliyor',
      blocked: 'Başlayamaz',
      manual: 'Otomatik değil',
      pending: 'Bekliyor',
      unknown: 'Bilinmiyor',
    },
    pending: 'Bu derlemede bekliyor: burada yapılacak bir şey yok.',
    image: {
      present: 'Yeni imaj bu sunucuda zaten var.',
      tar: 'Yeni imaj, kurulum dizinindeki bir arşivden yüklenir (sürüm kilidine göre doğrulanır).',
      pull: 'Yeni imaj kilitli özet (digest) değeriyle indirilir ve sürüm kilidine göre doğrulanır.',
      copy: 'Yeni imaj başka bir düğümden kopyalanır ve sürüm kilidine göre doğrulanır.',
      channel: 'İmzalı imaj arşivi, güncelleme başlarken güncelleme kanalından indirilir ve hiçbir şey yüklenmeden önce sürümün imzalı kaydına göre (SHA-256, imaj kimliği, katmanlar) doğrulanır.',
      build: 'UYARI: imzalı arşiv yok (güncelleme kanalı ya da çevrimdışı paket): imaj bu sunucuda derlenir ve imzalı bir kimliği yoktur.',
      missing: 'Yeni imaj yok: doğrulanamayan hiçbir şey indirilmez.',
    },
    order: 'Sıra: {order}.',
    confirm: {
      clickhouse_downtime: 'Güncelleme sürerken log veritabanının tüm düğümlerde kullanılamayacağını kabul ediyorum',
      clickhouse_no_rollback: 'Yeni ClickHouse veri dizinini açtıktan sonra eski ClickHouse\'a dönüş olmadığını anlıyorum; yedeğim var',
      clickhouse_single_node: 'Bunun tek sunucu olduğunu onaylıyorum: log veritabanı geri gelene kadar panolar ve aramalar durur',
      redpanda_downtime: 'Log kabulünün ve işlemenin dakikalarca duracağını kabul ediyorum (olaylar Vector disk tamponunda ve Filebeat\'te bekler; bağlantının koptuğu anda yoldaki düz TCP syslog satırları kaybolabilir; UDP syslog dinleyicisi yoktur)',
      vector_gap: 'Tek sunucu: Vector değişirken log girişi birkaç saniye dinlemez (uçuştaki olaylar disk tamponunda kalır)',
    },
    blocked: 'Güncelleme başlayamaz: yukarıdaki nedeni giderin. Hiçbir şey değişmez.',
    ready: 'Her adım bir sonrakinden önce doğrulanır; dönüşü olmayan noktadan önce bir hata olursa eski sürüm geri konur. Başlatmak için parolanızı girin.',
    apply: 'Güncelle',
    running: 'Altyapı güncelleniyor…',
    runTitle: 'Son güncelleme',
    outage: 'Kesinti: {s} sn',
    showSteps: 'Adımları göster ({n})',
    hideSteps: 'Adımları gizle',
    state: {
      running: 'Sürüyor',
      succeeded: 'Tamamlandı',
      failed: 'Başarısız',
      rolled_back: 'Geri alındı',
      interrupted: 'Yarıda kaldı',
    },
    svcState: {
      pending: 'Bekliyor',
      running: 'Sürüyor',
      succeeded: 'Tamamlandı',
      failed: 'Başarısız',
      rolled_back: 'Geri alındı',
      skipped: 'Atlandı',
    },
    banner: {
      title: 'Altyapı bileşenleri bu sürümün gerisinde',
      cta: 'Altyapıyı güncelle',
    },
  },
};

export default infraUpdate;
