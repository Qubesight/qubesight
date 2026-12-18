// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useEffect, useMemo, useRef, useState } from 'react';
import { Download, Pencil, Plus, RefreshCw, Trash2, Upload, Users, X } from 'lucide-react';
import { useSearchParams } from 'next/navigation';
import { fetchWithRetry } from '@/lib/api';
import { PARAMETER_DEFINITIONS } from '@/components/guardium/criteriaMetadata';
import { downloadGroupMembers, parseGroupMembersFile } from '@/lib/group-member-transfer';
import { useI18n } from '@/i18n';
import { useConfigAccess } from '@/components/shell/useConfigAccess';
import AdminOnlyNote from '@/components/ui/AdminOnlyNote';
import { SkeletonTable } from '@/components/ui/Skeleton';
import { useToast } from '@/components/ui/Toast';
import { useConfirm } from '@/components/ui/ConfirmModal';
import InfoHint from '@/components/ui/InfoHint';
import DataTable, { type Column } from '@/components/ui/DataTable';
import Notice from '@/components/ui/Notice';
import RowActions from '@/components/ui/RowActions';
import StatusBadge from '@/components/ui/StatusBadge';
import Toolbar from '@/components/ui/Toolbar';
import { Btn, Field, Modal, TextInput, fmtNum } from '@/components/assurance/shared';
import { FitPanel, Pager } from '@/components/assurance/fit';

const PAGE_SIZE = 20;
const MAX_MEMBERS = 10000;
const MAX_MEMBER_BYTES = 2048;
const MAX_FILE_BYTES = 5 * 1024 * 1024;

const POLICY_GROUP_TYPES = PARAMETER_DEFINITIONS
  .map(parameter => parameter.groupTypeName?.trim())
  .filter((type): type is string => Boolean(type));

/** Guardium group types that no policy parameter names but an appliance export can carry. */
const OTHER_GUARDIUM_GROUP_TYPES = [
  'GLOBAL ID', 'MANAGED UNITS', 'CLIENT OS', 'SERVER OS', 'SERVER TYPE',
  'APPLICATION USER', 'DB ERROR CODES', 'FAM COMMANDS',
];

type Group = {
  group_id: number;
  description: string;
  type: string;
  application: string;
  member_count: number;
  sync_status: string;
};
type Member = { group_id: number; member: string };
type GroupResponse = {
  items: Group[];
  types: string[];
  total_count: number;
  all_count: number;
  has_integration: boolean;
  import_available: boolean;
};

const SELECT_CLS = 'h-8 max-w-[200px] cursor-pointer rounded-md border border-border-strong bg-background px-2 text-sm text-foreground focus:border-primary focus:outline-none';
const FILE_ACCEPT = '.json,.xml,application/json,application/xml,text/xml';

/**
 * User, server, object and other groups (Guardium-compatible group store kept in QubeSight). Rendered on Groups > "User and server groups"
 * and on Guardium > Groups; the server lets only administrators change groups, so other roles see and export them.
 */
export default function GroupsView() {
  const { t, locale } = useI18n();
  const { canConfigure } = useConfigAccess();
  // A link from the policy editor (?search=) fills the first search.
  const initialSearch = useSearchParams().get('search') || '';
  const [groups, setGroups] = useState<Group[]>([]);
  const [types, setTypes] = useState<string[]>([]);
  const [totalCount, setTotalCount] = useState(0);
  const [allCount, setAllCount] = useState(0);
  const [hasIntegration, setHasIntegration] = useState(false);
  const [importAvailable, setImportAvailable] = useState(false);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');
  const toast = useToast();
  const notifyError = (message: string) => { if (message) toast(message, 'error'); };
  const notifyOk = (message: string) => { if (message) toast(message, 'success'); };
  const [ask, confirmEl] = useConfirm();
  const [page, setPage] = useState(1);
  const [searchInput, setSearchInput] = useState(initialSearch);
  const [search, setSearch] = useState(initialSearch);
  const [selectedType, setSelectedType] = useState('ALL');
  const [importing, setImporting] = useState(false);
  const [importProgress, setImportProgress] = useState('');
  const [editor, setEditor] = useState<Group | 'new' | null>(null);
  const [groupName, setGroupName] = useState('');
  const [groupType, setGroupType] = useState('USERS');
  const [application, setApplication] = useState('Public');
  const [saving, setSaving] = useState(false);
  const [draftMembers, setDraftMembers] = useState<string[]>([]);
  const [draftMemberInput, setDraftMemberInput] = useState('');
  const [importingMembers, setImportingMembers] = useState(false);
  const editorFormRef = useRef<HTMLFormElement>(null);
  const editorFileRef = useRef<HTMLInputElement>(null);
  const memberFileRef = useRef<HTMLInputElement>(null);
  const [activeGroup, setActiveGroup] = useState<Group | null>(null);
  const [members, setMembers] = useState<Member[]>([]);
  const [membersLoading, setMembersLoading] = useState(false);
  const [memberInput, setMemberInput] = useState('');
  const [memberSearch, setMemberSearch] = useState('');
  const [memberSaving, setMemberSaving] = useState(false);

  // Only the latest request updates the screen: a slow older answer (e.g. the reload after a save) must not overwrite a newer search.
  const requestSeq = useRef(0);
  const fetchGroups = async (targetPage = page, targetSearch = search, targetType = selectedType) => {
    const seq = ++requestSeq.current;
    setLoading(true);
    const params = new URLSearchParams({ page: String(targetPage), page_size: String(PAGE_SIZE), search: targetSearch, type: targetType === 'ALL' ? '' : targetType });
    const result = await fetchWithRetry<GroupResponse>(`/api/v1/guardium/groups?${params}`, { bypassCache: true, useCache: false });
    if (seq !== requestSeq.current) return;
    if (result.ok && result.data) {
      setGroups(result.data.items || []);
      setTypes(result.data.types || []);
      setTotalCount(result.data.total_count || 0);
      setAllCount(result.data.all_count || 0);
      setHasIntegration(Boolean(result.data.has_integration));
      setImportAvailable(Boolean(result.data.import_available));
      setError('');
    } else {
      setError(result.error || t('groups.errors.load'));
    }
    setLoading(false);
  };
  // The effect reads the latest fetchGroups through a ref, so it runs only when the page or the filters change.
  const fetchRef = useRef(fetchGroups);
  fetchRef.current = fetchGroups;
  useEffect(() => { void fetchRef.current(page, search, selectedType); }, [page, search, selectedType]);

  const openEditor = (group: Group | 'new') => {
    setEditor(group);
    setGroupName(group === 'new' ? '' : group.description);
    setGroupType(group === 'new' ? 'USERS' : group.type);
    setApplication(group === 'new' ? 'Public' : group.application || 'Public');
    setDraftMembers([]);
    setDraftMemberInput('');
  };

  const addDraftMember = () => {
    const member = draftMemberInput.trim();
    if (!member) return;
    if (new TextEncoder().encode(member).length > MAX_MEMBER_BYTES) { notifyError(t('groups.notice.memberTooLong')); return; }
    if (draftMembers.length >= MAX_MEMBERS) { notifyError(t('groups.notice.memberLimit')); return; }
    setDraftMembers(previous => previous.some(value => value.toLowerCase() === member.toLowerCase()) ? previous : [...previous, member]);
    setDraftMemberInput('');
  };

  const importMembersFile = async (file: File, destination: 'draft' | 'existing') => {
    if (file.size > MAX_FILE_BYTES) { notifyError(t('groups.notice.fileTooLarge')); return; }
    setImportingMembers(true);
    try {
      const imported = parseGroupMembersFile(await file.text(), file.name);
      if (destination === 'draft') {
        const merged: string[] = [];
        const seen = new Set<string>();
        for (const member of [...draftMembers, ...imported.members]) {
          const key = member.toLowerCase();
          if (!seen.has(key)) {
            seen.add(key);
            merged.push(member);
          }
        }
        if (merged.length > MAX_MEMBERS) throw new Error(t('groups.notice.memberLimit'));
        setDraftMembers(merged);
        if (!groupName.trim() && imported.name) setGroupName(imported.name);
        if (imported.type) setGroupType(imported.type);
        if (imported.application) setApplication(imported.application);
        notifyOk(t('groups.notice.importedToForm', { n: imported.members.length }));
      } else if (activeGroup) {
        const result = await fetchWithRetry<{ added: number; skipped: number }>('/api/v1/guardium/groups/members/import', {
          method: 'POST', headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ group_id: activeGroup.group_id, members: imported.members }),
        });
        if (!result.ok) throw new Error(result.error || t('groups.errors.importMembers'));
        notifyOk(t('groups.notice.membersImported', { added: result.data?.added ?? 0, skipped: result.data?.skipped ?? 0 }));
        await loadMembers(activeGroup);
        await fetchGroups();
      }
    } catch (e) {
      notifyError(e instanceof Error ? e.message : t('groups.errors.importFile'));
    } finally { setImportingMembers(false); }
  };

  const exportMembers = (format: 'json' | 'xml', fromDraft: boolean) => {
    try {
      downloadGroupMembers({
        name: fromDraft ? groupName : activeGroup?.description,
        type: fromDraft ? groupType : activeGroup?.type,
        application: fromDraft ? application : activeGroup?.application,
        members: fromDraft ? draftMembers : members.map(member => member.member),
      }, format);
    } catch (e) { notifyError(e instanceof Error ? e.message : t('groups.errors.export')); }
  };

  const saveGroup = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!editor || !groupName.trim() || !groupType.trim()) return;
    setSaving(true);
    const isNew = editor === 'new';
    const result = await fetchWithRetry('/api/v1/guardium/groups', {
      method: isNew ? 'POST' : 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ group_id: isNew ? undefined : editor.group_id, description: groupName.trim(), type: groupType.trim(), application: application.trim() || 'Public', members: isNew ? draftMembers : undefined }),
    });
    setSaving(false);
    if (!result.ok) { notifyError(result.error || t('groups.errors.save')); return; }
    setEditor(null);
    notifyOk(isNew ? t('groups.notice.groupCreated') : t('groups.notice.groupUpdated'));
    if (page !== 1) setPage(1); else await fetchGroups();
  };

  const deleteGroup = async (group: Group) => {
    if (!(await ask({ title: t('groups.confirm.deleteGroupTitle'), body: t('groups.confirm.deleteGroup', { name: group.description }), confirmLabel: t('groups.table.delete') }))) return;
    const result = await fetchWithRetry(`/api/v1/guardium/groups?group_id=${group.group_id}`, { method: 'DELETE' });
    if (!result.ok) { notifyError(result.error || t('groups.errors.delete')); return; }
    notifyOk(t('groups.notice.groupDeleted'));
    if (page > 1 && groups.length === 1) setPage(page - 1); else await fetchGroups();
  };

  // First import: start the copy, then poll its state every 2 s for up to about 15 minutes.
  const importOnce = async () => {
    setImporting(true); setImportProgress(t('groups.notice.importStarting'));
    const start = await fetchWithRetry<{ status: string; message?: string }>('/api/v1/guardium/groups/sync', { method: 'POST' });
    if (!start.ok) { notifyError(start.error || t('groups.errors.importStart')); setImporting(false); return; }
    try {
      for (let i = 0; i < 450; i++) {
        const state = await fetchWithRetry<{ running: boolean; phase: string; message: string; message_en?: string; error?: string }>('/api/v1/guardium/groups/sync', { bypassCache: true, useCache: false });
        if (!state.ok || !state.data) throw new Error(state.error || t('groups.errors.importStatus'));
        // The server sends the progress text in Turkish (message) and English (message_en).
        const msg = (locale === 'en' ? state.data.message_en : '') || state.data.message;
        setImportProgress(msg || t('groups.notice.importing'));
        if (!state.data.running) {
          if (state.data.phase === 'error') throw new Error(state.data.error || msg);
          notifyOk(msg || t('groups.notice.importDone'));
          await fetchGroups(1, '', 'ALL');
          break;
        }
        await new Promise(resolve => setTimeout(resolve, 2000));
      }
    } catch (e) { notifyError(e instanceof Error ? e.message : t('groups.errors.import')); }
    setImporting(false); setImportProgress('');
  };

  const loadMembers = async (group: Group) => {
    setActiveGroup(group); setMembers([]); setMemberSearch(''); setMemberInput(''); setMembersLoading(true);
    const result = await fetchWithRetry<{ members: Member[] }>(`/api/v1/guardium/groups/members?group_id=${group.group_id}`, { bypassCache: true, useCache: false });
    if (result.ok && result.data) setMembers(result.data.members || []);
    else notifyError(result.error || t('groups.errors.membersLoad'));
    setMembersLoading(false);
  };

  const addMember = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!activeGroup || !memberInput.trim()) return;
    setMemberSaving(true);
    // The server answers with message (TR) and message_en; fetchWithRetry hands over the one in the UI language.
    const result = await fetchWithRetry<{ message?: string }>('/api/v1/guardium/groups/members', {
      method: 'POST', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ group_id: activeGroup.group_id, member: memberInput.trim() }),
    });
    setMemberSaving(false);
    if (!result.ok) { notifyError(result.error || t('groups.errors.memberAdd')); return; }
    notifyOk(result.data?.message || '');
    setMemberInput(''); await loadMembers(activeGroup); await fetchGroups();
  };

  const deleteMember = async (member: string) => {
    if (!activeGroup || !(await ask({ title: t('groups.confirm.deleteMemberTitle'), body: t('groups.confirm.deleteMember', { name: member }), confirmLabel: t('groups.table.delete') }))) return;
    setMemberSaving(true);
    const result = await fetchWithRetry<{ message?: string }>('/api/v1/guardium/groups/members', {
      method: 'DELETE', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ group_id: activeGroup.group_id, member }),
    });
    setMemberSaving(false);
    if (!result.ok) { notifyError(result.error || t('groups.errors.memberDelete')); return; }
    notifyOk(result.data?.message || '');
    await loadMembers(activeGroup); await fetchGroups();
  };

  const shownMembers = useMemo(() => members.filter(m => m.member.toLowerCase().includes(memberSearch.toLowerCase())), [members, memberSearch]);
  const availableTypes = useMemo(() => {
    const byName = new Map<string, string>();
    for (const type of [groupType, ...types, ...POLICY_GROUP_TYPES, ...OTHER_GUARDIUM_GROUP_TYPES]) {
      const name = type.trim();
      const key = name.toLocaleLowerCase(locale);
      if (name && !byName.has(key)) byName.set(key, name);
    }
    return Array.from(byName.values()).sort((a, b) => a.localeCompare(b, locale));
  }, [types, groupType, locale]);

  const integrationHint = hasIntegration ? (importAvailable ? t('groups.integration.importHint') : t('groups.integration.managedHint')) : t('groups.integration.notConnectedHint');
  const cols: Column<Group>[] = [
    { key: 'group', header: t('groups.table.group'), render: (g) => <span className="font-medium text-foreground [overflow-wrap:anywhere]">{g.description}</span> },
    { key: 'id', header: t('groups.table.id'), className: 'w-20 tabular-nums', render: (g) => <span className="font-mono text-xs">{g.group_id}</span> },
    { key: 'app', header: t('groups.table.application'), render: (g) => <span className="text-xs">{g.application || '—'}</span> },
    { key: 'type', header: t('groups.table.type'), render: (g) => <span className="text-xs">{g.type}</span> },
    { key: 'members', header: t('groups.table.members'), className: 'text-right tabular-nums', headerClassName: 'text-right', render: (g) => fmtNum(g.member_count) },
    {
      key: 'source',
      header: t('groups.table.source'),
      render: (g) => (g.sync_status === 'guardium' ? <StatusBadge tone="info" label={t('groups.table.sourceGuardium')} /> : <StatusBadge tone="neutral" label={t('groups.table.sourceQubeSight')} />),
    },
  ];

  // Inside a padded page (Groups page) the view adds no padding of its own; inside the Guardium hub it pads itself.
  return <div className="w-full min-w-0 space-y-3 p-4 text-foreground sm:p-6 [[data-fit]_&]:p-0 fit:flex fit:min-h-0 fit:flex-1 fit:flex-col fit:space-y-0 fit:gap-3 [&>*]:shrink-0">
    {importing && (
      <Notice tone="info" role="status" testId="groups-import-progress">
        <span className="inline-flex flex-wrap items-center gap-2"><StatusBadge tone="running" label={t('groups.notice.importing')} />{importProgress}</span>
      </Notice>
    )}
    {error && <Notice tone="danger" role="alert" testId="groups-load-error">{error}</Notice>}
    <FitPanel
      className="fit:!shrink"
      bodyClassName="p-0"
      toolbar={
        <form onSubmit={e => { e.preventDefault(); setPage(1); setSearch(searchInput.trim()); }}>
          <Toolbar
            testId="general-groups-toolbar"
            search={{ value: searchInput, onChange: setSearchInput, placeholder: t('groups.search.placeholder'), testId: 'general-groups-search' }}
            filters={
              <>
                <Btn type="submit" variant="ghost" testId="general-groups-search-submit">{t('groups.search.button')}</Btn>
                <select value={selectedType} onChange={e => { setSelectedType(e.target.value); setPage(1); }} aria-label={t('groups.table.type')} className={SELECT_CLS} data-testid="general-groups-type">
                  <option value="ALL">{t('groups.search.allTypes')}</option>
                  {types.map(type => <option key={type} value={type}>{type}</option>)}
                </select>
                <StatusBadge tone={hasIntegration ? 'ok' : 'neutral'} label={t(hasIntegration ? 'groups.integration.connected' : 'groups.integration.notConnected')} title={integrationHint} testId="general-groups-integration" />
                {hasIntegration && importAvailable && <StatusBadge tone="info" dot={false} label={t('groups.integration.importAvailable')} />}
                <InfoHint text={`${t('groups.subtitle')} ${integrationHint}`} guide="using/assurance/groups/" />
              </>
            }
            meta={t('groups.integration.count', { n: fmtNum(allCount) })}
            actions={
              <>
                <Btn onClick={() => void fetchGroups()} disabled={loading} title={t('groups.actions.refreshTitle')} testId="general-groups-refresh"><RefreshCw className="w-3.5 h-3.5" /> {t('groups.actions.refresh')}</Btn>
                {canConfigure && hasIntegration && importAvailable && (
                  <RowActions
                    testId="general-groups-more"
                    menuLabel={t('groups.actions.more')}
                    items={[{ id: 'import-first', label: t('groups.actions.importFirst'), icon: RefreshCw, onSelect: () => void importOnce(), disabled: importing }]}
                  />
                )}
                {canConfigure ? (
                  <Btn variant="primary" onClick={() => openEditor('new')} testId="general-groups-new"><Plus className="w-3.5 h-3.5" /> {t('groups.actions.newGroup')}</Btn>
                ) : <AdminOnlyNote />}
              </>
            }
          />
        </form>
      }
      footer={totalCount > PAGE_SIZE ? <Pager page={page - 1} size={PAGE_SIZE} total={totalCount} onPage={p => setPage(p + 1)} testId="general-groups-pager" /> : undefined}
    >
      {loading && groups.length === 0 ? (
        <SkeletonTable rows={6} cols={5} className="border-0 rounded-none" />
      ) : (
        <DataTable
          columns={cols}
          rows={groups}
          rowKey={g => g.group_id}
          onRowClick={g => void loadMembers(g)}
          rowLabel={g => g.description}
          rowTestId="general-groups-row"
          testId="general-groups-table"
          ariaLabel={t('groups.table.group')}
          stickyHeader
          emptyTitle={allCount === 0 ? t('groups.table.emptyAll') : t('groups.table.emptyFiltered')}
          rowActions={g => (
            <RowActions
              testId="general-groups-row"
              menuLabel={t('groups.table.actionsFor', { name: g.description })}
              items={[
                { id: 'members', label: t('groups.table.membersButton'), icon: Users, onSelect: () => void loadMembers(g) },
                { id: 'edit', label: t('groups.table.edit'), icon: Pencil, onSelect: () => openEditor(g), hidden: !canConfigure },
                { id: 'delete', label: t('groups.table.delete'), icon: Trash2, onSelect: () => void deleteGroup(g), danger: true, hidden: !canConfigure },
              ]}
            />
          )}
        />
      )}
    </FitPanel>

    <Modal
      open={!!editor && canConfigure}
      onClose={() => setEditor(null)}
      wide={editor === 'new'}
      title={editor === 'new' ? t('groups.editor.newTitle') : t('groups.editor.editTitle')}
      footer={
        <>
          <Btn onClick={() => setEditor(null)}>{t('groups.editor.cancel')}</Btn>
          <Btn variant="primary" loading={saving} disabled={importingMembers} onClick={() => editorFormRef.current?.requestSubmit()} testId="general-groups-save">{t('groups.editor.save')}</Btn>
        </>
      }
    >
      <form ref={editorFormRef} onSubmit={saveGroup} className="space-y-3" data-testid="general-groups-editor">
        <Field label={t('groups.editor.name')} required><TextInput required maxLength={255} value={groupName} onChange={e => setGroupName(e.target.value)} /></Field>
        <div className="grid gap-3 sm:grid-cols-2">
          <Field label={t('groups.editor.type')} required>
            <select required value={groupType} onChange={e => setGroupType(e.target.value)} className={`${SELECT_CLS} w-full max-w-none`}>{availableTypes.map(type => <option key={type} value={type}>{type}</option>)}</select>
          </Field>
          <Field label={t('groups.editor.application')}><TextInput maxLength={128} value={application} onChange={e => setApplication(e.target.value)} /></Field>
        </div>
        {editor === 'new' && (
          <section className="space-y-2 border-t border-border pt-3">
            <div className="flex items-center gap-2">
              <h3 className="text-sm font-medium">{t('groups.editor.members')}</h3>
              <span className="text-xs tabular-nums text-muted">{fmtNum(draftMembers.length)}</span>
              <InfoHint text={t('groups.editor.formatHint')} side="top" testId="groups-import-hint" />
              <input ref={editorFileRef} type="file" accept={FILE_ACCEPT} className="hidden" onChange={e => { const file = e.target.files?.[0]; e.target.value = ''; if (file) void importMembersFile(file, 'draft'); }} />
              <span className="ml-auto">
                <RowActions
                  testId="general-groups-draft-transfer"
                  menuLabel={t('groups.editor.transfer')}
                  items={[
                    { id: 'import', label: t('groups.editor.importFile'), icon: Upload, onSelect: () => editorFileRef.current?.click(), disabled: importingMembers },
                    { id: 'export-json', label: t('groups.members.exportJson'), icon: Download, onSelect: () => exportMembers('json', true), disabled: draftMembers.length === 0 },
                    { id: 'export-xml', label: t('groups.members.exportXml'), icon: Download, onSelect: () => exportMembers('xml', true), disabled: draftMembers.length === 0 },
                  ]}
                />
              </span>
            </div>
            <div className="flex gap-2">
              <TextInput value={draftMemberInput} onChange={e => setDraftMemberInput(e.target.value)} onKeyDown={e => { if (e.key === 'Enter') { e.preventDefault(); addDraftMember(); } }} placeholder={t('groups.editor.memberPlaceholder')} aria-label={t('groups.editor.memberPlaceholder')} />
              <Btn onClick={addDraftMember} disabled={!draftMemberInput.trim()}><Plus className="w-3.5 h-3.5" /> {t('groups.editor.addMember')}</Btn>
            </div>
            {draftMembers.length === 0 ? (
              <p className="py-2 text-xs text-muted">{t('groups.editor.draftEmpty')}</p>
            ) : (
              <ul className="flex max-h-44 flex-wrap gap-1.5 overflow-y-auto custom-scrollbar">
                {draftMembers.map(member => (
                  <li key={member} className="inline-flex max-w-full items-center gap-1 rounded border border-border bg-surface-2 py-0.5 pl-2 pr-0.5 text-xs">
                    <span className="break-all">{member}</span>
                    <button type="button" onClick={() => setDraftMembers(previous => previous.filter(value => value !== member))} aria-label={t('groups.editor.removeMemberTitle')} title={t('groups.editor.removeMemberTitle')} className="cursor-pointer rounded p-0.5 text-muted hover:bg-surface hover:text-danger"><X className="h-3 w-3" /></button>
                  </li>
                ))}
              </ul>
            )}
          </section>
        )}
      </form>
    </Modal>

    <Modal open={!!activeGroup} onClose={() => setActiveGroup(null)} title={activeGroup?.description ?? ''} footer={<Btn onClick={() => setActiveGroup(null)}>{t('groups.editor.close')}</Btn>}>
      <div className="space-y-3" data-testid="general-groups-members">
        {canConfigure && (
          <form onSubmit={addMember} className="flex gap-2">
            <TextInput value={memberInput} onChange={e => setMemberInput(e.target.value)} placeholder={t('groups.members.newPlaceholder')} aria-label={t('groups.members.newPlaceholder')} />
            <Btn type="submit" variant="primary" disabled={memberSaving || !memberInput.trim()}><Plus className="w-3.5 h-3.5" /> {t('groups.members.add')}</Btn>
          </form>
        )}
        <input ref={memberFileRef} type="file" accept={FILE_ACCEPT} className="hidden" onChange={e => { const file = e.target.files?.[0]; e.target.value = ''; if (file) void importMembersFile(file, 'existing'); }} />
        <Toolbar
          search={{ value: memberSearch, onChange: setMemberSearch, placeholder: t('groups.members.searchPlaceholder'), widthClass: 'w-48' }}
          filters={canConfigure ? <InfoHint text={t('groups.members.formatHint')} side="top" testId="groups-members-import-hint" /> : undefined}
          meta={t('groups.members.count', { n: fmtNum(members.length) })}
          actions={
            <RowActions
              testId="general-groups-member-transfer"
              menuLabel={t('groups.editor.transfer')}
              items={[
                { id: 'import', label: t('groups.members.importFile'), icon: Upload, onSelect: () => memberFileRef.current?.click(), hidden: !canConfigure, disabled: importingMembers || memberSaving },
                { id: 'export-json', label: t('groups.members.exportJson'), icon: Download, onSelect: () => exportMembers('json', false), hidden: members.length === 0 },
                { id: 'export-xml', label: t('groups.members.exportXml'), icon: Download, onSelect: () => exportMembers('xml', false), hidden: members.length === 0 },
              ]}
            />
          }
        />
        {membersLoading ? (
          <SkeletonTable rows={4} cols={1} />
        ) : (
          <div className="max-h-[50vh] overflow-y-auto custom-scrollbar">
            <DataTable
              columns={[{ key: 'member', header: t('groups.table.members'), render: (m: Member) => <span className="text-xs break-all">{m.member}</span> }]}
              rows={shownMembers}
              rowKey={m => m.member}
              dense
              ariaLabel={t('groups.table.members')}
              emptyTitle={t('groups.members.empty')}
              rowActions={canConfigure ? m => (
                <RowActions
                  testId="general-groups-member"
                  menuLabel={t('groups.members.actionsFor', { name: m.member })}
                  items={[{ id: 'delete', label: t('groups.members.deleteTitle'), icon: Trash2, onSelect: () => void deleteMember(m.member), danger: true, disabled: memberSaving }]}
                />
              ) : undefined}
            />
          </div>
        )}
      </div>
    </Modal>
    {confirmEl}
  </div>;
}
