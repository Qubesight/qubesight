// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Shared types and helpers for Orchestration (formerly the AI hub) and the home page card.

export interface AIHubJob {
  id: string;
  availability: 'ok' | 'needs_setup';
  reason?: 'not_licensed' | 'no_llm' | 'no_smtp';
  reason_text?: { tr: string; en: string };
  edition: 'community' | 'enterprise';
  pending?: number;
  detail?: Record<string, number>;
  link: string;
}

/** A source awaiting a decision (overview: "Awaiting decision"). */
export interface AIHubInboxItem {
  source: string;
  state: 'waiting' | 'clear' | 'needs_setup' | 'unavailable';
  count: number;
  detail?: Record<string, number>;
  reason?: 'not_licensed' | 'no_llm' | 'no_smtp';
  reason_text?: { tr: string; en: string };
  link: string;
  /** The server marks the figure as old (not recomputed): never shown as a current number. */
  stale?: boolean;
}

/** An active agent or automation (overview: "Working"). */
export interface AIHubWorker {
  kind: 'agent' | 'rule';
  id: number;
  key?: string;
  name: string;
  name_en?: string;
  mode: 'preview' | 'approval' | 'automatic';
  running: boolean;
  last_run_at?: string;
  today_runs: number;
  today_proposals: number;
  link: string;
}

export interface AIHubOverview {
  assistant: { provider?: string; kind?: string; external_active: boolean; local_available: boolean; last_ok_at?: string; cooling_down?: boolean };
  /** Job list: the home page card reads this. */
  jobs: AIHubJob[];
  inbox?: AIHubInboxItem[];
  at_work?: AIHubWorker[];
  today?: { runs: number; proposals: number; tokens: number };
  paused?: boolean;
  generated_at: string;
}

export const AI_HUB_URL = '/api/v1/ai/overview';

/** The "Set up" link: the right settings tab for the reason. */
export function setupHref(job: AIHubJob): string {
  switch (job.reason) {
    case 'no_llm':
      return '/settings?tab=assistant';
    case 'no_smtp':
      return '/settings?tab=notify';
    default:
      return '/settings?tab=license';
  }
}

/** Setup link by reason (inbox row or job). */
export function reasonHref(reason?: string): string {
  return setupHref({ reason } as AIHubJob);
}

const OLD_DECISIONS = '/assistant/hub?tab=decisions';

/**
 * The server still names the old Orchestration "Decisions" tab in some links. Proposals are now a sub-view of the Decision Center:
 * `/decisions?source=<source>` (no source: `/decisions`). Other query parameters are dropped; every other link is returned as it is.
 */
export function decisionHref(link: string): string {
  const old = link.startsWith(OLD_DECISIONS) || link.startsWith('/decisions?tab=proposals');
  if (!old) return link;
  const source = new URLSearchParams(link.split('?')[1] ?? '').get('source');
  return source ? `/decisions?source=${encodeURIComponent(source)}` : '/decisions';
}

/** A job's target: the job itself if it is usable, otherwise where to set it up. */
export function jobHref(job: AIHubJob): string {
  return job.availability === 'ok' ? decisionHref(job.link) : setupHref(job);
}

/** Jobs awaiting a decision (those with a count, and usable), largest first. */
export function pendingJobs(jobs: AIHubJob[]): AIHubJob[] {
  return jobs.filter((j) => j.availability === 'ok' && (j.pending ?? 0) > 0).sort((a, b) => (b.pending ?? 0) - (a.pending ?? 0));
}
