// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// dataPolicy - English part. Data sent to the model: Open / Smart masking / Strict for AI providers and MCP keys.

const dataPolicy = {
  dataPolicy: {
    label: 'Data sent to the model',
    open: 'Open',
    smart: 'Smart masking',
    strict: 'Strict',
    openHint: 'Values are sent as they are. Choose only for models that may receive the data (in-house / local).',
    smartHint: "Default. Every SQL value is sent as its type: '<TCKN>', '<EMAIL>', <NUM>, '<TEXT len=8>'. Attack traces (quotes, OR 1=1, UNION, SLEEP…) and equalities stay recognisable; the value itself is not sent.",
    strictHint: 'No SQL text is sent; only the operation, objects, counts and detection traces.',
    openAdminOnly: 'Only an administrator can choose Open (unmasked).',
    badge: 'sent masked ({p})',
    col: 'Data',
    changed: 'Data policy updated',
  },
};

export default dataPolicy;
