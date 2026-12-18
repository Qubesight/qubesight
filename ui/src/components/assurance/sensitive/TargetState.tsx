// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React from 'react';
import { useI18n } from '@/i18n';
import StatusBadge, { statusTone } from '@/components/ui/StatusBadge';
import type { ScanTarget } from './types';

/** State badge of a data source; a failed source carries its error as the tooltip. */
export default function TargetState({ tg }: { tg: ScanTarget }) {
  const { t } = useI18n();
  return <StatusBadge tone={statusTone(tg.state)} label={t(`assurance.sensitive.scan.state.${tg.state}`)} title={tg.state === 'failed' ? tg.last_error : undefined} />;
}
