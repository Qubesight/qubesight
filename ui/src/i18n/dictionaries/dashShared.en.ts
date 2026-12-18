// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// dashShared - English fragment: shared texts of the Security / Optimization /
// Audit dashboards (window picker, loading/error, empty states, heat grid).
export default {
  dashShared: {
    customFrom: 'From',
    customTo: 'To',
    zoneHint: 'Times are in the {zone} time zone (Settings).',
    pageInfo: 'Charts of database activity for the selected period. Click a number or bar to open the events behind it.',
    rollupBuilding: 'Preparing data; results may be incomplete',
    rollupAsOf: 'Data as of {t}',
    retry: 'Retry',
    nothingInWindow: 'Nothing in this window:',
    close: 'Close',
    computing: 'Computing dashboard...',
    dataError: 'Failed to fetch dashboard data',
    noDataWindow: 'No data in this range',
    events: 'events',
    uDay: 'd',
    uHour: 'h',
    uMin: 'min',
    dowMon: 'Mon',
    dowTue: 'Tue',
    dowWed: 'Wed',
    dowThu: 'Thu',
    dowFri: 'Fri',
    dowSat: 'Sat',
    dowSun: 'Sun',
    heatTip: '{day} {hour}:00: {n} events',
    // Fixed labels produced by the server (class names, empty values)
    lbl: {
      other: 'Other',
      none: '(none)',
      unknown: 'Unknown',
      otherNative: 'Other / unclassified',
      dql: 'DQL (query/read)',
      dml: 'DML (data write)',
      ddl: 'DDL (schema)',
      dcl: 'DCL (privilege)',
      tcl: 'TCL (transaction)',
      exec: 'EXEC (procedure)',
      session: 'SESSION (session/environment)',
      proc: 'PROC (control flow/block)',
      admin: 'ADMIN (administration/monitoring)',
      noStatement: 'Access (no statement text)',
      sessionConnect: 'Session connect',
      exception: 'Error / exception',
      policyViolation: 'Policy violation',
    },
  },
};
