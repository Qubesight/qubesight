// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useMemo, useState } from 'react';
import { useSearchParams } from 'next/navigation';
import { Copy, KeyRound, Pencil, Plus, ShieldOff, Trash2, Unlock, X } from 'lucide-react';
import { useI18n } from '@/i18n';
import DataTable, { type Column } from '@/components/ui/DataTable';
import RowActions from '@/components/ui/RowActions';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import StatusBadge, { type BadgeTone } from '@/components/ui/StatusBadge';
import Toolbar from '@/components/ui/Toolbar';
import { copyText } from '@/lib/clipboard';
import { SkeletonTable } from '@/components/ui/Skeleton';
import { useAuth } from '@/lib/auth';
import { useToast } from '@/components/ui/Toast';
import {
  Btn,
  CodeBlock,
  ErrorBox,
  Field,
  Modal,
  Panel,
  Select,
  TextInput,
  apiCallRaw,
  fmtRelative,
  qs,
  useApi,
  useDebounced,
} from '../shared';
import { ROLES, UserView } from './types';
import { authSourceLabel } from './labels';
import { useConfirm } from '../ConfirmModal';
import { Disclosure } from '../Disclosure';
import { FIT_BODY, FIT_PANEL, NoteBadge } from './Compact';
import { fmtNum } from '@/lib/format';

interface Props {
  canWrite: boolean;
  sodEnforced: boolean;
}

const STATUS_TONE: Record<string, BadgeTone> = { active: 'ok', locked: 'warn', disabled: 'neutral' };
const STATUSES = ['active', 'locked', 'disabled'];
// Link-only filters of the Overview tiles, applied to the loaded list: "enabled" = every account that is not disabled (the tile's
// "N active" count includes locked accounts), "dormant" = enabled and last sign-in more than 90 days ago (the "Dormant accounts" tile).
const PRESETS = ['enabled', 'dormant'] as const;
type Preset = (typeof PRESETS)[number];
const DORMANT_MS = 90 * 24 * 3600 * 1000;
function inPreset(u: UserView, p: Preset | ''): boolean {
  if (!p) return true;
  if (u.status === 'disabled') return false;
  if (p === 'enabled') return true;
  const last = u.last_login_at ? Date.parse(u.last_login_at) : NaN;
  return Number.isFinite(last) && Date.now() - last > DORMANT_MS;
}

const emptyForm = { username: '', display_name: '', email: '', person_ref: '', role: 'analyst', permissions: '', password: '' };

function splitList(s: string): string[] {
  return s.split(',').map((x) => x.trim()).filter(Boolean);
}

export default function UsersTab({ canWrite, sodEnforced }: Props) {
  const { t, locale } = useI18n();
  const { user: me } = useAuth();
  const toast = useToast();
  const { confirm, dialog } = useConfirm();
  // ?q= and ?status= preset the filters when another view links here (Overview tiles, sign-in rows, findings).
  const sp = useSearchParams();
  const [q, setQ] = useState(() => sp.get('q') || '');
  const [role, setRole] = useState('');
  const [status, setStatusRaw] = useState(() => (STATUSES.includes(sp.get('status') || '') ? sp.get('status') || '' : ''));
  const [preset, setPreset] = useState<Preset | ''>(() => (PRESETS as readonly string[]).includes(sp.get('status') || '') ? (sp.get('status') as Preset) : '');
  const setStatus = (v: string) => {
    setStatusRaw(v);
    setPreset('');
  };
  const dq = useDebounced(q);
  const { data, loading, error, reload } = useApi<{ users: UserView[]; total: number; ldap_enforced?: boolean }>(`/api/v1/assurance/users${qs({ q: dq, role, status })}`);
  const ldapEnforced = !!data?.ldap_enforced;
  const shown = useMemo(() => (data?.users ?? []).filter((u) => inPreset(u, preset)), [data, preset]);
  const [editing, setEditing] = useState<UserView | null>(null);
  const [creating, setCreating] = useState(false);
  const [form, setForm] = useState(emptyForm);
  const [busy, setBusy] = useState(false);
  const [formError, setFormError] = useState('');
  const [violations, setViolations] = useState<{ code: string; message: string; message_en?: string }[]>([]);
  const [secret, setSecret] = useState<{ username: string; password: string } | null>(null);
  const [resetTarget, setResetTarget] = useState<UserView | null>(null);
  const [resetPw, setResetPw] = useState('');

  const open = (u: UserView | null) => {
    setFormError('');
    setViolations([]);
    if (u) {
      setEditing(u);
      setCreating(false);
      setForm({ username: u.username, display_name: u.display_name, email: u.email, person_ref: u.person_ref, role: u.role, permissions: (u.permissions || []).join(', '), password: '' });
    } else {
      setEditing(null);
      setCreating(true);
      // While LDAP is enforced a local account can only be an administrator or an access manager.
      setForm({ ...emptyForm, role: ldapEnforced ? 'access_manager' : emptyForm.role });
    }
  };
  const close = () => {
    setEditing(null);
    setCreating(false);
  };

  const submit = async () => {
    setBusy(true);
    setFormError('');
    setViolations([]);
    const body: Record<string, unknown> = {
      display_name: form.display_name,
      email: form.email,
      person_ref: form.person_ref,
      role: form.role,
      permissions: splitList(form.permissions),
    };
    let r;
    if (creating) {
      body.username = form.username;
      if (form.password) body.password = form.password;
      r = await apiCallRaw('POST', '/api/v1/assurance/users', body);
    } else if (editing) {
      if (editing.auth_source === 'ldap' || editing.auth_source === 'oidc') {
        delete body.role;
        delete body.permissions;
      }
      r = await apiCallRaw('PUT', `/api/v1/assurance/users/${editing.id}`, body);
    }
    setBusy(false);
    if (!r) return;
    if (!r.ok) {
      setFormError(r.json?.detail || r.json?.message || r.json?.error || `HTTP ${r.status}`);
      setViolations(r.json?.violations || []);
      return;
    }
    (r.json?.warnings || []).forEach((w: string) => toast(w, 'warning'));
    if (creating && r.json?.temporary_password) setSecret({ username: form.username, password: r.json.temporary_password });
    toast(creating ? t('assurance.identity.created') : t('assurance.identity.updated'), 'success');
    close();
    void reload();
  };

  const act = async (method: string, url: string, body?: unknown, okKey?: string) => {
    const r = await apiCallRaw(method, url, body);
    if (!r.ok) {
      toast(r.json?.detail || r.json?.message || r.json?.error || `HTTP ${r.status}`, 'error');
      return null;
    }
    if (okKey) toast(t(okKey), 'success');
    void reload();
    return r.json;
  };

  const doReset = async () => {
    if (!resetTarget) return;
    const r = await apiCallRaw('POST', `/api/v1/assurance/users/${resetTarget.id}/reset-password`, resetPw ? { password: resetPw } : {});
    if (!r.ok) {
      setViolations(r.json?.violations || []);
      setFormError(r.json?.detail || r.json?.message || r.json?.error || `HTTP ${r.status}`);
      return;
    }
    if (r.json?.temporary_password) setSecret({ username: resetTarget.username, password: r.json.temporary_password });
    else toast(t('assurance.identity.resetDone'), 'success');
    setResetTarget(null);
    setResetPw('');
    setFormError('');
    setViolations([]);
    void reload();
  };

  const columns: Column<UserView>[] = useMemo(
    () => [
      {
        key: 'username',
        header: t('assurance.identity.colUser'),
        render: (u) => (
          <div className="min-w-0">
            <div className="font-medium">{u.username}</div>
            <div className="text-xs text-muted">{u.display_name || u.email}</div>
          </div>
        ),
      },
      { key: 'role', header: t('assurance.identity.colRole'), render: (u) => t(`assurance.role.${u.role}`) },
      { key: 'auth_source', header: t('assurance.identity.colSource'), render: (u) => authSourceLabel(u.auth_source) },
      {
        key: 'status',
        header: t('assurance.identity.colStatus'),
        render: (u) => (
          <div className="flex flex-col items-start gap-1">
            <StatusBadge tone={STATUS_TONE[u.status] ?? 'neutral'} label={t(`assurance.identity.status.${u.status}`)} />
            {u.must_change_password && <StatusBadge tone="warn" label={t('assurance.identity.mustChange')} />}
            {u.local_login_blocked && <StatusBadge tone="warn" label={t('assurance.identity.localBlocked')} />}
          </div>
        ),
      },
      {
        key: 'mfa',
        header: t('mfa.users.header'),
        render: (u) =>
          u.mfa_exempt ? (
            <StatusBadge tone="info" label={t('mfa.users.sso')} />
          ) : (
            <span data-testid={`mfa-pill-${u.username}`} data-mfa={u.mfa_enabled ? 'on' : u.mfa_required ? 'missing' : 'off'}>
              {u.mfa_enabled ? <StatusBadge tone="ok" label={t('mfa.users.on')} /> : u.mfa_required ? <StatusBadge tone="warn" label={t('mfa.users.requiredMissing')} /> : <StatusBadge tone="neutral" label={t('mfa.users.off')} />}
            </span>
          ),
      },
      {
        key: 'last_login_at',
        header: t('assurance.identity.colLastLogin'),
        render: (u) => (
          <div>
            <div className="whitespace-nowrap">{u.last_login_at ? fmtRelative(u.last_login_at) : t('assurance.identity.never')}</div>
            <div className="text-xs text-muted font-mono">{u.last_login_ip}</div>
          </div>
        ),
      },
      {
        key: 'password',
        header: t('assurance.identity.colPassword'),
        render: (u) =>
          u.auth_source !== 'local' ? (
            <span className="text-muted">—</span>
          ) : (
            <div className="flex flex-col items-start gap-1">
              <span className="whitespace-nowrap">{u.password_age_days !== null ? t('assurance.identity.pwAge', { n: fmtNum(u.password_age_days) }) : <span className="text-muted">{t('assurance.identity.pwUnknown')}</span>}</span>
              {u.password_policy_ok === false && <StatusBadge tone="danger" label={t('assurance.identity.pwNoncompliant')} />}
              {u.password_policy_ok === true && <StatusBadge tone="ok" label={t('assurance.identity.pwCompliant')} />}
            </div>
          ),
      },
    ],
    [t],
  );

  const isSelf = (u: UserView) => me?.username?.toLowerCase() === u.username.toLowerCase();
  const setDisabled = async (u: UserView, disabled: boolean) => {
    // Disabling signs the person out at once, so it asks first; enabling again does not.
    if (disabled && !(await confirm({ title: t('assurance.identity.disableConfirmTitle'), body: t('assurance.identity.disableConfirmBody', { u: u.username }), confirmLabel: t('assurance.identity.disable') }))) return;
    void act('PUT', `/api/v1/assurance/users/${u.id}`, { disabled }, 'assurance.identity.updated');
  };
  const resetMfa = async (u: UserView) => {
    if (!(await confirm({ title: t('mfa.users.reset'), body: t('mfa.users.resetConfirm', { u: u.username }), confirmLabel: t('mfa.users.reset') }))) return;
    const out = await act('POST', `/api/v1/assurance/users/${u.id}/reset-mfa`);
    if (out) toast(out.was_enrolled ? t('mfa.users.resetDone') : t('mfa.users.resetNothing'), 'success');
  };
  const removeUser = async (u: UserView) => {
    if (await confirm({ title: t('assurance.identity.deleteTitle'), body: t('assurance.identity.confirmDelete', { u: u.username }), confirmLabel: t('assurance.common.delete') })) void act('DELETE', `/api/v1/assurance/users/${u.id}`, undefined, 'assurance.identity.deleted');
  };
  // Row actions: enable/disable is the row switch; the rest is in the overflow menu. Self-protection: no switch, password reset,
  // MFA reset or delete on the signed-in account.
  const rowActions = (u: UserView) => {
    const self = isSelf(u);
    return (
      <RowActions
        menuLabel={t('assurance.identity.ui85.actionsFor', { name: u.username })}
        testId={`user-actions-${u.username}`}
        toggle={self ? undefined : { checked: !u.disabled, onChange: (on) => void setDisabled(u, !on), label: u.disabled ? t('assurance.identity.enable') : t('assurance.identity.disable'), testId: `user-enabled-${u.username}` }}
        items={[
          { id: 'edit', label: t('assurance.common.edit'), icon: Pencil, onSelect: () => open(u) },
          { id: 'reset-password', label: t('assurance.identity.resetPassword'), icon: KeyRound, hidden: u.auth_source !== 'local' || self, onSelect: () => { setResetTarget(u); setResetPw(''); setFormError(''); setViolations([]); } },
          { id: 'reset-mfa', label: t('mfa.users.reset'), icon: ShieldOff, hidden: self || !u.mfa_enabled || u.mfa_exempt, onSelect: () => void resetMfa(u), testId: `mfa-reset-${u.username}` },
          { id: 'unlock', label: t('assurance.identity.unlock'), icon: Unlock, hidden: !u.locked, onSelect: () => void act('POST', `/api/v1/assurance/users/${u.id}/unlock`, undefined, 'assurance.identity.unlocked') },
          { id: 'delete', label: t('assurance.common.delete'), icon: Trash2, danger: true, hidden: self, onSelect: () => void removeUser(u) },
        ]}
      />
    );
  };

  const isLdap = editing?.auth_source === 'ldap';
  const isSso = editing?.auth_source === 'oidc';
  const isDirectory = isLdap || isSso;
  return (
    <>
      {dialog}
      <Panel
        rule
        title={
          <span className="inline-flex flex-wrap items-center gap-2">
            {t('assurance.identity.usersTitle')}
            {!canWrite && <NoteBadge testId="users-readonly-notice" tone="warn" label={t('assurance.identity.ui85.readOnly')} text={sodEnforced ? t('assurance.identity.readOnlySod') : t('assurance.identity.readOnlyRole')} />}
            {ldapEnforced && <NoteBadge testId="ldap-rule-banner" tone="info" label={t('assurance.identity.ui85.ldapRule')} text={t('assurance.identity.ldapRuleBanner')} />}
          </span>
        }
        // The account list is the main content and takes the free height; the sessions card below keeps its natural height (capped).
        className={`${FIT_PANEL} fit:flex-1`}
        bodyClassName={`p-2 ${FIT_BODY}`}
      >
        <Toolbar
          className="px-1 pb-2"
          testId="users-filters"
          search={{ value: q, onChange: setQ, placeholder: t('assurance.common.search') }}
          segmented={
            <SegmentedFilter
              label={t('assurance.identity.colStatus')}
              value={status || 'all'}
              onChange={(v) => setStatus(v === 'all' ? '' : v)}
              testId="users-status-filter"
              options={[{ id: 'all', label: t('assurance.common.all') }, ...(['active', 'locked', 'disabled'] as const).map((s) => ({ id: s, label: t(`assurance.identity.status.${s}`) }))]}
            />
          }
          filters={
            <>
              <div className="w-44">
                <Select value={role} onChange={setRole} options={[{ value: '', label: t('assurance.identity.allRoles') }, ...ROLES.map((r) => ({ value: r, label: t(`assurance.role.${r}`) }))]} />
              </div>
              {preset && (
                <span className="inline-flex h-7 items-center gap-1 rounded-md border border-border-strong bg-surface-2 pl-2 pr-1 text-xs text-foreground" data-testid="users-preset">
                  {preset === 'dormant' ? t('assurance.identity.statStale') : t('assurance.identity.ui85.presetEnabled')}
                  <button type="button" className="inline-flex h-5 w-5 cursor-pointer items-center justify-center rounded text-muted hover:bg-surface hover:text-foreground" aria-label={t('assurance.identity.ui85.presetClear')} title={t('assurance.identity.ui85.presetClear')} onClick={() => setPreset('')}>
                    <X className="h-3 w-3" aria-hidden="true" />
                  </button>
                </span>
              )}
            </>
          }
          actions={
            canWrite ? (
              <Btn variant="primary" onClick={() => open(null)}>
                <Plus className="w-3.5 h-3.5" /> {t('assurance.identity.newUser')}
              </Btn>
            ) : undefined
          }
        />
        {loading && !data ? (
          <SkeletonTable rows={8} cols={7} className="border-0" />
        ) : error ? (
          <ErrorBox error={error} onRetry={reload} />
        ) : (
          <DataTable<UserView>
            dense
            stickyHeader
            testId="users-table"
            columns={columns}
            rows={shown}
            rowKey={(u) => u.id}
            emptyTitle={t('assurance.common.noData')}
            onRowClick={canWrite ? open : undefined}
            rowLabel={(u) => u.username}
            rowActions={canWrite ? rowActions : undefined}
          />
        )}
      </Panel>

      <Modal
        open={creating || !!editing}
        onClose={close}
        title={creating ? t('assurance.identity.newUser') : t('assurance.identity.editUser', { u: editing?.username || '' })}
        footer={
          <>
            <Btn onClick={close}>{t('assurance.common.cancel')}</Btn>
            <Btn variant="primary" onClick={submit} loading={busy}>
              {t('assurance.common.save')}
            </Btn>
          </>
        }
      >
        {formError && <ErrorBox error={formError} />}
        {violations.length > 0 && (
          <ul className="text-xs text-danger list-disc pl-5">
            {violations.map((v) => (
              <li key={v.code}>{locale === 'en' && v.message_en ? v.message_en : v.message}</li>
            ))}
          </ul>
        )}
        {isLdap && <p className="text-xs text-muted">{t('assurance.identity.ldapManaged')}</p>}
        {isSso && <p className="text-xs text-muted" data-testid="sso-managed">{t('sso.users.managed')}</p>}
        <div className="grid grid-cols-2 gap-3">
          <Field label={t('assurance.identity.fUsername')} required>
            <TextInput value={form.username} disabled={!creating} onChange={(e) => setForm({ ...form, username: e.target.value })} />
          </Field>
          <Field label={t('assurance.identity.fRole')} required hint={ldapEnforced && !isDirectory ? t('assurance.identity.ldapLocalRoleHint') : undefined}>
            <Select value={form.role} disabled={isDirectory} onChange={(v) => setForm({ ...form, role: v })} options={ROLES.filter((r) => !ldapEnforced || isDirectory || r === 'admin' || r === 'access_manager' || r === form.role).map((r) => ({ value: r, label: t(`assurance.role.${r}`) }))} />
          </Field>
          <Field label={t('assurance.identity.fDisplayName')}>
            <TextInput value={form.display_name} onChange={(e) => setForm({ ...form, display_name: e.target.value })} />
          </Field>
          <Field label={t('assurance.identity.fEmail')}>
            <TextInput value={form.email} onChange={(e) => setForm({ ...form, email: e.target.value })} />
          </Field>
          <Field label={t('assurance.identity.fPersonRef')} hint={t('assurance.identity.fPersonRefHint')}>
            <TextInput value={form.person_ref} onChange={(e) => setForm({ ...form, person_ref: e.target.value })} />
          </Field>
          {creating && (
            <Field label={t('assurance.identity.fPassword')} hint={t('assurance.identity.fPasswordHint')}>
              <TextInput type="password" autoComplete="new-password" value={form.password} onChange={(e) => setForm({ ...form, password: e.target.value })} />
            </Field>
          )}
        </div>
        {/* Extra permissions are raw permission strings (e.g. reports:export), so they sit in the collapsed Advanced section. */}
        <Disclosure kind="advanced">
          <Field label={t('assurance.identity.fPerms')} hint={t('assurance.identity.fPermsHint')}>
            <TextInput value={form.permissions} disabled={isDirectory} onChange={(e) => setForm({ ...form, permissions: e.target.value })} />
          </Field>
        </Disclosure>
      </Modal>

      <Modal
        open={!!resetTarget}
        onClose={() => setResetTarget(null)}
        title={t('assurance.identity.resetTitle', { u: resetTarget?.username || '' })}
        footer={
          <>
            <Btn onClick={() => setResetTarget(null)}>{t('assurance.common.cancel')}</Btn>
            <Btn variant="primary" onClick={doReset}>
              {t('assurance.identity.resetPassword')}
            </Btn>
          </>
        }
      >
        {formError && <ErrorBox error={formError} />}
        {violations.length > 0 && (
          <ul className="text-xs text-danger list-disc pl-5">
            {violations.map((v) => (
              <li key={v.code}>{locale === 'en' && v.message_en ? v.message_en : v.message}</li>
            ))}
          </ul>
        )}
        <Field label={t('assurance.identity.fPassword')} hint={`${t('assurance.identity.resetHint')} ${t('assurance.identity.fPasswordHint')}`}>
          <TextInput type="password" autoComplete="new-password" value={resetPw} onChange={(e) => setResetPw(e.target.value)} />
        </Field>
      </Modal>

      <Modal
        open={!!secret}
        onClose={() => setSecret(null)}
        title={t('assurance.identity.tempTitle', { u: secret?.username || '' })}
        footer={
          <>
            <Btn
              onClick={async () => {
                if (!secret) return;
                // One-time password: if copying fails the dialog stays open so the password can be selected by hand below.
                if (await copyText(secret.password)) toast(t('assurance.common.copied'), 'success');
                else toast(t('i18nExtra.lib.copyFailed'), 'error');
              }}
            >
              <Copy className="w-3.5 h-3.5" /> {t('assurance.common.copy')}
            </Btn>
            <Btn variant="primary" onClick={() => setSecret(null)}>
              {t('assurance.common.close')}
            </Btn>
          </>
        }
      >
        <p className="text-xs text-warning">{t('assurance.identity.tempWarn')}</p>
        <CodeBlock>{secret?.password}</CodeBlock>
        <p className="text-xs text-muted">{t('assurance.identity.tempHint')}</p>
      </Modal>
    </>
  );
}
