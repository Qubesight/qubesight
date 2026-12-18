// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Decision Center icon: one path that splits three ways (left, straight on, right). Drawn in the same line style as the other menu
// icons (24x24, stroke only), so it takes size and colour from className like any of them.
import { createLucideIcon, type LucideIcon } from 'lucide-react';

export const DecisionIcon: LucideIcon = createLucideIcon('decision-three-ways', [
  ['path', { d: 'M12 21V3', key: 'stem' }],
  ['path', { d: 'm8.5 6.5 3.5-3.5 3.5 3.5', key: 'head-up' }],
  ['path', { d: 'M12 19v-3a3 3 0 0 0-3-3H3', key: 'branch-left' }],
  ['path', { d: 'm6 10-3 3 3 3', key: 'head-left' }],
  ['path', { d: 'M12 19v-3a3 3 0 0 1 3-3h6', key: 'branch-right' }],
  ['path', { d: 'm18 10 3 3-3 3', key: 'head-right' }],
]);
