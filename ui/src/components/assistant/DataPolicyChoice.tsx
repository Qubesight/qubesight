// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Data sent to the model: smart masking (default), strict or open. The large-model provider form and MCP key creation use the same
// component. With allowOpen=false "open" cannot be picked (administrators only).

import React from 'react';
import { useI18n } from '@/i18n';
import StatusBadge from '@/components/ui/StatusBadge';

export type DataPolicy = 'open' | 'smart' | 'strict';
export const DATA_POLICIES: DataPolicy[] = ['smart', 'strict', 'open'];

export function DataPolicyChoice({ value, onChange, allowOpen = true, name = 'data-policy' }: { value: DataPolicy; onChange: (v: DataPolicy) => void; allowOpen?: boolean; name?: string }) {
  const { t } = useI18n();
  return (
    <fieldset className="space-y-1.5" data-testid="data-policy-choice">
      <legend className="mb-1 text-xs font-semibold text-muted">{t('dataPolicy.label')}</legend>
      {DATA_POLICIES.map((p) => {
        const disabled = p === 'open' && !allowOpen && value !== 'open';
        return (
          <label key={p} className={`flex items-start gap-2 rounded-md border px-2.5 py-1.5 text-xs ${value === p ? 'border-primary bg-primary/5' : 'border-border'} ${disabled ? 'opacity-60 cursor-not-allowed' : 'cursor-pointer'}`}>
            <input type="radio" name={name} value={p} checked={value === p} disabled={disabled} onChange={() => onChange(p)} className="mt-0.5" data-testid={`data-policy-${p}`} />
            <span>
              {p === 'open' ? <StatusBadge tone="warn" label={t(`dataPolicy.${p}`)} /> : <span className="font-semibold text-foreground">{t(`dataPolicy.${p}`)}</span>}
              <span className="block text-xs text-muted">{t(`dataPolicy.${p}Hint`)}{disabled ? ` ${t('dataPolicy.openAdminOnly')}` : ''}</span>
            </span>
          </label>
        );
      })}
    </fieldset>
  );
}

/** Short name in tables; "open" is a warning state. */
export function DataPolicyLabel({ value }: { value?: string }) {
  const { t } = useI18n();
  const v = (value === 'open' || value === 'strict' ? value : 'smart') as DataPolicy;
  return <StatusBadge tone={v === 'open' ? 'warn' : 'neutral'} label={t(`dataPolicy.${v}`)} testId="data-policy-label" />;
}
