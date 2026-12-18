// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import { SearchX } from 'lucide-react';
import { useI18n } from '@/i18n';
import StateScreen, { StateLink } from '@/components/shell/StateScreen';

// 404: the shared state screen; the single action is Home.
export default function NotFound() {
  const { t } = useI18n();
  return (
    <StateScreen
      icon={SearchX}
      role="status"
      badge={{ label: '404', tone: 'neutral' }}
      title={t('miscUi.notFound.title')}
      message={t('miscUi.notFound.message')}
      testId="not-found"
      actions={<StateLink href="/" variant="primary">{t('miscUi.capGuard.homeLink')}</StateLink>}
    />
  );
}
