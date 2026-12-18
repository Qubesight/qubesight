// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// decisions - English part. Decision Center: the one list of what waits for a person.

const decisions = {
  decisions: {
    nav: 'Decision Center',
    title: 'Decision Center',
    subtitle: "What needs your decision or a look today.",
    info: "What needs your decision or a look today, with the summary of the system.",
    briefingHistory: 'Earlier briefings',
    briefingLoadError: 'The briefing could not be loaded.',
    empty: "Nothing needs your decision today.",
    summary: "Today's summary",
    check: "Things to check",
    now: "now",
    col: { severity: "Severity", count: "Count", what: "What to check", date: "Date" },
    checkSummary: "{topics} topics · {waiting} items waiting",
    asOf: "as of {time}",
    unknown: "Could not be read right now; tried again on the next refresh",
    updating: "updating",
    back: "Decision Center",
    loadError: 'The Decision Center could not be loaded.',
    retry: 'Retry',
    open: 'Open',
    header: 'Decisions waiting: {n}',
    menuBadge: '{n} waiting',
    row: {
      agent_proposals: { name: 'Agent proposals', todo: 'Approve or reject what an agent wants to change.' },
      automation_proposals: { name: 'Automation proposals', todo: 'Approve or reject what an automation prepared.' },
      change_proposals: { name: 'Assistant change proposals', todo: 'Review changes the assistant proposes and apply them.' },
      sensitive_review: { name: 'Sensitive data review', todo: 'Confirm or dismiss the AI findings.' },
      masking: { name: 'Masking suggestions', todo: 'Decide which columns to mask.' },
      tickets: { name: 'Tickets that need attention', todo: 'Read the replies and close or follow up.' },
      needs_mapping: { name: 'Accounts that need mapping', todo: 'Match each database account to a person.' },
      open_alerts: { name: 'Open alerts', todo: 'Review the alerts and close or escalate them.' },
    },
  },
};

export default decisions;
