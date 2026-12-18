// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// infraUpdate - English part. "Update infrastructure" (src/components/settings/InfraUpdatePanel.tsx): Patch Management and System & Cluster -> Cluster -> Access;
// the standing notice (src/components/shell/InfraBehindBanner.tsx).

const infraUpdate = {
  infraUpdate: {
    title: 'Update infrastructure',
    hintShort: {
      single: 'Brings the components under QubeSight (log database, log intake, message broker, assistant) to the versions this release ships, in a safe order.',
      cluster: 'Brings the components under QubeSight on every cluster node to the versions this release ships, one step at a time and in a safe order.',
    },
    hint: 'A release can ship newer vendor components than the ones an existing installation runs. Updating QubeSight does not restart them on new versions by itself; this action does, explicitly. Each component is its own step with its own cost: what is unavailable meanwhile, how long it takes and whether it can be undone. The steps run in the order shown, one after the other, and the run stops at the first failure; start it again afterwards and it continues with what is still behind. Events wait at their source or in a disk buffer while a step runs, so none are lost. Take a backup first: the irreversible steps leave no way back once the new version has opened the data.',
    open: 'Review and update',
    cost: {
      down: 'Unavailable meanwhile',
      duration: 'Takes',
      reversible: {
        yes: 'Can be undone: a failed step puts the old definition back',
        until_open: 'Can be undone until the point named below',
        no: 'Cannot be undone once done',
      },
    },
    unfinishedHint: 'The update is done, but the final check did not pass. Run the check again: it changes nothing, it only repeats the check and finishes the record.',
    whyHere: 'Why in this position',
    rowState: {
      current: 'Current',
      behind: 'Behind',
      unfinished: 'Update done, final check pending',
      blocked: 'Cannot start',
      manual: 'Not automated',
      pending: 'Pending',
      unknown: 'Unknown',
    },
    pending: 'Pending in this build: nothing to do here yet.',
    image: {
      present: 'The new image is already on this server.',
      tar: 'The new image is loaded from an archive in the install directory (checked against the release lock).',
      pull: 'The new image is downloaded by its locked digest and checked against the release lock.',
      copy: 'The new image is copied from another node and checked against the release lock.',
      channel: 'The signed image archive is downloaded from the update channel when the update starts and checked against the signed record of the release (SHA-256, image ID, layers) before anything is loaded.',
      build: 'WARNING: no signed archive is available (update channel or offline package): the image is built on this server and has no signed identity.',
      missing: 'The new image is not available: nothing is downloaded without a way to verify it.',
    },
    order: 'Order: {order}.',
    confirm: {
      clickhouse_downtime: 'I accept that the log database is unavailable on every node while it is updated',
      clickhouse_no_rollback: 'I understand that there is no way back to the old ClickHouse once the new one has opened the data directory; I have a backup',
      clickhouse_single_node: 'I confirm that this is a single server: dashboards and searches stop until the log database is back',
      redpanda_downtime: 'I accept that log acceptance and processing stop for minutes (events wait in the Vector disk buffer and at Filebeat; plain TCP syslog lines in flight when the connection is cut can be lost; there is no UDP syslog listener)',
      vector_gap: 'Single server: log intake does not listen for a few seconds while Vector is swapped (events in flight stay in the disk buffer)',
    },
    blocked: 'The update cannot start: resolve the reason above. Nothing is changed.',
    ready: 'Each step is verified before the next one; a failure before the point of no return puts the old version back. Enter your password to start.',
    apply: 'Update',
    running: 'The infrastructure is being updated…',
    runTitle: 'Last update',
    outage: 'Interruption: {s} s',
    showSteps: 'Show steps ({n})',
    hideSteps: 'Hide steps',
    state: {
      running: 'Running',
      succeeded: 'Completed',
      failed: 'Failed',
      rolled_back: 'Rolled back',
      interrupted: 'Interrupted',
    },
    svcState: {
      pending: 'Waiting',
      running: 'Running',
      succeeded: 'Completed',
      failed: 'Failed',
      rolled_back: 'Rolled back',
      skipped: 'Skipped',
    },
    banner: {
      title: 'Infrastructure components are behind this release',
      cta: 'Update infrastructure',
    },
  },
};

export default infraUpdate;
