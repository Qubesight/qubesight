// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// guiPort - English part. System & Cluster -> Cluster -> GUI access (src/components/assurance/continuity/GuiPortPanel.tsx).

const guiPort = {
  guiPort: {
    title: 'GUI access',
    hintShort: 'The web interface port; a change reaches every full node in turn.',
    hint: 'The port of the web interface. A change is applied to every full node of the cluster in turn; log ingest is not affected.',
    current: 'Interface port',
    address: 'Address',
    mixed: 'The nodes use different ports (an interrupted change): apply the same port again.',
    change: 'Change port',
    newPort: 'New port',
    newPortHint: 'E.g. 443 (the address is then typed without a port). The product\'s own ports are not accepted.',
    check: 'Check',
    checking: 'Checking the nodes…',
    nodeCol: 'Node',
    stateCol: 'State',
    vipHolder: 'holds the virtual IP',
    allFree: 'The port is free on every node; the change can be made.',
    notFree: 'The port cannot be used on some nodes; the change cannot be made.',
    already: 'The interface already uses this port.',
    stepsTitle: 'What happens',
    step1: 'Nodes without the virtual IP first: the gateway restarts on the new port and is checked to answer.',
    step2: 'The node holding the virtual IP last: its gateway moves to the new port; the virtual IP does not move.',
    step3: 'If the new port does not answer on a node, every node goes back to the old port.',
    step4: 'The interface is down for a few seconds; this page moves to the new address by itself. Log ingest (syslog, Kafka, Guardium) does not stop.',
    settingsTitle: 'Settings that contain the old port (update them after the change)',
    cloudTitle: 'Cloud installation',
    cloudAck: 'I opened the cloud load balancer and security rules for the new port',
    apply: 'Change port',
    running: 'Changing the port…',
    jobTitle: 'Last port change',
    showSteps: 'Show steps ({n})',
    hideSteps: 'Hide steps',
    succeeded: 'Completed',
    failed: 'Failed',
    runningState: 'Running',
    moving: 'The interface moved to the new port. Opening the new address: {url}',
    openNew: 'Open the new address',
    newAddress: 'New address',
    pendingTitle: 'Pending keepalived setting',
    pendingText: 'On {nodes} keepalived already watches the new port (its check script was updated in place), but its persistent setting is written with "Apply now": it was not restarted now so that the virtual IP does not move. Until then, if the container restarts, the interface check looks at the old port; the log ingest check is not affected.',
    pendingApply: 'Apply now',
    pendingWarn: 'The virtual IP moves to the other node for a few seconds: TCP log sources reconnect; a line in flight at that moment can be lost (plain TCP syslog has no acknowledgement). Do it at a quiet hour.',
    pendingPwHint: 'Your own sign-in password (re-authentication). keepalived has no separate password to enter.',
    pendingDone: 'The keepalived persistent setting was applied.',
    devNote: 'This page was not opened through the gateway, so it does not move to the new address by itself.',
  },
};

export default guiPort;
