// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React from 'react';
import { type DashRangeState } from '@/components/dashboards/shared';
import { fmtNum } from '@/components/dashboards/shared';
import { useI18n } from '@/i18n';
import InfoHint from '@/components/ui/InfoHint';
import Switch from '@/components/ui/Switch';
import Toolbar from '@/components/ui/Toolbar';
import DashCardsHost from '@/components/dashboards/DashCardsHost';
import { useSecScope } from '@/components/dashboards/SecWidgets';
import type { DashLayoutState } from '@/components/dashboards/useDashLayout';

// Security dashboard: the cards (key figures, detection categories, threat actors, Guardium alerts, event volume) are widgets in
// SecWidgets.tsx laid out by the user's layout; this tab adds the scope line and the "include system accounts" switch above them.

/** Scope and false-positive transparency: what is counted, which system accounts are left out, and the switch to include them. */
function SecToolbar() {
  const { t } = useI18n();
  const { includeSystem, setIncludeSystem, excluded } = useSecScope();
  return (
    <Toolbar
      testId="sec-toolbar"
      meta={
        <span className="inline-flex items-center gap-1">
          {excluded > 0 ? t('dashSec.systemExcluded', { n: fmtNum(excluded) }) : t('dashSec.scopeShort')}
          <InfoHint text={`${t('dashSec.scopeNote')} ${t('dashSec.systemExcludedHint')}`} label={t('dashSec.includeSystem')} />
        </span>
      }
      actions={<Switch checked={includeSystem} onChange={setIncludeSystem} label={t('dashSec.includeSystem')} showLabel testId="sec-include-system" />}
    />
  );
}

export default function SecurityDashboard({ range, lay }: { range: DashRangeState; lay: DashLayoutState }) {
  return <DashCardsHost lay={lay} mode="fit" range={range} testId="dash-security" header={<SecToolbar />} />;
}
