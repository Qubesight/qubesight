// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Person tickets: API types and small helpers.

export type TicketStatus = 'open' | 'awaiting_reply' | 'replied' | 'follow_up_sent' | 'reminded' | 'escalated' | 'closed';
export type Severity = 'critical' | 'high' | 'medium' | 'low' | 'info';
export type AiClass = '' | 'explained_consistent' | 'explained_no_record' | 'vague' | 'denies';

export interface PersonTicket {
  id: string;
  person_name: string;
  person_mail: string;
  person_department: string;
  manager_name: string;
  manager_mail: string;
  person_kind: string;
  person_source: string;
  db_user: string;
  db_server: string;
  db_type: string;
  client_ip: string;
  subject: string;
  /** When the server sends an English subject, the English UI shows it. */
  subject_en?: string;
  severity: Severity;
  status: TicketStatus;
  origin: 'alert' | 'report' | 'assistant' | 'manual' | 'automation';
  origin_ref: string;
  lang: string;
  reopen: Record<string, unknown>;
  ai_class: AiClass;
  ai_reason_tr: string;
  ai_reason_en: string;
  ai_next: '' | 'close' | 'follow_up' | 'escalate' | 'wait';
  ai_draft_tr: string;
  ai_draft_en: string;
  ai_source: '' | 'llm' | 'rules';
  ai_change_note: string;
  ai_at: string | null;
  attention: boolean;
  attention_reason: string;
  reminders_sent: number;
  awaiting_since: string | null;
  last_out_at: string | null;
  replied_at: string | null;
  escalated_at: string | null;
  created_by: string;
  created_at: string;
  updated_at: string;
  last_activity_at: string;
  closed_by: string;
  closed_why: string;
  closed_at: string | null;
  evidence_count: number;
}

export interface TicketMessage {
  id: number;
  ticket_id: string;
  direction: 'out' | 'in' | 'system';
  kind: 'question' | 'reply' | 'follow_up' | 'reminder' | 'escalation' | 'note';
  author: string;
  to: string;
  subject: string;
  body: string;
  with_link: boolean;
  send_state: 'none' | 'pending' | 'sent' | 'failed' | 'not_sent';
  attempts: number;
  last_error: string;
  sent_at: string | null;
  created_at: string;
}

export interface EvidenceRow {
  id?: number;
  time: string;
  server: string;
  db_user: string;
  os_user?: string;
  client_ip: string;
  db_type?: string;
  verb: string;
  object: string;
  statement: string;
  rows?: number;
  source?: string;
}

export interface TicketDetailResp {
  ticket: PersonTicket;
  messages: TicketMessage[];
  evidence: EvidenceRow[];
  mail_configured: boolean;
  reply_link: boolean;
  /** What {{events}} in outgoing messages became in the mail (same masking; the escalation variant carries no SQL). */
  events_text?: string;
  events_text_no_sql?: string;
  mail_sql_policy?: MailSqlPolicy;
  /** Delivery state of the last outgoing message (whether the ticket loop retries it by itself). */
  delivery?: TicketDelivery;
  /** Nobody answered after the escalation (attention_reason = unanswered). */
  unanswered?: boolean;
}

export interface TicketDelivery {
  state: 'sent' | 'pending' | 'failed' | 'not_sent' | 'none';
  kind?: string;
  attempts: number;
  max_attempts: number;
  next_attempt_at?: string;
  last_error?: string;
  auto_retry: boolean;
}

/** Key of the delivery line: null when sent or nothing to send; otherwise retrying, waiting for a mail server, or gave up. */
export function deliveryLineKey(d: TicketDelivery | undefined): 'retrying' | 'waitingServer' | 'gaveUp' | null {
  if (!d || d.state === 'sent' || d.state === 'none') return null;
  if (d.state === 'not_sent') return d.auto_retry ? 'waitingServer' : null;
  if (d.state === 'failed' && !d.auto_retry) return 'gaveUp';
  return 'retrying';
}

/** SQL policy of mails: open as recorded, smart masks only sensitive values, strict carries no SQL. */
export type MailSqlPolicy = 'open' | 'smart' | 'strict';

/** Mail body variables (same names as on the server). */
export const VAR_EVENTS = '{{events}}';
export const VAR_EVENT_COUNT = '{{event_count}}';

/** Fills the body variables as the mail does (the first {{events}} becomes the list, later ones are dropped, as on the server). */
export function expandMailVars(body: string, eventsText: string | undefined, count: number): string {
  let out = body.split(VAR_EVENT_COUNT).join(String(count));
  const i = out.indexOf(VAR_EVENTS);
  if (i < 0 || eventsText === undefined) return out;
  out = out.slice(0, i) + eventsText + out.slice(i + VAR_EVENTS.length).split(VAR_EVENTS).join('');
  return out;
}

export interface TicketScope {
  alert_ids?: number[];
  rows?: Array<Partial<EvidenceRow> & { time?: string }>;
  report?: string;
  origin?: string;
  origin_ref?: string;
  /** Ticket language (tr | en); empty = the product's notification language. */
  lang?: string;
}

export interface PlanPerson { name: string; mail: string; department: string; manager_name: string; manager_mail: string; kind: string; source: string }

export interface PlannedTicket {
  key: string;
  person: PlanPerson;
  db_users: string[];
  servers: string[];
  severity: Severity;
  subject: string;
  mail_text: string;
  /** Preview text of {{events}} (same masking). */
  events_text?: string;
  /** SQL policy of the mail; 'off' = SQL switched off in the settings. */
  mail_sql_policy?: MailSqlPolicy | 'off';
  evidence: EvidenceRow[];
  evidence_total: number;
  existing_ticket?: string;
  origin: string;
  origin_ref: string;
  needs_mail: boolean;
  from_ldap?: boolean;
  matched_by?: 'db' | 'os' | '';
  matched_account?: string;
  conflict?: { by: 'db' | 'os'; account: string; person: PlanPerson };
}

export interface Unresolved { db_user: string; os_user?: string; server: string; client_ip?: string; reason: string; rows: number }

export interface LdapInfo { looked: number; found: number; capped: number; out_of_budget: number; unreachable: number; cap: number }

export interface TicketPlan {
  tickets: PlannedTicket[];
  unresolved: Unresolved[];
  mail_configured: boolean;
  reply_link: boolean;
  public_url_set: boolean;
  lang: string;
  input_rows: number;
  ldap?: LdapInfo;
  identity_order?: string;
  time_unknown?: number;
}

export interface CreatedRow { key: string; ticket_id?: string; existing: boolean; evidence_added: number; send_state?: string; skipped?: string; error?: string }

export interface TicketSettings {
  reply_link_enabled: boolean;
  token_ttl_days: number;
  remind_after_days: number;
  escalate_after_days: number;
  /** Days after the escalation before a ticket counts as unanswered (1-60, default 3). */
  unanswered_after_days?: number;
  max_reminders: number;
  signature: string;
  contact_mail: string;
  include_statement: boolean;
  mail_sql_policy: MailSqlPolicy;
  ldap_lookup: boolean;
  identity_order: 'db_first' | 'os_first' | 'db_only' | 'os_only';
  name_rule: { strip_prefixes?: string[]; strip_suffixes?: string[]; regex?: string };
}

/** System note in the form "sys:<key>|arg1|arg2"; null when it is not a key (a plain note). */
export function parseSys(body: string): { key: string; args: string[] } | null {
  if (!body.startsWith('sys:')) return null;
  const [key, ...args] = body.slice(4).split('|');
  return { key, args };
}

/** Closing reason shown to a person: a system reason code is translated into the user's language, a typed reason is shown as written. */
export function whyText(t: (k: string, v?: Record<string, string | number>) => string, why: string): string {
  return why === 'app_account' ? t('personTickets.why.app_account') : why;
}

/** Change-record check note ("found:CHG1|Closed|user", "not_found:A,B", "no_ref" ...) -> dictionary key + variables. */
export function parseChangeNote(note: string): { key: string; vars: Record<string, string> } | null {
  if (!note) return null;
  const ix = note.indexOf(':');
  const kind = ix < 0 ? note : note.slice(0, ix);
  const rest = ix < 0 ? '' : note.slice(ix + 1);
  if (kind === 'found' || kind === 'unapproved' || kind === 'not_found') {
    return { key: kind, vars: { key: rest.split('|')[0] || '' } };
  }
  if (kind === 'no_ref' || kind === 'no_source' || kind === 'lookup_error') return { key: kind, vars: {} };
  return null;
}

/** Light check of a mail address (the server does the real check). */
export function looksLikeMail(s: string): boolean {
  return /^[^\s@<>,;"]+@[^\s@<>,;"]+\.[^\s@<>,;"]+$/.test(s.trim());
}
