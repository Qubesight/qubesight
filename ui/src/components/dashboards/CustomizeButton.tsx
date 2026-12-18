// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// "Customize" button of the card tabs. From 1400 px it shows icon and word; below that it is an icon-only button (tooltip and aria-label
// carry the word) so the tab toolbar stays on one line at 1280 px.

import React from 'react';
import { SlidersHorizontal } from 'lucide-react';
import Button from '@/components/ui/Button';
import { useI18n } from '@/i18n';

export default function CustomizeButton({ onClick, testId }: { onClick: () => void; testId: string }) {
  const { t } = useI18n();
  const icon = <SlidersHorizontal className="h-3.5 w-3.5" aria-hidden="true" />;
  return (
    <>
      <Button variant="outline" size="icon-sm" onClick={onClick} data-testid={testId} data-customize="" aria-label={t('homeX.layout.customize')} title={t('homeX.layout.customizeTip')} className="wide:hidden">
        {icon}
      </Button>
      <Button variant="outline" size="sm" leftIcon={icon} onClick={onClick} data-testid={`${testId}-text`} data-customize="" title={t('homeX.layout.customizeTip')} className="hidden wide:inline-flex">
        {t('homeX.layout.customize')}
      </Button>
    </>
  );
}
