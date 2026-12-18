// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useMemo, useState } from 'react';
import Link from 'next/link';
import { BellRing, CalendarClock, Copy, FolderOpen, Pencil, Plus, RotateCcw, Sparkles, Trash2 } from 'lucide-react';
import { useI18n } from '@/i18n';
import Button from '@/components/ui/Button';
import DataTable, { type Column } from '@/components/ui/DataTable';
import RowActions from '@/components/ui/RowActions';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import StatusBadge from '@/components/ui/StatusBadge';
import Toolbar from '@/components/ui/Toolbar';
import { CubeLoader } from '@/components/ui/CubeLoader';

/** The fields of a report definition the catalogue shows. */
export interface CatalogReport {
  report_name: string;
  source?: string;
  source_prompt?: string;
}

/** One catalogue group (my reports, built-in basics, a template category) with its reports, in display order. */
export interface CatalogGroup<R extends CatalogReport> {
  key: string;
  label: string;
  mine: boolean;
  reports: R[];
}

type SourceFilter = 'all' | 'mine' | 'builtin' | 'ai';

export interface ReportCatalogProps<R extends CatalogReport> {
  groups: CatalogGroup<R>[];
  loaded: boolean;
  name: (r: R) => string;
  description: (r: R) => string | undefined;
  scheduled?: Set<string>;
  alertCounts?: Map<string, number>;
  /** Template editing (new, edit, copy, delete, restore built-ins) is limited to users who may configure. */
  canEdit: boolean;
  restoring: boolean;
  onOpen: (r: R) => void;
  onEdit: (r: R) => void;
  onCopy: (r: R) => void;
  onDelete: (r: R) => void;
  onNew: () => void;
  onRestoreBuiltins: () => void;
  /** Right-click on a row opens the same Edit / Copy / Delete menu as in the report list pane. */
  onContextMenu?: (e: React.MouseEvent, r: R) => void;
}

/**
 * Report catalogue: the landing view of the Reports tab. One table of every report definition, filtered by source (segmented) and
 * category (select). A row opens the report; template actions sit in the row's overflow menu.
 */
export default function ReportCatalog<R extends CatalogReport>({
  groups,
  loaded,
  name,
  description,
  scheduled,
  alertCounts,
  canEdit,
  restoring,
  onOpen,
  onEdit,
  onCopy,
  onDelete,
  onNew,
  onRestoreBuiltins,
  onContextMenu,
}: ReportCatalogProps<R>) {
  const { t } = useI18n();
  const [query, setQuery] = useState('');
  const [source, setSource] = useState<SourceFilter>('all');
  const [category, setCategory] = useState('');

  type Row = { report: R; group: CatalogGroup<R> };
  const all = useMemo<Row[]>(() => groups.flatMap((g) => g.reports.map((report) => ({ report, group: g }))), [groups]);
  const counts = useMemo(
    () => ({
      all: all.length,
      mine: all.filter((x) => x.group.mine).length,
      builtin: all.filter((x) => !x.group.mine).length,
      ai: all.filter((x) => x.report.source === 'ai').length,
    }),
    [all],
  );
  const rows = useMemo(() => {
    const q = query.trim().toLocaleLowerCase();
    return all.filter(({ report, group }) => {
      if (source === 'mine' && !group.mine) return false;
      if (source === 'builtin' && group.mine) return false;
      if (source === 'ai' && report.source !== 'ai') return false;
      if (category && group.key !== category) return false;
      if (!q) return true;
      return `${name(report)} ${report.report_name} ${description(report) ?? ''} ${group.label}`.toLocaleLowerCase().includes(q);
    });
  }, [all, source, category, query, name, description]);

  // A thin line between columns: easier to follow a row across a wide table.
  const COL_SEP = 'border-l border-border';
  const columns: Column<Row>[] = [
    {
      key: 'name',
      header: t('reportsPage.catalog.colName'),
      // A share of the table width, so a long name does not collapse into one word per line next to the description.
      className: 'w-[28%] min-w-[220px] max-w-[440px]',
      render: ({ report }) => (
        <span className="flex min-w-0 items-start gap-2">
          <span className="min-w-0 break-words font-medium text-foreground">{name(report)}</span>
          {report.source === 'ai' && (
            <StatusBadge tone="info" icon={Sparkles} label={t('aiBuilder.chipAi')} title={t('aiBuilder.chipAiTitle', { q: report.source_prompt || '' })} testId="report-ai-chip" />
          )}
        </span>
      ),
    },
    {
      key: 'category',
      header: t('reportsPage.catalog.colCategory'),
      className: `whitespace-nowrap text-muted ${COL_SEP}`,
      headerClassName: COL_SEP,
      render: ({ group }) => group.label,
    },
    {
      key: 'description',
      header: t('reportsPage.catalog.colDescription'),
      // Takes the width that is left and wraps: the whole text is readable, the row grows instead of cutting it off.
      className: `min-w-[260px] ${COL_SEP}`,
      headerClassName: COL_SEP,
      render: ({ report }) => {
        // Built-in descriptions list compliance mappings joined by middle dots; a semicolon keeps them apart without a dot-chain.
        const d = (description(report) ?? '').split(' · ').join('; ');
        return <span className="block whitespace-normal break-words text-muted" data-testid="report-description">{d}</span>;
      },
    },
    {
      key: 'delivery',
      header: t('reportsPage.catalog.colDelivery'),
      className: `whitespace-nowrap ${COL_SEP}`,
      headerClassName: COL_SEP,
      render: ({ report }) =>
        scheduled?.has(report.report_name) ? (
          <StatusBadge tone="ok" icon={CalendarClock} label={t('reportsPage.catalog.scheduled')} title={t('reportsPage.sidebar.scheduled')} testId="report-scheduled" />
        ) : null,
    },
    {
      key: 'alerts',
      header: t('reportsPage.catalog.colAlerts'),
      className: `whitespace-nowrap ${COL_SEP}`,
      headerClassName: COL_SEP,
      render: ({ report }) => {
        const n = alertCounts?.get(report.report_name) || 0;
        if (n === 0) return null;
        return (
          <Link
            href="/assurance/alerts?tab=report-alerts"
            onClick={(e) => e.stopPropagation()}
            title={t('reportAlert.badgeTitle')}
            className="inline-flex"
            data-testid="report-alert-count"
          >
            <StatusBadge tone="info" icon={BellRing} label={t('reportAlert.badge', { n })} className="cursor-pointer hover:border-info" />
          </Link>
        );
      },
    },
  ];

  const categoryOptions = groups.filter((g) => g.reports.length > 0);

  return (
    <div className="flex min-h-0 flex-1 flex-col gap-3 overflow-hidden px-5 py-4" data-testid="report-catalog">
      <Toolbar
        search={{ value: query, onChange: setQuery, placeholder: t('reportsPage.sidebar.searchPlaceholder'), label: t('reportsPage.sidebar.switchSearch'), testId: 'report-catalog-search' }}
        segmented={
          <SegmentedFilter
            label={t('reportsPage.catalog.show')}
            value={source}
            onChange={(id) => setSource(id as SourceFilter)}
            testId="report-catalog-source"
            options={[
              { id: 'all', label: t('reportsPage.catalog.all'), count: counts.all },
              { id: 'mine', label: t('reportsPage.sidebar.groupMine'), count: counts.mine },
              { id: 'builtin', label: t('reportsPage.catalog.builtin'), count: counts.builtin },
              { id: 'ai', label: t('aiBuilder.chipAi'), count: counts.ai, hidden: counts.ai === 0, testId: 'report-filter-ai' },
            ]}
          />
        }
        filters={
          <select
            value={category}
            onChange={(e) => setCategory(e.target.value)}
            aria-label={t('reportsPage.catalog.colCategory')}
            data-testid="report-catalog-category"
            className="h-8 max-w-[240px] cursor-pointer rounded-md border border-border-strong bg-background px-2 text-sm text-foreground focus:border-primary focus:outline-none"
          >
            <option value="">{t('reportsPage.catalog.allCategories')}</option>
            {categoryOptions.map((g) => (
              <option key={g.key} value={g.key}>{g.label}</option>
            ))}
          </select>
        }
        meta={t('reportsPage.catalog.count', { n: rows.length })}
        actions={
          canEdit ? (
            <>
              <RowActions
                testId="report-catalog-more"
                menuLabel={t('reportsPage.sidebar.options')}
                items={[{ id: 'restore-builtins', label: t('reportsPage.sidebar.restoreBuiltins'), icon: RotateCcw, onSelect: onRestoreBuiltins, disabled: restoring }]}
              />
              <Button variant="primary" size="md" icon={<Plus className="h-4 w-4" />} onClick={onNew} title={t('reportsPage.sidebar.newReportTitle')} data-testid="report-catalog-new">
                {t('reportsPage.catalog.newReport')}
              </Button>
            </>
          ) : undefined
        }
      />
      <div className="min-h-0 flex-1 overflow-y-auto custom-scrollbar">
        {!loaded ? (
          <div className="flex justify-center py-16">
            <CubeLoader className="h-6 w-6 animate-spin text-primary" />
          </div>
        ) : (
          <DataTable
            columns={columns}
            rows={rows}
            rowKey={(r) => r.report.report_name}
            onRowClick={(r) => onOpen(r.report)}
            rowLabel={(r) => name(r.report)}
            rowTestId="report-item"
            testId="report-catalog-table"
            ariaLabel={t('reportsPage.sidebar.title')}
            stickyHeader
            zebra
            alignTop
            emptyTitle={t('reportsPage.sidebar.noMatch')}
            rowActions={({ report }) => (
              <RowActions
                testId="report-row"
                menuLabel={t('reportsPage.catalog.actionsFor', { name: name(report) })}
                items={[
                  { id: 'open', label: t('reportsPage.catalog.open'), icon: FolderOpen, onSelect: () => onOpen(report) },
                  { id: 'edit', label: t('reportsPage.ctx.edit'), icon: Pencil, onSelect: () => onEdit(report), hidden: !canEdit },
                  { id: 'copy', label: t('reportsPage.ctx.copy'), icon: Copy, onSelect: () => onCopy(report), hidden: !canEdit },
                  { id: 'delete', label: t('reportsPage.ctx.delete'), icon: Trash2, onSelect: () => onDelete(report), danger: true, hidden: !canEdit },
                ]}
              />
            )}
            onRowContextMenu={canEdit && onContextMenu ? (e, r) => onContextMenu(e, r.report) : undefined}
          />
        )}
      </div>
    </div>
  );
}
