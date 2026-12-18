// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Daily briefing (GET /api/v1/analysis/briefing): a short summary of the last 24 hours of the system each morning. There is no pop-up: the summary
// is the right-hand panel of the Decision Center (/decisions).

export type Loc = { tr: string; en: string };

export type BriefingSeverity = 'critical' | 'high' | 'medium' | 'info';

export interface BriefingItem {
  id: string;
  section: string;
  severity: BriefingSeverity;
  text: Loc;
  link: string;
  note?: Loc;
}

export interface BriefingSettings {
  enabled: boolean;
  time: string;
  updated_at?: string;
  updated_by?: string;
}

export interface Briefing {
  status: 'ready' | 'generating' | 'none';
  date?: string;
  today: string;
  is_today: boolean;
  generated_at?: string;
  zone?: string;
  from?: string;
  to?: string;
  summary?: Loc;
  items: BriefingItem[];
  more: number;
  source?: 'external' | 'local' | 'template';
  llm?: { source: string; provider?: string; kind?: string; model?: string };
  fallback?: string;
  /** English of the fallback. */
  fallback_en?: string;
  history: string[];
  generating: boolean;
  last_error?: string;
  last_error_en?: string;
  settings: BriefingSettings;
  next_at?: string;
  can_generate: boolean;
  /** Collected facts, only the sections the role can see (only the fields used here are typed). */
  facts?: { sources?: { stopped?: { asset: string }[] | null } };
}

/** Names of the sources the briefing's own facts call out as stopped (explicit fields; nothing is guessed from the text). */
export function briefingEntities(b: Pick<Briefing, 'facts'> | null | undefined): string[] {
  return (b?.facts?.sources?.stopped ?? []).map((x) => x.asset).filter(Boolean);
}

/** Worst severity of the checklist as the tone of the summary's first clause: red for critical/high, amber for medium, none otherwise. */
export function briefingTone(items: readonly { severity: BriefingSeverity }[]): 'danger' | 'warning' | undefined {
  if (items.some((i) => i.severity === 'critical' || i.severity === 'high')) return 'danger';
  if (items.some((i) => i.severity === 'medium')) return 'warning';
  return undefined;
}

/** Live checklist (GET /api/v1/analysis/briefing/live): items from facts collected now, same shape as the stored checklist. */
export interface BriefingLive {
  generated_at: string;
  items: BriefingItem[];
  more: number;
}

export const BRIEFING_URL = '/api/v1/analysis/briefing';
export const BRIEFING_LIVE_URL = '/api/v1/analysis/briefing/live';

/** The server's bilingual free text (TR field + "_en" field): in the English UI the English if present. */
export function pickLang(locale: string, tr?: string, en?: string): string {
  return (locale === 'en' && en ? en : tr) || '';
}
