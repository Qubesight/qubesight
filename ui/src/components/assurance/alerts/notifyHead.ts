// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

import type React from 'react';

/** Explanation shown behind the toolbar's (i): the sub-view's own text, with its guide link. */
export interface NotifyHint {
  text: string;
  guide?: string;
  testId?: string;
}

/**
 * Renders the Notifications tab's single toolbar row (segmented filter, one (i), delivery-queue link). A sub-view passes its own actions
 * (at most one primary) and its explanation, so the tab never shows a second toolbar or two (i) icons side by side.
 */
export type NotifyHead = (actions?: React.ReactNode, hint?: NotifyHint) => React.ReactNode;
