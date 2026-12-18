// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Under a model picker: while no local model is loaded the "Local model" choice is disabled; this line says why and links to Settings -> Assistant.
// Always visible (a warning-class line), it is the only way an admin finds where to load a model from the picker.

import React from 'react';
import Link from 'next/link';
import { useI18n } from '@/i18n';
import InfoHint from '@/components/ui/InfoHint';
import { fmtFixed } from '@/lib/format';
import type { LocalModelInfo } from '@/lib/localModel';

/** Under a picker that has the local model chosen and loaded: the same warning the chat shows (slow on this server, data stays here). Visible line + (i). */
export function LocalModelWarn({ local, testId = 'local-model-warn' }: { local: LocalModelInfo; testId?: string }) {
  const { t } = useI18n();
  if (!local.known || !local.loaded) return null;
  const tps = local.tokensPerSecond ? fmtFixed(local.tokensPerSecond, 1) : '';
  return (
    <span className="flex items-center gap-1 text-xs text-warning" role="status" data-testid={testId}>
      {t('aichat.localWarn')}
      <InfoHint text={tps ? t('aichat.localRunInfo', { tps }) : t('aichat.localRunInfoNoSpeed')} testId={`${testId}-info`} />
    </span>
  );
}

/** Under a picker: the local model is chosen with tools but the model server's context cannot hold one tool-using question. The text is the server's own
 *  (numbers filled in); the link goes to where the model and its context are set. */
export function LocalToolsBlocked({ local, testId = 'local-tools-blocked' }: { local: LocalModelInfo; testId?: string }) {
  const { t, locale } = useI18n();
  if (!local.toolsBlocked) return null;
  return (
    <span className="block text-xs text-warning" role="status" data-testid={testId}>
      <span className="break-words">{locale === 'en' ? local.toolsBlocked.en : local.toolsBlocked.tr}</span>{' '}
      <Link href="/settings?tab=assistant" className="font-medium text-primary hover:underline" data-testid={`${testId}-link`}>{t('aichat.openSettings')}</Link>
    </span>
  );
}

export default function LocalModelHint({ local, testId = 'local-model-none' }: { local: LocalModelInfo; testId?: string }) {
  const { t } = useI18n();
  if (!local.known || local.loaded) return null;
  return (
    <span className="block text-xs text-warning" role="status" data-testid={testId}>
      {t('assistant.model.pickerNone')}{' '}
      <Link href="/settings?tab=assistant" className="font-medium text-primary hover:underline" data-testid={`${testId}-link`}>{t('assistant.model.pickerLink')}</Link>
    </span>
  );
}
