// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useMemo, useState } from 'react';
import { CheckCheck, Flag, FolderOpen, Layers, Pencil, Pin, PinOff, Plus, RefreshCw, RotateCcw, Trash2 } from 'lucide-react';
import { dbObject } from '@/lib/dbObject';
import { groupNameForLocale } from '@/lib/enText';
import { useI18n } from '@/i18n';
import { useToast } from '@/components/ui/Toast';
import { SkeletonTable } from '@/components/ui/Skeleton';
import InfoHint from '@/components/ui/InfoHint';
import DataTable, { type Column } from '@/components/ui/DataTable';
import MetaList from '@/components/ui/MetaList';
import Notice from '@/components/ui/Notice';
import RowActions from '@/components/ui/RowActions';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import StatusBadge, { type BadgeTone } from '@/components/ui/StatusBadge';
import Toolbar from '@/components/ui/Toolbar';
import { Kpi, KpiRow } from '@/components/ui/Kpi';
import { Btn, ErrorBox, Field, Modal, Select, TextInput, Textarea, Toggle, apiCallRaw, fmtNum, fmtTime, qs, useApi, useDebounced } from '../shared';
import { FIT_COL, FitPanel, Pager } from '../fit';
import { useConfirm } from '../ConfirmModal';
import BreakableName from '@/components/ui/BreakableName';

interface FalsePositive {
  db_name: string;
  object: string;
  reason: string;
  prev_source: string;
  excluded_by: string;
  excluded_at: string;
}

/** Membership rule of a dynamic group. */
interface GroupRule {
  labels?: string[];
  regulations?: string[];
  min_level?: string;
  db_pattern?: string;
  obj_pattern?: string;
}

/** Sensitive-data group as GET /api/v1/assurance/groups returns it. */
interface SensitiveGroup {
  id: number;
  key?: string;
  name: string;
  name_en?: string;
  kind: 'dynamic' | 'static';
  builtin: boolean;
  rule: GroupRule;
  notes: string;
  members: number;
  new_members: number;
  /** Members of a dynamic group that were added by hand (pinned). */
  pinned?: number;
  used_by: string[];
  created_by: string;
  updated_at?: string;
}

interface Member {
  db_name: string;
  object: string;
  source: 'catalog' | 'manual';
  level: string;
  labels: string[];
  regulations: string[];
  added_at: string;
  added_by: string;
  is_new: boolean;
  reviewed_by?: string;
  reviewed_at?: string;
  /** Added by hand to a dynamic group: stays regardless of the rule and of recomputation; added_by/added_at say who and when. */
  pinned?: boolean;
  /** Pinned members only: the object also matches the rule today, so it stays in the group when the pin is removed. */
  rule_match?: boolean;
}

interface HistoryRow {
  id: number;
  group_id: number;
  group_name: string;
  group_name_en?: string;
  action: string;
  db_name: string;
  object: string;
  source: string;
  actor: string;
  details: Record<string, unknown>;
  at: string;
  /** Summary rows of a collapsed run only: how many groups and objects the run spans when they differ. */
  groups?: number;
  objects?: number;
}

/** Body of a failed or successful write call; every field is optional because the server sends only what applies. */
interface WriteResult {
  detail?: string;
  error?: string;
  code?: string;
  conflicts?: string[];
  id?: number;
  count?: number;
  added?: number;
  removed?: number;
  already?: number;
  fp_cleared?: string[];
  kept_by_rule?: boolean;
}

type ObjectRef = { db_name: string; object: string };
type GroupForm = { id?: number; name: string; name_en: string; kind: 'dynamic' | 'static'; rule: GroupRule; notes: string };
type Show = 'all' | 'builtin' | 'custom' | 'review' | 'used';

const LABELS = ['PII', 'PCI', 'PHI', 'FIN', 'CRED'];
const REGULATIONS = ['KVKK', 'KVKK Md.6', 'GDPR', 'PCI DSS', 'HIPAA', 'BDDK', 'SOX', 'ISO 27001'];
const LEVELS = ['', 'low', 'medium', 'high', 'critical'];
const MEMBER_EXAMPLE = 'sales.dbo.customers\nhr.salary';
const SELECT_CLS = 'h-8 max-w-[200px] cursor-pointer rounded-md border border-border-strong bg-background px-2 text-sm text-foreground focus:border-primary focus:outline-none';

function levelTone(l: string): BadgeTone {
  return l === 'critical' ? 'danger' : l === 'high' ? 'warn' : l === 'medium' ? 'info' : 'neutral';
}

const objName = (m: ObjectRef) => `${m.db_name ? `${m.db_name}.` : ''}${m.object}`;
const refKey = (m: ObjectRef) => `${m.db_name}\u0000${m.object}`;
const refsOf = (keys: Set<string>): ObjectRef[] => [...keys].map((k) => { const [db_name, object] = k.split('\u0000'); return { db_name, object }; });
const togglePick = (set: Set<string>, k: string) => { const n = new Set(set); if (n.has(k)) n.delete(k); else n.add(k); return n; };
const toggle = (list: string[] | undefined, v: string) => {
  const s = new Set(list || []);
  if (s.has(v)) s.delete(v);
  else s.add(v);
  return Array.from(s);
};
/** One object per line or comma; "db.object" splits at the first dot, a bare name has no database. */
const parseRefs = (text: string): ObjectRef[] =>
  text
    .split(/\n|,/)
    .map((s) => s.trim())
    .filter(Boolean)
    .map((s) => {
      const i = s.indexOf('.');
      return i > 0 ? { db_name: s.slice(0, i), object: s.slice(i + 1) } : { db_name: '', object: s };
    });

/** Data chip: one value of a list (rule condition, alert rule name, label). Not a state, so it is not a StatusBadge. */
function Chip({ children, mono = false, title }: { children: React.ReactNode; mono?: boolean; title?: string }) {
  return (
    <span title={title} className={`inline-flex max-w-full items-center rounded border border-border bg-surface-2 px-1.5 py-0.5 text-xs leading-none text-foreground ${mono ? 'font-mono' : ''}`}>
      <span className="truncate">{children}</span>
    </span>
  );
}

function ChipList({ items, mono = false, empty = '—' }: { items: string[]; mono?: boolean; empty?: React.ReactNode }) {
  if (items.length === 0) return <span className="text-xs text-muted">{empty}</span>;
  return (
    <ul className="flex flex-wrap gap-1">
      {items.map((x) => (
        <li key={x} className="flex min-w-0"><Chip mono={mono}>{x}</Chip></li>
      ))}
    </ul>
  );
}

/** Display name of a group (English name in the English UI when there is one). */
function useGroupName() {
  const { locale } = useI18n();
  return (g: Pick<SensitiveGroup, 'name' | 'name_en'>) => (locale === 'en' && g.name_en ? g.name_en : g.name);
}

/** Conditions of a rule, one entry each, for chips. */
function useRuleParts() {
  const { t } = useI18n();
  return (r: GroupRule | undefined): string[] => {
    if (!r) return [];
    const parts: string[] = [];
    if (r.labels?.length) parts.push(t('assurance.groups.ruleLabels', { v: r.labels.join(', ') }));
    if (r.regulations?.length) parts.push(t('assurance.groups.ruleRegs', { v: r.regulations.join(', ') }));
    if (r.min_level) parts.push(t('assurance.groups.ruleLevel', { v: t(`assurance.severity.${r.min_level}`) }));
    if (r.db_pattern) parts.push(t('assurance.groups.ruleDb', { v: r.db_pattern }));
    if (r.obj_pattern) parts.push(t('assurance.groups.ruleObj', { v: r.obj_pattern }));
    return parts;
  };
}

/** Error text of a failed call: the server's detail, else a translated "request failed (HTTP n)". */
function useErrText() {
  const { t } = useI18n();
  return (r: { status: number; json: WriteResult | null }) => r.json?.detail || r.json?.error || t('assurance.groups.requestFailed', { s: r.status });
}

/** Kind and "built-in" badges. `common` holds what every listed row shares (said once in the column header), so a row shows only how it differs. */
function KindBadges({ g, common }: { g: Pick<SensitiveGroup, 'kind' | 'builtin'>; common?: { kind?: string; builtin?: boolean } }) {
  const { t } = useI18n();
  const showKind = common?.kind !== g.kind;
  const showBuiltin = g.builtin && common?.builtin !== true;
  if (!showKind && !showBuiltin) return null;
  return (
    <span className="inline-flex flex-nowrap items-center gap-1 whitespace-nowrap">
      {showKind && <StatusBadge tone="neutral" label={t(`assurance.groups.kind.${g.kind}`)} />}
      {showBuiltin && <StatusBadge tone="info" dot={false} label={t('assurance.groups.builtin')} />}
    </span>
  );
}

/** The value every row shares, or undefined when the rows differ (or there are fewer than two). */
function shared<T, V>(rows: T[], pick: (r: T) => V): V | undefined {
  if (rows.length < 2) return undefined;
  const v = pick(rows[0]);
  return rows.every((r) => pick(r) === v) ? v : undefined;
}

export default function GroupsView({ canEdit, canReview }: { canEdit: boolean; canReview: boolean }) {
  const { t } = useI18n();
  const toast = useToast();
  const { confirm, dialog } = useConfirm();
  const name = useGroupName();
  const ruleParts = useRuleParts();
  const errText = useErrText();
  const { data, loading, error, reload } = useApi<{ groups: SensitiveGroup[] }>('/api/v1/assurance/groups');
  const [sel, setSel] = useState<number | null>(null);
  const [form, setForm] = useState<GroupForm | null>(null);
  const [busy, setBusy] = useState('');
  const [err, setErr] = useState('');
  const [show, setShow] = useState<Show>('all');
  const [search, setSearch] = useState('');
  const groups = useMemo(() => data?.groups || [], [data]);
  const builtin = groups.filter((g) => g.builtin);
  const custom = groups.filter((g) => !g.builtin);
  const review = groups.filter((g) => g.new_members > 0);
  const used = groups.filter((g) => g.used_by.length > 0);
  const totalNew = groups.reduce((n, g) => n + g.new_members, 0);
  const selected = groups.find((g) => g.id === sel) || null;
  const needle = search.trim().toLocaleLowerCase();
  const byShow: Record<Show, SensitiveGroup[]> = { all: groups, builtin, custom, review, used };
  const rows = byShow[show].filter((g) => !needle || name(g).toLocaleLowerCase().includes(needle) || g.name.toLocaleLowerCase().includes(needle));

  const refresh = async () => {
    setBusy('refresh');
    const r = await apiCallRaw('POST', '/api/v1/assurance/groups/refresh');
    setBusy('');
    const j = r.json as WriteResult | null;
    if (!r.ok) toast(errText({ status: r.status, json: j }), 'error');
    else {
      toast(t('assurance.groups.refreshed', { a: j?.added ?? 0, r: j?.removed ?? 0 }), 'success');
      void reload();
    }
  };

  const save = async () => {
    if (!form) return;
    setBusy('save');
    setErr('');
    const body = { name: form.name, name_en: form.name_en, kind: form.kind, notes: form.notes, rule: form.kind === 'dynamic' ? form.rule : undefined };
    const r = await apiCallRaw(form.id ? 'PUT' : 'POST', form.id ? `/api/v1/assurance/groups/${form.id}` : '/api/v1/assurance/groups', body);
    setBusy('');
    const j = r.json as WriteResult | null;
    if (!r.ok) {
      setErr(errText({ status: r.status, json: j }));
      return;
    }
    toast(t('assurance.groups.saved'), 'success');
    setForm(null);
    void reload();
    if (!form.id && j?.id) setSel(j.id);
  };

  const markReviewed = async (g: SensitiveGroup) => {
    setBusy('review');
    const r = await apiCallRaw('POST', `/api/v1/assurance/groups/${g.id}/review`);
    setBusy('');
    if (!r.ok) {
      toast(errText({ status: r.status, json: r.json as WriteResult | null }), 'error');
      return false;
    }
    toast(t('assurance.groups.reviewedAll'), 'success');
    void reload();
    return true;
  };

  const remove = async (g: SensitiveGroup) => {
    if (!(await confirm({ title: t('assurance.groups.deleteTitle'), body: t('assurance.groups.deleteBody', { n: name(g) }), confirmLabel: t('assurance.common.delete') }))) return;
    setBusy('del');
    const r = await apiCallRaw('DELETE', `/api/v1/assurance/groups/${g.id}`);
    setBusy('');
    if (!r.ok) {
      toast(errText({ status: r.status, json: r.json as WriteResult | null }), 'error');
      return;
    }
    toast(t('assurance.groups.deleted'), 'success');
    if (sel === g.id) setSel(null);
    void reload();
  };

  const openCreate = () => { setErr(''); setForm({ name: '', name_en: '', kind: 'dynamic', rule: { labels: ['PII'] }, notes: '' }); };
  const openEdit = (g: SensitiveGroup) => { setErr(''); setForm({ id: g.id, name: g.name, name_en: g.name_en || '', kind: g.kind, rule: g.rule || {}, notes: g.notes || '' }); };

  if (error && !data) return <ErrorBox error={error} onRetry={reload} />;
  if (loading && !data) return <SkeletonTable rows={8} cols={5} />;

  // Badges every listed group shares are said once in the column header; a row shows only how it differs.
  const commonKind = { kind: shared(rows, (g) => g.kind), builtin: shared(rows, (g) => g.builtin) };
  const commonKindLabel = [commonKind.kind && t(`assurance.groups.kind.${commonKind.kind}`), commonKind.builtin === true && t('assurance.groups.builtin')].filter(Boolean).join(', ');
  const cols: Column<SensitiveGroup>[] = [
    {
      key: 'name',
      header: t('assurance.groups.colName'),
      render: (g) => (
        <div className="min-w-[20rem] space-y-1">
          <div className="font-medium text-foreground">{name(g)}</div>
          {g.kind === 'dynamic' ? <ChipList items={ruleParts(g.rule)} /> : <div className="text-xs text-muted">{t('assurance.groups.staticHint')}</div>}
        </div>
      ),
    },
    {
      key: 'kind',
      header: commonKindLabel ? `${t('assurance.groups.colKind')}: ${commonKindLabel}` : t('assurance.groups.colKind'),
      render: (g) => <KindBadges g={g} common={commonKind} />,
    },
    { key: 'members', header: t('assurance.groups.colMembers'), className: 'text-right tabular-nums', headerClassName: 'text-right', render: (g) => fmtNum(g.members) },
    {
      key: 'pinned',
      header: t('assurance.groups.pin.onlyPinned'),
      className: 'text-right tabular-nums',
      headerClassName: 'text-right',
      render: (g) => (g.pinned ? fmtNum(g.pinned) : <span className="text-muted">—</span>),
    },
    {
      key: 'new',
      header: t('assurance.groups.colNew'),
      className: 'text-right',
      headerClassName: 'text-right',
      render: (g) => (g.new_members > 0 ? <StatusBadge tone="warn" label={fmtNum(g.new_members)} title={t('assurance.groups.newCount', { n: g.new_members })} /> : <span className="text-muted">—</span>),
    },
    { key: 'used', header: t('assurance.groups.colUsedBy'), render: (g) => <ChipList items={g.used_by} /> },
  ];

  return (
    <div className={FIT_COL} data-testid="sensitive-groups">
      <KpiRow className="shrink-0 grid-cols-2 md:grid-cols-4" testId="groups-kpis">
        <Kpi compact label={t('assurance.groups.statGroups')} value={fmtNum(groups.length)} sub={t('assurance.groups.statGroupsSub', { b: builtin.length, c: custom.length })} testId="groups-kpi-all" />
        <Kpi compact label={t('assurance.groups.statMembers')} value={fmtNum(groups.find((g) => g.key === 'sens.all')?.members ?? 0)} sub={t('assurance.groups.statMembersSub')} />
        <Kpi compact label={t('assurance.groups.statNew')} value={fmtNum(totalNew)} tone={totalNew > 0 ? 'warning' : 'success'} sub={t('assurance.groups.statNewSub')} onClick={() => setShow(show === 'review' ? 'all' : 'review')} active={show === 'review'} testId="groups-kpi-review" />
        <Kpi compact label={t('assurance.groups.statUsed')} value={fmtNum(used.length)} sub={t('assurance.groups.statUsedSub')} onClick={() => setShow(show === 'used' ? 'all' : 'used')} active={show === 'used'} testId="groups-kpi-used" />
      </KpiRow>
      <FitPanel
        bodyClassName="p-0"
        toolbar={
          <Toolbar
            testId="groups-toolbar"
            search={{ value: search, onChange: setSearch, placeholder: t('assurance.groups.groupSearchPh'), testId: 'groups-search' }}
            segmented={
              <SegmentedFilter
                label={t('assurance.groups.show')}
                value={show}
                onChange={(id) => setShow(id as Show)}
                testId="groups-show"
                options={[
                  { id: 'all', label: t('assurance.common.all'), count: groups.length },
                  { id: 'builtin', label: t('assurance.groups.showBuiltin'), count: builtin.length },
                  { id: 'custom', label: t('assurance.groups.customTitle'), count: custom.length },
                ]}
              />
            }
            filters={<InfoHint text={t('assurance.groups.listHint')} guide="using/assurance/groups/" />}
            actions={
              canEdit ? (
                <>
                  <Btn onClick={refresh} loading={busy === 'refresh'} testId="groups-recompute">
                    <RefreshCw className="w-3.5 h-3.5" /> {t('assurance.groups.refresh')}
                  </Btn>
                  <Btn variant="primary" onClick={openCreate} testId="groups-create">
                    <Plus className="w-3.5 h-3.5" /> {t('assurance.groups.create')}
                  </Btn>
                </>
              ) : undefined
            }
          />
        }
      >
        <DataTable
          columns={cols}
          rows={rows}
          rowKey={(g) => g.id}
          onRowClick={(g) => setSel(g.id)}
          rowLabel={(g) => name(g)}
          rowTestId="groups-row"
          testId="groups-table"
          ariaLabel={t('assurance.groups.listTitle')}
          stickyHeader
          emptyTitle={show === 'custom' && !needle ? t('assurance.groups.customEmpty') : t('assurance.groups.noMatch')}
          rowActions={(g) => (
            <RowActions
              testId="groups-row"
              menuLabel={t('assurance.groups.actionsFor', { n: name(g) })}
              items={[
                { id: 'open', label: t('assurance.groups.open'), icon: FolderOpen, onSelect: () => setSel(g.id) },
                { id: 'review', label: t('assurance.groups.reviewAll', { n: g.new_members }), icon: CheckCheck, onSelect: () => void markReviewed(g), hidden: !canReview || g.new_members === 0, disabled: busy === 'review' },
                { id: 'edit', label: t('assurance.groups.edit'), icon: Pencil, onSelect: () => openEdit(g), hidden: !canEdit || g.builtin },
                { id: 'delete', label: t('assurance.groups.delete'), icon: Trash2, onSelect: () => void remove(g), danger: true, hidden: !canEdit || g.builtin },
              ]}
            />
          )}
        />
      </FitPanel>

      <GroupDialog
        group={selected}
        canEdit={canEdit}
        canReview={canReview}
        onClose={() => setSel(null)}
        onChanged={() => void reload()}
        onEdit={openEdit}
        onReview={markReviewed}
        onDelete={remove}
        busy={busy}
      />

      <Modal
        open={!!form}
        onClose={() => setForm(null)}
        title={form?.id ? t('assurance.groups.editTitle') : t('assurance.groups.createTitle')}
        wide
        footer={
          <>
            <Btn onClick={() => setForm(null)}>{t('assurance.common.cancel')}</Btn>
            <Btn variant="primary" onClick={save} loading={busy === 'save'} disabled={!form?.name.trim()}>{t('assurance.common.save')}</Btn>
          </>
        }
      >
        {form && (
          <div className="space-y-3">
            {err && <ErrorBox error={err} />}
            <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
              <Field label={t('assurance.groups.fName')}><TextInput value={form.name} onChange={(e) => setForm({ ...form, name: e.target.value })} placeholder={t('assurance.groups.fNamePh')} /></Field>
              <Field label={t('assurance.groups.fNameEn')}><TextInput value={form.name_en} onChange={(e) => setForm({ ...form, name_en: e.target.value })} /></Field>
            </div>
            {!form.id && (
              <Field label={t('assurance.groups.fKind')} hint={t(`assurance.groups.kindHint.${form.kind}`)}>
                <Select value={form.kind} onChange={(v) => setForm({ ...form, kind: v as 'dynamic' | 'static' })} options={[{ value: 'dynamic', label: t('assurance.groups.kind.dynamic') }, { value: 'static', label: t('assurance.groups.kind.static') }]} />
              </Field>
            )}
            {form.kind === 'dynamic' && (
              <div className="pt-3 border-t border-border space-y-3" data-testid="group-rule-editor">
                <div className="text-sm font-medium">
                  {t('assurance.groups.ruleTitle')}
                  <InfoHint text={t('assurance.groups.ruleHint')} className="ml-1" />
                </div>
                <Field label={t('assurance.groups.fLabels')}>
                  <div className="flex flex-wrap gap-3">
                    {LABELS.map((l) => (
                      <Toggle key={l} checked={!!form.rule.labels?.includes(l)} onChange={() => setForm({ ...form, rule: { ...form.rule, labels: toggle(form.rule.labels, l) } })} label={l} />
                    ))}
                  </div>
                </Field>
                <Field label={t('assurance.groups.fRegs')} hint={t('assurance.groups.fRegsHint')}>
                  <div className="flex flex-wrap gap-3">
                    {REGULATIONS.map((r) => (
                      <Toggle key={r} checked={!!form.rule.regulations?.includes(r)} onChange={() => setForm({ ...form, rule: { ...form.rule, regulations: toggle(form.rule.regulations, r) } })} label={r} />
                    ))}
                  </div>
                </Field>
                <div className="grid grid-cols-1 md:grid-cols-3 gap-3">
                  <Field label={t('assurance.groups.fLevel')}>
                    <Select value={form.rule.min_level || ''} onChange={(v) => setForm({ ...form, rule: { ...form.rule, min_level: v } })} options={LEVELS.map((l) => ({ value: l, label: l ? t(`assurance.severity.${l}`) : t('assurance.groups.anyLevel') }))} />
                  </Field>
                  <Field label={t('assurance.groups.fDb')} hint={t('assurance.groups.patternHint')}><TextInput value={form.rule.db_pattern || ''} onChange={(e) => setForm({ ...form, rule: { ...form.rule, db_pattern: e.target.value } })} placeholder={t('assurance.groups.fDbPh')} /></Field>
                  <Field label={t('assurance.groups.fObj')} hint={t('assurance.groups.patternHint')}><TextInput value={form.rule.obj_pattern || ''} onChange={(e) => setForm({ ...form, rule: { ...form.rule, obj_pattern: e.target.value } })} placeholder={t('assurance.groups.fObjPh')} /></Field>
                </div>
              </div>
            )}
            <Field label={t('assurance.groups.fNotes')}><Textarea value={form.notes} onChange={(v) => setForm({ ...form, notes: v })} rows={2} /></Field>
          </div>
        )}
      </Modal>
      {dialog}
    </div>
  );
}

type Segment = 'members' | 'fp' | 'history';

function GroupDialog({
  group,
  canEdit,
  canReview,
  onClose,
  onChanged,
  onEdit,
  onReview,
  onDelete,
  busy: parentBusy,
}: {
  group: SensitiveGroup | null;
  canEdit: boolean;
  canReview: boolean;
  onClose: () => void;
  onChanged: () => void;
  onEdit: (g: SensitiveGroup) => void;
  onReview: (g: SensitiveGroup) => Promise<boolean>;
  onDelete: (g: SensitiveGroup) => Promise<void>;
  busy: string;
}) {
  const { t } = useI18n();
  const toast = useToast();
  const { confirm, dialog } = useConfirm();
  const name = useGroupName();
  const ruleParts = useRuleParts();
  const errText = useErrText();
  const [seg, setSeg] = useState<Segment>('members');
  const [q, setQ] = useState('');
  // Members picked for "mark as false positive": they leave the group and the rule never adds them back.
  const [picked, setPicked] = useState<Set<string>>(new Set());
  const [fpPicked, setFpPicked] = useState<Set<string>>(new Set());
  const [fpOpen, setFpOpen] = useState(false);
  const [fpReason, setFpReason] = useState('');
  const [onlyNew, setOnlyNew] = useState(false);
  const [onlyPinned, setOnlyPinned] = useState(false);
  // One dialog adds objects: to a static group directly, to a dynamic group as pins (kept regardless of the rule).
  const [addOpen, setAddOpen] = useState(false);
  const [addText, setAddText] = useState('');
  // Pinned objects the server reported for a false-positive request whose selection was outside the shown list.
  const [fpPinnedConflict, setFpPinnedConflict] = useState<string[]>([]);
  const [busy, setBusy] = useState('');
  const id = group?.id;
  const url = id ? `/api/v1/assurance/groups/${id}?limit=500${onlyNew ? '&new=1' : ''}${onlyPinned ? '&pinned=1' : ''}${q ? `&q=${encodeURIComponent(q)}` : ''}` : null;
  const detail = useApi<{ group: SensitiveGroup; members: Member[]; total: number }>(url);
  const fpUrl = id && seg === 'fp' ? `/api/v1/assurance/groups/${id}/false-positives?limit=500${q ? `&q=${encodeURIComponent(q)}` : ''}` : null;
  const fps = useApi<{ items: FalsePositive[]; total: number }>(fpUrl);

  const call = async (key: string, method: string, path: string, body?: unknown, ok?: string): Promise<WriteResult | null> => {
    setBusy(key);
    const r = await apiCallRaw(method, `/api/v1/assurance/groups/${id}${path}`, body);
    setBusy('');
    const j = (r.json as WriteResult | null) ?? {};
    if (!r.ok) {
      toast(errText({ status: r.status, json: j }), 'error');
      return null;
    }
    if (ok) toast(ok, 'success');
    void detail.reload();
    if (fpUrl) void fps.reload();
    onChanged();
    return j;
  };
  const members = detail.data?.members || [];
  const pinnedKeys = new Set(members.filter((m) => m.pinned).map(refKey));
  const pickedPinned = [...picked].filter((k) => pinnedKeys.has(k)).map((k) => k.replace('\u0000', '.').replace(/^\./, ''));
  const fpPinnedList = Array.from(new Set([...pickedPinned, ...fpPinnedConflict]));

  const markFP = async () => {
    // A picked pinned member is named in the dialog; confirming also removes its pin (unpin: true).
    setBusy('fp');
    const r = await apiCallRaw('POST', `/api/v1/assurance/groups/${id}/false-positives`, { members: refsOf(picked), reason: fpReason.trim(), unpin: fpPinnedList.length > 0 });
    setBusy('');
    const j = r.json as WriteResult | null;
    if (!r.ok && r.status === 409 && j?.code === 'pinned_conflict') {
      setFpPinnedConflict(j.conflicts || []);
      return;
    }
    if (!r.ok) {
      toast(errText({ status: r.status, json: j }), 'error');
      return;
    }
    toast(t('assurance.groups.fp.marked', { n: j?.count ?? 0 }), 'success');
    setPicked(new Set());
    setFpOpen(false);
    setFpReason('');
    setFpPinnedConflict([]);
    void detail.reload();
    onChanged();
  };

  const pinObjects = async () => {
    const refs = parseRefs(addText);
    if (!refs.length) return;
    const send = (clear: boolean) => apiCallRaw('POST', `/api/v1/assurance/groups/${id}/pins`, { members: refs, clear_false_positives: clear });
    setBusy('pin');
    let r = await send(false);
    setBusy('');
    let j = r.json as WriteResult | null;
    // A pinned object that is marked false positive needs an explicit yes: pinning removes the mark.
    if (!r.ok && r.status === 409 && j?.code === 'false_positive_conflict') {
      const list = j.conflicts || [];
      const ok = await confirm({
        title: t('assurance.groups.pin.fpConfirmTitle'),
        body: (
          <div className="space-y-2">
            <p>{t('assurance.groups.pin.fpConfirmBody', { n: list.length })}</p>
            <ul className="max-h-32 overflow-auto rounded-md border border-border bg-surface-2/40 p-2 font-mono text-xs">
              {list.slice(0, 50).map((o) => <li key={o}>{o}</li>)}
            </ul>
          </div>
        ),
        confirmLabel: t('assurance.groups.pin.fpConfirmOk'),
        danger: false,
      });
      if (!ok) return;
      setBusy('pin');
      r = await send(true);
      setBusy('');
      j = r.json as WriteResult | null;
    }
    if (!r.ok) {
      toast(errText({ status: r.status, json: j }), 'error');
      return;
    }
    const parts = [t('assurance.groups.pin.done', { n: j?.count ?? 0 })];
    if (j?.already) parts.push(t('assurance.groups.pin.already', { n: j.already }));
    if (j?.fp_cleared?.length) parts.push(t('assurance.groups.pin.fpCleared', { n: j.fp_cleared.length }));
    toast(parts.join('; '), 'success');
    setAddText('');
    setAddOpen(false);
    void detail.reload();
    onChanged();
  };

  const addStatic = async () => {
    const res = await call('add', 'POST', '/members', { members: parseRefs(addText) });
    if (res) {
      toast(t('assurance.groups.added', { n: res.count ?? 0 }), 'success');
      setAddText('');
      setAddOpen(false);
    }
  };

  const unpin = async (m: Member) => {
    const obj = objName(m);
    const ok = await confirm({
      title: t('assurance.groups.pin.unpinTitle'),
      body: t(m.rule_match ? 'assurance.groups.pin.unpinKeeps' : 'assurance.groups.pin.unpinRemoves', { o: obj }),
      confirmLabel: t('assurance.groups.pin.unpin'),
      danger: !m.rule_match,
    });
    if (!ok) return;
    const res = await call('unpin', 'DELETE', '/pins', { members: [{ db_name: m.db_name, object: m.object }] });
    if (res) toast(t(res.kept_by_rule ? 'assurance.groups.pin.unpinnedKept' : 'assurance.groups.pin.unpinnedRemoved', { o: obj }), 'success');
  };

  // Removing a member of a static group is undone only by adding it again: ask first.
  const removeMember = async (m: Member) => {
    const ok = await confirm({ title: t('assurance.groups.removeTitle'), body: t('assurance.groups.removeBody', { o: objName(m) }), confirmLabel: t('assurance.groups.remove') });
    if (!ok) return;
    await call('rm', 'DELETE', '/members', { members: [{ db_name: m.db_name, object: m.object }] }, t('assurance.groups.removed'));
  };

  const restoreFP = async () => {
    const res = await call('fpr', 'DELETE', '/false-positives', { members: refsOf(fpPicked) });
    if (res) {
      toast(t('assurance.groups.fp.restored', { n: res.count ?? 0 }), 'success');
      setFpPicked(new Set());
    }
  };

  const openAdd = () => { setSeg('members'); setAddText(''); setAddOpen(true); };
  // Escape closes only the topmost dialog: the group dialog ignores it while one of its own dialogs is open.
  const closeMain = () => { if (!fpOpen && !addOpen) onClose(); };

  // Same rule as the group list: a source or "new" badge that every listed member shares moves to the column header.
  const commonSource = shared(members.filter((m) => !m.pinned), (m) => m.source);
  const allNew = shared(members, (m) => m.is_new) === true;
  // Without pinned rows a shared source says nothing per row: the column goes and the source is listed once in the dialog facts.
  const sourceInMeta = !!commonSource && !members.some((m) => m.pinned);
  const memberColsAll: Column<Member>[] = [
    { key: 'obj', header: t('assurance.groups.colObject'), render: (m) => <span className="inline-block min-w-[14rem] font-mono text-xs break-words"><BreakableName text={objName(m)} /></span> },
    { key: 'level', header: t('assurance.groups.colLevel'), render: (m) => (m.level ? <StatusBadge tone={levelTone(m.level)} label={t(`assurance.severity.${m.level}`)} /> : <span className="text-muted">—</span>) },
    { key: 'labels', header: t('assurance.groups.colLabels'), render: (m) => <span className="text-xs">{m.labels.join(', ') || '—'}</span> },
    {
      key: 'source',
      header: commonSource ? `${t('assurance.groups.colSource')}: ${t(`assurance.groups.source.${commonSource}`)}` : t('assurance.groups.colSource'),
      render: (m) =>
        m.pinned ? (
          <span className="inline-flex flex-wrap items-center gap-1">
            <StatusBadge tone="info" icon={Pin} label={t('assurance.groups.pin.badge')} title={t('assurance.groups.pin.badgeTitle', { by: m.added_by, at: fmtTime(m.added_at) })} testId="group-pinned-badge" />
            <StatusBadge tone={m.rule_match ? 'ok' : 'warn'} label={t(m.rule_match ? 'assurance.groups.pin.matches' : 'assurance.groups.pin.noMatch')} />
          </span>
        ) : commonSource ? null : (
          <StatusBadge tone="neutral" label={t(`assurance.groups.source.${m.source}`)} />
        ),
    },
    {
      key: 'added',
      header: allNew ? `${t('assurance.groups.colAdded')}: ${t('assurance.groups.newBadge')}` : t('assurance.groups.colAdded'),
      render: (m) => (
        <span className="flex items-center gap-1.5 text-xs whitespace-nowrap">
          {m.is_new && !allNew && <StatusBadge tone="warn" label={t('assurance.groups.newBadge')} />}
          {fmtTime(m.added_at)}
        </span>
      ),
    },
  ];
  const memberCols = sourceInMeta ? memberColsAll.filter((c) => c.key !== 'source') : memberColsAll;
  const fpCols: Column<FalsePositive>[] = [
    { key: 'obj', header: t('assurance.groups.colObject'), render: (m) => <span className="font-mono text-xs">{objName(m)}</span> },
    { key: 'reason', header: t('assurance.groups.fp.colReason'), render: (m) => <span className="text-xs break-words">{m.reason || '—'}</span> },
    { key: 'by', header: t('assurance.groups.colActor'), render: (m) => <span className="text-xs">{m.excluded_by || '—'}</span> },
    { key: 'at', header: t('assurance.groups.colAt'), render: (m) => <span className="text-xs whitespace-nowrap">{fmtTime(m.excluded_at)}</span> },
    { key: 'src', header: t('assurance.groups.colSource'), render: (m) => (m.prev_source ? <StatusBadge tone="neutral" label={t(`assurance.groups.source.${m.prev_source}`)} /> : <span className="text-muted">—</span>) },
  ];
  const fpItems = fps.data?.items || [];
  const dynamic = group?.kind === 'dynamic';

  return (
    <>
      <Modal open={!!group} onClose={closeMain} wide title={group ? name(group) : ''} footer={<Btn onClick={onClose}>{t('assurance.common.close')}</Btn>}>
        {group && (
          <div className="space-y-3" data-testid="group-dialog">
            <MetaList
              testId="group-meta"
              items={[
                { label: t('assurance.groups.colKind'), value: <KindBadges g={group} /> },
                { label: t('assurance.groups.colMembers'), value: <span className="tabular-nums">{fmtNum(group.members)}</span> },
                { label: t('assurance.groups.colNew'), value: group.new_members ? <StatusBadge tone="warn" label={fmtNum(group.new_members)} /> : '—' },
                { label: t('assurance.groups.colSource'), value: commonSource ? t(`assurance.groups.source.${commonSource}`) : '', hidden: !sourceInMeta },
                { label: t('assurance.groups.pin.onlyPinned'), value: group.pinned ? <span className="tabular-nums">{fmtNum(group.pinned)}</span> : '—', hidden: !dynamic },
                { label: t('assurance.groups.colUsedBy'), value: <ChipList items={group.used_by} empty={t('assurance.groups.notUsed')} /> },
              ]}
            />
            {(dynamic || group.notes) && (
              <MetaList
                layout="grid"
                items={[
                  { label: t('assurance.groups.ruleTitle'), value: <ChipList items={ruleParts(group.rule)} />, hidden: !dynamic },
                  { label: t('assurance.groups.fNotes'), value: group.notes, hidden: !group.notes },
                ]}
              />
            )}
            <Toolbar
              testId="group-dialog-toolbar"
              segmented={
                <SegmentedFilter
                  label={t('assurance.groups.segment')}
                  value={seg}
                  onChange={(v) => setSeg(v as Segment)}
                  testId="group-segments"
                  options={(['members', 'fp', 'history'] as const).map((k) => ({ id: k, label: t(`assurance.groups.tab.${k}`), testId: `group-seg-${k}` }))}
                />
              }
              actions={
                <>
                  <RowActions
                    testId="group-more"
                    menuLabel={t('assurance.groups.actionsFor', { n: name(group) })}
                    items={[
                      { id: 'review', label: t('assurance.groups.reviewAll', { n: group.new_members }), icon: CheckCheck, onSelect: () => void onReview(group).then((ok) => { if (ok) void detail.reload(); }), hidden: !canReview || group.new_members === 0, disabled: parentBusy === 'review', testId: 'group-review' },
                      { id: 'edit', label: t('assurance.groups.edit'), icon: Pencil, onSelect: () => onEdit(group), hidden: !canEdit || group.builtin },
                      { id: 'delete', label: t('assurance.groups.delete'), icon: Trash2, onSelect: () => void onDelete(group), danger: true, hidden: !canEdit || group.builtin, disabled: parentBusy === 'del' },
                    ]}
                  />
                  {canEdit && (
                    <Btn variant="primary" onClick={openAdd} testId={dynamic ? 'group-pin-open' : 'group-add-open'}>
                      {dynamic ? <Pin className="w-3.5 h-3.5" /> : <Plus className="w-3.5 h-3.5" />} {t(dynamic ? 'assurance.groups.pin.open' : 'assurance.groups.addMembers')}
                    </Btn>
                  )}
                </>
              }
            />
            {seg === 'members' && (
              <div className="space-y-3">
                <Toolbar
                  search={{ value: q, onChange: setQ, placeholder: t('assurance.groups.searchPh'), testId: 'group-member-search' }}
                  filters={
                    <>
                      <Toggle checked={onlyNew} onChange={setOnlyNew} label={<span className="whitespace-nowrap">{t('assurance.groups.onlyNew')}</span>} />
                      {dynamic && <Toggle checked={onlyPinned} onChange={setOnlyPinned} label={<span className="whitespace-nowrap">{t('assurance.groups.pin.onlyPinned')}</span>} />}
                      {canEdit && <InfoHint text={`${t('assurance.groups.fp.hint')}${dynamic ? ` ${t('assurance.groups.pin.listHint')}` : ''}`} guide="using/assurance/groups/" />}
                    </>
                  }
                  meta={t('assurance.groups.shown', { n: fmtNum(members.length), total: fmtNum(detail.data?.total ?? 0) })}
                  actions={
                    canEdit ? (
                      <Btn disabled={picked.size === 0} title={picked.size ? undefined : t('assurance.groups.fp.pickFirst')} onClick={() => setFpOpen(true)} testId="group-fp-mark">
                        <Flag className="w-3.5 h-3.5" /> {picked.size ? t('assurance.groups.fp.mark', { n: picked.size }) : t('assurance.groups.fp.confirm')}
                      </Btn>
                    ) : undefined
                  }
                />
                {detail.loading && !detail.data ? (
                  <SkeletonTable rows={6} cols={5} />
                ) : (
                  <DataTable
                    columns={memberCols}
                    rows={members}
                    rowKey={(m) => refKey(m)}
                    dense
                    testId="group-members"
                    ariaLabel={t('assurance.groups.tab.members')}
                    emptyTitle={t('assurance.groups.noMembers')}
                    selectable={
                      canEdit
                        ? {
                            isSelected: (m) => picked.has(refKey(m)),
                            onToggleRow: (m) => setPicked(togglePick(picked, refKey(m))),
                            allSelected: members.length > 0 && members.every((m) => picked.has(refKey(m))),
                            onToggleAll: () => setPicked(members.length > 0 && members.every((m) => picked.has(refKey(m))) ? new Set() : new Set(members.map(refKey))),
                          }
                        : undefined
                    }
                    rowActions={
                      canEdit
                        ? (m) => (
                            <RowActions
                              testId="group-member"
                              menuLabel={t('assurance.groups.actionsFor', { n: objName(m) })}
                              items={[
                                { id: 'unpin', label: t('assurance.groups.pin.unpin'), icon: PinOff, onSelect: () => void unpin(m), hidden: !m.pinned, testId: 'group-unpin' },
                                { id: 'remove', label: t('assurance.groups.remove'), icon: Trash2, onSelect: () => void removeMember(m), danger: true, hidden: group.kind !== 'static', testId: 'group-remove' },
                              ]}
                            />
                          )
                        : undefined
                    }
                  />
                )}
              </div>
            )}
            {seg === 'fp' && (
              <div className="space-y-3" data-testid="group-fp-list">
                <Toolbar
                  search={{ value: q, onChange: setQ, placeholder: t('assurance.groups.searchPh'), widthClass: 'w-64' }}
                  filters={<InfoHint text={t('assurance.groups.fp.listHint')} guide="using/assurance/groups/" />}
                  meta={t('assurance.groups.shown', { n: fmtNum(fpItems.length), total: fmtNum(fps.data?.total ?? 0) })}
                  actions={
                    canEdit ? (
                      <Btn disabled={fpPicked.size === 0} title={fpPicked.size ? undefined : t('assurance.groups.fp.pickFirst')} loading={busy === 'fpr'} onClick={restoreFP} testId="group-fp-restore">
                        <RotateCcw className="w-3.5 h-3.5" /> {fpPicked.size ? t('assurance.groups.fp.restore', { n: fpPicked.size }) : t('assurance.groups.fp.restoreNone')}
                      </Btn>
                    ) : undefined
                  }
                />
                {fps.loading && !fps.data ? (
                  <SkeletonTable rows={4} cols={5} />
                ) : (
                  <DataTable
                    columns={fpCols}
                    rows={fpItems}
                    rowKey={(m) => refKey(m)}
                    dense
                    ariaLabel={t('assurance.groups.tab.fp')}
                    emptyTitle={t('assurance.groups.fp.empty')}
                    selectable={
                      canEdit
                        ? {
                            isSelected: (m) => fpPicked.has(refKey(m)),
                            onToggleRow: (m) => setFpPicked(togglePick(fpPicked, refKey(m))),
                            allSelected: fpItems.length > 0 && fpItems.every((m) => fpPicked.has(refKey(m))),
                            onToggleAll: () => setFpPicked(fpItems.length > 0 && fpItems.every((m) => fpPicked.has(refKey(m))) ? new Set() : new Set(fpItems.map(refKey))),
                          }
                        : undefined
                    }
                  />
                )}
              </div>
            )}
            {seg === 'history' && id && <HistoryList groupId={id} />}
          </div>
        )}
      </Modal>

      <Modal
        open={addOpen && !!group}
        onClose={() => setAddOpen(false)}
        title={t(dynamic ? 'assurance.groups.pin.title' : 'assurance.groups.addMembers')}
        footer={
          <>
            <Btn onClick={() => { setAddOpen(false); setAddText(''); }}>{t('assurance.common.cancel')}</Btn>
            {dynamic ? (
              <Btn variant="primary" disabled={!addText.trim()} loading={busy === 'pin'} onClick={pinObjects} testId="group-pin-submit">
                <Pin className="w-3.5 h-3.5" /> {t('assurance.groups.pin.submit')}
              </Btn>
            ) : (
              <Btn variant="primary" disabled={!addText.trim()} loading={busy === 'add'} onClick={addStatic} testId="group-add-submit">
                <Plus className="w-3.5 h-3.5" /> {t('assurance.groups.add')}
              </Btn>
            )}
          </>
        }
      >
        <div data-testid={dynamic ? 'group-pin-panel' : 'group-add-panel'}>
          <Field label={t('assurance.groups.objectsField')} hint={t(dynamic ? 'assurance.groups.pin.hint' : 'assurance.groups.addMembersHint')}>
            <Textarea value={addText} onChange={setAddText} rows={5} mono placeholder={MEMBER_EXAMPLE} />
          </Field>
        </div>
      </Modal>

      <Modal
        open={fpOpen}
        onClose={() => { setFpOpen(false); setFpPinnedConflict([]); }}
        title={t('assurance.groups.fp.title', { n: picked.size })}
        footer={
          <>
            <Btn onClick={() => setFpOpen(false)}>{t('assurance.common.cancel')}</Btn>
            <Btn variant="primary" onClick={markFP} loading={busy === 'fp'} disabled={picked.size === 0}>
              <Flag className="w-3.5 h-3.5" /> {fpPinnedList.length > 0 ? t('assurance.groups.pin.fpConfirmUnpin') : t('assurance.groups.fp.confirm')}
            </Btn>
          </>
        }
      >
        <div className="space-y-3" data-testid="group-fp-dialog">
          <p className="text-sm text-foreground">{t('assurance.groups.fp.body')}</p>
          {fpPinnedList.length > 0 && (
            <Notice variant="strip" tone="warn" role="alert" testId="group-fp-pinned-warning">
              <Notice tone="warn">{t('assurance.groups.pin.fpUnpinWarn', { n: fpPinnedList.length })}</Notice>
              <ChipList mono items={fpPinnedList.slice(0, 20).concat(fpPinnedList.length > 20 ? [t('assurance.groups.moreCount', { n: fpPinnedList.length - 20 })] : [])} />
            </Notice>
          )}
          <ul className="max-h-32 overflow-auto rounded-md border border-border bg-surface-2/40 p-2 font-mono text-xs">
            {refsOf(picked).slice(0, 50).map((m) => <li key={refKey(m)}>{objName(m)}</li>)}
            {picked.size > 50 && <li className="text-muted">{t('assurance.groups.moreCount', { n: picked.size - 50 })}</li>}
          </ul>
          <Field label={t('assurance.groups.fp.reason')} hint={t('assurance.groups.fp.reasonHint')}>
            <Textarea value={fpReason} onChange={setFpReason} rows={2} placeholder={t('assurance.groups.fp.reasonPh')} />
          </Field>
        </div>
      </Modal>
      {dialog}
    </>
  );
}

/** Short note of pin and false-positive history rows: why the object stayed or left, or which mark was removed. */
function historyNote(h: HistoryRow): string {
  if (h.action === 'unpinned') return h.details?.result === 'kept_by_rule' ? 'keptByRule' : 'removedFromGroup';
  if (h.action === 'pinned' && h.details?.fp_cleared) return 'fpCleared';
  if (h.action === 'false_positive' && h.details?.unpinned) return 'pinRemoved';
  return '';
}

function actionTone(a: string): BadgeTone {
  return a === 'added' ? 'ok' : a === 'removed' || a === 'deleted' ? 'danger' : 'neutral';
}

function HistoryTable({ rows, loading, showGroup = false }: { rows: HistoryRow[] | null; loading: boolean; showGroup?: boolean }) {
  const { t, locale } = useI18n();
  if (loading && !rows) return <SkeletonTable rows={6} cols={4} />;
  const cols: Column<HistoryRow>[] = [
    { key: 'at', header: t('assurance.groups.colAt'), render: (h) => <span className="text-xs whitespace-nowrap">{fmtTime(h.at)}</span> },
    ...(showGroup
      ? [{ key: 'group', header: t('assurance.groups.colName'), render: (h: HistoryRow) => <span className="text-xs">{h.groups && h.groups > 1 ? t('assurance.groups.nGroups', { n: fmtNum(h.groups) }) : groupNameForLocale(h.group_name, h.group_name_en, locale)}</span> }]
      : []),
    { key: 'action', header: t('assurance.groups.colAction'), render: (h) => <StatusBadge tone={actionTone(h.action)} label={t(`assurance.groups.action.${h.action}`)} /> },
    {
      key: 'obj',
      header: t('assurance.groups.colObject'),
      render: (h, ctx) => {
        if (h.objects && h.objects > 1) return <span className="text-xs">{t('assurance.groups.nObjects', { n: fmtNum(h.objects) })}</span>;
        if (h.object) {
          const note = historyNote(h);
          return (
            <span className="block text-xs">
              <span className="font-mono">{dbObject(h.db_name, h.object)}</span>
              {ctx.group === 'summary' ? null : note && <span className="block text-muted">{t(`assurance.groups.pin.note.${note}`)}</span>}
            </span>
          );
        }
        if (h.action === 'populated') return <span className="text-xs">{t('assurance.groups.populatedDetail', { n: String(h.details?.members ?? 0) })}</span>;
        return <span className="text-muted">—</span>;
      },
    },
    { key: 'actor', header: t('assurance.groups.colActor'), render: (h) => <span className="text-xs">{h.actor === 'system' ? t('assurance.groups.system') : h.actor}</span> },
  ];
  return (
    <DataTable
      columns={cols}
      rows={rows || []}
      rowKey={(h) => h.id}
      dense
      stickyHeader
      testId="group-history-rows"
      ariaLabel={t('assurance.groups.historyTitle')}
      emptyTitle={t('assurance.groups.noHistory')}
      // One catalog change fans out to every group the object belongs to, and a recompute adds or removes many objects at once: runs of
      // the same event by the same actor in the same minute collapse into one row (all groups: per object; one group: per group).
      groupBy={{
        key: (h) => (showGroup ? `${h.action}|${h.db_name}|${h.object}|${h.actor}|${h.at.slice(0, 16)}` : `${h.group_id}|${h.action}|${h.actor}|${h.at.slice(0, 16)}`),
        summary: (run) => ({ ...run[0], groups: new Set(run.map((h) => h.group_id)).size, objects: new Set(run.map((h) => `${h.db_name}.${h.object}`)).size }),
      }}
    />
  );
}

// Runs of the same event collapse into one row, so a page holds more raw records than it shows rows.
const HISTORY_PAGE = 100;
const HISTORY_ACTIONS = ['created', 'populated', 'updated', 'deleted', 'added', 'removed', 'reviewed', 'false_positive', 'fp_restored', 'pinned', 'unpinned'];
// The widest preset is one year; older records are reached with a custom range (the server also caps an open-ended request at one year).
const HISTORY_RANGES: Record<string, number> = { '24h': 24, '7d': 24 * 7, '30d': 24 * 30, '90d': 24 * 90, '1y': 24 * 365 };

const isoOrEmpty = (v: string) => {
  if (!v) return '';
  const d = new Date(v);
  return Number.isNaN(d.getTime()) ? '' : d.toISOString();
};

/**
 * Group history: time range (preset or from/to), event type and search, paged on the server (25 per page). With groupId only that group.
 * fill: takes the remaining height (History tab); inside the group dialog it flows normally.
 */
function HistoryList({ groupId, showGroup = false, fill = false, title, info }: { groupId?: number; showGroup?: boolean; fill?: boolean; title?: React.ReactNode; info?: React.ReactNode }) {
  const { t } = useI18n();
  const [range, setRange] = useState('30d');
  const [from, setFrom] = useState('');
  const [to, setTo] = useState('');
  const [action, setAction] = useState('');
  const [q, setQ] = useState('');
  const [page, setPage] = useState(0);
  const dq = useDebounced(q);
  // The start of a preset range is computed once per filter change, so paging does not slide with the clock.
  const since = useMemo(() => (HISTORY_RANGES[range] ? new Date(Date.now() - HISTORY_RANGES[range] * 3600e3).toISOString() : ''), [range]);
  const params = range === 'custom' ? { from: isoOrEmpty(from), to: isoOrEmpty(to) } : { from: since };
  const base = groupId ? `/api/v1/assurance/groups/${groupId}/history` : '/api/v1/assurance/groups/history';
  const { data, loading, error, reload } = useApi<{ history: HistoryRow[]; total?: number }>(`${base}${qs({ ...params, action, q: dq, limit: HISTORY_PAGE, offset: page * HISTORY_PAGE })}`);
  const rows = data?.history || null;
  // A server that sends no total: a full page means there may be a next one.
  const total = data?.total ?? page * HISTORY_PAGE + (rows?.length || 0) + ((rows?.length || 0) === HISTORY_PAGE ? 1 : 0);
  const reset = <T,>(set: (v: T) => void) => (v: T) => {
    set(v);
    setPage(0);
  };
  const filters = (
    <Toolbar
      testId="group-history-filters"
      search={{ value: q, onChange: reset(setQ), placeholder: t('assurance.groups.historySearchPh'), widthClass: 'w-52' }}
      filters={
        <>
          <select value={range} onChange={(e) => reset(setRange)(e.target.value)} aria-label={t('assurance.groups.fRange')} className={SELECT_CLS} data-testid="group-history-range">
            {[...Object.keys(HISTORY_RANGES), 'custom'].map((r) => <option key={r} value={r}>{t(`assurance.groups.range.${r}`)}</option>)}
          </select>
          {range === 'custom' && (
            <>
              <TextInput type="datetime-local" value={from} onChange={(e) => reset(setFrom)(e.target.value)} aria-label={t('assurance.common.from')} className="!w-48" />
              <TextInput type="datetime-local" value={to} onChange={(e) => reset(setTo)(e.target.value)} aria-label={t('assurance.common.to')} className="!w-48" />
            </>
          )}
          <select value={action} onChange={(e) => reset(setAction)(e.target.value)} aria-label={t('assurance.groups.colAction')} className={SELECT_CLS} data-testid="group-history-action">
            <option value="">{t('assurance.groups.allEvents')}</option>
            {HISTORY_ACTIONS.map((a) => <option key={a} value={a}>{t(`assurance.groups.action.${a}`)}</option>)}
          </select>
        </>
      }
    />
  );
  const body = error && !data ? <ErrorBox error={error} onRetry={reload} /> : <HistoryTable rows={rows} loading={loading} showGroup={showGroup} />;
  const pager = data ? <Pager page={page} size={HISTORY_PAGE} total={total} onPage={setPage} testId="group-history-pager" /> : null;
  if (fill) {
    return (
      <FitPanel title={title} info={info} toolbar={filters} footer={pager} bodyClassName="p-0" testId="group-history-table">
        {body}
      </FitPanel>
    );
  }
  return (
    <div className="space-y-3" data-testid="group-history">
      {filters}
      {body}
      {pager}
    </div>
  );
}

/** Groups > History: the history of every group (paged, time-ranged). */
export function AllHistory() {
  const { t } = useI18n();
  return <HistoryList showGroup fill title={t('assurance.groups.historyTitle')} info={t('assurance.groups.historyHint')} />;
}

export const GroupsIcon = Layers;
