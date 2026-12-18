// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Scheduled compliance report: when a delivery's report is "compliance", the filter rows carry the frameworks and the language. Only admins and auditors
// see it (the server enforces this too). When the delivery fires, a real compliance run starts over the delivery's time range; the PDF and the check table are attached.

import React from 'react';
import { useI18n } from '@/i18n';
import InfoHint from '@/components/ui/InfoHint';
import { useApi } from '@/components/assurance/shared';

export const COMPLIANCE_DELIVERY = 'compliance';

interface Param {
  key: string;
  value: string;
}

interface FwInfo {
  id: string;
  name_tr: string;
  name_en: string;
}

export function complianceParam(params: Param[], key: string): string {
  return params.find((p) => p.key === key)?.value || '';
}

export default function ComplianceDeliveryFields({ params, onChange }: { params: Param[]; onChange: (p: Param[]) => void }) {
  const { t, locale } = useI18n();
  const api = useApi<{ frameworks: FwInfo[] }>('/api/v1/assurance/compliance/frameworks', 0);
  const fws = complianceParam(params, 'frameworks').split(',').map((x) => x.trim()).filter(Boolean);
  const lang = complianceParam(params, 'lang') === 'en' ? 'en' : 'tr';
  const set = (nextFws: string[], nextLang: string) =>
    onChange([...(nextFws.length ? [{ key: 'frameworks', value: nextFws.join(',') }] : []), { key: 'lang', value: nextLang }]);
  return (
    <div className="rounded-lg border border-border bg-surface p-3 space-y-2" data-testid="delivery-compliance">
      <div className="text-xs font-medium text-muted flex items-center gap-1">
        {t('reportDelivery.compliance.frameworks')}
        <InfoHint text={t('reportDelivery.compliance.hint')} />
      </div>
      <div className="flex flex-wrap gap-x-4 gap-y-1">
        {(api.data?.frameworks || []).map((f) => (
          <label key={f.id} className="inline-flex items-center gap-1.5 text-sm text-foreground cursor-pointer">
            <input type="checkbox" checked={fws.includes(f.id)} data-testid={`delivery-compliance-fw-${f.id}`}
              onChange={(e) => set(e.target.checked ? [...fws, f.id] : fws.filter((x) => x !== f.id), lang)} />
            {locale === 'en' ? f.name_en : f.name_tr}
          </label>
        ))}
      </div>
      <label className="flex items-center gap-2 text-sm text-foreground">
        {t('reportDelivery.compliance.lang')}
        <select value={lang} onChange={(e) => set(fws, e.target.value)} data-testid="delivery-compliance-lang"
          className="h-8 bg-surface border border-border rounded-lg px-2 text-sm text-foreground">
          <option value="tr">{t('reportDelivery.compliance.langTr')}</option>
          <option value="en">{t('reportDelivery.compliance.langEn')}</option>
        </select>
      </label>
    </div>
  );
}
