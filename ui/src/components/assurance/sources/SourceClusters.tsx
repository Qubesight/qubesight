// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useMemo, useState } from 'react';
import { Pencil, Trash2 } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useToast } from '@/components/ui/Toast';
import InfoHint from '@/components/ui/InfoHint';
import RowActions from '@/components/ui/RowActions';
import { useConfirm } from '../ConfirmModal';
import { Btn, ErrorBox, Field, Modal, Spinner, Table, TextInput, apiCallRaw, useApi } from '../shared';

// Source Health -> Clusters: list, add / edit / delete and suggestions (Confirm / Not a cluster).
// Every reader role can read; only an administrator can write (the server checks it too).

interface SourceCluster {
  id: number;
  name: string;
  note: string;
  members: string[];
  active_asset?: string;
  since?: string;
  previous_asset?: string;
}

interface Suggestion {
  key: string;
  members: string[];
  engine: string;
  name: string;
  reason: { tr: string; en: string };
}

type ApiErr = { status: number; json?: { error?: string; error_en?: string; detail?: string; detail_en?: string } | null };
const errText = (r: ApiErr, locale: string) =>
  (locale === 'en' ? r.json?.error_en || r.json?.detail_en : '') || r.json?.error || r.json?.detail || `HTTP ${r.status}`;

/** Add / edit form, shown inside the same dialog. */
function ClusterForm({
  initial,
  assets,
  owner,
  onCancel,
  onSaved,
}: {
  initial: { id?: number; name: string; note: string; members: string[] };
  assets: string[];
  /** Source that already belongs to another cluster -> that cluster's name. */
  owner: Record<string, string>;
  onCancel: () => void;
  onSaved: () => void;
}) {
  const { t, locale } = useI18n();
  const toast = useToast();
  const [name, setName] = useState(initial.name);
  const [note, setNote] = useState(initial.note);
  const [picked, setPicked] = useState<Set<string>>(new Set(initial.members));
  const [q, setQ] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const list = useMemo(() => {
    const all = Array.from(new Set([...assets, ...initial.members])).sort();
    return all.filter((a) => !q || a.toLocaleLowerCase().includes(q.toLocaleLowerCase()));
  }, [assets, initial.members, q]);
  const toggle = (a: string) =>
    setPicked((cur) => {
      const n = new Set(cur);
      if (n.has(a)) n.delete(a);
      else n.add(a);
      return n;
    });
  const save = async () => {
    setBusy(true);
    setError('');
    const body = { name, note, members: Array.from(picked) };
    const r = initial.id
      ? await apiCallRaw('PUT', `/api/v1/assurance/sources/clusters/${initial.id}`, body)
      : await apiCallRaw('POST', '/api/v1/assurance/sources/clusters', body);
    setBusy(false);
    if (!r.ok) {
      setError(errText(r, locale));
      return;
    }
    toast(t('assurance.sources.clusters.saved', { name }), 'success');
    onSaved();
  };
  return (
    <div className="space-y-3" data-testid="cluster-form">
      {error && (
        <div role="alert" data-testid="cluster-form-error">
          <ErrorBox error={error} />
        </div>
      )}
      <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
        <Field label={t('assurance.sources.clusters.name')}>
          <TextInput value={name} onChange={(e) => setName(e.target.value)} maxLength={100} data-testid="cluster-name" />
        </Field>
        <Field label={t('assurance.sources.clusters.note')}>
          <TextInput value={note} onChange={(e) => setNote(e.target.value)} maxLength={500} />
        </Field>
      </div>
      <div>
        <div className="flex items-center justify-between gap-2 pb-1">
          <span className="inline-flex items-center gap-1 text-xs font-medium text-muted">
            {t('assurance.sources.clusters.members', { n: picked.size })}
            <InfoHint text={t('assurance.sources.clusters.membersHint')} />
          </span>
          <div className="w-44">
            <TextInput value={q} onChange={(e) => setQ(e.target.value)} placeholder={t('assurance.sources.clusters.filterPh')} aria-label={t('assurance.sources.clusters.filterPh')} />
          </div>
        </div>
        <ul className="max-h-48 overflow-auto border-y border-border py-1 text-xs space-y-0.5" data-testid="cluster-member-list">
          {list.map((a) => {
            const other = owner[a];
            return (
              <li key={a}>
                <label className={`flex items-center gap-2 px-1 py-0.5 rounded-md ${other ? 'text-muted' : 'cursor-pointer hover:bg-surface-2'}`}>
                  <input type="checkbox" className="accent-primary" checked={picked.has(a)} disabled={!!other} onChange={() => toggle(a)} data-testid={`cluster-member-${a}`} />
                  <span className="font-mono break-all">{a}</span>
                  {other && <span className="ml-auto whitespace-nowrap">{t('assurance.sources.clusters.inOther', { name: other })}</span>}
                </label>
              </li>
            );
          })}
        </ul>
      </div>
      <div className="flex justify-end gap-2">
        <Btn onClick={onCancel}>{t('assurance.common.cancel')}</Btn>
        <Btn variant="primary" onClick={() => void save()} disabled={!name.trim() || picked.size < 2} loading={busy} testId="cluster-save">
          {t('assurance.common.save')}
        </Btn>
      </div>
    </div>
  );
}

/** Clusters dialog. assets: the Source Health sources that can be picked as members. */
export function ClustersModal({ assets, isAdmin, onClose, onChanged }: { assets: string[]; isAdmin: boolean; onClose: () => void; onChanged: () => void }) {
  const { t, locale } = useI18n();
  const toast = useToast();
  const { confirm, dialog } = useConfirm();
  const { data, loading, error, reload } = useApi<{ clusters: SourceCluster[] }>('/api/v1/assurance/sources/clusters');
  const sug = useApi<{ suggestions: Suggestion[] }>('/api/v1/assurance/sources/clusters/suggestions');
  const [form, setForm] = useState<{ id?: number; name: string; note: string; members: string[] } | null>(null);
  const [busy, setBusy] = useState('');
  const changed = () => {
    void reload();
    void sug.reload();
    onChanged();
  };
  const owner = useMemo(() => {
    const m: Record<string, string> = {};
    (data?.clusters || []).forEach((c) => {
      if (form?.id === c.id) return;
      c.members.forEach((a) => (m[a] = c.name));
    });
    return m;
  }, [data, form]);
  const remove = async (c: SourceCluster) => {
    if (!(await confirm({ title: t('assurance.sources.clusters.deleteTitle', { name: c.name }), body: t('assurance.sources.clusters.deleteBody'), confirmLabel: t('assurance.common.delete') }))) return;
    const r = await apiCallRaw('DELETE', `/api/v1/assurance/sources/clusters/${c.id}`);
    if (!r.ok) {
      toast(errText(r, locale), 'error');
      return;
    }
    toast(t('assurance.sources.clusters.deleted', { name: c.name }), 'success');
    changed();
  };
  const accept = async (s: Suggestion) => {
    setBusy(s.key);
    const r = await apiCallRaw('POST', '/api/v1/assurance/sources/clusters', { name: s.name, members: s.members });
    setBusy('');
    if (!r.ok) {
      toast(errText(r, locale), 'error');
      return;
    }
    toast(t('assurance.sources.clusters.saved', { name: s.name }), 'success');
    changed();
  };
  const dismiss = async (s: Suggestion) => {
    setBusy(s.key);
    const r = await apiCallRaw('POST', '/api/v1/assurance/sources/clusters/suggestions/dismiss', { members: s.members });
    setBusy('');
    if (!r.ok) {
      toast(errText(r, locale), 'error');
      return;
    }
    toast(t('assurance.sources.clusters.dismissed'), 'success');
    void sug.reload();
  };
  const suggestions = sug.data?.suggestions || [];
  return (
    <Modal
      open
      wide
      onClose={onClose}
      title={<span className="inline-flex items-center gap-1">{t('assurance.sources.clusters.title')}<InfoHint text={t('assurance.sources.clusters.hint')} /></span>}
      footer={
        <>
          {isAdmin && !form && (
            <Btn variant="primary" onClick={() => setForm({ name: '', note: '', members: [] })} testId="cluster-add">
              {t('assurance.sources.clusters.add')}
            </Btn>
          )}
          <Btn onClick={onClose}>{t('assurance.common.close')}</Btn>
        </>
      }
    >
      {form ? (
        <ClusterForm
          initial={form}
          assets={assets}
          owner={owner}
          onCancel={() => setForm(null)}
          onSaved={() => {
            setForm(null);
            changed();
          }}
        />
      ) : (
        <>
          {suggestions.length > 0 && (
            <div className="space-y-1 border-b border-border pb-3" data-testid="cluster-suggestions">
              <p className="inline-flex items-center gap-1 text-xs font-medium text-muted">
                {t('assurance.sources.clusters.suggestions')}
                <InfoHint text={t('assurance.sources.clusters.suggestionsHint')} />
              </p>
              {suggestions.map((s) => (
                <div key={s.key} className="flex flex-wrap items-center gap-2 text-sm" data-testid={`cluster-suggestion-${s.key}`}>
                  <b className="font-medium">{s.name}</b>
                  <span className="font-mono text-xs">{s.members.join(', ')}</span>
                  <InfoHint text={locale === 'en' ? s.reason.en : s.reason.tr} />
                  {isAdmin && (
                    <span className="ml-auto flex gap-1">
                      {/* Secondary row button: the dialog's single filled action is "Add cluster" in the footer. */}
                      <Btn size="sm" onClick={() => void accept(s)} loading={busy === s.key} testId="cluster-suggestion-confirm">
                        {t('assurance.sources.clusters.confirm')}
                      </Btn>
                      <Btn size="sm" variant="ghost" onClick={() => void dismiss(s)} disabled={busy === s.key} testId="cluster-suggestion-dismiss">
                        {t('assurance.sources.clusters.notCluster')}
                      </Btn>
                    </span>
                  )}
                </div>
              ))}
            </div>
          )}
          {!isAdmin && <p className="text-xs text-muted">{t('assurance.sources.clusters.readOnly')}</p>}
          {loading && !data ? (
            <Spinner />
          ) : error && !data ? (
            <ErrorBox error={error} onRetry={reload} />
          ) : (
            <Table
              rows={data?.clusters}
              empty={t('assurance.sources.clusters.none')}
              rowKey={(c) => c.id}
              columns={[
                { key: 'name', header: t('assurance.sources.clusters.colName'), render: (c) => <span className="block min-w-0"><b className="font-medium">{c.name}</b>{c.note && <span className="block text-xs text-muted">{c.note}</span>}</span> },
                { key: 'members', header: t('assurance.sources.clusters.colMembers'), render: (c) => <span className="font-mono text-xs break-all">{c.members.join(', ')}</span> },
                { key: 'active', header: t('assurance.sources.clusters.colActive'), render: (c) => <span className="font-mono text-xs">{c.active_asset || '—'}</span> },
                ...(isAdmin
                  ? [
                      {
                        key: 'act',
                        header: '',
                        render: (c: SourceCluster) => (
                          <RowActions
                            testId={`cluster-actions-${c.id}`}
                            menuLabel={c.name}
                            items={[
                              { id: 'edit', label: t('assurance.common.edit'), icon: Pencil, onSelect: () => setForm({ id: c.id, name: c.name, note: c.note, members: c.members }) },
                              { id: 'delete', label: t('assurance.common.delete'), icon: Trash2, danger: true, onSelect: () => void remove(c) },
                            ]}
                          />
                        ),
                      },
                    ]
                  : []),
              ]}
            />
          )}
        </>
      )}
      {dialog}
    </Modal>
  );
}
