// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Shared refresh layout at the right of the page header: a short "Updated ..." / "Data as of ..." note and a small refresh icon.
// Activity Summary and Dashboards use the same layout, so refresh sits in the same place and looks the same on every page.

import React from 'react';
import { RefreshCw } from 'lucide-react';
import { useI18n } from '@/i18n';

export function PageRefresh({
  note,
  onRefresh,
  loading = false,
  testId,
}: {
  /** Short note to the left of the icon (optional). */
  note?: React.ReactNode;
  onRefresh: () => void;
  /** The icon spins while loading. */
  loading?: boolean;
  testId?: string;
}) {
  const { t } = useI18n();
  return (
    <div className="flex items-center gap-1.5">
      {note}
      <button
        type="button"
        onClick={onRefresh}
        title={t('common.refresh')}
        aria-label={t('common.refresh')}
        data-testid={testId}
        className="p-1.5 rounded-md text-muted hover:text-foreground hover:bg-surface-2 cursor-pointer transition-colors"
      >
        <RefreshCw className={`w-3.5 h-3.5 ${loading ? 'animate-spin' : ''}`} />
      </button>
    </div>
  );
}
