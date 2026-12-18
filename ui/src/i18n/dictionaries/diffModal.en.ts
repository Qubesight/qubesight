// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// diffModal - DetailedDiffModal English fragment (key-parallel with .tr.ts).
const diffModal = {
  diffModal: {
    title: 'Guardium Live vs Local State Comparison (Diff)',
    entityGroup: 'Group',
    entityPolicy: 'Policy',
    errorFetch: 'Failed to fetch live diff information',
    errorLoad: 'An error occurred while loading the diff',
    loading: 'Calculating differences with the Guardium live device...',
    noDiff: 'Diff information not found.',
    inSync: 'Fully Synchronized: No differences found.',
    inSyncNote:
      'The definition in the QubeSight local database fully matches the one on Guardium CM.',
    toAdd: 'To Be Added',
    toRemove: 'To Be Removed',
    toModify: 'To Be Modified',
    detailsTitle: 'Difference Details ({n})',
    badgeAdded: 'New',
    badgeRemoved: 'Removed',
    badgeModified: 'Modified',
    close: 'Close',
  },
};

export default diffModal;
