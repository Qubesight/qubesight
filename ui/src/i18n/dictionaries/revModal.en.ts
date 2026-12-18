// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// revModal - RevisionHistoryModal English fragment (key-parallel with .tr.ts).
const revModal = {
  revModal: {
    title: 'Revision & Snapshot History',
    entityGroup: 'Group',
    entityPolicy: 'Policy',
    errorFetch: 'Failed to fetch snapshot history',
    errorLoad: 'An error occurred while loading history',
    confirmRollbackTitle: 'Roll back to Revision #{revision}?',
    confirmRollback:
      '"{title}" is rolled back to Revision #{revision}; this creates a new revision record.',
    rollbackFailed: 'Rollback operation failed',
    rollbackSuccess: 'Successfully rolled back to Revision #{revision}.',
    rollbackError: 'An error occurred during rollback',
    loading: 'Loading snapshot history...',
    empty: 'No saved snapshots or revisions yet.',
    emptyNote:
      'An automatic snapshot is generated whenever a change is made or a synchronization completes.',
    revisionLabel: 'Revision #{revision}',
    latestBadge: 'Current Active',
    defaultDescription: 'Snapshot',
    system: 'System',
    rollingBack: 'Rolling back...',
    rollbackBtn: 'Roll Back to This Version',
    close: 'Close',
  },
};

export default revModal;
