// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Delete senders that do not show the success notice themselves, with the place that does.
module.exports = {
  'src/lib/aiChat.ts#deleteSession': 'request helper; components/assistant/AssistantPage.tsx remove() shows asstPage.deleted',
  'src/lib/patchUpload.tsx#cancel': 'cancels a running upload; the upload card switches to its cancelled state (phase: cancelled) at once',
  'src/components/dashboards/prefApi.ts#del': 'request helper for the card layout; "Reset to default" shows the default layout at once and a failure shows an error toast (useDashLayout)',
};
