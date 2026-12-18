// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// clusterRerender - Turkish part. System and Cluster -> Cluster -> Node files (src/components/assurance/continuity/ClusterRerenderPanel.tsx).

const clusterRerender = {
  clusterRerender: {
    title: 'Düğüm dosyaları',
    hintShort: 'Yeni sürümün compose değişikliklerini mevcut düğümlere uygular.',
    hint: 'Sihirbazla eklenen düğümlerin docker-compose.yml ve node.env dosyasını yeniden üretir. Yalnız tanımı değişen uygulama servisleri tek tek yeniden oluşturulur; PostgreSQL, ClickHouse, Keeper, Redpanda ve etcd yeniden başlatılmaz.',
    open: 'Düğüm dosyalarını yeniden üret',
    nodeCol: 'Düğüm',
    stateCol: 'Durum',
    restartCol: 'Yeniden oluşturulacak',
    self: 'bu düğüm',
    none: 'Hiçbiri',
    files: 'Yazılacak: {files}',
    selfLater: 'control-plane iş bitince yeniden açılır',
    commands: 'Bu düğümde elle çalıştırın:',
    allCurrent: 'Bütün düğümler güncel; hiçbir şey yeniden başlamaz.',
    blocked: 'İş başlatılamaz: kırmızı satırlardaki neden giderilmeli. Hiçbir düğüme yazılmaz.',
    ready: 'Düğümler tek tek yenilenir; bir düğümde hata olursa eski dosyalar geri konur ve iş durur.',
    apply: 'Yeniden üret',
    running: 'Düğüm dosyaları yeniden üretiliyor…',
    jobTitle: 'Son yeniden üretme',
    jobBy: '{by} · {at}',
    showSteps: 'Adımları göster ({n})',
    hideSteps: 'Adımları gizle',
    succeeded: 'Tamamlandı',
    failed: 'Başarısız',
    runningState: 'Sürüyor',
    state: {
      current: 'Güncel',
      changes: 'Değişiklik var',
      blocked: 'Reddedilir',
      manual: 'Elle yapılır',
      skipped: 'Atlanır',
      unreachable: 'Erişilemiyor',
      error: 'Hata',
    },
  },
};

export default clusterRerender;
