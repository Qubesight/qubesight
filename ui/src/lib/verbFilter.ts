// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Command (verb) filter from dashboard to report. Dashboards uppercase the verb and count (SELECT and select are one row: analytics_dashboards.go
// perfVerbKey, analytics_dash_list.go "verbs", the Query Type card uniqExact(upper(verb))). The report filter is the same definition: a case-
// insensitive EXACT verb: a "SELECT" row also finds events written as select, but not "SELECT INTO". The value is the report's "~" (RE2) operator.

/** Escapes RE2 special characters. */
const reQuote = (v: string) => v.replace(/[\\.+*?()|[\]{}^$]/g, '\\$&');

/** Report filter: { key: 'verb', value: '~(?i)^VERB$' }. */
export const verbParam = (verb: string) => ({ key: 'verb', value: `~(?i)^${reQuote(verb.trim())}$` });
