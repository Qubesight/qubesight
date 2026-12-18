// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// info - English part. Shared strings of the explanation components (InfoHint, InfoBox, CopyField, Field required marker).
// Namespace is `info` (not `common`: core already owns the top-level `common` key and fragments are spread shallowly).

const info = {
  info: {
    label: 'More information',
    labelFor: 'More information about {name}',
    guide: 'Guide',
    copy: 'Copy',
    copied: 'Copied',
    copyFailed: 'Could not copy',
    required: 'Required',
    showTipsAgain: 'Show tips again',
    dismiss: 'Dismiss',
    expand: 'Show details',
    collapse: 'Hide details',
  },
};

export default info;
