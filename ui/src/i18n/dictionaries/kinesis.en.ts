// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// kinesis - English fragment
const kinesis = {
  kinesis: {
    col: {
      name: 'Name',
      status: 'Access',
      kind: 'Type',
      stream: 'Stream',
      credentials: 'Credentials',
      workerIdentity: 'Worker identity',
      actionsFor: 'Actions for {name}',
      testing: 'Testing…',
    },
    subtitle: 'Reads RDS/Aurora activity and audit logs from Kinesis Data Streams.',
    info: 'Receives RDS/Aurora Database Activity Streams records (KMS-encrypted) and RDS/Aurora audit logs that arrive through CloudWatch Logs.',
    actions: {
      newIntegration: 'New integration',
    },
    errors: {
      loadFailed: 'Failed to load the list',
      connection: 'Connection error',
      requiredFields: 'Name, Region and Stream are required',
      saveFailed: 'Could not save',
      deleteFailed: 'Could not delete',
    },
    notices: {
      saved: 'Saved',
      deleted: 'Deleted',
      testOk: 'Connection successful',
      testFail: 'Connection failed',
    },
    deleteConfirmTitle: 'Delete this integration?',
    deleteConfirm: 'Log intake from "{name}" stops. Logs already received and the read position are not deleted.',
    status: {
      connected: 'Access verified',
      failed: 'Access error',
      pausedLicense: 'Enterprise feature — paused',
      paused: 'Paused (reading is off)',
      unknown: 'Not tested',
    },
    empty: {
      title: 'No Kinesis integrations yet',
      step1: 'On AWS: turn on Database Activity Stream or log export',
      step1Info: 'Aurora and RDS for Oracle/SQL Server: start a Database Activity Stream (async) with a customer managed KMS key and use the aws-rds-das-<resource-id> stream. Otherwise enable log export and add a Subscription Filter on the log group that targets Kinesis.',
      step2: 'Allow QubeSight to read the stream (IAM actions)',
      step2Info: 'Add these actions for the stream. For a Database Activity Stream also grant kms:Decrypt on its KMS key.',
      step3: 'Add first integration: region, stream name, keys; then Test',
      step3Info: 'Without keys, the worker\'s AWS identity (instance profile / IRSA) is used. The worker follows shards by itself and keeps read positions in PostgreSQL.',
      step4: 'Events arrive; lines that are not JSON go to the Log Queue',
      step4Info: 'Accepted bodies: CloudWatch Logs envelope (logEvents[].message), JSON array, {"records":[...]} envelope, or one event JSON.',
      addFirst: 'Add first integration',
    },
    kind: {
      das: 'Database Activity Streams',
      cloudwatch: 'CloudWatch Logs',
    },
    card: {
      disabled: 'Disabled',
      keysStored: 'IAM keys stored',
      eventsReceived: 'Events received',
      lastEvent: 'Last event',
      noEvents: 'No events yet',
      workerStatus: 'Worker status',
      onHold: 'Access problem — reading on hold',
      listening: 'Shards listening',
      disabledStatus: 'Disabled',
    },
    form: {
      editTitle: 'Edit integration',
      newTitle: 'New Kinesis integration',
      name: 'Integration name',
      namePh: 'e.g. Prod RDS Audit',
      sourceLabel: 'Source tag:',
      sourceNamePlaceholder: '<name>',
      region: 'AWS region',
      regionPh: 'e.g. eu-central-1',
      stream: 'Stream name',
      streamPh: 'e.g. aws-rds-das-cluster-ABC123 or rds-audit-logs',
      streamInfo: 'For a Database Activity Stream (aws-rds-das-...) kms:Decrypt on its KMS key is also needed; Test checks it by decrypting a record.',
      keysInfo: 'Keys are stored encrypted. Left empty, the worker\'s AWS credential chain is used (instance profile / IRSA). Needed: kinesis:DescribeStreamSummary, GetShardIterator, GetRecords, ListShards.',
      saving: 'Saving...',
    },
  },
};

export default kinesis;
