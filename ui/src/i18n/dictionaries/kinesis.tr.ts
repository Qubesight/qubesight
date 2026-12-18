// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// kinesis - Turkish part
const kinesis = {
  kinesis: {
    col: {
      name: 'Ad',
      status: 'Erişim',
      kind: 'Tür',
      stream: 'Stream',
      credentials: 'Kimlik',
      workerIdentity: 'Worker kimliği',
      actionsFor: '{name} eylemleri',
      testing: 'Sınanıyor…',
    },
    subtitle: 'RDS/Aurora etkinlik ve denetim loglarını AWS Kinesis Data Streams\'ten okur.',
    info: 'RDS/Aurora Database Activity Streams kayıtlarını (KMS ile şifreli) ve CloudWatch Logs üzerinden gelen RDS/Aurora denetim loglarını alır.',
    actions: {
      newIntegration: 'Yeni entegrasyon',
    },
    errors: {
      loadFailed: 'Liste alınamadı',
      connection: 'Bağlantı hatası',
      requiredFields: 'Ad, Region ve Stream zorunludur',
      saveFailed: 'Kaydedilemedi',
      deleteFailed: 'Silinemedi',
    },
    notices: {
      saved: 'Kaydedildi',
      deleted: 'Silindi',
      testOk: 'Bağlantı başarılı',
      testFail: 'Bağlantı başarısız',
    },
    deleteConfirmTitle: 'Entegrasyon silinsin mi?',
    deleteConfirm: '"{name}" entegrasyonundan log alımı durur. Daha önce alınan loglar ve okuma konumu silinmez.',
    status: {
      connected: 'Erişim doğrulandı',
      failed: 'Erişim hatası',
      pausedLicense: 'Enterprise özelliği — duraklatıldı',
      paused: 'Duraklatıldı (okuma devre dışı)',
      unknown: 'Sınanmadı',
    },
    empty: {
      title: 'Henüz Kinesis entegrasyonu yok',
      step1: 'AWS\'de Database Activity Stream\'i ya da log export\'u açın',
      step1Info: 'Aurora ve RDS for Oracle/SQL Server: Database Activity Stream\'i (async) müşteri KMS anahtarıyla başlatın, aws-rds-das-<kaynak-kimliği> akışını kullanın. Aksi halde log export\'u açıp log group\'a Kinesis hedefli Subscription Filter ekleyin.',
      step2: 'QubeSight\'ın akışı okumasına izin verin (IAM eylemleri)',
      step2Info: 'Bu eylemleri akış için ekleyin. Database Activity Stream için ayrıca KMS anahtarında kms:Decrypt verin.',
      step3: 'İlk entegrasyonu ekle: region, akış adı, anahtarlar; sonra Sına',
      step3Info: 'Anahtar girilmezse worker\'ın AWS kimliği (instance profile / IRSA) kullanılır. Worker shard\'ları kendisi izler, okuma konumlarını PostgreSQL\'de tutar.',
      step4: 'Olaylar gelir; JSON olmayan satırlar Log Kuyruğu\'na düşer',
      step4Info: 'Kabul edilen gövdeler: CloudWatch Logs zarfı (logEvents[].message), JSON dizisi, {"records":[...]} zarfı ya da tek olay JSON.',
      addFirst: 'İlk entegrasyonu ekle',
    },
    kind: {
      das: 'Database Activity Streams',
      cloudwatch: 'CloudWatch Logs',
    },
    card: {
      disabled: 'Devre dışı',
      keysStored: 'IAM anahtarları kayıtlı',
      eventsReceived: 'Alınan olay',
      lastEvent: 'Son olay',
      noEvents: 'Henüz olay yok',
      workerStatus: 'Worker durumu',
      onHold: 'Erişim sorunu — okuma bekletiliyor',
      listening: 'Shard\u2019lar dinlemede',
      disabledStatus: 'Devre dışı',
    },
    form: {
      editTitle: 'Entegrasyonu düzenle',
      newTitle: 'Yeni Kinesis entegrasyonu',
      name: 'Entegrasyon adı',
      namePh: 'örn. Prod RDS Audit',
      sourceLabel: 'Kaynak etiketi:',
      sourceNamePlaceholder: '<ad>',
      region: 'AWS bölgesi',
      regionPh: 'örn. eu-central-1',
      stream: 'Stream adı',
      streamPh: 'örn. aws-rds-das-cluster-ABC123 ya da rds-audit-logs',
      streamInfo: 'Database Activity Stream\'de (aws-rds-das-...) ayrıca KMS anahtarında kms:Decrypt gerekir; Sınama bir kaydı çözerek bunu doğrular.',
      keysInfo: 'Anahtarlar şifreli saklanır. Boşsa worker\'ın AWS kimlik zinciri kullanılır (instance profile / IRSA). Gerekli: kinesis:DescribeStreamSummary, GetShardIterator, GetRecords, ListShards.',
      saving: 'Kaydediliyor...',
    },
  },
};

export default kinesis;
