// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// briefing - English part. Daily briefing (src/components/assistant/Briefing*.tsx): the empty chat of the Assistant page, the "Earlier briefings" dialog,
// Settings -> Assistant -> Morning briefing.

const briefing = {
  briefing: {
    title: "Today's briefing",
    subtitle: 'The last 24 hours of the system ({date})',
    subtitleNone: 'The last 24 hours of the system',
    notToday: 'Latest (today not ready yet)',
    todo: "Today's checklist",
    openNewTab: 'Opens in a new tab',
    nothingToDo: 'Nothing needs special attention today.',
    more: '+{n} more items (lower priority)',
    asOf: 'As of',
    showMore: 'Show all',
    showAllItems: 'Show all ({n})',
    showLess: 'Show less',
    writtenByLabel: 'Written by',
    sourceTemplate: 'rule-based template',
    sourceLocal: 'local model',
    pickDay: 'Pick a day',
    generating: 'Preparing the briefing…',
    regenerating: 'A new briefing is being prepared; it will appear here when ready.',
    noneYet: 'No briefing yet. It is prepared every day at {time}.',
    disabled: 'The morning briefing is off (Settings → Assistant).',
    lastError: 'Last generation error: {err}',
    nextAt: 'Next briefing: {at}',
    generateNow: 'Generate now',
    sev: {
      critical: 'Critical',
      high: 'High',
      medium: 'Medium',
      info: 'Info',
    },
    settings: {
      title: 'Morning briefing',
      intro: 'Every day at the set time QubeSight looks at the last 24 hours (log intake, security detections, alarms, Guardium agents, cluster, backups, disk, licence) and writes a short summary; it appears in the Decision Center. The active large model writes it; otherwise the local model or a rule-based template.',
      on: 'On',
      off: 'Off',
      last: 'Last briefing',
      source: 'Written by',
      model: 'Model',
      enabled: 'Prepare a briefing every day',
      time: 'Time',
      timeHint: 'HH:MM, display time zone',
      saved: 'Saved.',
      started: 'The briefing is being prepared; about half a minute with a large model, a few minutes with the local model.',
      fallback: 'The model could not be used, the template wrote it: {why}',
    },
  },
};

export default briefing;
