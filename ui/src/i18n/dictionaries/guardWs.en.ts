// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// guardWs - English fragment (hardcoded strings in GuardiumWorkspace.tsx not
// covered by the core guardium.* section).

const guardWs = {
  guardWs: {
    col: {
      name: 'Name',
      status: 'Status',
      cmAddress: 'CM address',
      cliUser: 'CLI user',
      api: 'REST API',
      server: 'Server',
      protocol: 'Protocol',
      directory: 'Directory',
      secrets: 'Secret keys',
      actionsFor: 'Actions for {name}',
    },
    // Path discovery
    discoverFail: 'Discovery failed',
    discoverError: 'Directory discovery error',
    serverAndPassRequired: 'Server and password are required',

    // Health data / Inspection Engine
    healthFetchFail: 'Failed to fetch Guardium health data',
    engineApplyFail: 'Failed to apply Inspection Engine setting',
    engineApplyPartial: 'Inspection Engine setting applied; {n} collectors could not be restarted.',
    engineApplyOk: 'Inspection Engine setting applied and collectors restarted sequentially.',
    engineFixConfirmTitle: 'Restart the collectors?',
    engineFixConfirmBody: 'The Inspection Engine setting is applied to these collectors under {cm}, and each is restarted in turn:\n{list}',
    engineFixConfirmAccept: 'Apply and restart',

    // Default archive environment names (human-readable names stored in backend)
    archiveEnvSuffix: ' Archive',
    localArchiveName: 'Local Archive',
    archiveHostNamed: 'Archive-{host}',

    // Wizard / bootstrap notifications
    wizDoneDetail: '{n} archives',
    streamStartFail: 'Failed to start response stream',
    partialSetupNotice: 'Guardium connection saved; some optional setup steps were not completed.',
    archiveSaveFail: 'Failed to save archive environment: {msg}',

    // Group sync
    groupSyncTitle: 'Copy the Guardium groups?',
    groupSyncConfirm: 'Group names, members and types are copied to QubeSight as-is. If you skip, you can copy them later from the Groups tab.',
    groupSyncAccept: 'Copy groups',
    groupSyncSkip: 'Skip for now',
    groupSyncFailed: 'Could not start the group sync',
    groupSyncAlreadyRunning: 'Group sync is already running',
    groupSyncStarted: 'Guardium groups are being copied in the background (names/types/members)',
    groupSyncProgressHint: 'You can follow the progress on the Groups page',

    // Delete confirmations / notifications
    deleteIntegrationFail: 'Failed to delete {ip} integration',
    deleteIntegrationOk: '{ip} integration deleted',
    confirmDeleteEnvTitle: 'Delete the "{name}" archive environment?',
    confirmDeleteEnv: 'The environment and its file records are deleted. This cannot be undone.',
    deleteEnvFail: 'Failed to delete {name} archive environment',
    deleteEnvOk: '{name} archive environment deleted',

    // Connected sources list
    fallbackArchiveName: 'Guardium Archive ({host})',
    secretCount: '{n} secrets',
    archiveConfigured: 'Configured',
    archiveConfiguredHint: 'Registered; the connection is tested during scans and restores',

    // Health check section
    healthDetailsTitle: 'Detailed telemetry and topology',
    healthDetailsDesc: 'Topology map, SNMP and Buff Usage charts, engine settings and best-practice checks',
    healthCheckTitle: 'Health check',
    sub: { overview: 'Overview', telemetry: 'Telemetry (SNMP, Buff)', topology: 'Topology', checks: 'Health check' },
    healthCheckDesc: 'Best-practice checks refresh every {n} minutes.',
    healthRefreshTitle: 'Refresh health view',
    refresh: 'Refresh',
    healthLoading: 'Reading health data…',
    healthWaiting: 'Waiting for health data.',

    // CLI password prompt (engine restart)
    cliPassRequiredTitle: 'CLI password required',
    cliPassRequiredDesc: 'No CLI password is stored for {ip}. The restart runs sequentially across collectors.',
    cliPassWarning: 'The password is used only for this operation; it is never stored permanently.',
    cliUserLabel: 'CLI user',
    cliPassLabel: 'CLI password',
    applyAndRestart: 'Apply setting and restart',

    // Wizard source cards
    ehSourceDesc: 'Database event stream via Event Hubs (Kafka protocol)',
    kinesisSourceDesc: 'Audit stream via RDS/Aurora → CloudWatch Logs → Kinesis Data Streams',
    roadmapDamName: 'Other DAM platforms',
    roadmapVaultName: 'Database audit vaults',
    roadmapDamDesc: 'DAM and WAF audit logs',
    roadmapVaultDesc: 'Centralized database audit vault',
    syslogAllowlistDesc: 'No setup needed; sender addresses are allowed in Data Sources → Access allowlist.',

    // SSH host key confirmation (Guardium CLI, archive server)
    sshHostKeyUnknownTitle: 'Confirm the SSH key of {address}',
    sshHostKeyChangedTitle: 'The SSH key of {address} changed',
    sshHostKeyAccept: 'Accept key',
    sshHostKeyUnknown:
      'The SSH key of {address} is not confirmed yet; no password was sent.\n\nFingerprint ({type}):\n{fp}\n\nCheck it with the server’s administrator (compare with ssh-keyscan output). If you confirm, the key is pinned and the connection is retried.',
    sshHostKeyChanged:
      'The SSH key of {address} differs from the confirmed one; no password was sent. Unless the server was reinstalled this may be an attack.\n\nNew fingerprint ({type}):\n{fp}\n\nConfirm only after checking with the server’s administrator; the new key replaces the old one.',
    sshHostKeyRejected: 'SSH host key not confirmed; no connection was made.',
    subLabel: 'Health view',
  },
};

export default guardWs;
