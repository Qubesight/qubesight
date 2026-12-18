// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useCallback, useEffect, useMemo, useState } from 'react';
import { useParams, useRouter } from 'next/navigation';
import { AlertTriangle, CheckCircle2, LogIn, ShieldAlert, XCircle } from 'lucide-react';
import InfoHint from '@/components/ui/InfoHint';
import Stepper from '@/components/ui/Stepper';
import { CubeLoader } from '@/components/ui/CubeLoader';
import Button from '@/components/ui/Button';
import MetaList, { type MetaItem } from '@/components/ui/MetaList';
import Notice from '@/components/ui/Notice';
import { useI18n } from '@/i18n';
import { useAuth } from '@/lib/auth';
import { canonicalRole } from '@/lib/nav';
import { DATA_ACTION_ROLES, roleMayRead } from '@/lib/roleReads';
import { fmtNum, fmtPct, fmtTime } from '@/lib/format';
import type { ActionPreview, DiskPoint, NoiseTarget, PublicProposal, PublicRule } from '@/components/guardium/noise/types';
import { localizeApiBody } from '@/lib/apiError';

// Confirmation page of a mailed (or copied) action link. Public: the one-time token in the link is the credential.
// OPENING the page changes nothing (mail scanners pre-open links); the change is only POSTed by the button below.
// When the administrator requires sign-in, the same action goes through the session endpoints.

type Phase = 'loading' | 'ready' | 'submitting' | 'done' | 'error' | 'cancelled';

interface ConfirmResult {
  state: string;
  message?: string;
  code?: string;
  transient?: boolean;
  proposal?: PublicProposal;
  rule?: PublicRule;
  qs_rule?: { id: number; keep_per_minute: number; expires_at?: string; status: string };
  targets?: NoiseTarget[];
  warning?: string;
}

const TTL_LABEL = (t: (k: string, p?: Record<string, string | number>) => string, d: number) => (d === 0 ? t('actionLink.durForever') : t('actionLink.durDays', { n: d }));


function Shell({ children }: { children: React.ReactNode }) {
  const { t } = useI18n();
  return (
    <div className="min-h-screen w-full flex items-start sm:items-center justify-center bg-background p-4">
      <div className="w-full max-w-xl space-y-5 py-6">
        <div className="flex flex-col items-center text-center space-y-2">
          <h1 className="text-xl font-semibold text-foreground">QubeSight</h1>
          <p className="text-xs text-muted">{t('actionLink.tagline')}</p>
        </div>
        {children}
      </div>
    </div>
  );
}

const CARD_TONE = { neutral: 'border-border', success: 'border-success/40', danger: 'border-danger/40', warning: 'border-warning/40' };

/** The page card; its border carries the state tone (the icon inside repeats it). */
function Card({ children, tone = 'neutral', testId }: { children: React.ReactNode; tone?: 'neutral' | 'success' | 'danger' | 'warning'; testId?: string }) {
  return <div data-testid={testId} data-tone={tone} className={`space-y-4 rounded-lg border bg-surface p-5 ${CARD_TONE[tone]}`}>{children}</div>;
}

export default function ActionLinkPage() {
  const { t, locale } = useI18n();
  const params = useParams<{ token: string }>();
  // Broken percent-encoding (/a/%) makes decodeURIComponent throw: show the invalid-link page, not a client error.
  const token = (() => {
    try { return decodeURIComponent(String(params?.token || '')); } catch { return ''; }
  })();
  const auth = useAuth();
  // Applying the proposal is a write: the server refuses it to the auditor (read-only) and the account manager.
  const canApply = roleMayRead(canonicalRole(auth.user?.role), DATA_ACTION_ROLES);
  const router = useRouter();
  const [preview, setPreview] = useState<ActionPreview | null>(null);
  const [phase, setPhase] = useState<Phase>('loading');
  const [mode, setMode] = useState('');
  const [ttl, setTtl] = useState(30);
  // Target choice (noise management): Guardium (ignore) / QubeSight (summarize) / both.
  const [targets, setTargets] = useState<NoiseTarget[]>([]);
  const [result, setResult] = useState<ConfirmResult | null>(null);

  const load = useCallback(async () => {
    setPhase('loading');
    try {
      // Signed in: the session noise endpoint (no Guardium licence needed); otherwise the public preview (asks for sign-in).
      let p: ActionPreview;
      if (auth.isAuthenticated) {
        const r = await fetch(`/api/v1/noise/token/preview?token=${encodeURIComponent(token)}`, { cache: 'no-store' });
        p = (localizeApiBody(await r.json())) as ActionPreview;
      } else {
        const r = await fetch(`/api/v1/actions/preview?token=${encodeURIComponent(token)}`, { cache: 'no-store' });
        p = r.ok ? ((localizeApiBody(await r.json())) as ActionPreview) : ({ state: 'login_required', default_ttl_days: 0, require_login: true } as ActionPreview);
      }
      setPreview(p);
      if (p.state === 'ok') {
        setMode(p.default_mode || p.modes?.[0]?.mode || '');
        setTtl(p.default_ttl_days);
        setTargets(p.default_targets || p.targets || []);
      }
      setPhase('ready');
    } catch {
      setPreview(null);
      setResult({ state: 'error', message: t('actionLink.networkError'), transient: true });
      setPhase('error');
    }
  }, [token, auth.isAuthenticated, t]);

  useEffect(() => {
    if (auth.loading) return;
    void load();
  }, [auth.loading, load]);

  const confirm = async () => {
    if (!preview || preview.state !== 'ok') return;
    setPhase('submitting');
    try {
      // Confirmation always uses the session (no unauthenticated change); a signed-out user is sent to sign in from the preview.
      const r = await fetch('/api/v1/noise/token/confirm', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ token, mode, ttl_days: ttl, targets }),
      });
      const body = (localizeApiBody(await r.json().catch(() => ({})))) as ConfirmResult;
      setResult(body);
      setPhase(body.state === 'done' ? 'done' : 'error');
    } catch {
      setResult({ state: 'error', message: t('actionLink.networkError'), transient: true });
      setPhase('error');
    }
  };

  const tuple = preview?.proposal?.tuple;
  const ev = preview?.proposal?.evidence;
  const isIgnore = preview?.action === 'ignore';
  const modeInfo = useMemo(() => preview?.modes?.find((m) => m.mode === mode), [preview, mode]);
  const dash = t('actionLink.any');
  const toGuardium = targets.includes('guardium');
  const toQS = targets.includes('qubesight');

  if (phase === 'loading' || auth.loading) {
    return (
      <Shell>
        <div className="flex items-center justify-center gap-2 text-sm text-muted py-10" data-testid="action-loading"><CubeLoader className="w-4 h-4 animate-spin" />{t('actionLink.loading')}</div>
      </Shell>
    );
  }

  // Link states (links that cannot be used)
  if (preview && preview.state !== 'ok' && phase !== 'done' && phase !== 'error') {
    const st = preview.state;
    if (st === 'login_required') {
      return (
        <Shell>
          <Card tone="warning" testId="action-state-login_required">
            <div className="flex items-start gap-3"><LogIn className="w-5 h-5 text-warning shrink-0 mt-0.5" /><div><h2 className="font-semibold text-foreground">{t('actionLink.loginRequired')}</h2><p className="text-sm text-muted mt-1">{t('actionLink.loginRequiredHelp')}</p></div></div>
            <Button variant="primary" icon={<LogIn className="h-3.5 w-3.5" />} onClick={() => router.push(`/login?redirect=${encodeURIComponent(`/a/${token}`)}`)}>{t('actionLink.goLogin')}</Button>
          </Card>
        </Shell>
      );
    }
    const known = ['invalid', 'expired', 'used', 'revoked', 'decided', 'disabled', 'review_required', 'rate_limited'];
    const key = known.includes(st) ? st : 'invalid';
    return (
      <Shell>
        <Card tone={st === 'used' || st === 'decided' ? 'neutral' : 'danger'} testId={`action-state-${key}`}>
          <div className="flex items-start gap-3">
            <XCircle className={`mt-0.5 h-5 w-5 shrink-0 ${st === 'used' || st === 'decided' ? 'text-muted' : 'text-danger'}`} />
            <div>
              <h2 className="font-semibold text-foreground">{t(`actionLink.state.${key}`)}</h2>
              <p className="text-sm text-muted mt-1">{t(`actionLink.stateHelp.${key}`, { status: preview.status ? t(`actionLink.status.${preview.status}`) : '' })}</p>
            </div>
          </div>
        </Card>
      </Shell>
    );
  }

  if (phase === 'done' && result) {
    const rule = result.rule;
    return (
      <Shell>
        <Card tone="success" testId="action-done">
          <div className="flex items-start gap-3">
            <CheckCircle2 className="w-5 h-5 text-success shrink-0 mt-0.5" />
            <div className="space-y-2">
              {(result.rule || result.qs_rule) ? (
                <>
                  {result.qs_rule && (
                    <>
                      <h2 className="font-semibold text-foreground" data-testid="action-done-qs">{t('actionLink.doneQsTitle')}</h2>
                      <p className="text-sm text-foreground">{t('actionLink.doneQsBody', { n: result.qs_rule.keep_per_minute })}</p>
                      <p className="text-sm text-muted">{result.qs_rule.expires_at ? t('actionLink.doneExpires', { when: fmtTime(result.qs_rule.expires_at) }) : t('actionLink.doneForever')}</p>
                    </>
                  )}
                  {result.warning && <Notice tone="warn">{result.warning}</Notice>}
                </>
              ) : null}
              {result.rule ? (
                <>
                  <h2 className="font-semibold text-foreground">{t('actionLink.doneIgnoreTitle')}</h2>
                  <p className="text-sm text-foreground">{t('actionLink.doneIgnoreBody', { member: rule?.member || '', policy: rule?.policy_name || '' })}</p>
                  <p className="text-sm text-muted">{rule?.expires_at ? t('actionLink.doneExpires', { when: fmtTime(rule.expires_at) }) : t('actionLink.doneForever')}</p>
                  <p className="text-xs text-muted">{t('actionLink.doneUndo')}</p>
                </>
              ) : result.qs_rule ? null : (
                <>
                  <h2 className="font-semibold text-foreground">{t('actionLink.doneDismissTitle')}</h2>
                  <p className="text-sm text-muted">{t('actionLink.doneDismissBody')}</p>
                </>
              )}
            </div>
          </div>
        </Card>
      </Shell>
    );
  }

  if (phase === 'error' && result) {
    const known = ['used', 'expired', 'revoked', 'decided', 'invalid', 'review_required', 'disabled', 'rate_limited'];
    if (known.includes(result.state)) {
      return (
        <Shell>
          <Card tone="neutral" testId={`action-state-${result.state}`}>
            <div className="flex items-start gap-3"><XCircle className="mt-0.5 h-5 w-5 shrink-0 text-muted" /><div><h2 className="font-semibold text-foreground">{t(`actionLink.state.${result.state}`)}</h2><p className="text-sm text-muted mt-1">{t(`actionLink.stateHelp.${result.state}`, { status: '' })}</p></div></div>
          </Card>
        </Shell>
      );
    }
    return (
      <Shell>
        <Card tone="danger" testId="action-error">
          <div className="flex items-start gap-3">
            <AlertTriangle className="w-5 h-5 text-danger shrink-0 mt-0.5" />
            <div className="space-y-1">
              <h2 className="font-semibold text-foreground">{t('actionLink.errorTitle')}</h2>
              <p className="text-sm text-foreground break-words">{result.message || result.state}</p>
              {result.transient && <p className="text-sm text-muted">{t('actionLink.errorTransient')}</p>}
            </div>
          </div>
          {result.transient && (
            <Button variant="primary" onClick={() => { setResult(null); void load(); }}>{t('actionLink.retry')}</Button>
          )}
        </Card>
      </Shell>
    );
  }

  if (phase === 'cancelled') {
    return (
      <Shell>
        <Card testId="action-cancelled"><p className="text-sm text-foreground">{t('actionLink.cancelled')}</p></Card>
      </Shell>
    );
  }

  if (!preview || preview.state !== 'ok' || !tuple) {
    return <Shell><Card tone="danger" testId="action-state-invalid"><p className="text-sm">{t('actionLink.state.invalid')}</p></Card></Shell>;
  }

  const disks = (ev?.disks || []).filter((d: DiskPoint) => d.var_percent !== undefined);
  const submitting = phase === 'submitting';
  const tupleItems: MetaItem[] = [
    { label: t('actionLink.dbUser'), value: tuple.db_user },
    { label: t('actionLink.clientIp'), value: tuple.client_ip || dash },
    { label: t('actionLink.sourceProgram'), value: tuple.source_program || dash },
    { label: t('actionLink.server'), value: `${tuple.server_ip || dash} / ${tuple.service_name || dash}`, hidden: !(tuple.server_ip || tuple.service_name) },
    {
      label: t('actionLink.activity'),
      value: ev ? t('actionLink.activityLine', { hours: ev.window_hours ?? 0, perHour: fmtNum(ev.recent_per_hour), share: ev.share_percent ?? 0 }) : '',
      hidden: ev?.recent_per_hour === undefined,
    },
    {
      label: t('actionLink.before'),
      value: ev ? (ev.new_tuple ? t('actionLink.newTuple') : t('actionLink.baselineLine', { avg: fmtNum(ev.baseline_avg_per_active_hour), ratio: ev.ratio ?? 0 })) : '',
      hidden: ev?.recent_per_hour === undefined,
    },
    ...disks.map((d: DiskPoint) => ({
      label: `${t('actionLink.disk')}: ${d.host}`,
      value: `${fmtPct(Math.round(d.var_percent || 0), 0)}${d.var_growth_points_24h !== undefined ? ` (${d.var_growth_points_24h > 0 ? '+' : ''}${Math.round(d.var_growth_points_24h)} ${t('actionLink.points24h')})` : ''}`,
    })),
  ];
  return (
    <Shell>
      <Card testId="action-ready">
        <div className="flex items-start gap-3">
          <ShieldAlert className="w-5 h-5 text-warning shrink-0 mt-0.5" />
          <div>
            <h2 className="font-semibold text-foreground">{isIgnore ? t('actionLink.ignoreTitle') : t('actionLink.dismissTitle')}</h2>
            <p className="text-sm text-muted mt-1">{isIgnore ? t('actionLink.ignoreLead') : t('actionLink.dismissLead')}</p>
          </div>
        </div>

        <MetaList layout="grid" testId="action-tuple" className="rounded-lg bg-surface-2/50 px-3 py-2" items={tupleItems} />

        {isIgnore && (
          <>
            {(preview.targets || []).length > 0 && (
              <fieldset className="space-y-2" data-testid="action-targets">
                <legend className="text-sm font-medium text-foreground mb-1">{t('actionLink.targets')}</legend>
                {(preview.targets || []).map((x) => (
                  <div key={x} className={`flex items-start gap-2 rounded-md border px-3 py-2 text-sm ${targets.includes(x) ? 'border-border-strong bg-surface-2' : 'border-border'}`}>
                    <label className="flex flex-1 items-start gap-2 cursor-pointer">
                      <input type="checkbox" checked={targets.includes(x)} disabled={submitting} className="mt-1" data-testid={`action-target-${x}`}
                        onChange={(e) => setTargets((cur) => (e.target.checked ? [...cur.filter((c) => c !== x), x].sort() as NoiseTarget[] : cur.filter((c) => c !== x)))} />
                      <span className="font-medium text-foreground">{t(`actionLink.target.${x}`)}</span>
                    </label>
                    <InfoHint text={t(`actionLink.target.${x}Help`, { n: preview.keep_per_minute ?? 20 })} side="top" className="mt-0.5" />
                  </div>
                ))}
              </fieldset>
            )}
            {toGuardium && preview.modes && preview.modes.length > 1 && (
              <fieldset className="space-y-2" data-testid="action-modes">
                <legend className="text-sm font-medium text-foreground mb-1">{t('actionLink.level')}</legend>
                {preview.modes.map((m) => (
                  <label key={m.mode} className={`flex items-start gap-2 rounded-md border px-3 py-2 text-sm cursor-pointer ${mode === m.mode ? 'border-border-strong bg-surface-2' : 'border-border'}`}>
                    <input type="radio" name="mode" value={m.mode} checked={mode === m.mode} onChange={() => setMode(m.mode)} className="mt-1" disabled={submitting} />
                    <span><span className="font-medium text-foreground">{locale === 'en' ? m.label.en : m.label.tr}</span><span className="block text-xs text-muted">{m.action}</span></span>
                  </label>
                ))}
              </fieldset>
            )}
            <div className="flex items-center gap-3 text-sm">
              <label htmlFor="ttl" className="text-muted">{t('actionLink.duration')}</label>
              <select id="ttl" value={ttl} onChange={(e) => setTtl(Number(e.target.value))} disabled={submitting} className="rounded-lg border border-border bg-background px-3 py-1.5 text-sm" data-testid="action-ttl">
                {(preview.ttl_choices || [30]).map((d) => <option key={d} value={d}>{TTL_LABEL(t, d)}</option>)}
              </select>
            </div>
            <div className="border-t border-border pt-3 text-sm space-y-1.5" data-testid="action-willdo">
              <div className="font-semibold text-foreground">{t('actionLink.willDo')}</div>
              <Stepper
                testId="action-willdo-steps"
                steps={[
                  ...(toGuardium ? [
                    { id: 'g1', title: t('actionLink.step1', { member: preview.member_example || '', group: modeInfo?.group || '' }) },
                    { id: 'g2', title: t('actionLink.step2', { policy: preview.policy || '', action: modeInfo?.action || '' }) },
                    { id: 'g3', title: t('actionLink.step3') },
                  ] : []),
                  ...(toQS ? [{ id: 'qs', title: t('actionLink.stepQs', { n: preview.keep_per_minute ?? 20 }) }] : []),
                  { id: 'ttl', title: ttl === 0 ? t('actionLink.step4Forever') : t('actionLink.step4Ttl', { days: ttl }) },
                ]}
              />
              {toGuardium && <Notice tone="warn" size="xs" className="pt-1">{t('actionLink.warn')}</Notice>}
              {toQS && <Notice tone="warn" size="xs" className="pt-1">{t('actionLink.warnQs')}</Notice>}
            </div>
          </>
        )}

        <div className="flex flex-wrap items-center gap-3 pt-1">
          <Button
            variant="primary"
            size="lg"
            onClick={() => void confirm()}
            disabled={!canApply || submitting || (isIgnore && (preview.targets || []).length > 0 && targets.length === 0)}
            loading={submitting}
            data-testid="action-confirm"
          >
            {submitting ? t('actionLink.working') : isIgnore ? (toGuardium ? t('actionLink.confirmIgnore') : t('actionLink.confirmQs')) : t('actionLink.confirmDismiss')}
          </Button>
          <Button variant="secondary" size="lg" onClick={() => setPhase('cancelled')} disabled={submitting} data-testid="action-cancel">{t('actionLink.cancel')}</Button>
        </div>
        {!canApply && <p role="status" className="text-xs text-muted" data-testid="action-role-closed">{t('actionLink.roleClosed')}</p>}
        {preview.expires_at && <p className="text-xs text-muted">{t('actionLink.validUntil', { when: fmtTime(preview.expires_at) })}</p>}
      </Card>
    </Shell>
  );
}
