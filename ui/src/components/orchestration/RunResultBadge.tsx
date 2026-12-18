// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React from 'react';
import { useI18n } from '@/i18n';
import StatusBadge, { statusTone } from '@/components/ui/StatusBadge';
import { toolsFailed } from './types';

/**
 * Result of an agent or automation run as one badge. A run that finished ("done") while some tool calls failed shows the warning
 * "Tools failed" instead, with the failed count in the tooltip: the answer may rest on no data.
 */
export function RunResultBadge({ result, failedTools, testId }: { result: string; failedTools?: number; testId?: string }) {
  const { t } = useI18n();
  if (toolsFailed({ result, failed_tools: failedTools })) {
    return <StatusBadge tone="warn" label={t('orch.runs.result.tools_failed')} title={t('orch.runs.toolsFailed.title', { n: failedTools ?? 0 })} testId={testId} />;
  }
  return <StatusBadge tone={statusTone(result)} label={t(`orch.runs.result.${result}`)} />;
}
