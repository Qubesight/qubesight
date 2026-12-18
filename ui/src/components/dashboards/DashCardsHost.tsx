// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Body of a Dashboards card tab (Security, Performance, Access and activity): the provider stack, the edit toolbar and the user's card layout.
// Uncustomised, the tab looks and behaves as it did before cards became customizable (the "default view": old column templates, cards
// without data collapsing into one row on Security and Performance, the Security scope line under the key figures). Once customised, every
// card has a minimum height and the tab scrolls instead of squeezing cards.

import React from 'react';
import { ActivityEditBar, ActivityLayoutGrid, type GridMode } from '@/components/dashboards/ActivityGrid';
import type { DashLayoutState } from '@/components/dashboards/useDashLayout';
import { DashWidgetsProvider } from '@/components/dashboards/DashWidgets';
import { DashEmptyRow, type DashRangeState } from '@/components/dashboards/shared';
import type { InspectSubject } from '@/components/dashboards/InventoryActions';
import { SecZeroCats, useSecHas } from '@/components/dashboards/SecWidgets';
import { useOptHas } from '@/components/dashboards/OptWidgets';
import { isDefaultLayout, legacyEmptyIds, widgetDef, type DataFlags } from '@/components/dashboards/activityLayout';
import { useI18n } from '@/i18n';

function Grid({ lay, mode, has, header, empty }: { lay: DashLayoutState; mode: GridMode; has: DataFlags; header?: React.ReactNode; empty?: React.ReactNode }) {
  return <ActivityLayoutGrid lay={lay} mode={mode} has={has} afterFirstRow={header} afterRows={empty} />;
}

function SecurityGrid({ lay, mode, header }: { lay: DashLayoutState; mode: GridMode; header?: React.ReactNode }) {
  const { t } = useI18n();
  const { has, zeroCats } = useSecHas();
  const names = legacyEmptyIds('security', has).map((id) => t(widgetDef(id)?.titleKey ?? ''));
  const empty = <DashEmptyRow testId="dash-sec-empty" names={names}>{has && !has.secCats && <SecZeroCats zeroCats={zeroCats} />}</DashEmptyRow>;
  return <Grid lay={lay} mode={mode} has={has} header={header} empty={empty} />;
}

function PerformanceGrid({ lay, mode }: { lay: DashLayoutState; mode: GridMode }) {
  const { t } = useI18n();
  const { has, measured } = useOptHas();
  const names = legacyEmptyIds('optimization', has).map((id) => t(widgetDef(id)?.titleKey ?? ''));
  return <Grid lay={lay} mode={mode} has={has} empty={<DashEmptyRow testId="dash-opt-empty" names={names} hint={measured ? undefined : t('dashOpt.noMeasureHint')} />} />;
}

export default function DashCardsHost({ lay, mode, range, onInspect, testId, header }: {
  lay: DashLayoutState;
  mode: GridMode;
  range: DashRangeState;
  onInspect?: (subject: InspectSubject, name: string) => void;
  testId: string;
  /** Scope line of the Security tab: under the key figures in the default view, above the cards once customised. Rendered inside the providers. */
  header?: React.ReactNode;
}) {
  const legacy = isDefaultLayout(lay.layout, lay.tab);
  return (
    <DashWidgetsProvider tab={lay.tab} range={{ query: range.query, nonce: range.nonce }} layout={lay.layout} rollupRange={range} onInspect={onInspect}>
      <div className={`flex flex-col gap-4 fit:flex-1 fit:gap-3 ${legacy ? 'fit:min-h-0' : 'fit:min-h-min'}`} data-testid={testId}>
        {lay.editing && <ActivityEditBar lay={lay} />}
        {(!legacy || lay.editing) && header}
        {lay.tab === 'security' ? <SecurityGrid lay={lay} mode={mode} header={header} />
          : lay.tab === 'optimization' ? <PerformanceGrid lay={lay} mode={mode} />
          : <Grid lay={lay} mode={mode} has={null} />}
      </div>
    </DashWidgetsProvider>
  );
}
