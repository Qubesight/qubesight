// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Report time range presets. The largest preset is "Last 1 year": "All" (all time) is not offered (an unbounded scan is dangerous
// on customer data in the terabytes). Older data is requested only with a custom start-end.

type ReportRelativePreset = '1h' | '24h' | '7d' | '30d' | '1y';

/**
 * Time range of a saved report template or the window of an old link: the old "all" opens as last 1 year; an unrecognized value
 * returns null (the caller uses its own default).
 */
export function normalizeReportPreset(v?: string | null): ReportRelativePreset | null {
  if (v === 'all') return '1y';
  return v === '1h' || v === '24h' || v === '7d' || v === '30d' || v === '1y' ? v : null;
}
