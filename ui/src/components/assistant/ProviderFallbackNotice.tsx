// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// One line under an assistant answer when the active external AI provider did not answer and the built-in model did (2.0.140, lab round 8 F1):
// "External provider did not answer (reason); answered by the built-in model." The sentence comes from the server (TR + EN, reason class only, never the
// vendor's text); the (i) hint says what it means and where the administrator finds the provider's own message.

import React from 'react';
import { useI18n } from '@/i18n';
import InfoHint from '@/components/ui/InfoHint';
import Notice from '@/components/ui/Notice';

export type LlmFallback = { tr: string; en: string };

export default function ProviderFallbackNotice({ fallback, testId }: { fallback: LlmFallback; testId?: string }) {
  const { t, locale } = useI18n();
  return (
    <span className="inline-flex items-center gap-1" data-testid={testId ?? 'llm-fallback-notice'}>
      <Notice tone="warn" size="xs" role="status">{locale === 'en' ? fallback.en : fallback.tr}</Notice>
      <InfoHint text={t('assistant.fallback.hint')} guide="integrations/llm-providers/" />
    </span>
  );
}
