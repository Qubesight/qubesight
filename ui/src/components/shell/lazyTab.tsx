// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Hub pages gather many former pages into one route, so tab bodies are loaded only when selected;
// the first load carries only the active tab's code.

import React from 'react';
import dynamic from 'next/dynamic';
import { SkeletonPanel } from '@/components/ui/Skeleton';

/** Skeleton shown while a tab body loads (the page's shape instead of a blank screen). */
export function TabLoading() {
  return <SkeletonPanel className="py-2" testId="tab-loading" />;
}

/** Component that loads a tab body on demand: `const View = lazyTab(() => import('@/components/x/View'))`. */
export function lazyTab<P extends object = Record<string, never>>(loader: () => Promise<{ default: React.ComponentType<P> }>) {
  return dynamic(loader, { loading: () => <TabLoading /> });
}
