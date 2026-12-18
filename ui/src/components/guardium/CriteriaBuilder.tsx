// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React from 'react';
import { Plus, Minus, Search, Activity, Terminal, SlidersHorizontal } from 'lucide-react';
import { useI18n } from '@/i18n';
import {
  CriteriaCategory,
  CriteriaRow,
  ParameterDef,
  getParamsByCategory,
  getParamDef,
} from './criteriaMetadata';

// Operator key -> i18n key map. Values (operator keys) sent to the backend stay untouched;
// only the visible option labels are resolved via t() at render time.
const OPERATOR_LABEL_KEYS: Record<string, string> = {
  '=': 'criteria.operators.eq',
  '!=': 'criteria.operators.ne',
  'In Group': 'criteria.operators.inGroup',
  'Not In Group': 'criteria.operators.notInGroup',
  'Every Member In Group': 'criteria.operators.everyMemberInGroup',
};

interface CriteriaBuilderProps {
  category: CriteriaCategory;
  rows: CriteriaRow[];
  onChangeRows: (newRows: CriteriaRow[]) => void;
  availableGroups: { group_id: number; group_name: string; group_type?: string }[];
}

export const createEmptyCriteriaRow = (
  paramKey = '',
  operator = '=',
  value = '',
  unit = ''
): CriteriaRow => ({
  id: Math.random().toString(36).substring(2, 9),
  paramKey,
  operator,
  value,
  unit,
});

export const CriteriaCategorySection: React.FC<CriteriaBuilderProps> = ({
  category,
  rows,
  onChangeRows,
  availableGroups,
}) => {
  const { t } = useI18n();
  const params = getParamsByCategory(category);

  // Resolve the visible parameter label from the dictionary at render time;
  // falls back to the metadata label if no translation exists.
  const paramLabel = (p: ParameterDef) => {
    const key = `criteria.params.${p.paramKey}`;
    const label = t(key);
    return label === key ? p.label : label;
  };

  // Resolve the visible operator label; the operator value itself is never changed.
  const operatorLabel = (op: string) => {
    const key = OPERATOR_LABEL_KEYS[op];
    if (!key) return op;
    const label = t(key);
    return label === key ? op : label;
  };

  // Select options are Guardium code values (kept literal) except the
  // descriptive log_flag labels, which are user-facing sentences.
  const selectOptionLabel = (p: ParameterDef, opt: { value: string; label: string }) => {
    if (p.paramKey === 'log_flag') {
      const key = `criteria.logFlag.${opt.value}`;
      const label = t(key);
      if (label !== key) return label;
    }
    return opt.label;
  };

  const getCategoryTitle = () => {
    switch (category) {
      case 'Session':
        return t('criteria.categories.session');
      case 'SQL':
        return t('criteria.categories.sql');
      case 'Others':
        return t('criteria.categories.others');
    }
  };

  const getCategoryIcon = () => {
    switch (category) {
      case 'Session':
        return <Activity className="h-3.5 w-3.5 text-primary" />;
      case 'SQL':
        return <Terminal className="h-3.5 w-3.5 text-primary" />;
      case 'Others':
        return <SlidersHorizontal className="h-3.5 w-3.5 text-primary" />;
    }
  };

  const handleAddRow = () => {
    onChangeRows([...rows, createEmptyCriteriaRow()]);
  };

  const handleRemoveRow = (id: string) => {
    if (rows.length <= 1) {
      // If only 1 row, just reset it to empty
      onChangeRows([createEmptyCriteriaRow()]);
    } else {
      onChangeRows(rows.filter(r => r.id !== id));
    }
  };

  const handleParamChange = (id: string, newParamKey: string) => {
    const pDef = getParamDef(newParamKey);
    const defaultOp = pDef && pDef.operators.length > 0 ? pDef.operators[0] : '=';
    let defaultValue = '';
    let defaultUnit = '';

    if (pDef?.type === 'Boolean') {
      defaultValue = 'true';
    } else if (pDef?.type === 'Select' && pDef.selectOptions && pDef.selectOptions.length > 0) {
      defaultValue = pDef.selectOptions[0].value;
    } else if (pDef?.unitOptions && pDef.unitOptions.length > 0) {
      defaultUnit = pDef.unitOptions[0];
    }

    onChangeRows(
      rows.map(r =>
        r.id === id
          ? {
              ...r,
              paramKey: newParamKey,
              operator: defaultOp,
              value: defaultValue,
              unit: defaultUnit,
            }
          : r
      )
    );
  };

  const handleOperatorChange = (id: string, newOp: string) => {
    onChangeRows(
      rows.map(r => {
        if (r.id !== id) return r;
        // If switching to a group operator and current value is not a group, keep or clear
        return {
          ...r,
          operator: newOp,
        };
      })
    );
  };

  const handleValueChange = (id: string, newVal: string) => {
    onChangeRows(rows.map(r => (r.id === id ? { ...r, value: newVal } : r)));
  };

  const handleUnitChange = (id: string, newUnit: string) => {
    onChangeRows(rows.map(r => (r.id === id ? { ...r, unit: newUnit } : r)));
  };

  // Filter available groups according to parameter's group type
  const getFilteredGroups = (paramDef?: ParameterDef) => {
    if (!paramDef || !paramDef.groupTypeName) {
      return availableGroups;
    }
    const targetType = paramDef.groupTypeName.toLowerCase();
    const matched = availableGroups.filter(g => {
      const gType = (g.group_type || '').toLowerCase();
      return (
        gType.includes(targetType) ||
        targetType.includes(gType) ||
        (targetType.includes('command') && gType.includes('command')) ||
        (targetType.includes('object') && gType.includes('object')) ||
        (targetType.includes('source program') && (gType.includes('source') || gType.includes('program'))) ||
        (targetType.includes('user') && gType.includes('user')) ||
        (targetType.includes('ip') && gType.includes('ip'))
      );
    });
    return matched.length > 0 ? matched : availableGroups;
  };

  return (
    <div className="space-y-2.5">
      {/* Category Section Header */}
      <div className="flex items-center gap-1.5 pb-1 border-b border-border/50">
        {getCategoryIcon()}
        <h5 className="text-xs font-bold text-primary">
          {getCategoryTitle()}
        </h5>
      </div>

      {/* Rows Container */}
      <div className="space-y-2">
        {rows.map((row, index) => {
          const paramDef = getParamDef(row.paramKey);
          const isBoolean = paramDef?.type === 'Boolean';
          const isGroupOperator =
            row.operator === 'In Group' ||
            row.operator === 'Not In Group' ||
            row.operator === 'Every Member In Group' ||
            paramDef?.type === 'GROUP';
          const datalistId = `groups-list-${category}-${row.id}`;
          const isLastRow = index === rows.length - 1;

          return (
            <div
              key={row.id}
              className="flex flex-wrap md:flex-nowrap items-center gap-2 py-2 border-b border-border/60 transition"
            >
              {/* 1. Parameter Name Dropdown */}
              <div className="w-full md:w-64 shrink-0">
                <select
                  value={row.paramKey}
                  onChange={e => handleParamChange(row.id, e.target.value)}
                  className="w-full bg-surface border border-border/80 rounded px-2.5 py-1.5 text-xs text-foreground font-medium focus:outline-none focus:border-primary"
                >
                  <option value="">{t('criteria.enterParamName')}</option>
                  {params.map(p => (
                    <option key={p.paramKey} value={p.paramKey}>
                      {paramLabel(p)}
                    </option>
                  ))}
                </select>
              </div>

              {/* 2. Operator Dropdown */}
              <div className="w-auto shrink-0">
                {isBoolean ? (
                  <div className="w-24 px-2 py-1.5 text-center text-xs text-muted font-medium bg-surface/50 border border-border/40 rounded">
                    =
                  </div>
                ) : (
                  <select
                    value={row.operator}
                    onChange={e => handleOperatorChange(row.id, e.target.value)}
                    disabled={!row.paramKey || (paramDef && paramDef.operators.length <= 1)}
                    className="w-28 md:w-32 bg-surface border border-border/80 rounded px-2.5 py-1.5 text-xs text-foreground font-medium focus:outline-none focus:border-primary disabled:opacity-60"
                  >
                    {(paramDef?.operators && paramDef.operators.length > 0
                      ? paramDef.operators
                      : ['=']
                    ).map(op => (
                      <option key={op} value={op}>
                        {operatorLabel(op)}
                      </option>
                    ))}
                  </select>
                )}
              </div>

              {/* 3. Value Input / Group Picker / Toggle */}
              <div className="flex-1 min-w-[200px]">
                {isBoolean ? (
                  <div className="flex items-center gap-1">
                    <button
                      type="button"
                      onClick={() => handleValueChange(row.id, 'true')}
                      className={`px-3 py-1 rounded text-xs font-semibold transition ${
                        row.value === 'true'
                          ? 'bg-primary text-primary-foreground'
                          : 'bg-surface border border-border text-muted hover:text-foreground'
                      }`}
                    >
                      {t('criteria.true')}
                    </button>
                    <button
                      type="button"
                      onClick={() => handleValueChange(row.id, 'false')}
                      className={`px-3 py-1 rounded text-xs font-semibold transition ${
                        row.value === 'false'
                          ? 'bg-primary text-primary-foreground'
                          : 'bg-surface border border-border text-muted hover:text-foreground'
                      }`}
                    >
                      {t('criteria.false')}
                    </button>
                  </div>
                ) : isGroupOperator ? (
                  <div className="relative">
                    <input
                      type="text"
                      list={datalistId}
                      value={row.value}
                      onChange={e => handleValueChange(row.id, e.target.value)}
                      placeholder={
                        paramDef?.groupTypeName
                          ? t('criteria.groupPlaceholderTyped', { type: paramDef.groupTypeName })
                          : t('criteria.groupPlaceholder')
                      }
                      className="w-full bg-surface border border-border/80 rounded px-2.5 py-1.5 text-xs text-foreground font-mono focus:outline-none focus:border-primary pr-7"
                    />
                    <datalist id={datalistId}>
                      {getFilteredGroups(paramDef).map(g => (
                        <option
                          key={g.group_id}
                          value={g.group_name.replace(/^-/, '')}
                        >
                          {g.group_name} {g.group_type ? `(${g.group_type})` : ''}
                        </option>
                      ))}
                    </datalist>
                    <Search className="absolute right-2 top-2 h-3.5 w-3.5 text-muted pointer-events-none" />
                  </div>
                ) : paramDef?.type === 'Select' && paramDef.selectOptions ? (
                  <select
                    value={row.value}
                    onChange={e => handleValueChange(row.id, e.target.value)}
                    className="w-full bg-surface border border-border/80 rounded px-2.5 py-1.5 text-xs text-foreground font-medium focus:outline-none focus:border-primary"
                  >
                    <option value="">{t('criteria.selectPlaceholder')}</option>
                    {paramDef.selectOptions.map(opt => (
                      <option key={opt.value} value={opt.value}>
                        {selectOptionLabel(paramDef, opt)}
                      </option>
                    ))}
                  </select>
                ) : paramDef?.paramKey === 'records_affected_threshold' ||
                  paramDef?.paramKey === 'response_length_threshold' ? (
                  <div className="flex items-center gap-2">
                    <input
                      type="number"
                      min="0"
                      value={row.value}
                      onChange={e => handleValueChange(row.id, e.target.value)}
                      placeholder={paramDef.placeholder || '10'}
                      className="w-24 bg-surface border border-border/80 rounded px-2.5 py-1.5 text-xs text-foreground font-mono focus:outline-none focus:border-primary"
                    />
                    <span className="text-xs text-muted font-bold">/</span>
                    <select
                      value={row.unit || '/ session'}
                      onChange={e => handleUnitChange(row.id, e.target.value)}
                      className="bg-surface border border-border/80 rounded px-2 py-1.5 text-xs text-foreground font-medium focus:outline-none focus:border-primary"
                    >
                      <option value="/ session">{t('criteria.unitSession')}</option>
                      <option value="/ query">{t('criteria.unitQuery')}</option>
                      {paramDef.paramKey === 'records_affected_threshold' && (
                        <option value="ROWCOUNT">ROWCOUNT</option>
                      )}
                    </select>
                  </div>
                ) : paramDef?.unitOptions && paramDef.unitOptions.includes('minutes') ? (
                  <div className="flex items-center gap-2">
                    <input
                      type="number"
                      min="0"
                      value={row.value}
                      onChange={e => handleValueChange(row.id, e.target.value)}
                      placeholder={paramDef.placeholder || '10'}
                      className="w-28 bg-surface border border-border/80 rounded px-2.5 py-1.5 text-xs text-foreground font-mono focus:outline-none focus:border-primary"
                    />
                    <span className="text-xs text-muted font-medium">{t('criteria.minutes')}</span>
                  </div>
                ) : (
                  <input
                    type="text"
                    value={row.value}
                    onChange={e => handleValueChange(row.id, e.target.value)}
                    placeholder={paramDef?.placeholder || t('criteria.valuePlaceholder')}
                    className="w-full bg-surface border border-border/80 rounded px-2.5 py-1.5 text-xs text-foreground font-mono focus:outline-none focus:border-primary"
                  />
                )}
              </div>

              {/* 4. Action Buttons (-) and (+) */}
              <div className="flex items-center gap-1.5 shrink-0 ml-auto md:ml-0">
                {/* Remove button (-) */}
                <button
                  type="button"
                  onClick={() => handleRemoveRow(row.id)}
                  title={t('criteria.removeCondition')}
                  className="w-6 h-6 rounded-md border border-border-strong text-muted hover:text-foreground hover:bg-surface-2 flex items-center justify-center transition cursor-pointer"
                >
                  <Minus className="w-3.5 h-3.5 stroke-[2.5]" />
                </button>

                {/* Add button (+) */}
                {isLastRow ? (
                  <button
                    type="button"
                    onClick={handleAddRow}
                    title={t('criteria.addRow')}
                    className="w-6 h-6 rounded-md border border-border-strong text-muted hover:text-foreground hover:bg-surface-2 flex items-center justify-center transition cursor-pointer"
                  >
                    <Plus className="w-3.5 h-3.5 stroke-[2.5]" />
                  </button>
                ) : (
                  <div className="w-6 h-6" /> // spacer to align
                )}
              </div>
            </div>
          );
        })}
      </div>
    </div>
  );
};
