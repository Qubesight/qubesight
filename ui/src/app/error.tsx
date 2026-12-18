// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import { AlertTriangle, RotateCcw } from 'lucide-react';
import { useI18n } from '@/i18n';
import Button from '@/components/ui/Button';
import StateScreen, { StateLink } from '@/components/shell/StateScreen';

// Unexpected render error: the shared state screen; primary action "Retry", secondary Home.
export default function ErrorPage({ error, reset }: { error: Error & { digest?: string }; reset: () => void }) {
  const { t } = useI18n();
  return (
    <StateScreen
      icon={AlertTriangle}
      iconTone="danger"
      title={t('miscUi.pageError.title')}
      message={t('miscUi.pageError.message')}
      testId="page-error"
      actions={
        <>
          <Button variant="primary" onClick={() => reset()} icon={<RotateCcw className="h-3.5 w-3.5" aria-hidden="true" />}>
            {t('miscUi.capGuard.retry')}
          </Button>
          <StateLink href="/">{t('miscUi.capGuard.homeLink')}</StateLink>
        </>
      }
    >
      {error.digest && <p className="mt-2 font-mono text-xs text-muted">{error.digest}</p>}
    </StateScreen>
  );
}
