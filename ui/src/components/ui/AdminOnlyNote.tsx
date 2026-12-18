// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import { Lock } from 'lucide-react';
import { useI18n } from '@/i18n';

/** Short note telling a non-admin user on a configuration screen why the edit buttons are missing. */
export default function AdminOnlyNote({ className = '' }: { className?: string }) {
  const { t } = useI18n();
  return (
    <p className={`inline-flex items-center gap-1.5 text-xs text-muted ${className}`}>
      <Lock className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />
      {t('common.adminOnly')}
    </p>
  );
}
