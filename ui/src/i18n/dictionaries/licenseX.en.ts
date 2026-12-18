// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// licenseX - English fragment (hardcoded strings in src/components/settings/LicenseView.tsx not
// covered by the core license.* section).

const licenseX = {
  licenseX: {
    sub: { overview: 'Licence status and upload' },
    // Offline activation
    offlineRequired: 'Please select a .lic licence file or enter a valid licence token.',
    offlineValidateFail: 'Licence validation failed',
    offlineUnexpectedError: 'An unexpected error occurred while uploading the licence.',

    // Marketplace activation
    marketRequired: 'Subscription ID and Plan ID fields are required.',
    marketValidateFail: 'Marketplace subscription validation failed',
    marketUnexpectedError: 'An unexpected error occurred while validating the Marketplace subscription.',

    // Metering
    meteringFlushFail: 'Usage sync failed',
    meteringFlushUnexpected: 'An error occurred during usage sync.',
    meteringSyncedShort: 'Synced',
    meteringQueued: '{n} queued',

    // Expiry / grace banners
    graceBannerBody: 'Your licence has expired, but the system is still running within its grace period. Please upload a new licence for uninterrupted monitoring ({n} days left).',
    expiredBannerBody: 'Your current licence and its entire grace period have expired. Enterprise entitlements may be restricted.',

    // Status card details
    daysUnit: '{n} days',
    endsOn: 'Ends {d}',
    offerLabel: 'Offer',
    uploadAcceptedOver: 'Licence activated, but it covers {m} databases while {c} are monitored now. Log ingestion continues with no data loss; the over-entitlement warning stays until a larger licence is installed.',
    statusLoading: 'Loading licence status…',
    statusLoadFailed: 'Could not load the licence status. Try again with Refresh.',
    trialOffer: '30-day licence',
    limitOf: '/ {n} limit',
    usagePercentLabel: 'Usage',
    unconstrainedDesc: 'This deployment has no limit on monitored database servers (Community Edition, metered or unconstrained enterprise contract).',
    nodeBindingsFree: 'Node and pod scaling is unrestricted (applies cluster-wide)',
    noEntitlements: 'No entitlement records found.',
    defaultMessage: 'QubeSight licensing is active.',

    // Role warning
    readonlyRoleNotice: 'Only an administrator can change the licence; your role ({role}) is read-only.',

    // File upload area
    selectedFile: 'Selected file:',
    clickToChange: 'Click to change',
    licFormatHint: 'Digitally signed .lic file',

    // Audit table
    auditCount: '{n} records',
    systemActor: 'system',

    // Definition of the monitored database count (Go: license.MonitoredWindowDays, metadata.CountMonitoredDatabases)
    monitoredHint: 'Database servers (engine + address + port) with activity seen in the logs in the last {n} days; the licence limit applies to this number.',

    // Go status message (message_code) equivalents
    badgeCommunity: 'Community Edition',
    detail: {
      restActivated: 'Activated via REST API',
      validationFailed: 'Validation failed: {error}',
      overLimit: 'Active database count ({count}) exceeds the licence limit ({limit})',
      activatedEdition: 'Activated edition {edition} for customer {customer} (limit: {limit} databases)',
      marketplaceFailed: 'Marketplace subscription validation failed ({provider}): {error}',
      overPlanLimit: 'Active database count ({count}) exceeds the marketplace plan limit ({limit})',
      activatedSubscription: 'Activated {provider} subscription {id} (plan: {plan}, offer: {offer})',
    },
    msg: {
      over_entitlement: 'Licence coverage exceeded: {c} monitored databases, the licence covers {m}. Log ingestion continues with no data loss; this warning stays until a new licence is installed. Contact your vendor for a larger licence.',
      trial: 'The Enterprise licence period is running: {d} days left. When it ends, Event Hub, Kinesis and CloudWatch Logs ingestion pauses without data loss (events wait in the source) and resumes where it stopped once a licence is installed.',
      community: 'No commercial licence installed; running in Community Edition mode.',
      active: 'Licence is active and valid.',
      grace: 'Licence expired; operating under a {n}-day grace period.',
      expired: 'Licence has expired; running in Community Edition mode. Stored logs remain accessible. Enterprise cloud ingest (Event Hub, Kinesis, CloudWatch Logs) is paused without data loss (events wait in the source) and resumes when a licence is installed; syslog, Kafka, Filebeat and Guardium ingestion continue.',
      marketplace_unverified: 'The {p} entitlement could not be verified for too long; Enterprise features are off until the next successful check. Enterprise cloud ingest (Event Hub, Kinesis, CloudWatch Logs) is paused without data loss (events wait in the source) and resumes when a licence is installed; syslog, Kafka, Filebeat and Guardium ingestion continue.',
      trial_ended: 'The Enterprise licence period ended on {e}; running in Community Edition mode. Enterprise cloud ingest (Event Hub, Kinesis, CloudWatch Logs) is paused without data loss (events wait in the source) and resumes when a licence is installed; syslog, Kafka, Filebeat and Guardium ingestion continue.',
      aws_pending: 'The AWS Marketplace entitlement has not been verified yet; Enterprise features are off until it is. Enterprise cloud ingest (Event Hub, Kinesis, CloudWatch Logs) is paused without data loss (events wait in the source) and resumes when a licence is installed; syslog, Kafka, Filebeat and Guardium ingestion continue.',
      aws_denied: 'No active AWS Marketplace entitlement for this product; running in Community Edition mode. Enterprise cloud ingest (Event Hub, Kinesis, CloudWatch Logs) is paused without data loss (events wait in the source) and resumes when a licence is installed; syslog, Kafka, Filebeat and Guardium ingestion continue.',
      azure_pending: 'The Azure Marketplace plan of this VM has not been verified yet (instance metadata); Enterprise features are off until it is. Enterprise cloud ingest (Event Hub, Kinesis, CloudWatch Logs) is paused without data loss (events wait in the source) and resumes when a licence is installed; syslog, Kafka, Filebeat and Guardium ingestion continue.',
      azure_community_plan: 'This VM was deployed from an Azure Marketplace plan without Enterprise (for example community); running in Community Edition mode. Enterprise cloud ingest (Event Hub, Kinesis, CloudWatch Logs) is paused without data loss (events wait in the source) and resumes when a licence is installed; syslog, Kafka, Filebeat and Guardium ingestion continue. For Enterprise install a licence or redeploy on an Enterprise plan and restore your backup.',
      marketplace_ended: 'The {p} entitlement has ended; Enterprise features are off. Enterprise cloud ingest (Event Hub, Kinesis, CloudWatch Logs) is paused without data loss (events wait in the source) and resumes when a licence is installed; syslog, Kafka, Filebeat and Guardium ingestion continue. Stored data is not affected.',
    },

    // AWS Marketplace yetki denetimi (License Manager)
    // Enterprise ingest sources paused without a license (Event Hub, Kinesis, CloudWatch Logs screens)
    pausedSrc: {
      title: 'Paused — Enterprise feature',
      body: 'These sources are not deleted or broken: reading stopped without data loss and the position does not advance; events wait {where} for its retention period. These are Enterprise features: once the licence key of an FK Labs Enterprise subscription is entered in Settings > License, reading resumes automatically where it stopped; the configuration is read-only in the meantime.',
      where: { eventhub: 'in the Event Hub', kinesis: 'in the Kinesis stream', cloudwatch: 'in the CloudWatch log group' },
      since: 'paused since {t}',
      readers: '{n} readers',
      noRecord: 'reading was off, or no pause record yet',
      cta: 'Install a licence',
    },
    banner: {
      trialTitle: 'The Enterprise licence period ends in {n} days',
      trialBody: 'Then Event Hub, Kinesis and CloudWatch Logs ingestion pauses (no data loss; events wait in the source); syslog, Filebeat and Guardium ingestion continue. Licences:',
      pausedTitle: 'Enterprise feature: {n} ingest sources paused',
      pausedBody: 'Events wait in the source and are not lost; reading resumes where it stopped once the Enterprise licence key is entered in Settings > License. Licences:',
      cta: 'License',
      overTitle: 'Licence coverage exceeded: {c}/{m} monitored databases',
      overBody: 'Log ingestion continues with no data loss. This warning stays until a larger licence is installed.',
      overAzure: 'The plan of an existing Azure VM cannot be changed: upgrade with a licence file (private offer) or redeploy with a bigger plan and restore from backup.',
      overUpgrade: 'Upgrade licences:',
      overSimulated: '(test limit)',
      more: '+{n} more',
    },
    mp: {
      title: 'AWS Marketplace entitlement',
      verified: 'Verified',
      denied: 'No active entitlement',
      unreachable: 'Could not check',
      pending: 'Not checked yet',
      checkNow: 'Check now',
      checking: 'Checking…',
      checkFail: 'The entitlement check failed',
      entitled: 'Databases purchased',
      monitored: 'Databases monitored',
      lastCheck: 'Last successful check',
      enterpriseUntil: 'Enterprise features on until',
      over: '{m} databases are monitored but {n} are purchased. Monitoring continues; extend the contract in AWS Marketplace.',
      errorPrefix: 'Last error:',
      failSafe: 'Checked hourly through AWS License Manager. The result only switches Enterprise features: Community ingestion, storage and stored data never stop; while Enterprise is off, Event Hub, Kinesis and CloudWatch Logs ingestion pauses without data loss. If AWS cannot be reached, Enterprise stays on for 14 days after the last successful check; without an active contract it ends after 72 hours.',
      cloudGeneric: 'cloud marketplace',
      azTitle: 'Azure Marketplace plan',
      azDenied: 'Not an Enterprise plan',
      azOver: '{m} databases are monitored but the plan covers {n}. Monitoring continues; the plan of an existing VM cannot be changed: upgrade with a licence file (private offer) or redeploy on a bigger plan and restore your backup.',
      azFailSafe: 'Read hourly from this VM\'s Azure instance metadata (deployment plan). The result only switches Enterprise features: Community ingestion and stored data never stop; while Enterprise is off, Event Hub, Kinesis and CloudWatch Logs ingestion pauses without data loss. If the metadata cannot be read, Enterprise stays on for 14 days after the last successful read.',
    },

    // License entitlements (Go: license.LicenseClaims.Entitlements, Community defaults in license/manager.go); unknown ids are shown raw
    ent: {
      all: 'All enterprise features',
      core_ingest: 'Core log ingestion',
      clickhouse_query: 'Log querying and reporting',
      guardium_sync: 'Guardium synchronization',
      sso: 'Single sign-on (SSO)',
      restore_analysis: 'Archive restore analysis',
      compliance_reporting: 'Compliance reporting',
    },

    // Audit log actions
    action: {
      activate: 'Activation',
      reject: 'Rejected',
    },
  },
};

export default licenseX;
