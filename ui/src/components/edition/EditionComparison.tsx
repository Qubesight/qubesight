// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Community / Enterprise comparison on the licence page. The rows mirror the server's edition gate (Enterprise categories open with a
// valid Enterprise licence; docs/EDITIONS.md), so the table cannot promise what the gate does not grant. This installation's edition is
// marked in its column header.

import React from 'react';
import { Check, Minus } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useCapabilities } from '@/lib/capabilities';
import InfoHint from '@/components/ui/InfoHint';
import StatusBadge from '@/components/ui/StatusBadge';
import { EDITION_MATRIX, type Cell, type Group } from './matrix';

export default function EditionComparison() {
  const { t } = useI18n();
  const { capabilities } = useCapabilities();
  const current = capabilities?.edition === 'enterprise' ? 'ee' : 'ce';

  const cell = (c: Cell, highlight: boolean) => {
    const base = `px-3 py-1.5 text-center align-middle ${highlight ? 'bg-surface-2' : ''}`;
    if (c === true) {
      return (
        <td className={base}>
          <Check className="inline w-4 h-4 text-success" aria-label={t('edition.cellYes')} />
        </td>
      );
    }
    if (c === false) {
      return (
        <td className={base}>
          <Minus className="inline w-4 h-4 text-muted" aria-label={t('edition.cellNo')} />
        </td>
      );
    }
    return <td className={`${base} text-sm text-foreground`}>{t(`edition.v.${c.key}`)}</td>;
  };

  const head = (id: 'ce' | 'ee', label: string, hi = 0) => (
    <th scope="col" className={`px-3 py-2 text-center w-32 align-middle ${current === id ? 'bg-surface-2' : ''}`}>
      <div className="text-sm font-medium text-foreground">{label}</div>
      {current === id && <StatusBadge tone="info" label={t('edition.thisInstall')} testId={hi === 0 ? 'edition-current' : undefined} className="mt-1" />}
    </th>
  );

  // Split the groups into two halves by row count (order kept) so the table fits one screen side by side.
  const total = EDITION_MATRIX.reduce((n, g) => n + g.rows.length + 1, 0);
  const halves: Group[][] = [[], []];
  let acc = 0;
  for (const g of EDITION_MATRIX) {
    halves[acc < total / 2 ? 0 : 1].push(g);
    acc += g.rows.length + 1;
  }

  return (
    <div className="bg-surface border border-border rounded-lg overflow-hidden" data-testid="edition-comparison" data-current={current}>
      <div className="px-4 py-3 border-b border-border">
        <div className="flex items-center gap-1.5">
          <h2 className="text-sm font-medium text-foreground">{t('edition.compareTitle')}</h2>
          <InfoHint text={`${t('edition.compareHint')} ${t('edition.contact')}`} testId="edition-compare-hint" />
        </div>
      </div>
      <div className="grid grid-cols-1 xl:grid-cols-2 xl:divide-x divide-border">
      {halves.map((groups, hi) => (
      <div key={hi} className="overflow-x-auto min-w-0">
        <table className="w-full text-sm">
          <thead className="border-b border-border">
            <tr>
              <th scope="col" className="px-4 py-3 text-left text-xs font-medium text-muted">{t('edition.colFeature')}</th>
              {head('ce', t('edition.colCommunity'), hi)}
              {head('ee', t('edition.colEnterprise'), hi)}
            </tr>
          </thead>
          <tbody>
            {groups.map((g) => (
              <React.Fragment key={g.key}>
                <tr className="bg-surface-2">
                  <td colSpan={3} className="px-4 py-1 text-left text-xs font-medium text-muted">
                    {t(`edition.g.${g.key}`)}
                  </td>
                </tr>
                {g.rows.map((r) => (
                  <tr key={r.key} className="border-t border-border" data-testid={`edition-row-${r.key}`}>
                    <td className="px-4 py-1.5 text-left text-sm text-foreground">{t(`edition.f.${r.key}`)}</td>
                    {cell(r.ce, current === 'ce')}
                    {cell(r.ee, current === 'ee')}
                  </tr>
                ))}
              </React.Fragment>
            ))}
          </tbody>
        </table>
      </div>
      ))}
      </div>
    </div>
  );
}
