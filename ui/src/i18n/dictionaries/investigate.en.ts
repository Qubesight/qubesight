// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// investigate - English part. Dashboards -> Security -> event -> Investigate (src/components/dashboards/InvestigatePanel.tsx).

const investigate = {
  inv: {
    button: 'Investigate',
    title: 'Investigation: {who}',
    collecting: 'Collecting evidence…',
    assessing: 'The language model is assessing the evidence…',
    verdict: { benign: 'Routine', suspicious: 'Suspicious', malicious: 'Malicious', needs_more_info: 'Not enough information' },
    conf: { low: 'low', medium: 'medium', high: 'high' },
    confidence: 'Confidence: {c}',
    localModel: 'local model',
    ruleBased: 'rule-based',
    nextSteps: 'Suggested steps:',
    aiNote: 'The assessment rests only on the evidence below; click a reference to highlight its row. The decision is a person\'s.',
    failed: 'failed',
    sensitive: 'sensitive',
    windowEvents: '{n} events in the window, {f} failed',
    subjectTitle: 'Subject',
    rate: '{w} events per hour (average of the previous {d} days: {b})',
    newClient: 'new client',
    newProgram: 'new program',
    newDatabase: 'new database',
    newClasses: 'first time: {c}',
    offHours: 'off hours',
    col: { id: '', time: 'Time', user: 'User', client: 'Client', db: 'Database', op: 'Operation', sql: 'SQL' },
    session: 'Events of the same session ({n})',
    sensitiveObjects: 'Sensitive objects:',
    changes: 'Change ticket:',
    signals: 'Threat signals:',
    logins: '{f} failed / {s} successful logins · peak {p} per minute',
    successAfterFailure: 'successful login after failures',
    accountsTried: 'accounts tried:',
    openReport: 'Open in report',
  },
};

export default investigate;
