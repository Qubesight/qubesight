// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// info - Turkish part. Shared strings of the explanation components (InfoHint, InfoBox, CopyField, Field required marker).
// The namespace is `info`: the core has a top-level `common` key and fragments are merged shallowly, so `common` cannot be used.

const info = {
  info: {
    label: 'Daha fazla bilgi',
    labelFor: '{name} hakkında daha fazla bilgi',
    guide: 'Kılavuz',
    copy: 'Kopyala',
    copied: 'Kopyalandı',
    copyFailed: 'Kopyalanamadı',
    required: 'Zorunlu',
    showTipsAgain: 'İpuçlarını yeniden göster',
    dismiss: 'Kapat',
    expand: 'Ayrıntıları göster',
    collapse: 'Ayrıntıları gizle',
  },
};

export default info;
