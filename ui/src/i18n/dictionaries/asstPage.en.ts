// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// asstPage - English part. Assistant page (src/components/assistant/AssistantPage.tsx) and Settings -> Assistant -> Organization
// instructions (src/components/assistant/OrgInstructionsPanel.tsx).

const asstPage = {
  asstPage: {
    title: 'Assistant',
    subtitle: 'Your chats',
    resize: 'Drag to change the width of the chat list (double click: default)',
    sessions: 'Chats',
    newChat: 'New chat',
    loading: 'Loading…',
    noSessions: 'No conversations yet. Your first question starts one and it is kept here.',
    untitled: 'Untitled chat',
    bucket: {
      today: 'Today',
      yesterday: 'Yesterday',
      older: 'Older',
    },
    delete: 'Delete',
    deleteConfirm: 'Delete this conversation permanently?',
    deleted: 'Conversation deleted.',
    privacy: 'Only you see your chats. Questions are audit-logged; deleting a chat keeps those records.',
    briefingMoved: "Today's briefing is in the Decision Center",
    proposalStored: 'This proposal was made in an earlier session; its confirmation expired with that session. Ask for it again to apply it.',
  },
  orgInstr: {
    title: 'Organization instructions',
    intro: "Notes from your organization appended to the assistant's built-in instructions (e.g. critical systems, terminology, priorities). They cannot replace the built-in rules: tools stay read-only, nothing is deleted, changes are only proposed, masking stays on. At most {max} characters; the local model uses the first {local}.",
    feature: {
      chat: 'Chat',
      briefing: "Today's briefing",
      investigate: 'Investigate',
      sensitive: 'Sensitive-data review',
    },
    featureHint: {
      chat: 'Assistant chat and the Investigate chat',
      briefing: 'The text of the morning briefing',
      investigate: 'The Investigate assessment on the Security dashboard',
      sensitive: 'Sensitive Data → Assistant review: reviewing the findings (Enterprise)',
    },
    placeholder: {
      chat: 'E.g. "PRODDB1 and PRODDB2 are production databases; cover them first. Use the term \'DB Team\' in answers."',
      briefing: 'E.g. "Write about Guardium and backups first; ignore quiet test sources."',
      investigate: 'E.g. "Night logins of svc_monitor are a monitoring job; treat other night logins as suspicious."',
      sensitive: 'E.g. "Tables in the HR_PROD schema hold employee data; tables starting with REF_ are code dictionaries, not personal data."',
    },
    try: 'Try',
    reset: 'Back to default',
    saved: 'Saved.',
    testQuestion: 'Test question: {q}',
    block: 'Block appended to the prompt',
    blockLocal: 'Block appended for the local model (shortened):',
    noBlock: '(empty: only the built-in instructions are used)',
    updated: 'Last change',
    updatedBy: 'Changed by',
  },
};

export default asstPage;
