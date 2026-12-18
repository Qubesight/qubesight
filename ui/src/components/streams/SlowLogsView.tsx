// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Stream Sources -> Slow-operation logs: switches (off by default) for PostgreSQL duration lines, the MySQL/MariaDB slow query log and
// MongoDB slow operations, rows written / not written in the last 24 h, step-by-step enabling instructions per platform, the rate limit and
// the Azure PostgreSQL log_line_prefix. Setting: GET/PUT /api/v1/ingest/slowlogs (admin only; every change is written to the audit trail).

import React, { useCallback, useEffect, useState } from 'react';
import { ChevronDown, ChevronUp, Save } from 'lucide-react';
import { Card, CardHeader } from '@/components/ui/Card';
import Button from '@/components/ui/Button';
import { Kpi, KpiRow } from '@/components/ui/Kpi';
import StatusBadge from '@/components/ui/StatusBadge';
import Switch from '@/components/ui/Switch';
import InfoHint from '@/components/ui/InfoHint';
import Stepper, { type StepDef } from '@/components/ui/Stepper';
import CopyField from '@/components/ui/CopyField';
import { SkeletonCards } from '@/components/ui/Skeleton';
import { useI18n } from '@/i18n';
import { useAuth } from '@/lib/auth';
import { localizeApiBody } from '@/lib/apiError';
import { fmtNum } from '@/lib/format';

type Kind = 'pg_duration' | 'mysql_slow' | 'mongo_slow';
const KINDS: Kind[] = ['pg_duration', 'mysql_slow', 'mongo_slow'];
const PLATFORMS = ['azure', 'rds', 'self'] as const;
const RECOMMENDED_PG_PREFIX = '%m [%p] %c %q%u@%d %h app=%a ';

interface Settings {
  pg_duration: boolean;
  mysql_slow: boolean;
  mongo_slow: boolean;
  rate_per_sec: number;
  pg_log_line_prefix?: string;
}
interface Stat {
  kind: Kind;
  written_24h: number;
  dropped_24h: number;
}

const ASSIGN_RE = /\b[a-z_]+ = [^\s,;()]+/g;
const MONGO_RE = /db\.setProfilingLevel\(.*?\}\s*\)/;

export default function SlowLogsView() {
  const { t } = useI18n();
  const { user } = useAuth();
  const isAdmin = user?.role === 'admin';
  const [settings, setSettings] = useState<Settings | null>(null);
  const [stats, setStats] = useState<Stat[]>([]);
  const [defRate, setDefRate] = useState(500);
  const [open, setOpen] = useState<Record<string, boolean>>({});
  const [saving, setSaving] = useState(false);
  const [msg, setMsg] = useState<{ ok: boolean; text: string } | null>(null);
  const [loadErr, setLoadErr] = useState<string | null>(null);

  const load = useCallback(async () => {
    try {
      const res = await fetch('/api/v1/ingest/slowlogs', { cache: 'no-store' });
      const body = localizeApiBody(await res.json().catch(() => ({} as Record<string, unknown>)));
      if (!res.ok) throw new Error((typeof body.error === 'string' && body.error) || `HTTP ${res.status}`);
      setSettings(body.settings as Settings);
      setStats((body.stats as Stat[]) ?? []);
      if (typeof body.default_rate_per_sec === 'number') setDefRate(body.default_rate_per_sec);
      setLoadErr(null);
    } catch (e) {
      setLoadErr(e instanceof Error ? e.message : String(e));
    }
  }, []);
  useEffect(() => {
    load();
  }, [load]);

  const steps = (kind: Kind, platform: string): string[] => {
    const out: string[] = [];
    for (let i = 0; i < 10; i++) {
      const k = `slowlogs.steps.${kind}.${platform}.${i}`;
      const v = t(k);
      if (v === k) break;
      out.push(v);
    }
    return out;
  };

  const stepDefs = (kind: Kind, platform: string): StepDef[] =>
    steps(kind, platform).map((text, i) => {
      const values = [...(text.match(MONGO_RE) ?? []), ...(text.match(ASSIGN_RE) ?? [])];
      return {
        id: `${kind}-${platform}-${i}`,
        title: text,
        slot: values.length > 0 ? <div className="space-y-1">{values.map((v) => <CopyField key={v} value={v} label={v} />)}</div> : undefined,
      };
    });

  const save = async () => {
    if (!settings) return;
    setSaving(true);
    setMsg(null);
    try {
      const res = await fetch('/api/v1/ingest/slowlogs', {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(settings),
      });
      const body = localizeApiBody(await res.json().catch(() => ({} as Record<string, unknown>)));
      if (!res.ok) throw new Error((typeof body.error === 'string' && body.error) || `HTTP ${res.status}`);
      setMsg({ ok: true, text: t('slowlogs.saved') });
      load();
    } catch (e) {
      setMsg({ ok: false, text: t('slowlogs.saveFailed', { error: e instanceof Error ? e.message : String(e) }) });
    } finally {
      setSaving(false);
    }
  };

  if (loadErr) {
    return <div className="p-4 sm:p-6 text-sm text-danger">{loadErr}</div>;
  }
  if (!settings) {
    return (
      <div className="p-4 sm:p-6">
        <SkeletonCards count={3} />
      </div>
    );
  }
  const statOf = (k: Kind) => stats.find((s) => s.kind === k);

  return (
    <div className="p-4 sm:p-6 w-full min-w-0 flex flex-col gap-4" data-testid="slowlogs-view">
      <p className="text-sm text-muted">
        {t('slowlogs.lead')}
        <InfoHint text={`${t('slowlogs.sub')} ${t('slowlogs.info')}`} guide="integrations/slow-logs/" className="ml-1" />
      </p>
      <p className="text-xs text-warning" data-testid="slowlogs-off-by-default">{t('slowlogs.offByDefaultShort')}<InfoHint text={t('slowlogs.offByDefault')} className="ml-1" /></p>

      <div className="grid gap-4 lg:grid-cols-3 min-w-0">
        {KINDS.map((k) => {
          const st = statOf(k);
          const on = settings[k];
          return (
            <Card key={k} className="flex flex-col min-w-0" data-testid={`slowlog-card-${k}`}>
              <CardHeader
                title={t(`slowlogs.kinds.${k}`)}
                info={t(`slowlogs.kindDesc.${k}`)}
                actions={
                  <>
                    <StatusBadge tone={on ? 'ok' : 'neutral'} label={on ? t('slowlogs.enabled') : t('slowlogs.disabled')} />
                    <Switch checked={on} disabled={!isAdmin} onChange={(v) => setSettings({ ...settings, [k]: v })} label={t(`slowlogs.kinds.${k}`)} testId={`slowlog-toggle-${k}`} />
                  </>
                }
              />
              <div className="flex flex-col gap-3 p-4">
                <KpiRow className="grid-cols-2">
                  <Kpi compact label={t('slowlogs.written24h')} value={fmtNum(st?.written_24h ?? 0)} />
                  <Kpi compact label={t('slowlogs.dropped24h')} value={fmtNum(st?.dropped_24h ?? 0)} tone={(st?.dropped_24h ?? 0) > 0 ? 'warning' : 'default'} />
                </KpiRow>
                <button
                  type="button"
                  className="self-start inline-flex items-center gap-1 text-xs text-primary hover:underline"
                  onClick={() => setOpen({ ...open, [k]: !open[k] })}
                  aria-expanded={!!open[k]}
                  data-testid={`slowlog-howto-${k}`}
                >
                  {open[k] ? <ChevronUp className="h-3 w-3" aria-hidden="true" /> : <ChevronDown className="h-3 w-3" aria-hidden="true" />}
                  {open[k] ? t('slowlogs.hideHowTo') : t('slowlogs.howTo')}
                </button>
                {open[k] && (
                  <div className="flex flex-col gap-2 text-xs min-w-0">
                    {PLATFORMS.map((p) => (
                      <div key={p} className="min-w-0">
                        <div className="font-medium text-foreground">{t(`slowlogs.platforms.${p}`)}</div>
                        <Stepper steps={stepDefs(k, p)} testId={`slowlog-steps-${k}-${p}`} className="mt-1" />
                      </div>
                    ))}
                  </div>
                )}
              </div>
            </Card>
          );
        })}
      </div>

      <Card
        variant="setting"
        heading={t('slowlogs.settingsTitle')}
        footer={
          <>
            {msg && (
              <span role="status" className={`mr-auto text-xs ${msg.ok ? 'text-success' : 'text-danger'}`} data-testid="slowlog-msg">
                {msg.text}
              </span>
            )}
            {isAdmin ? (
              <Button variant="primary" size="sm" onClick={save} disabled={saving} data-testid="slowlog-save">
                <Save className="h-3.5 w-3.5" aria-hidden="true" />
                {saving ? t('slowlogs.saving') : t('slowlogs.save')}
              </Button>
            ) : (
              <span className="text-xs text-muted">{t('slowlogs.adminOnly')}</span>
            )}
          </>
        }
      >
        <div className="grid gap-4 lg:grid-cols-[1fr_2fr] min-w-0">
          <div className="min-w-0">
            <div className="flex items-center gap-1.5">
              <label className="text-xs font-medium text-foreground" htmlFor="slowlog-rate">{t('slowlogs.rate')}</label>
              <InfoHint text={t('slowlogs.rateHint', { n: defRate })} />
            </div>
            <input
              id="slowlog-rate"
              type="number"
              min={0}
              max={100000}
              disabled={!isAdmin}
              value={settings.rate_per_sec || 0}
              onChange={(e) => setSettings({ ...settings, rate_per_sec: Math.max(0, Math.min(100000, Number(e.target.value) || 0)) })}
              className="mt-1 h-8 w-40 rounded-md border border-border-strong bg-background px-2 text-sm"
              data-testid="slowlog-rate"
            />
          </div>
          <div className="min-w-0">
            <div className="flex items-center gap-1.5">
              <label className="text-xs font-medium text-foreground" htmlFor="slowlog-prefix">{t('slowlogs.prefixTitle')}</label>
              <InfoHint text={t('slowlogs.prefixHint')} />
            </div>
            <div className="mt-1 flex flex-wrap items-center gap-2 min-w-0">
              <input
                id="slowlog-prefix"
                type="text"
                spellCheck={false}
                disabled={!isAdmin}
                value={settings.pg_log_line_prefix ?? ''}
                placeholder="%t-%c-"
                onChange={(e) => setSettings({ ...settings, pg_log_line_prefix: e.target.value })}
                className="h-8 flex-1 min-w-[12rem] rounded-md border border-border-strong bg-background px-2 font-mono text-sm"
                data-testid="slowlog-prefix"
              />
              {isAdmin && (
                <Button variant="ghost" size="sm" onClick={() => setSettings({ ...settings, pg_log_line_prefix: RECOMMENDED_PG_PREFIX })}>
                  {t('slowlogs.prefixUseRecommended')}
                </Button>
              )}
            </div>
          </div>
        </div>
      </Card>
    </div>
  );
}
