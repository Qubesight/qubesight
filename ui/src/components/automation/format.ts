// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

import { KIND_ALERT_INTENT, normConfig, type AutoRule } from './types';

// Automations: readable text of reason codes (an unknown code is shown as is).
const KNOWN = new Set([
  'unmapped', 'no_mail', 'service_account', 'shared_needs_ip', 'ldap_not_found', 'ldap_no_mail', 'ldap_ambiguous', 'ldap_unreachable', 'ldap_budget', 'ldap_cap', 'no_user',
  'excluded_user', 'excluded_app', 'excluded_host', 'business_hours', 'run_cap', 'day_cap', 'person_cap', 'fallback_recipient', 'mail_not_configured', 'send_failed',
  'quiet_hours', 'already_asked', 'no_db_user', 'platform_kind', 'global_cap', 'alert_gone',
]);

export function reasonText(t: (k: string, p?: Record<string, string | number>) => string, reason: string): string {
  return KNOWN.has(reason) ? t(`automation.reason.${reason}`) : reason;
}

type T = (k: string, p?: Record<string, string | number>) => string;

/** What the rule watches: alert kinds for intent mail, sensitive groups (+ tables) otherwise. */
export function scopeText(t: T, r: AutoRule): string {
  const c = normConfig(r.config);
  if (r.kind === KIND_ALERT_INTENT) return t('automation.intent.scope', { n: (c.alert_kinds ?? []).length });
  const what = c.group_ids.length ? t('automation.scope.groups', { n: c.group_ids.length }) : t('automation.scope.allGroups');
  return c.tables.length ? `${what} + ${t('automation.scope.tables', { n: c.tables.length })}` : what;
}

/** Which activity counts: operations for sensitive-data rules, minimum severity for intent mail. */
export function filterText(t: T, r: AutoRule): string {
  const c = normConfig(r.config);
  if (r.kind === KIND_ALERT_INTENT) return t('orch.agents.trig.sevPlus', { sev: t(`personTickets.sev.${c.min_severity || 'medium'}`).toLowerCase() });
  return c.operations.join('/') || '—';
}

