// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Plain-language sentences generated from a flow spec, shown in the settings panel (one per section and the whole automation at the top).
// They follow the same real config the editors change, so they update live.

import { actionOf, DEFAULT_CFG, SEVERITIES, TRIGGERS, type AgentDef, type FlowSpec, type T } from './catalog';
import { modeText, readySteps } from './flowModel';

export interface Summaries { s1: string; s2: string; s3: string; s4: string; full: string }

const up = (s: string) => (s ? s[0].toLocaleUpperCase() + s.slice(1) : s);

export function summarize(f: FlowSpec, agents: AgentDef[], t: T, groupName: (id: number) => string | undefined = () => undefined): Summaries {
  const c = f.cfg ?? DEFAULT_CFG;
  const join = (xs: string[]) => (xs.length <= 1 ? xs.join('') : `${xs.slice(0, -1).join(', ')} ${t('flows.sum.and')} ${xs[xs.length - 1]}`);
  const def = TRIGGERS.find((x) => x.key === f.trigger?.key);
  let s1 = t('flows.sum.notChosen');
  if (def && f.trigger) {
    if (def.key === 'sensitive_dml') {
      const groups = c.group_ids.map(groupName).filter(Boolean) as string[];
      const where = c.no_groups ? t('flows.sum.inTables', { v: c.tables.join(', ') || t('flows.sum.selectedTables') })
        : groups.length && c.tables.length ? t('flows.sum.inGroupsAndTables', { g: join(groups), v: c.tables.join(', ') })
        : groups.length ? t('flows.sum.inGroups', { v: join(groups) }) : c.tables.length ? t('flows.sum.inTables', { v: c.tables.join(', ') }) : t('flows.sum.inAllGroups');
      const srv = `${c.servers.length ? ` ${t('flows.sum.onServers', { v: join(c.servers) })}` : ''}${c.databases.length ? ` ${t('flows.sum.onDatabases', { v: join(c.databases) })}` : ''}`;
      s1 = t('flows.sum.sens', { where, srv, ops: c.operations.length ? c.operations.join(` ${t('flows.sum.or')} `) : t('flows.sum.noOp') });
    } else if (def.key === 'alert') {
      const sev = SEVERITIES.find((x) => x.id === c.min_severity)?.label;
      s1 = t('flows.sum.alert', { sev: sev ? t(sev) : '', n: (c.alert_kinds ?? []).length }).trim();
    } else {
      s1 = [t(def.label), ...Object.values(f.trigger.opts)].join(' · ');
    }
  }
  const parts: string[] = [];
  for (const s of readySteps(f)) {
    if (s.type === 'agent') parts.push(t('flows.sum.agentJudges', { name: agents.find((a) => a.key === s.agent)?.label ?? t('flows.sum.theAgent') }));
    else if (s.rule === 'skip') {
      const ex = [c.exclude_service_accounts ? t('flows.sum.svc') : '', c.exclude_users.length ? t('flows.sum.nUsers', { n: c.exclude_users.length }) : '', c.exclude_apps.length ? t('flows.sum.nApps', { n: c.exclude_apps.length }) : '', c.exclude_hosts.length ? t('flows.sum.nHosts', { n: c.exclude_hosts.length }) : ''].filter(Boolean);
      parts.push(ex.length ? t('flows.sum.excluded', { v: join(ex) }) : t('flows.sum.noneExcluded'));
    } else if (s.rule === 'time') parts.push(c.hours_mode === 'outside' ? t('flows.sum.offOnly') : t('flows.sum.anyHour'));
    else if (s.rule === 'changes') parts.push(c.check_changes ? t('flows.sum.noRecord') : t('flows.sum.recordsIgnored'));
    else if (s.rule === 'limits') parts.push(t('flows.sum.limits', { run: c.max_per_run, day: c.max_per_day }));
    else if (s.rule === 'cond') parts.push(t('flows.sum.condContinue', { v: s.opt ?? '' }));
  }
  const s2 = parts.length ? parts.join('; ') : t('flows.sum.noSteps');
  const res = f.results.filter((r) => r.action);
  const modeOf = (m?: FlowSpec['results'][number]['mode']) => (m ? modeText(t, m).toLocaleLowerCase() : '');
  const resText = (r: (typeof res)[number]) => {
    const a = actionOf(r.action);
    const what = a.key === 'open_person_tickets' ? t(c.period === 'week' ? 'flows.sum.ticketWeek' : 'flows.sum.ticketDay') : t(a.label).toLocaleLowerCase();
    return r.cond ? t('flows.sum.ifThen', { cond: r.cond, what }) : what;
  };
  const s3 = res.length ? res.map(resText).join('; ') : t('flows.sum.noResult');
  const s4 = res.length ? res.map((r) => `${t(actionOf(r.action).label)}: ${modeOf(r.mode) || t('flows.sum.noMode')}`).join(' · ') : t('flows.sum.noResultYet');
  const modes = Array.from(new Set(res.map((r) => modeOf(r.mode)).filter(Boolean)));
  const full = f.trigger && res.length ? `${up(s1)}; ${s2} → ${s3}${modes.length ? ` (${modes.join(', ')})` : ''}.` : t('flows.sum.fill');
  return { s1: up(s1), s2: up(s2), s3: up(s3), s4, full };
}
