// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// clusterRerender - English part. System & Cluster -> Cluster -> Node files (src/components/assurance/continuity/ClusterRerenderPanel.tsx).

const clusterRerender = {
  clusterRerender: {
    title: 'Node files',
    hintShort: 'Applies the compose changes of a new version to existing nodes.',
    hint: 'Re-renders the docker-compose.yml and node.env of nodes added by the wizard. Only application services whose definition changed are recreated, one at a time; PostgreSQL, ClickHouse, Keeper, Redpanda and etcd are not restarted.',
    open: 'Re-render node files',
    nodeCol: 'Node',
    stateCol: 'State',
    restartCol: 'Recreated',
    self: 'this node',
    none: 'None',
    files: 'Written: {files}',
    selfLater: 'control-plane restarts after the job ends',
    commands: 'Run on this node by hand:',
    allCurrent: 'Every node is current; nothing restarts.',
    blocked: 'The job cannot start: fix the reason in the red rows. Nothing is written to any node.',
    ready: 'Nodes are refreshed one at a time; if a node fails, its old files are put back and the job stops.',
    apply: 'Re-render',
    running: 'Re-rendering the node files…',
    jobTitle: 'Last re-render',
    jobBy: '{by} · {at}',
    showSteps: 'Show steps ({n})',
    hideSteps: 'Hide steps',
    succeeded: 'Completed',
    failed: 'Failed',
    runningState: 'Running',
    state: {
      current: 'Current',
      changes: 'Changes',
      blocked: 'Refused',
      manual: 'Manual',
      skipped: 'Skipped',
      unreachable: 'Unreachable',
      error: 'Error',
    },
  },
};

export default clusterRerender;
