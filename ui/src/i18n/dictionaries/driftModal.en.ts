// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// driftModal - DriftResolutionModal English fragment (key-parallel with .tr.ts).
const driftModal = {
  driftModal: {
    titlePolicy: 'Comparison with the Guardium CM',
    idLabel: 'ID: {id}',
    entityLabel: 'Entity:',
    loading: 'Comparing Guardium and QubeSight data...',
    noData: 'No comparison data found.',
    inSyncTitle: 'Fully Synchronized (No Drift)',
    inSyncMessage:
      'Definitions match exactly between the QubeSight local database and the Guardium Central Manager (CM).',
    driftTitle: 'Version Drift Detected',
    driftMessage:
      'There is an inconsistency between the Guardium Central Manager (CM) and the QubeSight local database. Please select which version should take precedence.',
    qsRuleCount: 'QubeSight Rule Count',
    cmRuleCount: 'Guardium CM Rule Count',
    detailedDiffs: 'Detailed Differences Detected ({n})',
    resolveErrorFallback: 'An error occurred during the synchronization operation.',
    syncSectionTitle: 'Synchronization Operation',
    syncFromGuardiumTitle: 'Guardium → QubeSight DB Sync',
    syncFromGuardiumDesc:
      'The current and authoritative record on Guardium CM is read and transferred into the QubeSight database.',
    syncFromGuardiumNote:
      'Differences are corrected automatically and the QubeSight local cache is refreshed.',
    syncingFromGuardium: 'Syncing from Guardium...',
    syncFromGuardiumBtn: 'Sync Current Version from Guardium (Write to DB)',
    showDetails: 'Detailed diff',
    close: 'Close',
  },
};

export default driftModal;
