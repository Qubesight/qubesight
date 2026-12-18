// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useState, useEffect, useRef } from 'react';
import { useModalFocus } from '@/components/ui/useModalFocus';
import { derivedKindFor, derivedLabelKeys, FIELD_ORIGIN_KEY } from '@/lib/fieldOrigin';
import { createPortal } from 'react-dom';
import {
  X,
  Copy,
  Check,
  Terminal,
  Search,
  FileJson,
} from 'lucide-react';
import { useI18n } from '@/i18n';
import { useCopyText } from '@/lib/useCopyText';
import { HitText } from '../HitText';
import { toCleanColumnKey } from '../InlineCreateReport';
import type { HighlightSpec } from '../searchHighlight';

interface DataTableRowInspectorProps {
  row: Record<string, unknown> | null;
  onClose: () => void;
  title?: string;
  /** Search term / contains filters of the run this row came from: marked in the values and in the full SQL block. */
  highlight?: HighlightSpec | null;
}

export function DataTableRowInspector({
  row,
  onClose,
  title,
  highlight = null,
}: DataTableRowInspectorProps) {
  const { t } = useI18n();
  const copyText = useCopyText();
  const resolvedTitle = title ?? t('reportsUi.inspector.defaultTitle');
  const [mounted, setMounted] = useState(false);
  const [search, setSearch] = useState('');
  const [copiedKey, setCopiedKey] = useState<string | null>(null);
  const [copiedAll, setCopiedAll] = useState(false);

  useEffect(() => setMounted(true), []);

  useEffect(() => {
    if (!row) return;
    const orig = document.body.style.overflow;
    document.body.style.overflow = 'hidden';
    return () => {
      document.body.style.overflow = orig;
    };
  }, [row]);

const dialogRef = useRef<HTMLDivElement>(null);
useModalFocus(dialogRef, !!(mounted && row), onClose);
  if (!mounted || !row) return null;

  const entries = Object.entries(row).filter(([k]) => k !== FIELD_ORIGIN_KEY);
  const filteredEntries = entries.filter(
    ([k, v]) =>
      k.toLowerCase().includes(search.toLowerCase()) ||
      String(v ?? '').toLowerCase().includes(search.toLowerCase())
  );

  const handleCopy = async (key: string, val: unknown) => {
    if (!(await copyText(String(val ?? '')))) return;
    setCopiedKey(key);
    setTimeout(() => setCopiedKey(null), 1500);
  };

  const handleCopyAll = async () => {
    if (!(await copyText(JSON.stringify(row, null, 2)))) return;
    setCopiedAll(true);
    setTimeout(() => setCopiedAll(false), 1500);
  };

  // Check if there is a primary SQL field to highlight at the top
  const sqlKey = Object.keys(row).find(
    (k) =>
      k.toLowerCase() === 'full_sql' ||
      k.toLowerCase() === 'sql' ||
      k.toLowerCase() === 'sql_statement'
  );
  const sqlValue = sqlKey ? String(row[sqlKey] ?? '') : null;

  return createPortal(
    <div
      className="fixed inset-0 z-[9999] bg-black/50 flex items-center justify-center p-3 sm:p-6"
      onClick={(e) => {
        if (e.target === e.currentTarget) onClose();
      }}
    >
      <div ref={dialogRef} tabIndex={-1} role="dialog" aria-modal="true" aria-label={resolvedTitle} className="bg-surface border border-border rounded-lg shadow-overlay w-full max-w-4xl max-h-[90vh] flex flex-col overflow-hidden text-foreground outline-none">
        {/* Header */}
        <div className="px-5 py-3 border-b border-border flex items-center justify-between">
          <div className="flex items-center gap-3">
            <div>
              <div className="flex items-center gap-2">
                <h3 className="text-sm font-medium text-foreground">{resolvedTitle}</h3>
                <span className="text-xs font-mono text-muted tabular-nums">
                  {t('reportsUi.inspector.fieldCount', { count: entries.length })}
                </span>
              </div>
              <p className="text-xs text-muted mt-0.5">
                {t('reportsUi.inspector.subtitle')}
              </p>
            </div>
          </div>

          <div className="flex items-center gap-2">
            <button
              type="button"
              onClick={handleCopyAll}
              className="flex items-center gap-1.5 px-3 h-8 rounded-md border border-border-strong hover:bg-surface-2 text-sm font-medium text-foreground transition cursor-pointer"
              title={t('reportsUi.inspector.copyAllTitle')}
            >
              {copiedAll ? (
                <>
                  <Check className="w-3.5 h-3.5 text-success" />
                  <span className="text-success">{t('reportsUi.inspector.copied')}</span>
                </>
              ) : (
                <>
                  <FileJson className="w-3.5 h-3.5 text-muted" />
                  <span>{t('reportsUi.inspector.copyJson')}</span>
                </>
              )}
            </button>
            <button
              type="button"
              onClick={onClose}
              className="p-1.5 text-muted hover:text-foreground hover:bg-surface-2 rounded-md transition cursor-pointer"
              title={t('reportsUi.inspector.close')}
              aria-label={t('reportsUi.inspector.close')}
            >
              <X className="w-4 h-4" />
            </button>
          </div>
        </div>

        {/* Search Bar */}
        <div className="px-5 py-2 border-b border-border flex items-center gap-2">
          <Search className="w-3.5 h-3.5 text-muted pointer-events-none" />
          <input
            type="text"
            value={search}
            onChange={(e) => setSearch(e.target.value)}
            placeholder={t('reportsUi.inspector.searchPlaceholder')}
            className="min-w-0 flex-1 bg-transparent text-sm text-foreground placeholder:text-muted focus:outline-none font-mono"
          />
          {search && (
            <button
              type="button"
              onClick={() => setSearch('')}
              className="text-xs text-muted hover:text-foreground cursor-pointer"
            >
              {t('reportsUi.inspector.clear')}
            </button>
          )}
        </div>

        {/* Content Body */}
        <div className="flex-1 overflow-y-auto custom-scrollbar">
          {/* Highlighted SQL Viewer */}
          {sqlValue && !search && (
            <div className="border-b border-border">
              <div className="px-5 py-2 border-b border-border flex items-center justify-between">
                <div className="flex items-center gap-2 text-xs font-medium text-muted font-mono">
                  <Terminal className="w-3.5 h-3.5" />
                  <span>{t('reportsUi.inspector.sqlLabel', { key: sqlKey ?? '' })}</span>
                </div>
                <button
                  type="button"
                  onClick={() => handleCopy(sqlKey!, sqlValue)}
                  className="flex items-center gap-1 text-xs text-muted hover:text-foreground transition cursor-pointer"
                >
                  {copiedKey === sqlKey ? (
                    <>
                      <Check className="w-3 h-3 text-success" />
                      <span className="text-success">{t('reportsUi.inspector.copied')}</span>
                    </>
                  ) : (
                    <>
                      <Copy className="w-3 h-3" />
                      <span>{t('reportsUi.inspector.copySql')}</span>
                    </>
                  )}
                </button>
              </div>
              <pre className="px-5 py-3 text-xs font-mono text-foreground overflow-x-auto whitespace-pre-wrap break-words leading-relaxed max-h-48 custom-scrollbar select-text">
                <HitText text={sqlValue} col="sql_query" spec={highlight} />
              </pre>
            </div>
          )}

          {/* Key-Value Table */}
          <div>
            <table className="w-full text-left text-sm border-collapse">
              <thead className="bg-surface-2 text-xs font-medium text-muted border-b border-border sticky top-0">
                <tr>
                  <th className="px-5 py-2 w-1/3">{t('reportsUi.inspector.fieldName')}</th>
                  <th className="px-3 py-2">{t('reportsUi.inspector.valueLabel')}</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-border font-mono">
                {filteredEntries.map(([key, val]) => {
                  const strVal = val === null || val === undefined ? '' : String(val);
                  const isCopied = copiedKey === key;
                  return (
                    <tr key={key} className="hover:bg-surface-2/60 group transition-colors">
                      <td className="px-5 py-2 text-muted align-top text-xs select-text">
                        {key}
                        {derivedKindFor(row as Record<string, unknown>, key) && (
                          <span
                            className="ml-1.5 text-xs font-medium text-warning"
                            title={t(derivedLabelKeys(derivedKindFor(row as Record<string, unknown>, key)).title)}
                          >
                            {t(derivedLabelKeys(derivedKindFor(row as Record<string, unknown>, key)).label)}
                          </span>
                        )}
                      </td>
                      <td className="px-3 py-2 align-top">
                        <div className="flex items-start justify-between gap-2">
                          <div className="text-foreground select-text break-words whitespace-pre-wrap flex-1 text-sm">
                            {strVal ? <HitText text={strVal} col={toCleanColumnKey(key)} spec={highlight} /> : <span className="text-tertiary">—</span>}
                          </div>
                          {strVal && (
                            <button
                              type="button"
                              onClick={() => handleCopy(key, strVal)}
                              className="opacity-60 group-hover:opacity-100 p-1 text-muted hover:text-foreground hover:bg-surface-3 rounded-md transition cursor-pointer shrink-0"
                              title={t('reportsUi.inspector.copyValue')}
                              aria-label={t('reportsUi.inspector.copyValue')}
                            >
                              {isCopied ? (
                                <Check className="w-3 h-3 text-success" />
                              ) : (
                                <Copy className="w-3 h-3" />
                              )}
                            </button>
                          )}
                        </div>
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        </div>

        {/* Footer */}
        <div className="px-5 py-3 border-t border-border flex items-center justify-end">
          <button
            type="button"
            onClick={onClose}
            className="h-8 px-3 rounded-md border border-border-strong hover:bg-surface-2 text-sm font-medium text-foreground transition cursor-pointer"
          >
            {t('reportsUi.inspector.close')}
          </button>
        </div>
      </div>
    </div>,
    document.body
  );
}
