// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// slowlogs - English part. Stream sources -> Slow-operation logs (src/components/streams/SlowLogsView.tsx) and Dashboards -> Slow queries
// (src/components/dashboards/SlowQueries.tsx), 2.0.101.

const slowlogs = {
  slowlogs: {
    lead: 'Turn slow-operation logs on per kind.',
    offByDefaultShort: 'All off by default.',
    settingsTitle: 'Ingest settings',
    title: 'Slow queries',
    sub: 'Long-running commands and their durations, for performance and data-pull detection.',
    info: 'Audit logs do not carry durations and row counts everywhere. If you send the slow-operation log too, QubeSight links each measurement to the SQL event of the same session ("derived" badge). It is not written to the event table.',
    offByDefault: 'All off by default: they add volume at the source and are not written while off.',
    written24h: 'Written in the last 24 hours',
    dropped24h: 'Not written',
    enabled: 'On',
    disabled: 'Off',
    howTo: 'How to turn it on?',
    hideHowTo: 'Hide the steps',
    save: 'Save',
    saving: 'Saving…',
    saved: 'Saved. Workers apply it within 30 seconds.',
    saveFailed: 'Could not save: {error}',
    adminOnly: 'You must be an administrator to change this.',
    rate: 'Rate limit (per kind, per worker, per second)',
    rateHint: '0 = default ({n}/s). Above it, the extra lines are counted, not written.',
    prefixTitle: 'PostgreSQL log_line_prefix (Azure flexible server)',
    prefixHint:
      'If you changed the prefix on the server, enter the same one here; the program (%a) and client host (%h) are read too. Empty means the default prefix (%t-%c-) and the RDS prefix. For safety, %a must come last and be followed by a separator.',
    prefixUseRecommended: 'Use the recommended prefix',
    kinds: {
      pg_duration: 'PostgreSQL duration lines',
      mysql_slow: 'MySQL / MariaDB slow query log',
      mongo_slow: 'MongoDB slow operations',
    },
    kindDesc: {
      pg_duration: 'log_min_duration_statement / log_duration lines: the statement duration.',
      mysql_slow: 'Query_time, Lock_time, Rows_sent, Rows_examined.',
      mongo_slow: 'durationMillis, nreturned, docsExamined, keysExamined, planSummary.',
    },
    platforms: { azure: 'Azure', rds: 'AWS RDS / Aurora', self: 'Your own server' },
    steps: {
      pg_duration: {
        azure: [
          'Server parameters: log_min_duration_statement = 1000 (ms; lower values only while troubleshooting).',
          'Diagnostic settings: the PostgreSQLLogs category already goes to the Event Hub you use for auditing; nothing else is needed.',
          'Optionally change log_line_prefix to the recommended prefix below and enter it here too (for program and host names).',
        ],
        rds: [
          'Parameter group: log_min_duration_statement = 1000 (ms).',
          'Instance → Modify → Log exports: keep "PostgreSQL log" selected (CloudWatch).',
          'The matching CloudWatch / Kinesis source in QubeSight already reads this log group.',
        ],
        self: ['postgresql.conf: log_min_duration_statement = 1000 and enter log_line_prefix here too; send the log over syslog.'],
      },
      mysql_slow: {
        azure: [
          'Server parameters: slow_query_log = ON, long_query_time = 1.',
          'Diagnostic settings: add the MySqlSlowLogs category to the Event Hub you use for auditing.',
        ],
        rds: [
          'Parameter group: slow_query_log = 1, long_query_time = 1, log_output = FILE.',
          'Instance → Modify → Log exports: select "Slow query log" (/aws/rds/instance/<name>/slowquery).',
          'Add this log group to the QubeSight CloudWatch source.',
        ],
        self: [
          'my.cnf: slow_query_log = 1, long_query_time = 1, slow_query_log_file = /var/log/mysql/slow.log.',
          'Add the file to Filebeat; multiline joining starts at a "# Time:" or "# User@Host:" line.',
        ],
      },
      mongo_slow: {
        azure: ['Azure Cosmos DB for MongoDB: not needed, the duration comes in the audit record.'],
        rds: ['Amazon DocumentDB / Atlas: not streamed (out of scope).'],
        self: [
          'At runtime: db.setProfilingLevel(0, { slowms: 100 }) — the profile collection stays empty; operations over 100 ms are written to mongod.log as "Slow query".',
          'Permanent: mongod.conf → operationProfiling: { mode: off, slowOpThresholdMs: 100 }.',
          'Add mongod.log (separate from the audit file) to Filebeat.',
        ],
      },
    },
    dash: {
      title: 'Slow queries',
      intro: 'Slowest SQL patterns; literal values are never shown (they appear as "?").',
      introInfo: 'The slowest SQL patterns from slow-operation logs and PostgreSQL duration lines. Values (national IDs, card numbers…) are never shown: literals appear as "?".',
      empty: 'No slow-operation measurements in this window.',
      emptyHint: 'Turn it on in Stream sources → Slow-operation logs and enable the log in your database.',
      openSettings: 'Open the settings',
      allKinds: 'All',
      colPattern: 'SQL pattern',
      colKind: 'Kind',
      colCount: 'Count',
      colAvg: 'Avg',
      colP95: 'p95',
      colMax: 'Max',
      colExamined: 'Rows examined (avg)',
      colDb: 'Database',
      colUser: 'User',
      colServer: 'Server',
      filterDb: 'Database',
      filterUser: 'User',
      filterMin: 'Max duration',
      any: 'All',
      kindShort: { pg_duration: 'PostgreSQL', mysql_slow: 'MySQL', mongo_slow: 'MongoDB' },
      shown: '{n} of {total} patterns',
      noMatch: 'No pattern matches these filters.',
      detailTitle: 'Statement detail',
      close: 'Close',
      detailNote: 'The statement is shown as a pattern: literal values are never kept.',
      colLast: 'Last',
    },
  },
};

export default slowlogs;
