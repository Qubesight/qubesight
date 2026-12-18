// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Where a report is used: report alerts and scheduled deliveries both point at a report by its name (report_name). Editing such a report asks first.

export type ReportUsage = { alerts: string[]; deliveries: string[] };

type Named = { name: string; report_name: string };

const key = (s: string) => s.trim().toLocaleLowerCase();

/** Names of the alerts and deliveries that reference `reportName` (same name rule as the server: case-insensitive, trimmed). */
export function usageOf(reportName: string, alerts: Named[], deliveries: Named[]): ReportUsage {
  const k = key(reportName);
  const pick = (xs: Named[]) => xs.filter((x) => key(x.report_name) === k).map((x) => x.name).filter(Boolean);
  return { alerts: pick(alerts), deliveries: pick(deliveries) };
}

export const usageCount = (u: ReportUsage) => u.alerts.length + u.deliveries.length;

/** At most `cap` names in total are listed; the rest is "+N more" (alerts first, then deliveries). */
export function usageLines(u: ReportUsage, cap: number): { alerts: string[]; deliveries: string[]; more: number } {
  const a = u.alerts.slice(0, cap);
  const d = u.deliveries.slice(0, Math.max(0, cap - a.length));
  return { alerts: a, deliveries: d, more: usageCount(u) - a.length - d.length };
}

/** "<name> (copy)", then "<name> (copy 2)", ... : the first one no existing report name (case-insensitive) already has. */
export function uniqueCopyName(base: string, existing: string[], word: string): string {
  const taken = new Set(existing.map(key));
  const first = `${base} (${word})`;
  if (!taken.has(key(first))) return first;
  for (let n = 2; ; n++) {
    const c = `${base} (${word} ${n})`;
    if (!taken.has(key(c))) return c;
  }
}
