// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Editors for every field of the real automation.Config (internal/automation/types.go), placed in the
// builder step they belong to. Basic fields are always visible; the rest sits behind a collapsible advanced-settings block inside the same step.
// Labels and option lists follow the product's automation wizard (dictionary keys automation.what, skip, check, action, limits, intent).

import React, { useState } from 'react';
import { ChevronDown } from 'lucide-react';
import { useI18n } from '@/i18n';
import type { AutoConfig } from '@/components/automation/types';
import { Select, Toggle } from '@/components/assurance/shared';
import InfoHint from '@/components/ui/InfoHint';
import { SEVERITIES, TICK_NOTE, type Choice } from './catalog';

export const OPS = ['DML', 'DDL', 'DCL', 'SELECT'];

export type SetCfg = (p: Partial<AutoConfig>) => void;
interface P { c: AutoConfig; set: SetCfg }

const IN = 'h-8 w-full rounded-md border border-border-strong bg-background px-2 text-sm text-foreground placeholder:text-muted focus:border-primary focus:outline-none';
const csv = (l: string[]) => l.join(', ');
const fromCsv = (s: string) => s.split(',').map((x) => x.trim()).filter(Boolean);

function L({ label, hint, children }: { label: string; hint?: string; children: React.ReactNode }) {
  return <label className="block space-y-0.5"><span className="text-xs text-muted">{label}{hint ? <InfoHint text={hint} /> : null}</span>{children}</label>;
}
function Chk({ on, onChange, label, testId }: { on: boolean; onChange: () => void; label: string; testId?: string }) {
  return (
    <label className="flex cursor-pointer items-center gap-1.5 text-xs text-foreground">
      <input type="checkbox" checked={on} onChange={onChange} data-testid={testId} />
      <span className={on ? 'font-medium' : ''}>{label}</span>
    </label>
  );
}
function Details({ id, children }: { id: string; children: React.ReactNode }) {
  const { t } = useI18n();
  const [open, setOpen] = useState(false);
  return (
    <div data-testid={`cfg-details-${id}`}>
      <button type="button" onClick={() => setOpen((v) => !v)} aria-expanded={open} className="flex items-center gap-1 text-xs font-medium text-primary hover:underline" data-testid={`cfg-details-toggle-${id}`}>
        <ChevronDown className={`h-3.5 w-3.5 transition-transform ${open ? '' : '-rotate-90'}`} aria-hidden="true" />{t('flows.cfg.advanced')}
      </button>
      {open && <div className="mt-1.5 space-y-1.5">{children}</div>}
    </div>
  );
}
const toggleIn = <T,>(list: T[], v: T) => (list.includes(v) ? list.filter((x) => x !== v) : [...list, v]);

/** Step 1, trigger: sensitive-table activity. */
export function SensitiveTrigger({ c, set, groups }: P & { groups: { id: number; label: string }[] }) {
  const { t } = useI18n();
  return (
    <div className="space-y-2" data-testid="cfg-sensitive">
      <p className="text-xs text-muted" data-testid="cfg-tick-note">{t(TICK_NOTE)}</p>
      <div>
        <span className="text-xs font-medium text-foreground">{t('flows.cfg.dataQ')}</span>
        <p className="text-xs text-muted">{t('flows.cfg.dataHelp')}</p>
        <div className="mt-1 max-h-28 divide-y divide-border overflow-auto rounded-md border border-border" data-testid="cfg-groups">
          <label className="flex cursor-pointer items-center gap-1.5 px-2 py-1 text-xs hover:bg-surface-2"><input type="checkbox" checked={c.group_ids.length === 0} onChange={() => set({ group_ids: [] })} /><span>{t('flows.cfg.allGroups')}</span></label>
          {groups.map((g) => (
            <label key={g.id} className="flex cursor-pointer items-center gap-1.5 px-2 py-1 text-xs hover:bg-surface-2"><input type="checkbox" checked={c.group_ids.includes(g.id)} onChange={() => set({ group_ids: toggleIn(c.group_ids, g.id) })} data-testid={`cfg-group-${g.id}`} /><span>{g.label}</span></label>
          ))}
        </div>
      </div>
      <div>
        <span className="text-xs font-medium text-foreground">{t('flows.cfg.opsQ')}</span>
        <div className="mt-1 space-y-1" data-testid="cfg-ops">
          {OPS.map((o) => <Chk key={o} on={c.operations.includes(o)} onChange={() => set({ operations: toggleIn(c.operations, o) })} label={t(`flows.cfg.op.${o}`)} testId={`cfg-op-${o}`} />)}
        </div>
        {c.operations.includes('SELECT') && <p role="alert" className="mt-1 text-xs text-warning" data-testid="cfg-select-warn">{t('flows.cfg.selectWarn')}</p>}
      </div>
      <Details id="trigger">
        <L label={t('flows.cfg.extraTables')}><input className={IN} value={csv(c.tables)} onChange={(e) => set({ tables: fromCsv(e.target.value) })} placeholder="hr.salaries, public.customers" data-testid="cfg-tables" /></L>
        <Toggle checked={c.no_groups} onChange={(b) => set({ no_groups: b })} label={t('flows.cfg.onlyExtra')} ariaLabel={t('flows.cfg.onlyExtraAria')} />
        <L label={t('flows.cfg.serversQ')}><input className={IN} value={csv(c.servers)} onChange={(e) => set({ servers: fromCsv(e.target.value) })} placeholder={t('flows.cfg.serversPh')} data-testid="cfg-servers" /></L>
        <L label={t('flows.cfg.dbsQ')}><input className={IN} value={csv(c.databases)} onChange={(e) => set({ databases: fromCsv(e.target.value) })} placeholder={t('flows.cfg.dbsPh')} data-testid="cfg-databases" /></L>
      </Details>
    </div>
  );
}

/** Step 1, trigger: new alert (kind alert_intent). */
export function AlertTrigger({ c, set, kindsList, agent }: P & { kindsList: Choice[]; agent?: boolean }) {
  const { t } = useI18n();
  const kinds = c.alert_kinds ?? [];
  return (
    <div className="space-y-2" data-testid="cfg-alert">
      <p className="text-xs text-muted" data-testid="cfg-tick-note">{t(TICK_NOTE)}</p>
      <div>
        <span className="text-xs font-medium text-foreground">{t('flows.cfg.kindsQ')} {agent ? t('flows.cfg.kindsAgent') : t('flows.cfg.kindsRule')}</span>{!agent && <InfoHint text={t('automation.intent.kinds.info')} />}
        <div className="mt-1 max-h-32 divide-y divide-border overflow-auto rounded-md border border-border" data-testid="cfg-kinds">
          {kindsList.map((k) => (
            <label key={k.id} className="flex cursor-pointer items-center gap-1.5 px-2 py-1 text-xs hover:bg-surface-2"><input type="checkbox" checked={kinds.includes(k.id)} onChange={() => set({ alert_kinds: toggleIn(kinds, k.id) })} data-testid={`cfg-kind-${k.id}`} /><span>{k.label}</span></label>
          ))}
        </div>
      </div>
      <L label={t('flows.cfg.minSevQ')} hint={agent ? undefined : t('automation.intent.minSeverity.info')}><Select ariaLabel={t('flows.cfg.minSevAria')} testId="cfg-min-severity" value={c.min_severity ?? 'medium'} onChange={(v) => set({ min_severity: v as AutoConfig['severity'] })} options={SEVERITIES.map((s) => ({ value: s.id, label: t('flows.cfg.andAbove', { v: t(s.label) }) }))} /></L>
      {!agent && <Details id="alert">
        <div className="flex items-start gap-1"><Toggle checked={!!c.quiet_hours} onChange={(b) => set({ quiet_hours: b })} label={t('flows.cfg.quietHours')} ariaLabel={t('flows.cfg.quietAria')} /><InfoHint text={t('automation.intent.quiet.info')} /></div>
        {c.quiet_hours && (
          <div className="grid grid-cols-2 gap-2">
            <L label={t('flows.cfg.quietStart')}><input className={IN} value={c.quiet_start ?? ''} onChange={(e) => set({ quiet_start: e.target.value })} data-testid="cfg-quiet-start" /></L>
            <L label={t('flows.cfg.quietEnd')}><input className={IN} value={c.quiet_end ?? ''} onChange={(e) => set({ quiet_end: e.target.value })} data-testid="cfg-quiet-end" /></L>
            <div className="col-span-2"><L label={t('flows.cfg.tzQ')}><input className={IN} value={c.tz} onChange={(e) => set({ tz: e.target.value })} placeholder={t('flows.cfg.tzPh')} data-testid="cfg-tz" /></L></div>
          </div>
        )}
        <L label={t('flows.cfg.refireQ')} hint={t('automation.intent.refire.info')}><input type="number" min={1} max={90} className={IN} value={c.refire_days ?? 7} onChange={(e) => set({ refire_days: Number(e.target.value) })} data-testid="cfg-refire" /></L>
      </Details>}
    </div>
  );
}

/** Step 2 row, excluded accounts: the activity of these accounts, applications and hosts never opens a ticket. */
export function SkipRule({ c, set, alert }: P & { alert?: boolean }) {
  const { t } = useI18n();
  if (alert) {
    return <L label={t('flows.cfg.exUsers')} hint={t('automation.intent.users.info')}><input className={IN} value={csv(c.exclude_users)} onChange={(e) => set({ exclude_users: fromCsv(e.target.value) })} placeholder={t('flows.cfg.exUsersPhAlert')} data-testid="cfg-users" /></L>;
  }
  return (
    <div className="space-y-1.5" data-testid="cfg-skip">
      <Toggle checked={c.exclude_service_accounts} onChange={(b) => set({ exclude_service_accounts: b })} label={t('flows.cfg.exService')} ariaLabel={t('flows.cfg.exService')} />
      <p className="text-xs text-muted">{t('flows.cfg.exServiceHelp')}</p>
      <Details id="skip">
        <L label={t('flows.cfg.exUsers')}><input className={IN} value={csv(c.exclude_users)} onChange={(e) => set({ exclude_users: fromCsv(e.target.value) })} placeholder={t('flows.cfg.exUsersPh')} data-testid="cfg-users" /></L>
        <L label={t('flows.cfg.exApps')}><input className={IN} value={csv(c.exclude_apps)} onChange={(e) => set({ exclude_apps: fromCsv(e.target.value) })} placeholder={t('flows.cfg.exAppsPh')} data-testid="cfg-apps" /></L>
        <L label={t('flows.cfg.exHosts')}><input className={IN} value={csv(c.exclude_hosts)} onChange={(e) => set({ exclude_hosts: fromCsv(e.target.value) })} placeholder={t('flows.cfg.exHostsPh')} data-testid="cfg-hosts" /></L>
      </Details>
    </div>
  );
}

/** Step 2 row, time: working hours are not an exclusion of people; they decide which hours of activity open a ticket. */
export function TimeRule({ c, set }: P) {
  const { t } = useI18n();
  return (
    <div className="space-y-1.5" data-testid="cfg-time">
      <Select ariaLabel={t('flows.cfg.hoursQ')} testId="cfg-hours-mode" value={c.hours_mode} onChange={(v) => set({ hours_mode: v as AutoConfig['hours_mode'] })}
        options={[{ value: 'always', label: t('flows.cfg.hoursAlways') }, { value: 'outside', label: t('flows.cfg.hoursOutside') }]} />
      {c.hours_mode === 'outside' ? (
        <>
          <div className="grid grid-cols-2 gap-2">
            <L label={t('flows.cfg.hoursStart')}><input className={IN} value={c.hours_start} onChange={(e) => set({ hours_start: e.target.value })} data-testid="cfg-hours-start" /></L>
            <L label={t('flows.cfg.hoursEnd')}><input className={IN} value={c.hours_end} onChange={(e) => set({ hours_end: e.target.value })} data-testid="cfg-hours-end" /></L>
          </div>
          <Toggle checked={c.weekdays_only} onChange={(b) => set({ weekdays_only: b })} label={t('flows.cfg.weekendOff')} ariaLabel={t('flows.cfg.weekendOff')} />
          <L label={t('flows.cfg.tzQ')}><input className={IN} value={c.tz} onChange={(e) => set({ tz: e.target.value })} placeholder={t('flows.cfg.tzPh')} data-testid="cfg-tz" /></L>
        </>
      ) : <p className="text-xs text-muted">{t('flows.cfg.hoursAllNote')}</p>}
    </div>
  );
}

/** Step 2 row, approved-change check. */
export function ChangesRule({ c, set }: P) {
  const { t } = useI18n();
  return (
    <div className="space-y-1.5" data-testid="cfg-changes">
      <Toggle checked={c.check_changes} onChange={(b) => set({ check_changes: b })} label={t('flows.cfg.chkChanges')} ariaLabel={t('flows.cfg.chkChangesAria')} />
      <Details id="changes">
        <p className="text-xs text-muted">{t('flows.cfg.windowQ')}</p>
        <div className="grid grid-cols-2 gap-2">
          <L label={t('flows.cfg.winBefore')}><input type="number" min={0} className={IN} value={c.window_before_minutes} onChange={(e) => set({ window_before_minutes: Number(e.target.value) })} data-testid="cfg-win-before" /></L>
          <L label={t('flows.cfg.winAfter')}><input type="number" min={0} className={IN} value={c.window_after_minutes} onChange={(e) => set({ window_after_minutes: Number(e.target.value) })} data-testid="cfg-win-after" /></L>
        </div>
        <Toggle checked={c.notify_covered} onChange={(b) => set({ notify_covered: b })} label={t('flows.cfg.askCovered')} ariaLabel={t('flows.cfg.askCovered')} />
      </Details>
    </div>
  );
}

/** Step 2 row, ticket caps. */
export function LimitsRule({ c, set, period, globalCap }: P & { period?: string; globalCap?: number }) {
  const { t } = useI18n();
    return (
    <div className="space-y-1.5" data-testid="cfg-limits">
      <L label={t('flows.cfg.capRun')}><input type="number" min={1} className={IN} value={c.max_per_run} onChange={(e) => set({ max_per_run: Number(e.target.value) })} data-testid="cfg-cap-run" /></L>
      <L label={t('flows.cfg.capDay')}><input type="number" min={1} className={IN} value={c.max_per_day} onChange={(e) => set({ max_per_day: Number(e.target.value) })} data-testid="cfg-cap-day" /></L>
      <L label={t(period === 'week' ? 'flows.cfg.capPersonWeek' : 'flows.cfg.capPersonDay')}><input type="number" min={1} className={IN} value={c.max_per_person} onChange={(e) => set({ max_per_person: Number(e.target.value) })} data-testid="cfg-cap-person" /></L>
      {globalCap !== undefined && <p className="text-xs text-muted" data-keep-visible data-testid="cfg-global-cap">{t('flows.cfg.globalCap', { n: globalCap })}<InfoHint text={t('automation.intent.caps.info', { n: globalCap })} /></p>}
    </div>
  );
}

/** Step 3, result: open a person ticket. The follow-up chain (reminder, escalation, no-answer days) is a global ticket setting, not per automation. */
export function TicketResult({ c, set }: P) {
  const { t } = useI18n();
  return (
    <div className="space-y-1.5 rounded border border-border p-2" data-testid="cfg-ticket">
      <L label={t('flows.cfg.mailLang')}><Select ariaLabel={t('flows.cfg.mailLang')} testId="cfg-lang" value={c.lang} onChange={(v) => set({ lang: v as AutoConfig['lang'] })} options={[{ value: '', label: t('flows.cfg.langByNotify') }, { value: 'tr', label: t('flows.cfg.langTr') }, { value: 'en', label: t('flows.cfg.langEn') }]} /></L>
      <L label={t('flows.cfg.ticketSev')}><Select ariaLabel={t('flows.cfg.ticketSev')} testId="cfg-severity" value={c.severity} onChange={(v) => set({ severity: v as AutoConfig['severity'] })} options={SEVERITIES.map((s) => ({ value: s.id, label: t(s.label) }))} /></L>
      <L label={t('flows.cfg.periodQ')}><Select ariaLabel={t('flows.cfg.periodAria')} testId="cfg-period" value={c.period} onChange={(v) => set({ period: v as AutoConfig['period'] })} options={[{ value: 'day', label: t('flows.cfg.periodDay') }, { value: 'week', label: t('flows.cfg.periodWeek') }]} /></L>
      <L label={t('flows.cfg.fallbackQ')}><input className={IN} value={c.fallback_mail} onChange={(e) => set({ fallback_mail: e.target.value })} placeholder={t('flows.cfg.fallbackPh')} data-testid="cfg-fallback" /></L>
      <div className="flex items-start gap-1"><Toggle checked={!!c.auto_close_expected} onChange={(b) => set({ auto_close_expected: b })} label={t('flows.cfg.autoClose')} ariaLabel={t('flows.cfg.autoCloseAria')} /><InfoHint text={t('automation.intent.autoClose.info')} /></div>
      <Details id="ticket">
        <L label={t('flows.cfg.tplTr')}><textarea className="min-h-[56px] w-full rounded-md border border-border-strong bg-background p-2 text-xs text-foreground" value={c.template_tr} onChange={(e) => set({ template_tr: e.target.value })} data-testid="cfg-template-tr" /></L>
        <L label={t('flows.cfg.tplEn')}><textarea className="min-h-[56px] w-full rounded-md border border-border-strong bg-background p-2 text-xs text-foreground" value={c.template_en} onChange={(e) => set({ template_en: e.target.value })} data-testid="cfg-template-en" /></L>
      </Details>
      <p className="text-xs text-muted" data-testid="cfg-followup">{t('flows.cfg.followNote')} <a href="/assurance/tickets" className="font-medium text-primary hover:underline" data-testid="cfg-ticket-settings-link">{t('flows.cfg.followLink')}</a></p>
    </div>
  );
}
