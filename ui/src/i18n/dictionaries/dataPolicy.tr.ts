// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// dataPolicy - Turkish part. Data policy for what is sent to the model: Open / Smart masking / Strict for an AI provider and an MCP key.

const dataPolicy = {
  dataPolicy: {
    label: 'Modele giden veri',
    open: 'Açık',
    smart: 'Akıllı maskeleme',
    strict: 'Sıkı',
    openHint: 'Değerler olduğu gibi gider. Yalnız verinin çıkmasına izin verilen modellerde (kurum içi / yerel) seçin.',
    smartHint: "Varsayılan. SQL'deki her değer türüyle gider: '<TCKN>', '<EMAIL>', <NUM>, '<TEXT len=8>'. Saldırı izleri (tırnak, OR 1=1, UNION, SLEEP…) ve eşitlikler tanınır kalır; değerin kendisi gitmez.",
    strictHint: 'SQL metni hiç gitmez; yalnız işlem türü, nesneler, sayılar ve tespit izleri.',
    openAdminOnly: 'Açık (maskesiz) seçeneğini yalnız yönetici seçebilir.',
    badge: 'maskeli gönderildi ({p})',
    col: 'Veri',
    changed: 'Veri politikası güncellendi',
  },
};

export default dataPolicy;
